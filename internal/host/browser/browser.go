// Package browser opens a project's site in a throwaway Chromium-family
// browser profile: no logins, cookies, extensions, sync or keyring, and
// network access only to the project's published ports and, through the
// project's proxy, its allowlisted domains.
package browser

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strikecamp/internal/host/platform"
	"strikecamp/internal/sanitize"
	"strings"
	"syscall"
	"time"
)

// Candidates are searched in PATH in this order.
var Candidates = []string{"chromium", "chromium-browser", "google-chrome-stable", "google-chrome",
	"brave-browser", "brave", "microsoft-edge-stable", "microsoft-edge"}

// Find returns the browser to use: explicit, $STRIKECAMP_BROWSER, or the
// first Chromium-family browser in PATH.
func Find(explicit string) (string, error) {
	if explicit == "" {
		explicit = os.Getenv("STRIKECAMP_BROWSER")
	}
	if explicit != "" {
		p, err := exec.LookPath(explicit)
		if err != nil {
			return "", err
		}
		if strings.Contains(strings.ToLower(filepath.Base(p)), "firefox") {
			return "", errors.New("Firefox isn't supported yet (its proxy exceptions can't be limited to ports); use a Chromium-based browser")
		}
		return p, nil
	}
	for _, c := range Candidates {
		if p, err := exec.LookPath(c); err == nil {
			return p, nil
		}
	}
	// macOS app bundles; on WSL, the Windows browsers.
	for _, p := range platform.Browsers() {
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
			return p, nil
		}
	}
	return "", errors.New("no Chromium-based browser found (" + strings.Join(Candidates, ", ") + "); pass --browser")
}

// Options for Args.
type Options struct {
	Profile   string // empty, throwaway user-data-dir
	ProxyPort int    // the project proxy's port on 127.0.0.1
	Ports     []int  // the project's published ports, reached directly
	URL       string
	App       bool // a standalone app window (no tabs or address bar)
}

// Args returns the browser's arguments. Everything goes through the project
// proxy except the project's own ports on 127.0.0.1. <-loopback> removes
// Chromium's implicit loopback bypass and must come first (later rules win),
// so other local services go to the proxy, which refuses them. Local DNS is
// disabled; the proxy resolves names.
func Args(o Options) []string {
	bypass := []string{"<-loopback>"}
	for _, p := range o.Ports {
		bypass = append(bypass, "127.0.0.1:"+strconv.Itoa(p))
	}
	args := []string{
		"--user-data-dir=" + o.Profile,
		"--no-first-run", "--no-default-browser-check",
		"--disable-extensions", "--disable-sync", "--disable-default-apps",
		"--disable-background-networking", "--disable-component-update",
		"--password-store=basic", // never the desktop keyring
		"--proxy-server=http://127.0.0.1:" + strconv.Itoa(o.ProxyPort),
		"--proxy-bypass-list=" + strings.Join(bypass, ";"),
		"--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE 127.0.0.1",
		// Chromium warns about the flag above in a bar across every
		// window; --test-type only hides that bar.
		"--test-type",
		"--force-webrtc-ip-handling-policy=disable_non_proxied_udp",
		"--webrtc-ip-handling-policy=disable_non_proxied_udp",
		"--disable-quic",
	}
	if o.App {
		return append(args, "--app="+o.URL)
	}
	return append(args, "--new-window", o.URL)
}

// Env is the browser's environment: the user's, minus proxy variables
// (the command line sets the proxy).
func Env() []string {
	var env []string
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		switch strings.ToUpper(k) {
		case "HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY":
			continue
		}
		env = append(env, kv)
	}
	return env
}

// Run opens url in a fresh profile, waits for the browser to exit, then
// deletes the profile.
func Run(ctx context.Context, bin string, o Options, extra ...string) error {
	dir, err := os.MkdirTemp("", "camp-browser-")
	if err != nil {
		return err
	}
	o.Profile = dir
	if platform.WindowsBrowser(bin) {
		// A Windows browser (WSL) needs a Windows folder for its profile.
		os.RemoveAll(dir)
		if dir, o.Profile, err = platform.WindowsTemp("camp-browser-"); err != nil {
			return fmt.Errorf("a profile folder for the Windows browser: %w", err)
		}
	}
	defer os.RemoveAll(dir)
	args := append(extra, Args(o)...)
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Env = Env()
	var errOut tailBuffer
	cmd.Stdout, cmd.Stderr = nil, &errOut
	// Launchers like brave-browser are scripts that start the real browser
	// as a child: run them in their own process group and end the whole
	// group when camp stops (Ctrl-C), or the window would outlive camp,
	// and its profile would never be deleted.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) }
	cmd.WaitDelay = 5 * time.Second
	start := time.Now()
	err = cmd.Run()
	if cmd.Process != nil {
		syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) // anything it left behind
	}
	if ctx.Err() != nil {
		return nil // stopped by the user
	}
	if err != nil || time.Since(start) < 3*time.Second {
		// It never showed a window (or crashed): say what it said.
		why := strings.TrimSpace(sanitize.String(errOut.String()))
		if err == nil {
			err = errors.New("exited at once")
		}
		if why != "" {
			return fmt.Errorf("%s: %w:\n%s", filepath.Base(bin), err, why)
		}
		return fmt.Errorf("%s: %w", filepath.Base(bin), err)
	}
	return nil
}

// tailBuffer keeps the last lines a browser writes to stderr, minus its
// usual noise.
type tailBuffer struct{ lines []string }

func (t *tailBuffer) Write(b []byte) (int, error) {
	for _, l := range strings.Split(string(b), "\n") {
		l = strings.TrimSpace(l)
		if l == "" || strings.Contains(l, "Gtk-WARNING") || strings.Contains(l, "Vulkan") || strings.Contains(l, "dbus") {
			continue
		}
		t.lines = append(t.lines, l)
		if len(t.lines) > 8 {
			t.lines = t.lines[1:]
		}
	}
	return len(b), nil
}

func (t *tailBuffer) String() string { return strings.Join(t.lines, "\n") }
