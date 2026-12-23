// Package templates holds the starter projects camp new can write into a
// new repo's first commit: a dev container whose image build installs the
// language toolchain, plus a minimal program. Everything here becomes repo
// content, reviewed and pushed like any other commit.
package templates

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"text/template"
)

// Template is a starter project.
type Template struct {
	Key      string
	Label    string
	Presets  []string            // allowlist presets the project needs
	Packages map[string][]string // package manager (dnf, apt, pacman) -> packages
	Ports    []int
	Files    map[string]string // path -> text/template source
	Setup    string            // shell run after the packages, for what distros lack
	Run      string            // the root Containerfile after the toolchain (camp run)
}

// Vars fill in a template.
type Vars struct {
	Name  string // project name
	Image string // pinned base image
	User  string // remoteUser, if the image has one
}

// Blank is the default: just a dev container on the chosen image.
const Blank = "blank"

// List is the menu, Blank first.
var List = []Template{
	{Key: Blank, Label: "Blank: a dev container and nothing else"},
	{Key: "rust", Run: `COPY . .
RUN --mount=type=cache,target=/root/.cargo/registry --mount=type=cache,target=/app/target \
    cargo build && find target/debug -maxdepth 1 -type f -perm -u+x -exec cp {} /usr/local/bin/app \;
CMD ["app"]
`, Label: "Rust: cargo, rustfmt, clippy", Presets: []string{"rust"},
		Packages: map[string][]string{"dnf": {"rust", "cargo", "rustfmt", "clippy", "gcc"}, "apt": {"rustc", "cargo", "gcc", "libc6-dev"}, "pacman": {"rust", "gcc"}},
		Files: map[string]string{
			"Cargo.toml":  "[package]\nname = \"{{.Name}}\"\nversion = \"0.1.0\"\nedition = \"2021\"\n\n[dependencies]\n",
			"src/main.rs": "fn main() {\n    println!(\"Hello from {{.Name}}!\");\n}\n",
			".gitignore":  "/target\n",
		}},
	{Key: "go", Run: `COPY go.mod go.sum* ./
RUN --mount=type=cache,target=/root/go/pkg/mod go mod download
COPY . .
RUN --mount=type=cache,target=/root/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    go build -o /usr/local/bin/app .
CMD ["app"]
`, Label: "Go", Presets: []string{"go"},
		Packages: map[string][]string{"dnf": {"golang"}, "apt": {"golang-go"}, "pacman": {"go"}},
		Files: map[string]string{
			"go.mod":  "module {{.Name}}\n",
			"main.go": "package main\n\nimport \"fmt\"\n\nfunc main() {\n\tfmt.Println(\"Hello from {{.Name}}!\")\n}\n",
		}},
	{Key: "zig", Run: `# Zig compiles its own build system the first time; this makes that take
# seconds, not minutes. It doesn't change how your program is built.
ENV ZIG_DEBUG_CMD=1
COPY . .
RUN --mount=type=cache,target=/root/.cache/zig --mount=type=cache,target=/app/.zig-cache \
    zig build && cp zig-out/bin/* /usr/local/bin/app
CMD ["app"]
`, Label: "Zig", Presets: []string{"zig"}, Setup: zigSetup,
		Packages: map[string][]string{"dnf": {"curl", "xz"}, "apt": {"ca-certificates", "curl", "xz-utils"}, "pacman": {"curl", "xz"}},
		Files: map[string]string{
			"build.zig":    zigBuild,
			"src/main.zig": zigMain,
			".gitignore":   ".zig-cache/\nzig-out/\n",
		}},
	{Key: "node", Run: `COPY package.json package-lock.json* ./
RUN --mount=type=cache,target=/root/.npm npm install
COPY . .
CMD ["npm", "start"]
`, Label: "Node.js: npm, a web server on port 3000", Presets: []string{"node"}, Ports: []int{3000},
		Packages: map[string][]string{"dnf": {"nodejs", "npm"}, "apt": {"nodejs", "npm"}, "pacman": {"nodejs", "npm"}},
		Files: map[string]string{
			"package.json": "{\n  \"name\": \"{{.Name}}\",\n  \"version\": \"0.1.0\",\n  \"private\": true,\n  \"scripts\": {\n    \"start\": \"node index.js\"\n  }\n}\n",
			"index.js":     "const http = require(\"node:http\");\n\nconst port = 3000;\nhttp\n  .createServer((req, res) => res.end(\"Hello from {{.Name}}!\\n\"))\n  .listen(port, \"0.0.0.0\", () => console.log(`listening on ${port}`));\n",
			".gitignore":   "node_modules/\n",
		}},
	{Key: "python", Run: `ENV PYTHONUNBUFFERED=1
COPY requirements.txt ./
RUN --mount=type=cache,target=/root/.cache/pip python3 -m venv /venv && /venv/bin/pip install -r requirements.txt
COPY . .
CMD ["/venv/bin/python", "main.py"]
`, Label: "Python: pip and venv, a web server on port 8000", Presets: []string{"python"}, Ports: []int{8000},
		Packages: map[string][]string{"dnf": {"python3", "python3-pip"}, "apt": {"python3", "python3-pip", "python3-venv"}, "pacman": {"python", "python-pip"}},
		Files: map[string]string{
			"main.py":          "from http.server import BaseHTTPRequestHandler, HTTPServer\n\n\nclass Hello(BaseHTTPRequestHandler):\n    def do_GET(self):\n        self.send_response(200)\n        self.end_headers()\n        self.wfile.write(b\"Hello from {{.Name}}!\\n\")\n\n\nif __name__ == \"__main__\":\n    print(\"listening on 8000\")\n    HTTPServer((\"0.0.0.0\", 8000), Hello).serve_forever()\n",
			"requirements.txt": "",
			".gitignore":       ".venv/\n__pycache__/\n",
		}},
}

