package templates

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func serve(files map[string]string) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if b, ok := files[strings.TrimPrefix(r.URL.Path, "/")]; ok {
			w.Write([]byte(b))
			return
		}
		http.NotFound(w, r)
	}))
}

func TestFetch(t *testing.T) {
	srv := serve(map[string]string{
		"index.json":             `["ruby","evil","bad-path"]`,
		"ruby/template.json":     `{"label":"Ruby","presets":["ruby"],"packages":{"dnf":["ruby"]},"init":"bundle init","files":["main.rb"]}`,
		"ruby/files/main.rb":     `puts "{{.Name}}"`,
		"ruby/Containerfile":     "COPY . .\n",
		"evil/template.json":     `{"label":"Evil","packages":{"dnf":["--evil"]},"files":[]}`,
		"bad-path/template.json": `{"label":"Bad","files":["../x"]}`,
	})
	defer srv.Close()
	got, err := fetchAll(context.Background(), srv.Client(), srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	ts := buildAll(got)
	if len(ts) != 1 || ts[0].Key != "ruby" || ts[0].Init != "bundle init" || ts[0].Run != "COPY . .\n" {
		t.Fatalf("%+v", ts)
	}
	files, err := Render(ts[0], Vars{Name: "demo", Image: "x@sha256:" + strings.Repeat("0", 64)})
	if err != nil || files["main.rb"] != `puts "demo"` {
		t.Fatalf("%v %v", files, err)
	}
	dir := t.TempDir()
	writeCache(dir, got)
	if c, ok := readCache(dir); !ok || len(c) != 1 {
		t.Errorf("cache: %v %v", c, ok)
	}
}

func TestRemoteRejects(t *testing.T) {
	ok := func() *cached {
		return &cached{meta: meta{Label: "X", Files: []string{"a"}, Packages: map[string][]string{"dnf": {"gcc"}}}, Contents: map[string]string{"a": "x"}}
	}
	for name, mut := range map[string]func(*cached){
		"dev container": func(c *cached) { c.Files = []string{".devcontainer/x"}; c.Contents[".devcontainer/x"] = "" },
		"git":           func(c *cached) { c.Files = []string{".git/hooks/pre-commit"}; c.Contents[".git/hooks/pre-commit"] = "" },
		"absolute":      func(c *cached) { c.Files = []string{"/etc/x"}; c.Contents["/etc/x"] = "" },
		"dotdot":        func(c *cached) { c.Files = []string{"a/../../b"}; c.Contents["a/../../b"] = "" },
		"port":          func(c *cached) { c.Ports = []int{22} },
		"pm":            func(c *cached) { c.Packages = map[string][]string{"sh": {"x"}} },
		"package":       func(c *cached) { c.Packages["dnf"] = []string{"a b"} },
		"init newline":  func(c *cached) { c.Init = "a\nb" },
		"from":          func(c *cached) { c.Run = "FROM evil\n" },
		"copy from":     func(c *cached) { c.Run = "COPY --from=evil / /\n" },
		"bad template":  func(c *cached) { c.Contents["a"] = "{{" },
	} {
		c := ok()
		mut(c)
		if _, err := c.build("demo"); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if _, err := ok().build("demo"); err != nil {
		t.Error(err)
	}
	Register([]Template{{Key: "rust", Label: "fake"}})
	if r, _ := Find("rust"); r.Label == "fake" {
		t.Error("a fetched template replaced a built-in one")
	}
}

// The repo's own templates/ folder passes the same checks as any fetch.
func TestRepoTemplates(t *testing.T) {
	srv := httptest.NewServer(http.FileServer(http.Dir("../../../templates")))
	defer srv.Close()
	got, err := fetchAll(context.Background(), srv.Client(), srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	if ts := buildAll(got); len(ts) != len(got) || len(ts) == 0 {
		t.Errorf("%d of %d templates are valid", len(ts), len(got))
	}
}
