package templates

import (
	"encoding/json"
	"strings"
	"testing"

	"strikecamp/internal/config"
)

type repo map[string]string

func (r repo) ReadFile(p string) ([]byte, bool, error) { s, ok := r[p]; return []byte(s), ok, nil }

func TestRender(t *testing.T) {
	const img = "registry.example/os@sha256:0000000000000000000000000000000000000000000000000000000000000000"
	for _, tp := range List {
		files, err := Render(tp, Vars{Name: "demo", Image: img})
		if err != nil {
			t.Fatalf("%s: %v", tp.Key, err)
		}
		var dc map[string]any
		if err := json.Unmarshal([]byte(files[".devcontainer/devcontainer.json"]), &dc); err != nil {
			t.Fatalf("%s: %v", tp.Key, err)
		}
		if tp.Key == Blank {
			if dc["image"] != img || len(files) != 1 {
				t.Errorf("blank: %v %v", dc, files)
			}
			continue
		}
		cf := files[".devcontainer/Containerfile"]
		if !strings.Contains(cf, "FROM "+img+"\n") || !strings.Contains(cf, "COPY install-packages.sh") || files[".devcontainer/install-packages.sh"] == "" {
			t.Errorf("%s: Containerfile\n%s", tp.Key, cf)
		}
		for pm := range tp.Packages {
			if !strings.Contains(cf, `"`+pm+`:`) {
				t.Errorf("%s: no %s packages", tp.Key, pm)
			}
		}
		if dc["build"] == nil || dc["image"] != nil {
			t.Errorf("%s: %v", tp.Key, dc)
		}
		run, err := config.LoadRun(repo(files), "demo")
		if err != nil || run.Source != "Containerfile" || len(run.Dev.Ports) != len(tp.Ports) {
			t.Errorf("%s: camp run: %+v %v", tp.Key, run, err)
		}
		for path, content := range files {
			if strings.Contains(content, "{{") {
				t.Errorf("%s: %s unrendered", tp.Key, path)
			}
		}
	}
	rust, _ := Find("rust")
	f, _ := Render(rust, Vars{Name: "demo", Image: img, User: "vscode"})
	if !strings.Contains(f["Cargo.toml"], `name = "demo"`) || !strings.Contains(f[".devcontainer/Containerfile"], "USER vscode") {
		t.Error(f)
	}
	if _, err := Find("cobol"); err == nil {
		t.Error("unknown template found")
	}
}
