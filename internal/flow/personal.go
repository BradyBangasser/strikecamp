package flow

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"strikecamp/internal/config"
	"strikecamp/internal/host/dotfiles"
	"strikecamp/internal/host/podman"
	"strikecamp/internal/host/project"
	"strikecamp/internal/host/review"
	"strikecamp/internal/sanitize"
)

// The personal layer: your packages (starship, tmux, neovim...) installed
// on top of a project's dev image. camp builds it from a recipe it owns
// (never from repo content), through a proxy that allows only package
// mirrors, and keeps it as a read-only image keyed by base image and
// package list, so projects on the same base share it (rule 8: images,
// not writable caches).

// personalOwner owns the layer's resources. It isn't a valid project name,
// so no project can claim them and no project's done deletes them.
const personalOwner = "_personal"

// mirrorHosts are all the personal build can reach. Repo configs are
// pointed at these fixed hosts first (Fedora's metalink and Arch's
// mirrorlist would otherwise send it to arbitrary mirrors).
var mirrorHosts = []string{
	"dl.fedoraproject.org",
	"archive.ubuntu.com", "security.ubuntu.com", "ports.ubuntu.com",
	"deb.debian.org", "security.debian.org",
	"geo.mirror.pkgbuild.com",
}

// release is a tool taken from its project's own release (a static or
// self-contained Linux build) instead of distro packages, because the
// distros don't all have it. Version, URL and SHA-256 are pinned here, per
// GOARCH; the install checks the hash first. An archive holds the program
// under its name, or a folder with it and what it needs beside it (zig),
// which goes to /usr/local/lib; any other URL is the program itself.
type release struct {
	Version string
	URL     map[string]string
	SHA256  map[string]string
	Hosts   []string // what the download reaches
}

var githubHosts = []string{"github.com", "release-assets.githubusercontent.com", "objects.githubusercontent.com"}

var releases = map[string]release{
	"starship": {"1.28.1",
		map[string]string{
			"amd64": "https://github.com/starship/starship/releases/download/v1.28.1/starship-x86_64-unknown-linux-musl.tar.gz",
			"arm64": "https://github.com/starship/starship/releases/download/v1.28.1/starship-aarch64-unknown-linux-musl.tar.gz",
		},
		map[string]string{
			"amd64": "e37c84a07c3ed34da273934c2474380ddac1f1c67a6593051e8a938b04e3e168",
			"arm64": "d75976c3c9dc52da148657e7615ac04f7aa93ae0c87e5c67cd938e252812bdb4",
		}, githubHosts},
	"claude": {"2.1.352",
		map[string]string{
			"amd64": "https://downloads.claude.ai/claude-code-releases/2.1.352/linux-x64/claude",
			"arm64": "https://downloads.claude.ai/claude-code-releases/2.1.352/linux-arm64/claude",
		},
		map[string]string{
			"amd64": "8bc94a846d365351c589c3e249b3c15de0f4fa7b17e32b903ad137d9cfdfa2fa",
			"arm64": "c8cb45c2b0d99c8ff8c8d5c82bee3164a367da500de74635afb656278edf8588",
		}, []string{"downloads.claude.ai"}},
	"copilot": {"1.0.129",
		map[string]string{
			"amd64": "https://github.com/github/copilot-cli/releases/download/v1.0.129/copilot-linux-x64.tar.gz",
			"arm64": "https://github.com/github/copilot-cli/releases/download/v1.0.129/copilot-linux-arm64.tar.gz",
		},
		map[string]string{
			"amd64": "b505a3226876543e5f24a20fe00916b80ece8d349a78e7ab6d37dcb368bddf87",
			"arm64": "cf54443fc1a324fa72eb1a5a94f22f622252b54bf43af7c9d8e892f155ea6701",
		}, githubHosts},
	// Distros lack Zig or have an old one, and zls must match its version.
	// ziglang.org is slow and asks tools to use a mirror from its list.
	"zig": {"0.17.1",
		map[string]string{
			"amd64": "https://pkg.hexops.org/zig/zig-x86_64-linux-0.17.1.tar.xz",
			"arm64": "https://pkg.hexops.org/zig/zig-aarch64-linux-0.17.1.tar.xz",
		},
		map[string]string{
			"amd64": "3581863e3cbcfd0fce0efc682ce7e9e93da96668a977791d356a26d2a7e9b17a",
			"arm64": "a1546d5646eb184437918d6635ca6b762a0e889eac09cef720ee7a1ed3fe7795",
		}, []string{"pkg.hexops.org"}},
	"zls": {"0.17.1",
		map[string]string{
			"amd64": "https://builds.zigtools.org/zls-x86_64-linux-0.17.1.tar.xz",
			"arm64": "https://builds.zigtools.org/zls-aarch64-linux-0.17.1.tar.xz",
		},
		map[string]string{
			"amd64": "ea33f60cf1dc01bffd8c3894ebbef1979268b4e3377851fa1beb5366d369c183",
			"arm64": "b3db1b59665c43843dd903c8212c325e140892cb61c474b36745e41129ed5ccc",
		}, []string{"builds.zigtools.org"}},
}

