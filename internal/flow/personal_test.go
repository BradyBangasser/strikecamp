package flow

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"strikecamp/internal/host/templates"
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
	specs, hosts := buildSpecs([]string{"apt:vim", "starship", "tmux"})
	if !slices.Contains(hosts, "github.com") || len(specs) != 3 || specs[0] != "apt:vim" || specs[2] != "tmux" {
		t.Fatalf("%v %v", specs, hosts)
	}
	if !strings.HasPrefix(specs[1], "bin:starship=https://github.com/starship/starship/releases/download/v1.28.1/") ||
		strings.Count(specs[1], "=") != 2 || len(specs[1][strings.LastIndex(specs[1], "=")+1:]) != 64 {
		t.Errorf("release spec %q", specs[1])
	}
	if _, hosts := buildSpecs([]string{"tmux"}); len(hosts) != 0 {
		t.Error("release hosts for distro packages only")
	}
}

// The Zig template installs the same Zig as camp tools.
func TestZigTemplateMatchesRelease(t *testing.T) {
	zig, err := templates.Find("zig")
	if err != nil {
		t.Fatal(err)
	}
	r := releases["zig"]
	for _, want := range []string{"v=" + r.Version + " ", r.SHA256["amd64"], r.SHA256["arm64"], r.Hosts[0]} {
		if !strings.Contains(zig.Setup, want) {
			t.Errorf("template lacks %s", want)
		}
	}
	if releases["zls"].Version != r.Version {
		t.Error("zls must match Zig's version")
	}
}

func TestReleasesArePinned(t *testing.T) {
	for name, r := range releases {
		for _, arch := range []string{"amd64", "arm64"} {
			if !strings.HasPrefix(r.URL[arch], "https://"+r.Hosts[0]+"/") || !strings.Contains(r.URL[arch], r.Version) || len(r.SHA256[arch]) != 64 {
				t.Errorf("%s %s: %q %q", name, arch, r.URL[arch], r.SHA256[arch])
			}
		}
	}
}
