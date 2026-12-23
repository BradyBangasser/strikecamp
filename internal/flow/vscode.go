package flow

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strikecamp/internal/config"
	"strings"
	"time"

	"strikecamp/internal/host/browser"
	"strikecamp/internal/host/dotfiles"
	"strikecamp/internal/host/podman"
	"strikecamp/internal/host/project"
	"strikecamp/internal/host/review"
	"strikecamp/internal/sanitize"
	"strikecamp/internal/validate"
)

// VS Code in the browser. If your VS Code settings are on the dotfiles
// list, or you asked for it (camp code, camp sandbox --code), the personal layer gets Microsoft's VS Code CLI and the matching
// web server (version and SHA-256 pinned here), and camp open starts a
// sidecar container from the project's dev image that runs
// `code serve-web` on the project's volume. camp code opens it in the
// throwaway browser profile.
//
// The sidecar is as hostile as the dev container: same image, same
// volume, no host paths, no credentials. It has its own proxy, allowing
// the project's allowlist plus VS Code's update and marketplace hosts, so
// the dev container's allowlist doesn't widen. Its port is on 127.0.0.1
// and needs a random token (stored on the host) besides.

const (
	vscodeVersion = "1.151.1"
	vscodeCommit  = "5333c1dd678257d8b3d71cbd683e0923ad2d3d0d"
	vscodeDir     = "/opt/camp/vscode"  // CLI data and server, writable by anyone in the container
	vscodeHome    = vscodeDir + "/home" // the sidecar's HOME (container layer: kept until close)
	vscodePort    = "8000"              // in the sidecar
	vscodeLicense = "https://aka.ms/vscode-server-license"
)

var vscodeServer = map[string]struct{ URL, SHA256 string }{
	"amd64": {"https://vscode.download.prss.microsoft.com/dbazure/download/stable/" + vscodeCommit + "/vscode-server-linux-x64-web.tar.gz",
		"d54029d76fc11a0763ba17dc1c687940ff0dcac6b953f43737269ab76ebca2ca"},
	"arm64": {"https://vscode.download.prss.microsoft.com/dbazure/download/stable/" + vscodeCommit + "/vscode-server-linux-arm64-web.tar.gz",
		"41b8b641b643b8b8663748895afba313733134b6fddbeefd38f27b70c943ca9d"},
}

// vscodeDeps are what VS Code's extension signature check (vsce-sign, a
// .NET program) needs from the image: OpenSSL 3 and ICU. Names differ by
// distro and release; ones a distro lacks are skipped.
var vscodeDeps = []string{"dnf:openssl3-libs", "dnf:libicu",
	"apt:libssl3t64", "apt:libssl3", "apt:libicu74", "apt:libicu72",
	"pacman:openssl", "pacman:icu"}

// vscodeBuildHosts: where the server download comes from.
var vscodeBuildHosts = []string{"vscode.download.prss.microsoft.com"}

// vscodeHosts are added to the sidecar's proxy: updates, the extension
// marketplace and the CDN webviews load from.
var vscodeHosts = []string{
	"vscode.download.prss.microsoft.com", "update.code.visualstudio.com",
	"marketplace.visualstudio.com", "*.gallery.vsassets.io", "*.gallerycdn.vsassets.io",
	"*.vscode-cdn.net", "vscode-unpkg.net", "*.vscode-unpkg.net",
}

// codeAvailable: this engine and machine can run it, and it isn't off.
func codeAvailable() bool {
	return os.Getenv("STRIKECAMP_VSCODE") != "off" && podman.Supported("vscode") && vscodeServer[runtime.GOARCH].URL != ""
}

// wantsCode: this project's image gets VS Code.
func (s *session) wantsCode() bool { return s.p.Code && codeAvailable() || vscodeWanted() }