// buildSpecs turns package specs into the install script's arguments
// (releases become bin:name=url=sha) and lists the hosts releases need.
func buildSpecs(pkgs []string) (specs, hosts []string) {
	for _, p := range pkgs {
		name := strings.TrimPrefix(p, "bin:")
		if r, ok := releases[name]; ok && r.URL[runtime.GOARCH] != "" {
			specs = append(specs, "bin:"+name+"="+r.URL[runtime.GOARCH]+"="+r.SHA256[runtime.GOARCH])
			hosts = append(hosts, r.Hosts...)
			continue
		}
		specs = append(specs, p)
	}
	return specs, hosts
}

// displayName: "starship 1.28.1" for releases, else the spec.
func displayName(p string) string {
	if r, ok := releases[p]; ok {
		return p + " " + r.Version
	}
	return p
}

// recipeVersion changes the key when the install script changes.
const recipeVersion = "11"

// dnfMirror and pacmanMirror point the package manager at the one mirror
// the proxy allows.
const (
	dnfMirror = `  # Fedora 41+ ships repo files in /usr/share/dnf5/repos.d; a same-named
  # file in /etc/yum.repos.d overrides one there.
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
`
	pacmanMirror = `  echo 'Server = https://geo.mirror.pkgbuild.com/$repo/os/$arch' > /etc/pacman.d/mirrorlist
`
)

// installScript runs as root in the build, with the package specs as
// arguments. It prints "camp-missing: <pkg>" for packages it couldn't get.
const installScript = `set -u
if command -v dnf >/dev/null 2>&1; then
  pm=dnf
` + dnfMirror + `  install() { dnf install -y -q --setopt=install_weak_deps=False --setopt=max_parallel_downloads=10 "$@"; }
elif command -v apt-get >/dev/null 2>&1; then
  pm=apt
  export DEBIAN_FRONTEND=noninteractive
  apt-get update -q >/dev/null || { echo "camp: apt-get update failed" >&2; exit 1; }
  install() { apt-get install -y -q --no-install-recommends "$@"; }
elif command -v pacman >/dev/null 2>&1; then
  pm=pacman
` + pacmanMirror + `  pacman -Sy --noconfirm >/dev/null || { echo "camp: pacman -Sy failed" >&2; exit 1; }
  install() { pacman -S --noconfirm --needed "$@"; }
else
  echo "camp: the image has no dnf, apt-get or pacman" >&2; exit 1
fi
want="" bins=""
for a do
  case "$a" in
    bin:*) bins="$bins ${a#bin:}"; continue ;;
    *:*) [ "${a%%:*}" = "$pm" ] || continue; a=${a#*:} ;;
  esac
  want="$want $a"
done
# shellcheck disable=SC2086
if [ -n "$want" ] && ! install $want >/dev/null; then
  for a in $want; do install "$a" >/dev/null 2>&1 || echo "camp-missing: $a"; done
fi
# Release binaries: name=url=sha256, all pinned in camp.
for b in $bins; do
  n=${b%%=*} r=${b#*=}; u=${r%=*} h=${r##*=} t=/tmp/camp-$n.download d=/tmp/camp-$n.dir
  rm -rf "$d"
  if { curl -fsSL -o "$t" "$u" 2>/dev/null || wget -qO "$t" "$u" 2>/dev/null; } &&
    echo "$h  $t" | sha256sum -c - >/dev/null 2>&1 &&
    mkdir "$d" && case "$u" in
      *.tar.gz) tar -xzf "$t" --no-same-owner -C "$d" ;;
      *.tar.xz) tar -xJf "$t" --no-same-owner -C "$d" ;;
      *) mv -f "$t" "$d/$n" ;;
    esac && if [ -f "$d/$n" ]; then
      mv -f "$d/$n" "/usr/local/bin/$n" && chown 0:0 "/usr/local/bin/$n" && chmod 755 "/usr/local/bin/$n"
    else # a folder: name-version/{name,lib,...}
      rm -rf "/usr/local/lib/$n" && mv "$d"/* "/usr/local/lib/$n" && ln -sf "../lib/$n/$n" "/usr/local/bin/$n" && [ -x "/usr/local/bin/$n" ]
    fi; then :
  else echo "camp-missing: $n"; fi
  rm -rf "$t" "$d"
done
case $pm in
  dnf) dnf clean all -q ;;
  apt) rm -rf /var/lib/apt/lists/* ;;
  pacman) rm -rf /var/cache/pacman/pkg/* ;;
esac
exit 0
`

