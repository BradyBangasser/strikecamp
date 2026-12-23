package flow

import (
	"runtime"

	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strikecamp/internal/host/platform"
	"strikecamp/internal/host/podman"
	"strings"

	"strikecamp/internal/host/dotfiles"
	"strikecamp/internal/host/hostgit"
	"strikecamp/internal/host/project"
	"strikecamp/internal/host/run"
)

// Bundle is one piece of a profile: configs to copy into every dev
// container and packages for the package layer. Toolchains for building a
// project belong in its repo (templates), not here.
type Bundle struct {
	Key      string
	Label    string
	Configs  []string // dotfiles list entries
	Packages []string // package list entries
	Detect   []string // host programs that suggest it (besides its configs)
}

// HostBundle stands for the packages you dnf-installed on the host.
const HostBundle = "host"

// Bundles, in menu order.
var Bundles = []Bundle{
	{Key: "shell", Label: "Shell: rc files, aliases, colors",
		Configs: []string{".bashrc", ".bash_aliases", ".aliases", ".inputrc", ".dircolors", ".zshrc", ".zsh_aliases", ".config/fish/config.fish", ".config/fish/functions"}},
	{Key: "prompt", Label: "Prompt: starship", Configs: []string{".config/starship.toml"}, Packages: []string{"starship"}, Detect: []string{"starship"}},
	{Key: "tools", Label: "CLI tools: ripgrep, fd, jq, htop, tree, bat",
		Packages: []string{"ripgrep", "dnf:fd-find", "apt:fd-find", "pacman:fd", "jq", "htop", "tree", "bat"}, Detect: []string{"rg", "fd", "jq"}},
	{Key: "tmux", Label: "tmux and its config", Configs: []string{".tmux.conf", ".config/tmux"}, Packages: []string{"tmux"}, Detect: []string{"tmux"}},
	{Key: "neovim", Label: "Neovim and its config", Configs: []string{".config/nvim"}, Packages: []string{"neovim", "ripgrep"}, Detect: []string{"nvim"}},
	{Key: "vim", Label: "Vim and its config", Configs: []string{".vimrc", ".vim"}, Packages: []string{"dnf:vim-enhanced", "apt:vim", "pacman:vim"}},
	{Key: "vscode", Label: "VS Code settings, keybindings, snippets",
		Configs: []string{".config/Code/User/settings.json", ".config/Code/User/keybindings.json", ".config/Code/User/snippets"}},
	{Key: "claude", Label: "Claude Code skills", Configs: []string{".claude/skills"}},
	{Key: HostBundle, Label: "Packages you dnf-installed on this machine"},
}

// FindBundle looks up a bundle.
func FindBundle(key string) (Bundle, bool) {
	for _, b := range Bundles {
		if b.Key == key {
			return b, true
		}
	}
	return Bundle{}, false
}

// Starter is a ready-made profile to start from.
type Starter struct {
	Key, Label string
	Bundles    []string // nil for "match": whatever is detected
}

// Starters, the first is the default.
var Starters = []Starter{
	{"match", "Match this machine: everything camp finds here", nil},
	{"standard", "Standard: shell, prompt, CLI tools, Claude skills", []string{"shell", "prompt", "tools", "claude"}},
	{"minimal", "Minimal: just your shell files", []string{"shell"}},
	{"none", "Nothing: a plain container", []string{}},
}

// Detection is what setup found on the host.
type Detection struct {
	Bundles      []string // bundles with configs or programs here
	HostPackages []string // from dnf history (Fedora hosts)
	HostErr      error
}

// Detect looks at your home and PATH.
func Detect(ctx context.Context) Detection {
	var d Detection
	home, _ := project.UserHome()
	for _, b := range Bundles {
		found := false
		for _, c := range b.Configs {
			if _, err := os.Lstat(filepath.Join(home, c)); err == nil {
				found = true
			}
		}
		for _, p := range b.Detect {
			if _, err := exec.LookPath(p); err == nil {
				found = true
			}
		}
		if found {
			d.Bundles = append(d.Bundles, b.Key)
		}
	}
	d.HostPackages, d.HostErr = HostPackages(ctx)
	if len(d.HostPackages) > 0 {
		d.Bundles = append(d.Bundles, HostBundle)
	}
	return d
}

// SetupPlan is what setup will write.
type SetupPlan struct {
	OS           string
	Bundles      []string
	HostPackages []string
	List         string // dotfiles list file
	Packages     string // packages file
}

