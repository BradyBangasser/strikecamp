// Package update replaces the camp binary with a newer GitHub release. It
// runs on the host, sends nothing but the download requests, and installs
// a file only if its SHA-256 matches the release's checksums.txt.
package update

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"strikecamp/internal/host/project"
)

// Repo is where releases come from (.github/workflows/release.yml).
const Repo = "BradyBangasser/strikecamp"

// releases is fixed at build time (a test build points it at a local
// server with -ldflags -X), never by the environment.
var releases = "https://github.com/" + Repo + "/releases"

const (
	maxBinary = 200 << 20
	maxSums   = 64 << 10
	// Every is how often camp looks for a release by itself.
	Every = 24 * time.Hour
)

// Updater installs releases found at Base over the binary at Exe.
type Updater struct {
	Base string // the repo's releases page
	Exe  string
}

// New is the updater for the running binary.
func New() (*Updater, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	if exe, err = filepath.EvalSymlinks(exe); err != nil {
		return nil, err
	}
	return &Updater{Base: releases, Exe: exe}, nil
}

var tagRE = regexp.MustCompile(`^v(0|[1-9]\d{0,5})\.(0|[1-9]\d{0,5})\.(0|[1-9]\d{0,5})$`)

// IsRelease reports whether version is a release's (not "dev").
func IsRelease(version string) bool { return tagRE.MatchString(version) }

// Newer reports whether release a is later than release b.
func Newer(a, b string) bool {
	x, y := tagRE.FindStringSubmatch(a), tagRE.FindStringSubmatch(b)
	if x == nil || y == nil {
		return false
	}
	for i := 1; i < 4; i++ {
		n, _ := strconv.Atoi(x[i])
		m, _ := strconv.Atoi(y[i])
		if n != m {
			return n > m
		}
	}
	return false
}

// InCheckout: the binary is a build in a source checkout (bin/camp next to
// go.mod), which belongs to the checkout.
func InCheckout(exe string) bool {
	_, err := os.Stat(filepath.Join(filepath.Dir(filepath.Dir(exe)), "go.mod"))
	return err == nil
}

// Writable: the binary can be replaced by you.
func (u *Updater) Writable() error {
	f, err := os.CreateTemp(filepath.Dir(u.Exe), tmpPrefix)
	if err != nil {
		return fmt.Errorf("can't replace %s: %w", u.Exe, err)
	}
	f.Close()
	return os.Remove(f.Name())
}

// client follows redirects only as far as the base's own scheme allows:
// an https download never continues over http.
func (u *Updater) client(follow bool) *http.Client {
	secure := strings.HasPrefix(u.Base, "https://")
	return &http.Client{CheckRedirect: func(r *http.Request, via []*http.Request) error {
		switch {
		case !follow:
			return http.ErrUseLastResponse
		case secure && r.URL.Scheme != "https":
			return errors.New("refusing a redirect away from https")
		case len(via) > 5:
			return errors.New("too many redirects")
		}
		return nil
	}}
}

// Latest is the newest release's version. It reads where /latest
// redirects, which needs no login and has no API rate limit.
func (u *Updater) Latest(ctx context.Context) (string, error) {
	r, err := http.NewRequestWithContext(ctx, http.MethodHead, u.Base+"/latest", nil)
	if err != nil {
		return "", err
	}
	res, err := u.client(false).Do(r)
	if err != nil {
		return "", err
	}
	res.Body.Close()
	loc, err := url.Parse(res.Header.Get("Location"))
	if err != nil {
		return "", err
	}
	_, tag, _ := strings.Cut(loc.Path, "/releases/tag/")
	if !IsRelease(tag) {
		return "", fmt.Errorf("no release found (GitHub answered %s)", res.Status)
	}
	return tag, nil
}

// Asset is the release file for this computer.
func Asset(tag string) string { return "camp_" + tag + "_" + runtime.GOOS + "_" + runtime.GOARCH }

func (u *Updater) get(ctx context.Context, tag, file string, max int64, w io.Writer) error {
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, u.Base+"/download/"+tag+"/"+file, nil)
	if err != nil {
		return err
	}
	res, err := u.client(true).Do(r)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("release %s has no %s (%s)", tag, file, res.Status)
	}
	n, err := io.Copy(w, io.LimitReader(res.Body, max+1))
	if err == nil && n > max {
		err = fmt.Errorf("%s is too large", file)
	}
	return err
}