// codeImage is the image the sidecar runs: the dev container's if that has
// VS Code. Else (a sandbox, whose container is never replaced, or a project
// opened before you asked for VS Code) one made the same way, now with it.
func (s *session) codeImage(ctx context.Context, ui UI) (string, error) {
	if !codeAvailable() {
		return "", errors.New("VS Code isn't available here (STRIKECAMP_VSCODE=off, or this engine or machine can't run it)")
	}
	if !s.p.Sandbox {
		image, err := podman.Run(ctx, "container", "inspect", "--format", "{{.ImageName}}", s.p.ShellName())
		if err != nil {
			return "", err
		}
		if image = strings.TrimSpace(image); hasVSCode(ctx, image) {
			return image, nil
		}
	}
	if !s.p.Code {
		s.p.Code = true
		if err := s.p.Save(); err != nil {
			return "", err
		}
	}
	image, err := s.imageFor(ctx, &s.approved().Plan.Dev)
	if err != nil {
		return "", err
	}
	return s.addKits(ctx, ui, s.addPersonal(ctx, ui, image)), nil
}

// vscodeWanted: VS Code settings are on your dotfiles list and exist.
func vscodeWanted() bool {
	if !codeAvailable() {
		return false
	}
	cfg, err := ConfigDir()
	if err != nil {
		return false
	}
	home, err := dotfilesHome()
	if err != nil || home == "" {
		return false
	}
	list, _ := dotfiles.ReadList(dotfiles.ListPath(cfg))
	for _, e := range list {
		rel := strings.TrimPrefix(e, "~/")
		if strings.HasPrefix(rel, ".config/Code/User") {
			if _, err := os.Stat(filepath.Join(home, dotfiles.SourceRel(rel))); err == nil {
				return true
			}
		}
	}
	return false
}

// vscodeServerScript runs as root in the personal build: it unpacks the
// pinned web server (checked against its SHA-256) into vscodeServerDir.
func vscodeServerScript() string {
	s := vscodeServer[runtime.GOARCH]
	return `set -u
d=` + vscodeServerDir + ` t=/tmp/camp-vscode-server.tar.gz
mkdir -p "$d" ` + vscodeHome + `
if { curl -fsSL -o "$t" "` + s.URL + `" 2>/dev/null || wget -qO "$t" "` + s.URL + `" 2>/dev/null; } &&
  echo "` + s.SHA256 + `  $t" | sha256sum -c - >/dev/null 2>&1 && tar -xzf "$t" -C "$d" --strip-components=1; then
  echo "camp-vscode: ok"
  # In a shell, code explains where VS Code is.
  cat > /usr/local/bin/code <<'SHIM'
` + codeShim + `SHIM
  chmod 755 /usr/local/bin/code
  chmod -R a+rwX ` + vscodeDir + `
else
  rm -rf ` + vscodeDir + `; echo "camp-missing: vscode-server"
fi
rm -f "$t"
exit 0
`
}

// vscodeServerDir holds the server; the sidecar runs its bin/code-server.
const vscodeServerDir = vscodeDir + "/server"

// vscodeDefaultTheme is the pinned VS Code's desktop default. Browser VS
// Code defaults to its light theme instead, so camp names the desktop one
// when your settings don't pick a theme.
const vscodeDefaultTheme = "Dark 2026"

// machineSettingsFile is where camp puts the server's settings in the
// sidecar's home before it starts; codeScript moves them into place.
const machineSettingsFile = ".camp-vscode-settings.json"

// codeEnvFile carries the agents' logins (ai.go) into the sidecar.
const codeEnvFile = ".camp-env"

// codeShim is "code" in the dev shell. VS Code runs in the sidecar and
// opens on the host, where camp code puts it in the throwaway browser;
// nothing in a container can open windows on the host.
const codeShim = `#!/bin/sh
name=${HOSTNAME#camp-}
cat >&2 <<MSG
VS Code for this project runs beside this container and opens in its
own window with camp open. To reopen it, run on your machine (not here):

    camp code $name

It shows these same files, in /work/repo.
MSG
exit 1
`

