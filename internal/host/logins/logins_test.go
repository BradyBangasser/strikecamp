package logins

import (
	"os"
	"strings"
	"testing"
)

func TestLogins(t *testing.T) {
	d, fake := t.TempDir(), strings.Repeat("FAKE", 8)
	for _, c := range [][2]string{{Claude, "github_pat_" + fake}, {Claude, "short"}, {Claude, "sk-ant-oat01-" + fake + "\nx"},
		{Copilot, "ghp_" + fake}, {Copilot, "gho_" + fake}, {"codex", "sk-ant-oat01-" + fake}, {"../x", "github_pat_" + fake}} {
		if Save(d, c[0], c[1]) == nil {
			t.Errorf("%v saved", c)
		}
	}
	if tok, err := Load(d, Claude); tok != "" || err != nil {
		t.Errorf("%q %v", tok, err)
	}
	want := "sk-ant-oat01-" + fake
	if err := Save(d, Claude, want); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(path(d, Claude)); fi.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", fi.Mode())
	}
	if tok, err := Load(d, Claude); tok != want || err != nil || !IsOAuth(tok) {
		t.Errorf("%q %v", tok, err)
	}
	if ok, err := Delete(d, Claude); !ok || err != nil {
		t.Error(ok, err)
	}
	if ok, _ := Delete(d, Claude); ok {
		t.Error("deleted twice")
	}
}