// zigSetup installs Zig from its own release: Ubuntu and Debian don't have
// it and Fedora's is older. The same version and hashes as camp's own
// (flow's releases; a test compares them).
const zigSetup = `
# Zig, from a mirror on ziglang.org's list, checked against its release's hash.
v=0.17.1 arch=$(uname -m)
case $arch in
  x86_64) sha=3581863e3cbcfd0fce0efc682ce7e9e93da96668a977791d356a26d2a7e9b17a ;;
  aarch64) sha=a1546d5646eb184437918d6635ca6b762a0e889eac09cef720ee7a1ed3fe7795 ;;
  *) echo "no Zig for $arch" >&2; exit 1 ;;
esac
curl -fsSL -o /tmp/zig.tar.xz "https://pkg.hexops.org/zig/zig-$arch-linux-$v.tar.xz"
echo "$sha  /tmp/zig.tar.xz" | sha256sum -c -
mkdir -p /usr/local/lib/zig
tar -xJf /tmp/zig.tar.xz --no-same-owner --strip-components=1 -C /usr/local/lib/zig
ln -sf ../lib/zig/zig /usr/local/bin/zig
rm /tmp/zig.tar.xz
`

const zigBuild = `const std = @import("std");

pub fn build(b: *std.Build) void {
    const target = b.standardTargetOptions(.{});
    const optimize = b.standardOptimizeOption(.{});

    const exe = b.addExecutable(.{
        .name = "{{.Name}}",
        .root_module = b.createModule(.{
            .root_source_file = b.path("src/main.zig"),
            .target = target,
            .optimize = optimize,
        }),
    });
    b.installArtifact(exe);

    const run = b.addRunArtifact(exe);
    run.step.dependOn(b.getInstallStep());
    b.step("run", "Build and run the program").dependOn(&run.step);

    const tests = b.addTest(.{ .root_module = exe.root_module });
    b.step("test", "Run the tests").dependOn(&b.addRunArtifact(tests).step);
}
`

const zigMain = `const std = @import("std");

const greeting = "Hello from {{.Name}}!";

pub fn main(init: std.process.Init) !void {
    var buffer: [1024]u8 = undefined;
    var stdout: std.Io.File.Writer = .init(.stdout(), init.io, &buffer);
    try stdout.interface.print("{s}\n", .{greeting});
    try stdout.interface.flush();
}

test "greeting" {
    try std.testing.expect(std.mem.startsWith(u8, greeting, "Hello"));
}
`

// Find looks up a template by key.
func Find(key string) (Template, error) {
	for _, t := range List {
		if t.Key == key {
			return t, nil
		}
	}
	return Template{}, fmt.Errorf("unknown template %q (choices: %s)", key, Keys())
}

// Keys lists the template keys.
func Keys() string {
	k := make([]string, len(List))
	for i, t := range List {
		k[i] = t.Key
	}
	return strings.Join(k, ", ")
}

// PackageSetup prepares the image's package manager to fetch only from
// the distribution's main mirror (the proxy allows only listed hosts) and
// defines install(). It sets pm to dnf, apt or pacman.
const PackageSetup = `if command -v dnf >/dev/null 2>&1; then
  pm=dnf
  # Fedora 41+ ships repo files in /usr/share/dnf5/repos.d; a same-named
  # file in /etc/yum.repos.d overrides one there. Use the main download
  # host instead of the mirror list.
  mkdir -p /etc/yum.repos.d
  for f in /usr/share/dnf5/repos.d/*.repo; do
    [ -e "$f" ] && [ ! -e "/etc/yum.repos.d/${f##*/}" ] && cp "$f" /etc/yum.repos.d/
  done
  for f in /etc/yum.repos.d/*.repo; do
    [ -e "$f" ] || continue
    sed -i -e 's/^metalink=/#metalink=/' \
      -e 's|^#baseurl=http://download.example/pub/fedora/linux|baseurl=https://dl.fedoraproject.org/pub/fedora/linux|' "$f"
    grep -q '^baseurl=' "$f" || sed -i 's/^enabled=1/enabled=0/' "$f"
  done
  install() { dnf install -y -q --setopt=install_weak_deps=False "$@"; }
elif command -v apt-get >/dev/null 2>&1; then
  pm=apt
  export DEBIAN_FRONTEND=noninteractive
  apt-get update -q >/dev/null || { echo "apt-get update failed" >&2; exit 1; }
  install() { apt-get install -y -q --no-install-recommends "$@"; }
elif command -v pacman >/dev/null 2>&1; then
  pm=pacman
  echo 'Server = https://geo.mirror.pkgbuild.com/$repo/os/$arch' > /etc/pacman.d/mirrorlist
  pacman -Sy --noconfirm >/dev/null || { echo "pacman -Sy failed" >&2; exit 1; }
  install() { pacman -S --noconfirm --needed "$@"; }
else
  echo "the image has no dnf, apt-get or pacman" >&2; exit 1
fi
`