// codeScript is the sidecar's entrypoint: your settings (prepared by camp)
// become the server's own settings, the extensions are installed, then the
// server runs with the token from the environment. Workspace trust is off:
// the sidecar is the sandbox, so the project's folder opens trusted.
const codeScript = `set -e
if [ -f "$HOME/` + codeEnvFile + `" ]; then . "$HOME/` + codeEnvFile + `"; rm -f "$HOME/` + codeEnvFile + `"; fi
` + claudeFirstRun + `
D="$HOME/.vscode-server-web"
# Browser VS Code keeps user settings in the browser (a throwaway profile
# here); the server's own (Remote) settings are what it reads from disk.
mkdir -p "$D/data/Machine"
if [ -f "$HOME/` + machineSettingsFile + `" ] && [ ! -e "$D/data/Machine/settings.json" ]; then
  cp "$HOME/` + machineSettingsFile + `" "$D/data/Machine/settings.json"
fi
srv=` + vscodeServerDir + `/bin/code-server
# Extensions (IDs checked by camp), each once per sidecar.
for e in ${CAMP_CODE_EXTENSIONS:-}; do
  ls -d "$D/extensions/$e"-* >/dev/null 2>&1 && continue
  echo "camp: installing the VS Code extension $e"
  "$srv" --server-data-dir "$D" --install-extension "$e" >/dev/null 2>&1 ||
    echo "camp: couldn't install the VS Code extension $e"
done
umask 077
printf %s "$CAMP_CODE_TOKEN" > "$D/token"
exec "$srv" --host 0.0.0.0 --port ` + vscodePort + ` --connection-token-file "$D/token" \
  --accept-server-license-terms --server-data-dir "$D" --default-folder /work/repo \
  --disable-telemetry --disable-workspace-trust`

// codeArgs: the sidecar. Hardened like the other containers (it keeps
// no-new-privileges: no sudo here), on its own network with its own proxy.
func codeArgs(c *project.Project, image string, u *project.HostUser, tokenEnv string, exts []string) []string {
	args := []string{"create", "--name", c.SidecarName()}
	args = append(args, podman.LabelArgs(c.Name, podman.RoleCode)...)
	args = append(args, podman.Hardening...)
	if u != nil {
		args = append(args, "--userns", "keep-id", "--passwd-entry", u.PasswdEntry())
	}
	args = append(args, podman.Networked...)
	args = append(args,
		"--network", c.NetworkName(),
		"--publish", "127.0.0.1::"+vscodePort,
		"--volume", c.WorkVolume()+":/work",
		"--workdir", "/work",
		"--init")
	for _, kv := range codeEnv(c, tokenEnv, exts) {
		args = append(args, "--env", kv)
	}
	return append(args, "--entrypoint", "sh", image, "-c", codeScript)
}

func codeEnv(c *project.Project, tokenEnv string, exts []string) []string {
	env := append(proxyEnv(c, c.ProxyName()), "HOME="+vscodeHome, tokenEnv)
	var ok []string
	for _, e := range exts {
		if validate.ExtensionID(e) == nil {
			ok = append(ok, e)
		}
	}
	if len(ok) > 0 {
		env = append(env, "CAMP_CODE_EXTENSIONS="+strings.Join(ok, " "))
	}
	return env
}

// codeToken is the sidecar's access token, kept on the host (0600).
func codeToken(p *project.Project) (string, error) {
	path := filepath.Join(p.Dir(), "code-token")
	if b, err := os.ReadFile(path); err == nil && len(b) == 64 {
		return string(b), nil
	}
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	tok := hex.EncodeToString(b)
	return tok, os.WriteFile(path, []byte(tok), 0o600)
}

// vscodeAccepted asks once for Microsoft's license and remembers the answer.
func vscodeAccepted(ui UI, askAgain bool) bool {
	prof, _ := project.LoadProfile()
	if prof == nil {
		prof = &project.Profile{}
	}
	switch {
	case prof.VSCodeLicense == "accepted":
		return true
	case prof.VSCodeLicense == "declined" && !askAgain, ui == nil:
		return false
	}
	ok, err := ui.Confirm("VS Code in the browser uses Microsoft's VS Code Server, under its license ("+vscodeLicense+"). Accept it?", false)
	if err != nil {
		return false
	}
	prof.VSCodeLicense = map[bool]string{true: "accepted", false: "declined"}[ok]
	project.SaveProfile(prof)
	return ok
}