// PlanSetup renders the files for the chosen bundles.
func PlanSetup(osKey string, bundles []string, hostPkgs []string) SetupPlan {
	sp := SetupPlan{OS: osKey, Bundles: bundles}
	header := dotfiles.DefaultList[:strings.Index(dotfiles.DefaultList, "# Shell\n")]
	var list, pkgs strings.Builder
	list.WriteString(header)
	pkgs.WriteString(DefaultPackages[:strings.Index(DefaultPackages, "# Examples:")])
	for _, b := range Bundles {
		if !slices.Contains(bundles, b.Key) {
			continue
		}
		if len(b.Configs) > 0 {
			fmt.Fprintf(&list, "# %s\n%s\n\n", b.Label, strings.Join(b.Configs, "\n"))
		}
		if len(b.Packages) > 0 {
			fmt.Fprintf(&pkgs, "# %s\n%s\n\n", b.Label, strings.Join(b.Packages, "\n"))
		}
		if b.Key == HostBundle && len(hostPkgs) > 0 {
			sp.HostPackages = hostPkgs
			fmt.Fprintf(&pkgs, "# From this host's dnf install history (Fedora images only)\n")
			for _, p := range hostPkgs {
				fmt.Fprintf(&pkgs, "dnf:%s\n", p)
			}
			pkgs.WriteString("\n")
		}
	}
	sp.List, sp.Packages = list.String(), pkgs.String()
	return sp
}

// PackageEntries lists the plan's package lines.
func (sp SetupPlan) PackageEntries() []string {
	var out []string
	for _, l := range strings.Split(sp.Packages, "\n") {
		if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, "#") {
			out = append(out, l)
		}
	}
	return out
}

// Preview collects the configs the plan would copy (no container needed).
func (sp SetupPlan) Preview() (*dotfiles.Bundle, error) {
	home, err := project.UserHome()
	if err != nil {
		return nil, err
	}
	var entries []string
	for _, l := range strings.Split(sp.List, "\n") {
		if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, "#") {
			entries = append(entries, l)
		}
	}
	cfg, _ := project.ConfigDir()
	return dotfiles.Collect(home, entries, dotfiles.Options{Overlay: dotfiles.OverlayPath(cfg)})
}

// Apply writes the profile, the dotfiles list and the packages file. A
// file that would change is kept as <file>.bak. It returns the backups.
func (sp SetupPlan) Apply() ([]string, error) {
	cfg, err := project.ConfigDir()
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(cfg, 0o700); err != nil {
		return nil, err
	}
	var backups []string
	for path, content := range map[string]string{dotfiles.ListPath(cfg): sp.List, PackagesPath(cfg): sp.Packages} {
		if old, err := os.ReadFile(path); err == nil && string(old) != content {
			if err := os.WriteFile(path+".bak", old, 0o600); err != nil {
				return nil, err
			}
			backups = append(backups, path+".bak")
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			return nil, err
		}
	}
	slices.Sort(backups)
	return backups, project.SaveProfile(&project.Profile{OS: sp.OS, Bundles: sp.Bundles})
}

// Check is one prerequisite.
type Check struct {
	Name   string
	OK     bool
	Need   bool // camp can't work without it
	Detail string
}

// Checks looks at what camp relies on.
func Checks(ctx context.Context) []Check {
	var cs []Check
	switch platform.Kind() {
	case platform.MacOS:
		if runtime.GOARCH != "arm64" {
			cs = append(cs, Check{"System", false, true, "macOS on Intel isn't supported (Apple silicon only)"})
		} else {
			cs = append(cs, Check{"System", true, false, "macOS (Apple silicon): containers run in camp's own VM"})
		}
	case platform.WSL:
		cs = append(cs, Check{"System", true, false, "WSL2: the browser and VS Code windows open on Windows; " +
			"a USB security key needs usbipd-win to reach WSL"})
	}
	if d, err := podman.Describe(ctx); err != nil {
		cs = append(cs, Check{"Container engine", false, true, err.Error()})
	} else {
		cs = append(cs, Check{"Container engine", true, true, d})
	}
	if v, _, err := run.Run(ctx, run.Spec{Name: "git", Args: []string{"--version"}}); err == nil {
		cs = append(cs, Check{"git", true, true, strings.TrimPrefix(strings.TrimSpace(string(v)), "git version ")})
	} else {
		cs = append(cs, Check{"git", false, true, "not installed"})
	}
	id := hostgit.Identity{}
	if home, err := project.UserHome(); err == nil {
		if s, err := hostgit.UserConfig(ctx, home); err == nil {
			id = hostgit.IdentityFrom(s)
		}
	}
	if id.Name != "" && id.Email != "" {
		cs = append(cs, Check{"git identity", true, false, id.Name + " <" + id.Email + ">"})
	} else {
		cs = append(cs, Check{"git identity", false, false, "commits will say \"strikecamp\"; set them with `git config --global user.name` and `user.email`"})
	}
	if _, err := exec.LookPath("gh"); err != nil {
		cs = append(cs, Check{"gh", false, false, "not installed: `camp new --create` needs it; other remotes work"})
	} else if _, _, err := run.Run(ctx, run.Spec{Name: "gh", Args: []string{"auth", "status"}}); err != nil {
		cs = append(cs, Check{"gh", false, false, "installed but not logged in: run `gh auth login`"})
	} else {
		cs = append(cs, Check{"gh", true, false, "logged in: `camp new --create` works"})
	}
	return cs
}
