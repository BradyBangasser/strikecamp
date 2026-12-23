package project

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// Tool is a program from camp's picker that isn't a language (those are
// Kits). Any other distro package can be named too.
type Tool struct {
	Key      string
	Label    string
	Packages []string // specs, as in Kit; or a pinned release (flow's releases)
	Preset   string   // what it must reach to work, if anything
	Agent    bool     // an AI coding agent
}

// Tools is the catalog, in menu order.
var Tools = []Tool{
	{Key: "claude", Label: "Claude Code", Packages: []string{"claude"}, Preset: "claude", Agent: true},
	{Key: "copilot", Label: "GitHub Copilot CLI", Packages: []string{"copilot"}, Preset: "copilot", Agent: true},
	{Key: "ripgrep", Label: "fast search (rg)", Packages: []string{"ripgrep"}},
	{Key: "fd", Label: "fast find", Packages: []string{"dnf:fd-find", "apt:fd-find", "pacman:fd"}},
	{Key: "fzf", Label: "fuzzy finder", Packages: []string{"fzf"}},
	{Key: "jq", Label: "JSON on the command line", Packages: []string{"jq"}},
	{Key: "bat", Label: "cat with colors", Packages: []string{"bat"}},
	{Key: "tree", Label: "folders as a tree", Packages: []string{"tree"}},
	{Key: "htop", Label: "process viewer", Packages: []string{"htop"}},
	{Key: "tmux", Label: "terminal multiplexer", Packages: []string{"tmux"}},
	{Key: "neovim", Label: "editor", Packages: []string{"neovim"}},
	{Key: "vim", Label: "editor", Packages: []string{"dnf:vim-enhanced", "apt:vim", "pacman:vim"}},
	{Key: "make", Label: "build tool", Packages: []string{"make"}},
	{Key: "cmake", Label: "build tool for C and C++", Packages: []string{"cmake"}},
	{Key: "gcc", Label: "C and C++ compilers", Packages: []string{"gcc", "dnf:gcc-c++", "apt:g++"}},
	{Key: "clang", Label: "C and C++ compilers (LLVM)", Packages: []string{"clang"}},
	{Key: "gdb", Label: "debugger", Packages: []string{"gdb"}},
	{Key: "strace", Label: "system call tracer", Packages: []string{"strace"}},
	{Key: "shellcheck", Label: "shell script checker", Packages: []string{"dnf:ShellCheck", "apt:shellcheck", "pacman:shellcheck"}},
	{Key: "gh", Label: "GitHub CLI", Packages: []string{"dnf:gh", "apt:gh", "pacman:github-cli"}, Preset: "github"},
	{Key: "sqlite", Label: "SQLite shell", Packages: []string{"dnf:sqlite", "apt:sqlite3", "pacman:sqlite"}},
	{Key: "psql", Label: "PostgreSQL client", Packages: []string{"dnf:postgresql", "apt:postgresql-client", "pacman:postgresql-libs"}},
}

// FindTool looks up a tool by key.
func FindTool(key string) (Tool, bool) {
	for _, t := range Tools {
		if t.Key == key {
			return t, true
		}
	}
	return Tool{}, false
}

// packageRE is a package spec: a name, or one for a single package manager
// ("dnf:x"). Case matters to dnf (ShellCheck). No leading dash: specs
// become arguments.
var packageRE = regexp.MustCompile(`^(?:(?:dnf|apt|pacman):)?[A-Za-z0-9][A-Za-z0-9+._-]*$`)

// ValidPackage reports whether s can be a package spec.
func ValidPackage(s string) bool { return len(s) <= 100 && packageRE.MatchString(s) }

// SplitTools sorts names into languages and other tools or packages.
func SplitTools(names []string) (kits, pkgs []string, err error) {
	for _, n := range names {
		if _, ok := FindKit(n); ok {
			if !slices.Contains(kits, n) {
				kits = append(kits, n)
			}
		} else if ValidPackage(n) {
			if !slices.Contains(pkgs, n) {
				pkgs = append(pkgs, n)
			}
		} else {
			return nil, nil, fmt.Errorf("%q is neither a language (%s), a tool nor a package name", n, KitKeys())
		}
	}
	return kits, pkgs, nil
}

// ToolSpecs are the package specs for names (languages, tools, packages).
func ToolSpecs(names []string) []string {
	var out []string
	for _, n := range names {
		if k, ok := FindKit(n); ok {
			out = append(out, k.Packages...)
		} else if t, ok := FindTool(n); ok {
			out = append(out, t.Packages...)
		} else {
			out = append(out, n)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// toolPresets are the allowlist presets names need.
func toolPresets(names []string) []string {
	var out []string
	for _, n := range names {
		if _, ok := FindKit(n); ok {
			out = append(out, n)
		} else if t, ok := FindTool(n); ok && t.Preset != "" {
			out = append(out, t.Preset)
		}
	}
	return out
}

// ToolNames are the project's languages and other tools.
func (p *Project) ToolNames() []string { return slices.Concat(p.Kits, p.Packages) }

// AddTools records languages, tools or packages, and allows the domains
// they need. It returns the new ones. A sandbox's container is never
// replaced, so there they also wait in Pending to be installed in it.
func (p *Project) AddTools(names []string) ([]string, error) {
	kits, pkgs, err := SplitTools(names)
	if err != nil {
		return nil, err
	}
	var added []string
	for _, k := range kits {
		if !slices.Contains(p.Kits, k) {
			p.Kits, added = append(p.Kits, k), append(added, k)
		}
		p.DeclinedPresets = slices.DeleteFunc(p.DeclinedPresets, func(x string) bool { return x == k })
	}
	for _, k := range pkgs {
		if !slices.Contains(p.Packages, k) {
			p.Packages, added = append(p.Packages, k), append(added, k)
		}
	}
	domains, err := ExpandAllow(toolPresets(added))
	if err != nil {
		return nil, err
	}
	for _, d := range domains {
		if !slices.Contains(p.Allowlist, d) {
			p.Allowlist = append(p.Allowlist, d)
		}
	}
	if p.Sandbox {
		p.Pending = append(p.Pending, added...)
	}
	return added, p.Save()
}

// RemoveTools takes tools off the project's list; its next image is built
// without them. The allowlist stays.
func (p *Project) RemoveTools(names []string) error {
	for _, n := range names {
		if !slices.Contains(p.ToolNames(), n) {
			return fmt.Errorf("%s doesn't have %q (it has: %s)", p.Name, n, strings.Join(p.ToolNames(), ", "))
		}
	}
	gone := func(x string) bool { return slices.Contains(names, x) }
	p.Kits = slices.DeleteFunc(p.Kits, gone)
	p.Packages = slices.DeleteFunc(p.Packages, gone)
	return p.Save()
}
