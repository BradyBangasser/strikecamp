package flow

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestWantedPackages(t *testing.T) {
	cfg, home := t.TempDir(), t.TempDir()
	t.Setenv("STRIKECAMP_CONFIG_HOME", cfg)
	t.Setenv("STRIKECAMP_DOTFILES_HOME", home)
	t.Setenv("STRIKECAMP_PACKAGES", "")
	// First run writes the commented default: nothing listed.
	if p, err := wantedPackages(); err != nil || len(p) != 0 {
		t.Fatalf("%v %v", p, err)
	}
	if b, _ := os.ReadFile(PackagesPath(cfg)); !strings.Contains(string(b), "dnf:, apt: or pacman:") {
		t.Fatal("default list not written")
	}
	// Configs you have bring their programs; ones you don't, don't.
	os.MkdirAll(filepath.Join(home, ".config/nvim"), 0o755)
	os.WriteFile(filepath.Join(home, ".config/starship.toml"), nil, 0o644)
	os.WriteFile(filepath.Join(home, ".vimrc"), nil, 0o644)
	os.WriteFile(PackagesPath(cfg), []byte("# mine\nripgrep\napt:fd-find\nstarship\n"), 0o600)
	got, err := wantedPackages()
	want := []string{"apt:fd-find", "apt:vim", "dnf:vim-enhanced", "neovim", "pacman:vim", "ripgrep", "starship"}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("got %v %v\nwant %v", got, err, want)
	}
	for _, bad := range []string{"rm -rf /", "$(x)", "zypper:x", "-y"} {
		os.WriteFile(PackagesPath(cfg), []byte(bad+"\n"), 0o600)
		if _, err := wantedPackages(); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	t.Setenv("STRIKECAMP_PACKAGES", "off")
	if p, _ := wantedPackages(); p != nil {
		t.Error("off didn't turn it off")
	}
}

func TestBuildSpecs(t *testing.T) {
	specs, rel := buildSpecs([]string{"apt:vim", "starship", "tmux"})
	if !rel || len(specs) != 3 || specs[0] != "apt:vim" || specs[2] != "tmux" {
		t.Fatalf("%v %v", specs, rel)
	}
	if !strings.HasPrefix(specs[1], "bin:starship=https://github.com/starship/starship/releases/download/v1.28.1/") ||
		strings.Count(specs[1], "=") != 2 || len(specs[1][strings.LastIndex(specs[1], "=")+1:]) != 64 {
		t.Errorf("release spec %q", specs[1])
	}
	if _, rel := buildSpecs([]string{"tmux"}); rel {
		t.Error("release hosts for distro packages only")
	}
}
