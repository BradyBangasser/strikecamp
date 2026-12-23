package update

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNewer(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{{"v0.10.0", "v0.9.9", true}, {"v1.0.0", "v0.99.0", true}, {"v0.1.1", "v0.1.0", true},
		{"v0.1.0", "v0.1.0", false}, {"v0.1.0", "v0.2.0", false}, {"v0.2.0", "dev", false}, {"v0.2.0-rc1", "v0.1.0", false}} {
		if Newer(c.a, c.b) != c.want {
			t.Errorf("Newer(%s, %s)", c.a, c.b)
		}
	}
}

// release serves one release; sums and body can lie.
func release(t *testing.T, tag, body, sums string) *Updater {
	mux := http.NewServeMux()
	mux.HandleFunc("/releases/latest", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/releases/tag/"+tag, http.StatusFound)
	})
	mux.HandleFunc("/releases/download/"+tag+"/checksums.txt", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, sums) })
	mux.HandleFunc("/releases/download/"+tag+"/"+Asset(tag), func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, body) })
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	exe := filepath.Join(t.TempDir(), "camp")
	os.WriteFile(exe, []byte("old"), 0o755)
	return &Updater{Base: srv.URL + "/releases", Exe: exe}
}

func sums(tag, body string) string {
	return fmt.Sprintf("%064x  other\n%x  %s\n", 0, sha256.Sum256([]byte(body)), Asset(tag))
}

func TestInstall(t *testing.T) {
	ctx, tag := context.Background(), "v1.2.3"
	good := "#!/bin/sh\necho camp version v1.2.3\n"
	wrong := "#!/bin/sh\necho camp version v1.2.2\n"
	u := release(t, tag, good, sums(tag, good))
	if got, err := u.Latest(ctx); got != tag || err != nil {
		t.Fatal(got, err)
	}
	if err := u.Install(ctx, tag); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(u.Exe); string(b) != good {
		t.Errorf("installed %q", b)
	}
	for name, u := range map[string]*Updater{
		"tampered":      release(t, tag, good+"#", sums(tag, good)),
		"not listed":    release(t, tag, good, sums("v9.9.9", good)),
		"no sums":       release(t, tag, good, ""),
		"wrong version": release(t, tag, wrong, sums(tag, wrong)),
		"doesn't run":   release(t, tag, "junk", sums(tag, "junk")),
	} {
		if err := u.Install(ctx, tag); err == nil {
			t.Errorf("%s: installed", name)
		}
		if b, _ := os.ReadFile(u.Exe); string(b) != "old" {
			t.Errorf("%s: binary changed", name)
		}
		if l, _ := os.ReadDir(filepath.Dir(u.Exe)); len(l) != 1 {
			t.Errorf("%s: left files %v", name, l)
		}
	}
}

func TestRefusals(t *testing.T) {
	ctx := context.Background()
	for _, tag := range []string{"../../x", "v1", "nightly"} {
		if got, err := release(t, tag, "", "").Latest(ctx); err == nil {
			t.Errorf("accepted %q", got)
		}
	}
	// An https base never follows a redirect to http.
	c := (&Updater{Base: "https://example.invalid"}).client(true)
	r, _ := http.NewRequest("GET", "http://example.invalid/x", nil)
	if err := c.CheckRedirect(r, []*http.Request{r}); err == nil || !strings.Contains(err.Error(), "https") {
		t.Error("followed to http")
	}
}

func TestAutoSetting(t *testing.T) {
	t.Setenv("STRIKECAMP_CONFIG_HOME", filepath.Join(t.TempDir(), "cfg"))
	t.Setenv("STRIKECAMP_NO_UPDATE", "")
	for _, on := range []bool{false, true, true} {
		if err := SetAuto(on); err != nil || Auto() != on {
			t.Errorf("SetAuto(%v): %v %v", on, Auto(), err)
		}
	}
}