// installScript installs "pm:package" arguments for the image's package
// manager, then cleans the package caches.
const installScript = `#!/bin/sh
# Installs this project's toolchain while the dev image is built
# (see Containerfile). Arguments are "pm:package"; only those for this
# image's package manager are installed.
set -eu
` + PackageSetup + `want=""
for a do
  [ "${a%%:*}" = "$pm" ] && want="$want ${a#*:}"
done
# shellcheck disable=SC2086
[ -z "$want" ] || install $want
case $pm in
  dnf) dnf clean all -q ;;
  apt) rm -rf /var/lib/apt/lists/* ;;
  pacman) rm -rf /var/cache/pacman/pkg/* ;;
esac
`

// Render returns the files of t's first commit, by path. Every template,
// Blank included, gets .devcontainer/devcontainer.json.
func Render(t Template, v Vars) (map[string]string, error) {
	out := map[string]string{}
	for path, src := range t.Files {
		tp, err := template.New(path).Parse(src)
		if err != nil {
			return nil, err
		}
		var b bytes.Buffer
		if err := tp.Execute(&b, v); err != nil {
			return nil, err
		}
		out[path] = b.String()
	}
	dc := map[string]any{"name": v.Name}
	if len(t.Packages) == 0 {
		dc["image"] = v.Image
	} else {
		dc["build"] = map[string]string{"dockerfile": "Containerfile"}
		out[".devcontainer/Containerfile"] = containerfile(t, v)
		out[".devcontainer/install-packages.sh"] = installScript + t.Setup
		out["Containerfile"] = runContainerfile(t, v)
	}
	if v.User != "" {
		dc["remoteUser"] = v.User
	}
	if len(t.Ports) > 0 {
		dc["forwardPorts"] = t.Ports
	}
	b, err := json.MarshalIndent(dc, "", "  ")
	if err != nil {
		return nil, err
	}
	out[".devcontainer/devcontainer.json"] = string(b) + "\n"
	return out, nil
}

// runContainerfile is how camp run builds and runs the program: the
// toolchain, then the dependencies, then the code, so an edit to the code
// rebuilds only the last part.
func runContainerfile(t Template, v Vars) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# How camp run builds and runs %s, apart from your dev container.\n", v.Name)
	b.WriteString("# Steps that change least come first: unchanged ones are reused.\n")
	fmt.Fprintf(&b, "FROM %s\nUSER root\n", v.Image)
	b.WriteString("COPY .devcontainer/install-packages.sh /tmp/install-packages.sh\n")
	fmt.Fprintf(&b, "RUN %s\nWORKDIR /app\n%s", installRun(t), t.Run)
	for _, p := range t.Ports {
		fmt.Fprintf(&b, "EXPOSE %d\n", p)
	}
	return b.String()
}

// installRun is the RUN argument that installs t's packages.
func installRun(t Template) []byte {
	var args []string
	pms := make([]string, 0, len(t.Packages))
	for pm := range t.Packages {
		pms = append(pms, pm)
	}
	sort.Strings(pms)
	for _, pm := range pms {
		for _, p := range t.Packages[pm] {
			args = append(args, pm+":"+p)
		}
	}
	run, _ := json.Marshal(append([]string{"sh", "/tmp/install-packages.sh"}, args...))
	return run
}

func containerfile(t Template, v Vars) string {
	run := installRun(t)
	var b strings.Builder
	fmt.Fprintf(&b, "# The dev container image for %s. camp open builds it through the\n", v.Name)
	b.WriteString("# project's proxy and keeps it until camp done; edit it like any Containerfile.\n")
	fmt.Fprintf(&b, "FROM %s\n", v.Image)
	b.WriteString("USER root\n")
	b.WriteString("COPY install-packages.sh /tmp/install-packages.sh\n")
	fmt.Fprintf(&b, "RUN %s\n", run)
	if v.User != "" {
		fmt.Fprintf(&b, "USER %s\n", v.User)
	}
	return b.String()
}