// DefaultPackages is written the first time.
const DefaultPackages = `# Packages camp installs into every dev container, on top of the project's
# image, with the image's package manager (dnf, apt or pacman). One per
# line. Prefix one with dnf:, apt: or pacman: to install it only there
# (names differ: dnf:vim-enhanced, apt:vim).
#
# Programs your copied configs are for (starship, tmux, neovim, zsh, fish,
# vim) are added automatically when you have their config. Packages a
# distro doesn't have are skipped and reported. starship comes from its
# own release (pinned version and checksum), on every distro.
#
# Examples:
# ripgrep
# fzf
# bat
`

// toolPackages are what each NeedsTool program is called.
var toolPackages = map[string][]string{
	"nvim": {"neovim"},
	"vim":  {"dnf:vim-enhanced", "apt:vim", "pacman:vim"},
}

// PackagesPath is the packages list.
func PackagesPath(configDir string) string { return filepath.Join(configDir, "packages") }

// readPackages reads the list, writing the default first if there is none.
func readPackages(path string) ([]string, error) {
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return nil, err
		}
		if err := os.WriteFile(path, []byte(DefaultPackages), 0o600); err != nil {
			return nil, err
		}
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	var out []string
	for i, l := range strings.Split(string(b), "\n") {
		l = strings.TrimSpace(l)
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		if !project.ValidPackage(l) {
			return nil, fmt.Errorf("%s line %d: %q isn't a package name", path, i+1, l)
		}
		out = append(out, l)
	}
	return out, nil
}

// wantedPackages: the list plus programs your copied configs are for.
func wantedPackages() ([]string, error) {
	if os.Getenv("STRIKECAMP_PACKAGES") == "off" {
		return nil, nil
	}
	cfg, err := ConfigDir()
	if err != nil {
		return nil, err
	}
	pkgs, err := readPackages(PackagesPath(cfg))
	if err != nil {
		return nil, err
	}
	home, _ := dotfilesHome()
	list, _ := dotfiles.ReadList(dotfiles.ListPath(cfg))
	for _, e := range list {
		tool := dotfiles.NeedsTool(strings.TrimPrefix(e, "~/"))
		if tool == "" || home == "" {
			continue
		}
		if _, err := os.Lstat(filepath.Join(home, strings.TrimPrefix(e, "~/"))); err != nil {
			continue
		}
		names := toolPackages[tool]
		if names == nil {
			names = []string{tool}
		}
		pkgs = append(pkgs, names...)
	}
	slices.Sort(pkgs)
	return slices.Compact(pkgs), nil
}

