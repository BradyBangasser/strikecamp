package templates

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"text/template"
	"time"
)

// Templates are also fetched from the strikecamp repo, so a new one needs
// no release: a folder under templates/ there.
//
//	templates/index.json            ["rust", "mytemplate", ...]
//	templates/<key>/template.json   {"label", "presets", "ports", "packages", "init", "files"}
//	templates/<key>/files/<path>    each file named in "files" (text/template source)
//	templates/<key>/Containerfile   optional: what `camp run` builds after the toolchain
//
// They are data only: no setup shell (a template that needs one is built
// in), a fixed key, file and package syntax, and size limits. What they
// write is the first commit, which you review like any commit; their "init"
// command runs only if you say yes, in the dev container.

// Source is the folder the templates are fetched from. A test build points
// it at a local server with -ldflags -X, never the environment.
var Source = "https://raw.githubusercontent.com/BradyBangasser/strikecamp/main/templates"

const (
	maxFile   = 64 << 10
	maxFiles  = 40
	maxIndex  = 100
	fetchWait = 4 * time.Second
)

var (
	keyRE = regexp.MustCompile(`^[a-z][a-z0-9-]{0,23}$`)
	pkgRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9+._-]{0,63}$`)
	pmRE  = regexp.MustCompile(`^(dnf|apt|pacman)$`)
)

// meta is template.json.
type meta struct {
	Label    string              `json:"label"`
	Presets  []string            `json:"presets"`
	Ports    []int               `json:"ports"`
	Packages map[string][]string `json:"packages"`
	Init     string              `json:"init"`
	Files    []string            `json:"files"`
}

// cached is what's kept on disk: a fetched template, files included.
type cached struct {
	meta
	Run      string            `json:"run,omitempty"`
	Contents map[string]string `json:"contents"`
}

// Build checks a fetched template and makes it.
func (c *cached) build(key string) (Template, error) {
	if !keyRE.MatchString(key) {
		return Template{}, fmt.Errorf("bad template key %q", key)
	}
	if c.Label == "" || len(c.Label) > 80 || !printable(c.Label) {
		return Template{}, fmt.Errorf("%s: bad label", key)
	}
	if len(c.Files) > maxFiles || len(c.Presets) > 10 || len(c.Ports) > 10 {
		return Template{}, fmt.Errorf("%s: too many files, presets or ports", key)
	}
	for _, port := range c.Ports {
		if port < 1024 || port > 65535 {
			return Template{}, fmt.Errorf("%s: port %d (1024-65535 only)", key, port)
		}
	}
	for _, pr := range c.Presets {
		if !keyRE.MatchString(pr) {
			return Template{}, fmt.Errorf("%s: bad preset %q", key, pr)
		}
	}
	for pm, l := range c.Packages {
		if !pmRE.MatchString(pm) || len(l) > 50 {
			return Template{}, fmt.Errorf("%s: bad package manager %q", key, pm)
		}
		for _, p := range l {
			if !pkgRE.MatchString(p) {
				return Template{}, fmt.Errorf("%s: bad package name %q", key, p)
			}
		}
	}
	if c.Init != "" && (len(c.Init) > 200 || !printable(c.Init)) {
		return Template{}, fmt.Errorf("%s: init must be one short line of text", key)
	}
	files := map[string]string{}
	for _, f := range c.Files {
		if err := checkPath(f); err != nil {
			return Template{}, fmt.Errorf("%s: %w", key, err)
		}
		body, ok := c.Contents[f]
		if !ok {
			return Template{}, fmt.Errorf("%s: %s has no content", key, f)
		}
		if _, err := template.New(f).Parse(body); err != nil {
			return Template{}, fmt.Errorf("%s: %s: %w", key, f, err)
		}
		files[f] = body
	}
	if len(c.Packages) > 0 {
		// The toolchain's Containerfile is camp's own: a repo's Containerfile
		// for camp run starts at its tail, so it can't choose another base.
		for _, l := range strings.Split(c.Run, "\n") {
			w := strings.ToUpper(strings.TrimSpace(l))
			if strings.HasPrefix(w, "FROM ") || strings.HasPrefix(w, "ADD ") || strings.Contains(w, "--FROM") {
				return Template{}, fmt.Errorf("%s: the Containerfile can't use FROM, ADD or --from", key)
			}
		}
	}
	return Template{Key: key, Label: c.Label, Presets: c.Presets, Packages: c.Packages, Ports: c.Ports,
		Files: files, Run: c.Run, Init: c.Init}, nil
}

func printable(s string) bool {
	for _, r := range s {
		if r < ' ' || r == 0x7f || (r >= 0x80 && r < 0xa0) || r == 0x2028 || r == 0x2029 {
			return false
		}
	}
	return true
}

// checkPath allows plain relative files, never under .git or .devcontainer
// (camp writes the dev container itself) or camp run's Containerfile.
func checkPath(p string) error {
	if p == "" || len(p) > 200 || !printable(p) || strings.Contains(p, `\`) || path.IsAbs(p) ||
		path.Clean(p) != p || p == "." || strings.HasPrefix(p, "../") {
		return fmt.Errorf("bad file path %q", p)
	}
	top := strings.ToLower(strings.Split(p, "/")[0])
	if top == ".git" || top == ".devcontainer" || strings.ToLower(p) == "containerfile" {
		return fmt.Errorf("a template can't write %s", p)
	}
	return nil
}

// Load fetches the templates from Source and keeps them for offline use;
// without a network it uses the ones it kept. It never fails: a problem is
// returned beside whatever templates there are, to show or ignore.
func Load(ctx context.Context) ([]Template, error) {
	ctx, cancel := context.WithTimeout(ctx, fetchWait)
	defer cancel()
	got, err := fetchAll(ctx, http.DefaultClient, Source)
	dir, derr := cacheDir()
	if err != nil {
		if derr == nil {
			if ts, ok := readCache(dir); ok {
				return ts, err
			}
		}
		return nil, err
	}
	if derr == nil {
		writeCache(dir, got)
	}
	return buildAll(got), nil
}

// Cached is the templates Load kept, with no network.
func Cached() []Template {
	dir, err := cacheDir()
	if err != nil {
		return nil
	}
	ts, _ := readCache(dir)
	return ts
}

func cacheDir() (string, error) {
	d, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(d, "strikecamp", "templates"), nil
}

func buildAll(got map[string]*cached) []Template {
	keys := make([]string, 0, len(got))
	for k := range got {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	var out []Template
	for _, k := range keys {
		if t, err := got[k].build(k); err == nil {
			out = append(out, t)
		}
	}
	return out
}

func writeCache(dir string, got map[string]*cached) {
	if os.MkdirAll(dir, 0o700) != nil {
		return
	}
	b, err := json.Marshal(got)
	if err != nil {
		return
	}
	tmp := filepath.Join(dir, "all.json.tmp")
	if os.WriteFile(tmp, b, 0o600) == nil {
		os.Rename(tmp, filepath.Join(dir, "all.json"))
	}
}

// readCache re-checks what it reads: the cache is a file like any other.
func readCache(dir string) ([]Template, bool) {
	b, err := os.ReadFile(filepath.Join(dir, "all.json"))
	if err != nil || len(b) > 8<<20 {
		return nil, false
	}
	var got map[string]*cached
	if json.Unmarshal(b, &got) != nil {
		return nil, false
	}
	for k, c := range got {
		if c == nil {
			delete(got, k)
		}
	}
	return buildAll(got), true
}

func fetchAll(ctx context.Context, c *http.Client, base string) (map[string]*cached, error) {
	u, err := url.Parse(base)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return nil, errors.New("bad template source")
	}
	var keys []string
	if err := getJSON(ctx, c, base+"/index.json", &keys); err != nil {
		return nil, err
	}
	if len(keys) > maxIndex {
		return nil, errors.New("template index too long")
	}
	out := map[string]*cached{}
	var errs []error
	for _, k := range keys {
		if !keyRE.MatchString(k) {
			errs = append(errs, fmt.Errorf("bad template key %q", k))
			continue
		}
		t, err := fetchOne(ctx, c, base, k)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", k, err))
			continue
		}
		out[k] = t
	}
	if len(out) == 0 && len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	return out, nil
}

func fetchOne(ctx context.Context, c *http.Client, base, key string) (*cached, error) {
	t := &cached{Contents: map[string]string{}}
	if err := getJSON(ctx, c, base+"/"+key+"/template.json", &t.meta); err != nil {
		return nil, err
	}
	if len(t.Files) > maxFiles {
		return nil, errors.New("too many files")
	}
	for _, f := range t.Files {
		if err := checkPath(f); err != nil {
			return nil, err
		}
		b, err := get(ctx, c, base+"/"+key+"/files/"+(&url.URL{Path: f}).EscapedPath())
		if err != nil {
			return nil, err
		}
		t.Contents[f] = string(b)
	}
	if b, err := get(ctx, c, base+"/"+key+"/Containerfile"); err == nil {
		t.Run = string(b)
	} else if !errors.Is(err, errNotFound) {
		return nil, err
	}
	return t, nil
}

var errNotFound = errors.New("not found")

func getJSON(ctx context.Context, c *http.Client, u string, v any) error {
	b, err := get(ctx, c, u)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

func get(ctx context.Context, c *http.Client, u string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, errNotFound
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: %s", u, resp.Status)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxFile+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxFile {
		return nil, fmt.Errorf("%s is too big", u)
	}
	return b, nil
}
