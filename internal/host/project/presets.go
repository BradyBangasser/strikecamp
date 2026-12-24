package project

import (
	"fmt"
	"slices"
	"strings"

	"strikecamp/internal/validate"
)

// Preset is a named group of domains for the allowlist: a language's
// package registry, or an OS's package mirrors.
type Preset struct {
	Key     string
	Label   string
	Domains []string
	Markers []string // files at the repo root that suggest it
}

// Presets: registries first, then OS mirrors (what templates' image
// builds need). Hosts that accept uploads from anyone (cloud storage
// buckets, paste sites) are left out on purpose.
var Presets = []Preset{
	{"rust", "Rust: crates.io and rustup", []string{"crates.io", "index.crates.io", "static.crates.io", "static.rust-lang.org", "sh.rustup.rs"}, []string{"Cargo.toml"}},
	{"go", "Go modules", []string{"proxy.golang.org", "sum.golang.org", "go.dev", "dl.google.com"}, []string{"go.mod"}},
	{"zig", "Zig: compiler and language server downloads", []string{"pkg.hexops.org", "builds.zigtools.org", "ziglang.org"}, []string{"build.zig", "build.zig.zon"}},
	{"node", "Node: npm and yarn", []string{"registry.npmjs.org", "registry.yarnpkg.com", "nodejs.org"}, []string{"package.json"}},
	{"python", "Python: PyPI", []string{"pypi.org", "files.pythonhosted.org"}, []string{"pyproject.toml", "requirements.txt", "setup.py", "Pipfile"}},
	{"ruby", "Ruby: RubyGems", []string{"rubygems.org", "index.rubygems.org"}, []string{"Gemfile"}},
	{"java", "Java: Maven Central and Gradle", []string{"repo.maven.apache.org", "repo1.maven.org", "services.gradle.org", "plugins.gradle.org", "downloads.gradle.org"}, []string{"pom.xml", "build.gradle", "build.gradle.kts", "settings.gradle", "settings.gradle.kts"}},
	{"dotnet", ".NET: NuGet", []string{"api.nuget.org", "globalcdn.nuget.org"}, []string{"global.json", "nuget.config", "NuGet.config"}},
	{"github", "GitHub: git dependencies and release downloads", []string{"github.com", "codeload.github.com", "objects.githubusercontent.com", "release-assets.githubusercontent.com", "raw.githubusercontent.com"}, nil},
	// Mason (mason.nvim) installs language servers, formatters and linters
	// from the registry's GitHub releases and from each package's own
	// ecosystem (npm, PyPI, crates, Go, RubyGems).
	{"mason", "Mason (Neovim): registry, GitHub releases and package ecosystems", []string{"github.com", "api.github.com", "codeload.github.com", "objects.githubusercontent.com", "release-assets.githubusercontent.com", "raw.githubusercontent.com", "registry.npmjs.org", "pypi.org", "files.pythonhosted.org", "crates.io", "index.crates.io", "static.crates.io", "proxy.golang.org", "sum.golang.org", "rubygems.org", "index.rubygems.org"}, nil},
	// The agents' own services. Copilot signs in and downloads at GitHub.
	{"claude", "Claude Code", []string{"api.anthropic.com", "claude.ai", "claude.com", "platform.claude.com", "downloads.claude.ai"}, nil},
	{"copilot", "GitHub Copilot", []string{"github.com", "api.github.com", "*.githubcopilot.com", "release-assets.githubusercontent.com"}, nil},
	{"fedora", "Fedora packages (dnf)", []string{"dl.fedoraproject.org"}, nil},
	{"ubuntu", "Ubuntu packages (apt)", []string{"archive.ubuntu.com", "security.ubuntu.com", "ports.ubuntu.com"}, nil},
	{"debian", "Debian packages (apt)", []string{"deb.debian.org", "security.debian.org"}, nil},
	{"arch", "Arch packages (pacman)", []string{"geo.mirror.pkgbuild.com"}, nil},
}

// FindPreset looks up a preset by key.
func FindPreset(key string) (Preset, bool) {
	for _, p := range Presets {
		if p.Key == key {
			return p, true
		}
	}
	return Preset{}, false
}

// PresetKeys lists the keys, for help and errors.
func PresetKeys() string {
	keys := make([]string, len(Presets))
	for i, p := range Presets {
		keys[i] = p.Key
	}
	return strings.Join(keys, ", ")
}

// ExpandAllowStrict is ExpandAllow for what people type: a word with no
// dot that isn't a preset is taken for a typo, not a host name.
func ExpandAllowStrict(args []string) ([]string, error) {
	for _, a := range args {
		a = strings.ToLower(strings.TrimSpace(a))
		if _, ok := FindPreset(a); !ok && a != "" && !strings.Contains(a, ".") {
			return nil, fmt.Errorf("%q is neither a domain nor a preset (presets: %s)", a, PresetKeys())
		}
	}
	return ExpandAllow(args)
}

// ExpandAllow turns allowlist arguments into domains: a preset key becomes
// its domains, anything else must be a host name or *.wildcard.
func ExpandAllow(args []string) ([]string, error) {
	var out []string
	add := func(d string) {
		if !slices.Contains(out, d) {
			out = append(out, d)
		}
	}
	for _, a := range args {
		a = strings.ToLower(strings.TrimSpace(a))
		if a == "" {
			continue
		}
		if p, ok := FindPreset(a); ok {
			for _, d := range p.Domains {
				add(d)
			}
			continue
		}
		if err := validate.AllowPattern(a); err != nil {
			return nil, err
		}
		add(a)
	}
	return out, nil
}

// MissingDomains are the preset's domains not in allow.
func (p Preset) MissingDomains(allow []string) []string {
	var out []string
	for _, d := range p.Domains {
		if !slices.Contains(allow, d) {
			out = append(out, d)
		}
	}
	return out
}
