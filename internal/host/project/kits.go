package project

import (
	"fmt"
	"strings"
)

// Kit is a language's setup: its toolchain and language server from the
// distro's packages (in the project's own image), its VS Code extensions,
// and its registry on the allowlist (the preset of the same key).
type Kit struct {
	Key        string
	Label      string
	Packages   []string // "dnf:x", "apt:x", "pacman:x"; ones a distro lacks are skipped
	Extensions []string // VS Code extension IDs
}

// Kits share their keys and repo markers with Presets.
var Kits = []Kit{
	{"rust", "toolchain, rustfmt, clippy and rust-analyzer",
		[]string{"dnf:rust", "dnf:cargo", "dnf:rustfmt", "dnf:clippy", "dnf:rust-analyzer", "dnf:gcc",
			"apt:rustc", "apt:cargo", "apt:rustfmt", "apt:gcc", "apt:libc6-dev",
			"pacman:rust", "pacman:rust-analyzer", "pacman:gcc"},
		[]string{"rust-lang.rust-analyzer", "tamasfe.even-better-toml"}},
	{"go", "toolchain and gopls",
		[]string{"dnf:golang", "dnf:golang-x-tools-gopls", "apt:golang-go", "apt:gopls", "pacman:go", "pacman:gopls"},
		[]string{"golang.go"}},
	{"node", "Node.js and npm",
		[]string{"dnf:nodejs", "dnf:npm", "apt:nodejs", "apt:npm", "pacman:nodejs", "pacman:npm"},
		[]string{"dbaeumer.vscode-eslint", "esbenp.prettier-vscode"}},
	{"python", "Python, pip and venv",
		[]string{"dnf:python3", "dnf:python3-pip", "apt:python3", "apt:python3-pip", "apt:python3-venv", "pacman:python", "pacman:python-pip"},
		[]string{"ms-python.python", "ms-python.debugpy"}},
	{"ruby", "Ruby and Bundler",
		[]string{"dnf:ruby", "dnf:ruby-devel", "dnf:rubygem-bundler", "apt:ruby-full", "apt:ruby-bundler", "pacman:ruby"},
		[]string{"shopify.ruby-lsp"}},
	{"java", "a JDK and Maven",
		[]string{"dnf:java-latest-openjdk-devel", "dnf:maven", "apt:default-jdk", "apt:maven", "pacman:jdk-openjdk", "pacman:maven"},
		[]string{"redhat.java", "vscjava.vscode-java-debug"}},
	{"dotnet", "the .NET SDK",
		[]string{"dnf:dotnet-sdk-8.0", "pacman:dotnet-sdk"},
		[]string{"ms-dotnettools.csharp"}},
}

// FindKit looks up a kit by key.
func FindKit(key string) (Kit, bool) {
	for _, k := range Kits {
		if k.Key == key {
			return k, true
		}
	}
	return Kit{}, false
}

// KitKeys lists the keys, for help and errors.
func KitKeys() string {
	keys := make([]string, len(Kits))
	for i, k := range Kits {
		keys[i] = k.Key
	}
	return strings.Join(keys, ", ")
}

// SetKits replaces the project's language setups and saves.
func (p *Project) SetKits(keys []string) error {
	for _, k := range keys {
		if _, ok := FindKit(k); !ok {
			return fmt.Errorf("unknown language %q (languages: %s)", k, KitKeys())
		}
	}
	p.Kits = keys
	return p.Save()
}