// personalImage returns base with your packages on top, building what's
// missing. The layer is up to three stacked images, each cached on its own
// inputs, so a change rebuilds only its stage and those after it: your
// packages, then VS Code (changes with camp's pin), then your nvim plugins
// (changes with your config). With nothing to add it returns base. missing
// lists what couldn't be installed; built says whether a stage was built.
func (s *session) personalImage(ctx context.Context, base string, detail func(string)) (img string, pkgs, missing []string, built bool, err error) {
	pkgs, err = wantedPackages()
	if err != nil {
		return base, nil, nil, false, err
	}
	vscode := s.wantsCode() && vscodeServer[runtime.GOARCH].URL != ""
	if len(pkgs) == 0 && !vscode {
		return base, nil, nil, false, nil
	}
	user, err := podman.Run(ctx, "image", "inspect", "--format", "{{.Config.User}}", base)
	if err != nil {
		return base, pkgs, nil, false, err
	}
	user = strings.TrimSpace(user)
	nvim, nvimKey := nvimSeed(pkgs)
	var mason []string
	nvimAllow := nvimHosts
	if nvim != nil {
		pkgs = append(pkgs, nvimTools...)
		if cfg, err := ConfigDir(); err == nil {
			if mason, err = readMason(MasonPath(cfg)); err != nil {
				return base, pkgs, nil, false, err
			}
		}
		if len(mason) > 0 {
			nvimKey += "\x00mason\x00" + strings.Join(mason, " ")
			nvimAllow = slices.Concat(nvimHosts, masonHosts)
		}
	}
	specs, hosts := buildSpecs(pkgs)
	if vscode {
		// Not in pkgs: a distro without one of these names stays quiet.
		specs = append(specs, vscodeDeps...)
	}
	run, _ := json.Marshal(append([]string{"sh", "-c", installScript, "sh"}, specs...))
	var stages []stage
	if len(specs) > 0 {
		st := stage{name: "your packages", body: "RUN " + string(run) + "\n", key: strings.Join(specs, "\x00"), allow: slices.Concat(mirrorHosts, hosts)}
		stages = append(stages, st)
	}
	if vscode {
		vrun, _ := json.Marshal([]string{"sh", "-c", vscodeServerScript()})
		stages = append(stages, stage{name: "VS Code", key: vscodeCommit, allow: vscodeBuildHosts,
			body: "RUN " + string(vrun) + "\n", vscode: true})
	}
	if nvim != nil {
		nrun, _ := json.Marshal([]string{"sh", "-c", nvimScriptFor(mason)})
		stages = append(stages, stage{name: "nvim plugins", key: nvimKey, allow: nvimAllow,
			body:  "COPY " + nvimTarName + " /tmp/" + nvimTarName + "\nRUN " + string(nrun) + "\n",
			files: map[string][]byte{nvimTarName: nvim}})
	}
	baseKey := sha256.Sum256([]byte(base))
	from, keep := base, []string{}
	var b *builder
	defer func() {
		if b != nil {
			b.close(ctx)
		}
	}()
	for _, st := range stages {
		h := sha256.New()
		fmt.Fprintf(h, "%s\x00%s\x00%s\x00%s\x00%s", recipeVersion, from, user, st.name, st.key)
		tag := "localhost/camp-personal:" + hex.EncodeToString(h.Sum(nil))[:16]
		keep = append(keep, tag)
		switch err := podman.CheckOwned(ctx, podman.Image, tag, personalOwner); {
		case err == nil:
			from = tag
			continue
		case !errors.Is(err, podman.ErrNotFound):
			return base, pkgs, nil, false, err
		}
		if detail != nil {
			detail("building " + st.name)
		}
		if b == nil {
			b = &builder{ps: &session{p: &project.Project{Name: personalOwner}}}
		}
		if err := b.build(ctx, from, user, tag, hex.EncodeToString(baseKey[:8]), st, pkgs); err != nil {
			return base, pkgs, nil, false, fmt.Errorf("%s: %w", st.name, err)
		}
		from, built = tag, true
	}
	if built {
		removeOldPersonal(ctx, keep, hex.EncodeToString(baseKey[:8]))
	}
	out, _ := podman.Run(ctx, "image", "inspect", "--format", `{{index .Labels "strikecamp.missing"}}`, from)
	return from, pkgs, strings.Fields(out), built, nil
}