// labelVSCode marks a personal layer that has VS Code.
const labelVSCode = "strikecamp.vscode"

// hasVSCode reports whether image has camp's VS Code (the personal layer).
func hasVSCode(ctx context.Context, image string) bool {
	out, err := podman.Run(ctx, "image", "inspect", "--format", `{{index .Labels "`+labelVSCode+`"}}`, image)
	return err == nil && strings.TrimSpace(out) == vscodeCommit
}

// waitHTTP polls url until it answers.
func waitHTTP(ctx context.Context, url string, d time.Duration) error {
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{Proxy: nil}}
	deadline := time.Now().Add(d)
	for {
		resp, err := client.Get(url)
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode < 500 {
				return nil
			}
			err = fmt.Errorf("HTTP %d", resp.StatusCode)
		}
		if time.Now().After(deadline) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// startCode starts (or keeps) the VS Code sidecar on image.
func (s *session) startCode(ctx context.Context, ui UI, image string, askAgain bool) error {
	if !hasVSCode(ctx, image) {
		return errors.New("VS Code couldn't be added to the image (see the messages above, or try `camp code` again)")
	}
	if !vscodeAccepted(ui, askAgain) {
		return errDeclined
	}
	c := s.p.Sidecar("code")
	cs := &session{p: c, g: s.g, ap: s.ap, rev: s.rev}
	allow := append(slices.Clone(s.allowlist()), vscodeHosts...)
	if err := cs.ensureProxyAllow(ctx, allow); err != nil {
		return fmt.Errorf("VS Code proxy: %w", err)
	}
	tok, err := codeToken(s.p)
	if err != nil {
		return err
	}
	tokEnv := "CAMP_CODE_TOKEN=" + tok
	exts := s.codeExtensions()
	ensure := func() error {
		return cs.ensureContainer(ctx, codeArgs(c, image, s.shellUser(), tokEnv, exts), image,
			map[string]string{"/work": c.WorkVolume()}, codeEnv(c, tokEnv, exts))
	}
	// ensure recreates the sidecar if its definition (e.g. the image)
	// changed; a recreated one isn't running.
	if err := ensure(); err != nil {
		return err
	}
	if running, _ := podman.Running(ctx, c.SidecarName()); running {
		return nil
	}
	if err := cs.ensureBroker(ctx); err != nil {
		review.WarnOn(ui, "Claude isn't logged in in VS Code: "+err.Error())
	}
	create := func() error {
		if err := ensure(); err != nil {
			return err
		}
		return s.copyCodeSettings(ctx, cs)
	}
	if err := s.copyCodeSettings(ctx, cs); err != nil {
		return err
	}
	return startPorts(ctx, s.p, c.SidecarName(), create)
}

var errDeclined = errors.New("declined")