// sumFor finds name's hash in a sha256sum listing.
func sumFor(sums []byte, name string) (string, error) {
	sc := bufio.NewScanner(bytes.NewReader(sums))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) == 2 && strings.TrimPrefix(f[1], "*") == name && len(f[0]) == 64 {
			return strings.ToLower(f[0]), nil
		}
	}
	return "", fmt.Errorf("checksums.txt doesn't list %s", name)
}

const tmpPrefix = ".camp-update-"

// Install downloads release tag, checks its hash and that it runs, then
// swaps it in with a rename, so there is always a whole binary in place.
func (u *Updater) Install(ctx context.Context, tag string) error {
	if !IsRelease(tag) {
		return fmt.Errorf("%q isn't a release", tag)
	}
	before, err := os.Stat(u.Exe)
	if err != nil {
		return err
	}
	dir := filepath.Dir(u.Exe)
	u.removeStale(dir)
	var sums bytes.Buffer
	if err := u.get(ctx, tag, "checksums.txt", maxSums, &sums); err != nil {
		return err
	}
	want, err := sumFor(sums.Bytes(), Asset(tag))
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, tmpPrefix)
	if err != nil {
		return fmt.Errorf("can't replace %s: %w", u.Exe, err)
	}
	defer os.Remove(f.Name())
	h := sha256.New()
	err = u.get(ctx, tag, Asset(tag), maxBinary, io.MultiWriter(f, h))
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != want {
		return fmt.Errorf("%s doesn't match its checksum; not installed", Asset(tag))
	}
	if err := os.Chmod(f.Name(), 0o755); err != nil {
		return err
	}
	vctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	out, err := exec.CommandContext(vctx, f.Name(), "--version").Output()
	if err != nil || !strings.HasSuffix(strings.TrimSpace(string(out)), " "+tag) {
		return fmt.Errorf("the downloaded camp doesn't run as %s; not installed (%v)", tag, err)
	}
	// Uninstalled or replaced meanwhile: leave it alone.
	if now, err := os.Stat(u.Exe); err != nil || !os.SameFile(before, now) {
		return fmt.Errorf("%s changed during the update; not installed", u.Exe)
	}
	return os.Rename(f.Name(), u.Exe)
}

// removeStale deletes downloads an interrupted update left behind.
func (u *Updater) removeStale(dir string) {
	old, _ := filepath.Glob(filepath.Join(dir, tmpPrefix+"*"))
	for _, p := range old {
		if fi, err := os.Lstat(p); err == nil && time.Since(fi.ModTime()) > time.Hour {
			os.Remove(p)
		}
	}
}

// State is what automatic updates remember.
type State struct {
	Checked   time.Time `json:"checked"`             // last look for a release
	Installed string    `json:"installed,omitempty"` // installed in the background, not yet announced
}

func statePath() (string, error) {
	d, err := project.StateRoot()
	return filepath.Join(d, "update.json"), err
}

// LoadState returns the state, empty if there is none.
func LoadState() State {
	var s State
	if p, err := statePath(); err == nil {
		if b, err := os.ReadFile(p); err == nil && json.Unmarshal(b, &s) != nil {
			s = State{}
		}
	}
	return s
}

// Save writes the state. It doesn't create camp's state folder: after
// camp uninstall nothing should come back.
func (s State) Save() error {
	p, err := statePath()
	if err != nil {
		return err
	}
	b, _ := json.Marshal(s)
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

// offFile, in camp's config folder, turns automatic updates off.
const offFile = "no-auto-update"

// Auto reports whether automatic updates are on.
func Auto() bool {
	if os.Getenv("STRIKECAMP_NO_UPDATE") != "" {
		return false
	}
	d, err := project.ConfigDir()
	if err != nil {
		return false
	}
	_, err = os.Stat(filepath.Join(d, offFile))
	return errors.Is(err, os.ErrNotExist)
}

// SetAuto turns automatic updates on or off.
func SetAuto(on bool) error {
	d, err := project.ConfigDir()
	if err != nil {
		return err
	}
	p := filepath.Join(d, offFile)
	if on {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	if err := os.MkdirAll(d, 0o700); err != nil {
		return err
	}
	return os.WriteFile(p, []byte("camp doesn't update itself while this file exists (camp update --auto on)\n"), 0o600)
}