// stage is one image of the personal layer.
type stage struct {
	name   string
	key    string            // its inputs (with the image it starts from)
	body   string            // Containerfile lines after FROM
	files  map[string][]byte // build context
	allow  []string          // what its build may reach
	vscode bool              // marks the image as having VS Code
	owner  string            // labels the image for this project, not _personal
}

// builder holds the build network: a proxy that allows only the stage's
// hosts, and an anchor whose network namespace the build joins.
type builder struct {
	ps    *session
	ready bool
}

func (b *builder) close(ctx context.Context) {
	bg := context.WithoutCancel(ctx)
	p := b.ps.p
	podman.Remove(bg, podman.Container, p.BuildAnchor(), p.Name)
	podman.Remove(bg, podman.Container, p.ProxyName(), p.Name)
	podman.Remove(bg, podman.Network, p.NetworkName(), p.Name)
	podman.Remove(bg, podman.Network, p.EgressNetwork(), p.Name)
}

// build makes tag from "from" in two steps: the stage's commands, through
// the proxy (which allows only st.allow), then a no-network build that
// records what was missing (with what earlier stages missed) as a label.
func (b *builder) build(ctx context.Context, from, user, tag, baseKey string, st stage, pkgs []string) error {
	ps, p := b.ps, b.ps.p
	allow := slices.Clone(st.allow)
	slices.Sort(allow)
	if err := ps.ensureProxyAllow(ctx, slices.Compact(allow)); err != nil {
		return fmt.Errorf("package proxy: %w", err)
	}
	ip, err := ps.proxyIP(ctx)
	if err != nil {
		return err
	}
	if !b.ready {
		if err := podman.Remove(ctx, podman.Container, p.BuildAnchor(), p.Name); err != nil {
			return err
		}
		if _, err := podman.Run(ctx, anchorArgs(p)...); err != nil {
			return err
		}
		b.ready = true
	}
	pid, err := podman.Run(ctx, "container", "inspect", "--format", "{{.State.Pid}}", p.BuildAnchor())
	pid = strings.TrimSpace(pid)
	if err != nil || pid == "" || pid == "0" {
		return fmt.Errorf("build anchor not running: %v", err)
	}
	dir, err := os.MkdirTemp("", "camp-personal-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	df := "FROM " + from + "\nUSER root\n" + st.body
	if user != "" {
		df += "USER " + user + "\n"
	}
	if err := os.WriteFile(filepath.Join(dir, "Containerfile"), []byte(df), 0o600); err != nil {
		return err
	}
	ctxDir := filepath.Join(dir, "context")
	if err := os.Mkdir(ctxDir, 0o700); err != nil {
		return err
	}
	for name, data := range st.files {
		if err := os.WriteFile(filepath.Join(ctxDir, name), data, 0o600); err != nil {
			return err
		}
	}
	staged := tag + "-stage"
	out, err := podman.Run(ctx, buildArgs(p, "/proc/"+pid+"/ns/net", ip, staged, filepath.Join(dir, "Containerfile"), ctxDir, nil)...)
	if err != nil {
		return err
	}
	defer podman.Remove(context.WithoutCancel(ctx), podman.Image, staged, p.Name)
	prev, _ := podman.Run(ctx, "image", "inspect", "--format", `{{index .Labels "strikecamp.missing"}}`, from)
	missing := strings.Fields(prev)
	ok := true
	for _, l := range strings.Split(out, "\n") {
		l = strings.TrimSpace(l)
		if why, found := strings.CutPrefix(l, "camp-nvim-failed: "); found {
			missing = append(missing, "nvim-plugins("+strings.ReplaceAll(sanitize.String(why), " ", "_")+")")
		}
		if m, found := strings.CutPrefix(l, "camp-missing: "); found && (m == "vscode-server" || slices.ContainsFunc(pkgs, func(p string) bool {
			return p == m || strings.HasSuffix(p, ":"+m)
		})) {
			if m == "vscode-server" || m == "code" {
				ok = false
			}
			if !slices.Contains(missing, m) {
				missing = append(missing, m)
			}
		}
	}
	df2 := "FROM " + staged + "\nLABEL strikecamp.missing=\"" + strings.Join(missing, " ") + "\"\n"
	if st.vscode && ok {
		df2 += "LABEL " + labelVSCode + "=" + vscodeCommit + "\n"
	}
	if err := os.WriteFile(filepath.Join(dir, "Containerfile.2"), []byte(df2), 0o600); err != nil {
		return err
	}
	args2 := []string{"build", "--network", "none", "--pull=never", "--layers=false", "--no-cache",
		"--file", filepath.Join(dir, "Containerfile.2"), "--tag", tag}
	owner := p.Name
	if st.owner != "" {
		owner = st.owner
	} else {
		args2 = append(args2, "--label", labelBase+"="+baseKey)
	}
	args2 = append(args2, podman.LabelArgs(owner, podman.RoleImage)...)
	_, err = podman.Run(ctx, append(args2, ctxDir)...)
	return err
}

const labelBase = "strikecamp.base"

// removeOldPersonal deletes earlier layers for the same base (an old
// package list). One still used by a container stays until it isn't.
func removeOldPersonal(ctx context.Context, keep []string, baseKey string) {
	// Stages stack (a later one is FROM an earlier one), and podman won't
	// delete an image another one is built on: retry while that helps.
	for range 3 {
		names, err := podman.ListOwned(ctx, podman.Image, personalOwner)
		if err != nil {
			return
		}
		removed := false
		for _, n := range names {
			if slices.Contains(keep, n) || strings.HasSuffix(n, "-stage") {
				continue
			}
			if l, err := podman.LabelsOf(ctx, podman.Image, n); err == nil && l[labelBase] == baseKey {
				if podman.Remove(ctx, podman.Image, n, personalOwner) == nil {
					removed = true
				}
			}
		}
		if !removed {
			return
		}
	}
}

// addPersonal is the open step: base plus your packages, or base (with a
// warning) if that fails; your packages never block opening.
func (s *session) addPersonal(ctx context.Context, ui UI, base string) string {
	if !podman.Supported("build") {
		return base // Apptainer: no builds; the image is used as pulled
	}
	pr := step(ui, "Adding your packages")
	img, pkgs, missing, built, err := s.personalImage(ctx, base, pr.Detail)
	if err != nil {
		pr.Done(err)
		review.WarnOn(ui, "your packages weren't added; opening without them: "+sanitize.String(err.Error()))
		return base
	}
	names := make([]string, len(pkgs))
	for i, p := range pkgs {
		names[i] = displayName(p)
	}
	if img != base && s.wantsCode() {
		names = append(names, "VS Code "+vscodeVersion)
	}
	if len(names) == 0 {
		pr.DoneWith("none listed", nil)
		return base
	}
	note := strings.Join(names, ", ")
	if len(note) > 50 {
		note = fmt.Sprintf("%d packages", len(names))
	}
	if built {
		note += " (built)"
	}
	pr.DoneWith(note, nil)
	if len(missing) > 0 {
		review.WarnOn(ui, "not available from this image's distro, so not installed: "+strings.Join(missing, ", "))
	}
	return img
}

// removePersonalOn deletes the package layers built on base (a project's
// own built image, about to be deleted by camp done).
func removePersonalOn(ctx context.Context, base string) {
	k := sha256.Sum256([]byte(base))
	removeOldPersonal(ctx, nil, hex.EncodeToString(k[:8]))
}

// Prebuild pulls your default OS and builds your package layer on it, the
// image the dev container of every new project starts from.
func Prebuild(ctx context.Context, ui UI) error {
	o, err := project.FindOS(project.DefaultOSKey())
	if err != nil {
		return err
	}
	s := &session{p: &project.Project{Name: personalOwner, Image: o.Image}}
	s.ap = &config.Approved{Plan: *config.Default(o.Image), Pins: map[string]string{o.Image: o.Image}}
	if err := run1(ui, "Getting "+o.Label, func() error { return s.pullPinned(ctx) }); err != nil {
		return err
	}
	s.addPersonal(ctx, ui, o.Image)
	return nil
}