// copyCodeSettings copies your VS Code settings (deny list and secret
// scan as for the dev container) into the created sidecar's home.
func (s *session) copyCodeSettings(ctx context.Context, cs *session) error {
	name := cs.p.SidecarName()
	cfg, err := ConfigDir()
	if err != nil {
		return err
	}
	home, err := dotfilesHome()
	if err != nil {
		return err
	}
	list, _ := dotfiles.ReadList(dotfiles.ListPath(cfg))
	var code []string
	for _, e := range list {
		if strings.HasPrefix(strings.TrimPrefix(e, "~/"), ".config/Code/User") {
			code = append(code, e)
		}
	}
	b, err := dotfiles.Collect(home, code, dotfiles.Options{Overlay: dotfiles.OverlayPath(cfg)})
	if err != nil {
		return err
	}
	var user []byte
	if len(b.Files) > 0 {
		if _, err := podman.RunInput(ctx, b.Tar(), "cp", "-", name+":"+vscodeHome); err != nil {
			return err
		}
		user = bundleFile(b.Tar(), ".config/Code/User/settings.json")
	}
	var tb bytes.Buffer
	tw := tar.NewWriter(&tb)
	data := machineSettings(user)
	tw.WriteHeader(&tar.Header{Name: machineSettingsFile, Mode: 0o644, Size: int64(len(data)), Typeflag: tar.TypeReg})
	tw.Write(data)
	// The agents' logins for VS Code's terminal, or an empty file to
	// replace an old one. The entrypoint reads and deletes it.
	ai, err := cs.aiEnv()
	if err != nil {
		return err
	}
	env := ""
	for _, kv := range ai { // tokens, URLs and host names: nothing to escape
		k, v, _ := strings.Cut(kv, "=")
		env += "export " + k + "='" + v + "'\n"
	}
	tw.WriteHeader(&tar.Header{Name: codeEnvFile, Mode: 0o644, Size: int64(len(env)), Typeflag: tar.TypeReg})
	io.WriteString(tw, env)
	tw.Close()
	_, err = podman.RunInput(ctx, &tb, "cp", "-", name+":"+vscodeHome)
	return err
}

// bundleFile is one file's contents from a dotfiles bundle (nil if absent).
func bundleFile(r io.Reader, name string) []byte {
	tr := tar.NewReader(r)
	for {
		h, err := tr.Next()
		if err != nil {
			return nil
		}
		if strings.TrimPrefix(h.Name, "./") == name {
			b, _ := io.ReadAll(io.LimitReader(tr, 1<<20))
			return b
		}
	}
}

// machineSettings is your VS Code settings.json (already secret-scanned)
// with the desktop default theme added when it doesn't pick one, as the
// desktop does. Settings that don't parse are passed on as they are.
func machineSettings(user []byte) []byte {
	m := map[string]any{}
	if len(bytes.TrimSpace(user)) > 0 {
		if err := json.Unmarshal(config.StripJSONC(user), &m); err != nil {
			return user
		}
	}
	if _, ok := m["workbench.colorTheme"]; !ok && m["window.autoDetectColorScheme"] != true {
		m["workbench.colorTheme"] = vscodeDefaultTheme
	}
	out, _ := json.MarshalIndent(m, "", "  ")
	return append(out, '\n')
}

// codeStep is camp open's step for the sidecar. It never blocks opening.
func (s *session) codeStep(ctx context.Context, ui UI, image string) {
	if !s.wantsCode() {
		return
	}
	pr := step(ui, "Starting VS Code")
	err := s.startCode(ctx, ui, image, false)
	exts := len(s.codeExtensions())
	if err == nil && exts == 0 {
		err = s.codeAnswers(ctx)
	}
	switch {
	case err == nil && exts > 0:
		pr.DoneWith(fmt.Sprintf("installing %d %s; its window opens when they're in", exts, plural(exts, "extension", "extensions")), nil)
	case err == nil:
		pr.DoneWith("ready", nil)
	case errors.Is(err, errDeclined):
		pr.DoneWith("license not accepted; `camp code` asks again", nil)
	default:
		pr.Done(err)
		review.WarnOn(ui, "VS Code didn't start: "+err.Error())
	}
}

// CodeOptions: Browser binary ("" = find one) and Extra browser arguments.
type CodeOptions struct {
	UI      UI
	Browser string
	Extra   []string
	NoOpen  bool   // start and print the URL only (tests)
	Opened  func() // called as the window opens
}

// Code opens the project's browser VS Code in the throwaway profile,
// starting the sidecar first if it isn't running. It returns the URL.
func Code(ctx context.Context, name string, o CodeOptions) (string, error) {
	s, err := loadAny(name)
	if err != nil {
		return "", err
	}
	if running, err := podman.Running(ctx, s.p.ShellName()); err != nil || !running {
		return "", fmt.Errorf("%s isn't open; run `camp open %s` first", name, name)
	}
	if err := podman.CheckOwned(ctx, podman.Container, s.p.ShellName(), s.p.Name); err != nil {
		return "", err
	}
	image, err := s.codeImage(ctx, o.UI)
	if err != nil {
		return "", err
	}
	if err := s.startCode(ctx, o.UI, image, true); err != nil {
		if errors.Is(err, errDeclined) {
			return "", errors.New("VS Code needs Microsoft's VS Code Server license; not accepted")
		}
		return "", err
	}
	c := s.p.Sidecar("code")
	ports, err := loopbackPorts(ctx, c.SidecarName())
	if err != nil || len(ports) != 1 {
		return "", fmt.Errorf("VS Code port: %v %v", ports, err)
	}
	pp, err := loopbackPorts(ctx, c.ProxyName())
	if err != nil || len(pp) != 1 {
		return "", fmt.Errorf("VS Code proxy port: %v %v", pp, err)
	}
	tok, err := codeToken(s.p)
	if err != nil {
		return "", err
	}
	base := "http://127.0.0.1:" + strconv.Itoa(ports[0])
	if err := s.codeAnswers(ctx); err != nil {
		return "", err
	}
	url := base + "/?tkn=" + tok + "&folder=/work/repo"
	if o.NoOpen {
		return url, nil
	}
	bin, err := browser.Find(o.Browser)
	if err != nil {
		return url, err
	}
	if o.Opened != nil {
		o.Opened()
	}
	return url, browser.Run(ctx, bin, browser.Options{ProxyPort: pp[0], Ports: ports, URL: url, App: true}, o.Extra...)
}

// openCodeWindow opens VS Code's window in the background while the shell
// runs, if asked and the sidecar is up. The returned func closes the
// window (and its throwaway profile) and reports, after the shell, any
// error the window had: nothing may write to the terminal during the shell.
func (s *session) openCodeWindow(ctx context.Context, ui UI, o OpenOptions) func() {
	if !o.Code || os.Getenv("STRIKECAMP_VSCODE_WINDOW") == "off" {
		return func() {}
	}
	if ok, _ := podman.Running(ctx, s.p.Sidecar("code").SidecarName()); !ok {
		return func() {}
	}
	wctx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() {
		_, err := Code(wctx, s.p.Name, CodeOptions{Browser: o.CodeBrowser, Extra: o.CodeExtra})
		done <- err
	}()
	return func() {
		cancel()
		if err := <-done; err != nil && wctx.Err() == nil {
			review.WarnOn(ui, "VS Code's window didn't open: "+err.Error()+" (`camp code "+s.p.Name+"` tries again)")
		}
	}
}

// codeAnswers waits until the sidecar's server answers, and says why not
// (it exited, with its last log line) if it doesn't.
func (s *session) codeAnswers(ctx context.Context) error {
	c := s.p.Sidecar("code")
	ports, err := loopbackPorts(ctx, c.SidecarName())
	if err != nil || len(ports) != 1 {
		return fmt.Errorf("VS Code port: %v %v", ports, err)
	}
	tok, err := codeToken(s.p)
	if err != nil {
		return err
	}
	url := "http://127.0.0.1:" + strconv.Itoa(ports[0]) + "/?tkn=" + tok
	// Extensions install before the server starts.
	deadline := time.Now().Add(60*time.Second + time.Duration(len(s.codeExtensions()))*45*time.Second)
	for {
		if waitHTTP(ctx, url, 2*time.Second) == nil {
			return nil
		}
		if running, _ := podman.Running(ctx, c.SidecarName()); !running || time.Now().After(deadline) {
			logs, _ := podman.Run(ctx, "logs", "--tail", "1", c.SidecarName())
			why := strings.TrimSpace(sanitize.String(logs))
			if why == "" {
				why = "no log"
			}
			return fmt.Errorf("VS Code's server isn't answering (%s); see `podman logs %s`", clipTo(why, 160), c.SidecarName())
		}
	}
}

func clipTo(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}
