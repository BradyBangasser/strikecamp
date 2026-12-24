// Package project is the host-side, approved configuration of a project and
// its state folder. The push destination is fixed here at creation and never
// read from the repo or a container.
package project

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strikecamp/internal/host/templates"
	"strings"
	"time"

	"strikecamp/internal/config"
	"strikecamp/internal/host/hostgit"
	"strikecamp/internal/validate"
)

// DefaultImage is an official Debian image with git, pinned by digest: camp's
// own tool image (proxy, build anchor), and what tests use. It is
// also the image the staging server always runs, whatever the project image.
// Pinned per architecture: containers run on the host's (on macOS, the
// podman machine is arm64 Linux).
var DefaultImage = defaultImages[runtime.GOARCH]

var defaultImages = map[string]string{
	"amd64": "docker.io/library/buildpack-deps@sha256:7f1df9258f51f0379175ec1c069f66b5b93b4b86c8a2e796a084cfc689262160",
	"arm64": "docker.io/library/buildpack-deps@sha256:7061692da8a54199dd3470d625b140c4d43fe231c69bdfd605a1e6bf2e89cde0",
}

// Project is a project's host config (project.json).
type Project struct {
	Name      string    `json:"name"`
	Remote    string    `json:"remote"`
	Branch    string    `json:"branch"`
	Image     string    `json:"image"`
	Allowlist []string  `json:"allowlist"` // host names the proxy lets through
	Ports     []int     `json:"ports"`     // published on 127.0.0.1 only
	CreatedAt time.Time `json:"created_at"`
	// Template is the starter camp writes into an empty remote's first
	// commit; InitCommit is that commit (host-made, so its dev container
	// config needs no approval prompt).
	Template   string `json:"template,omitempty"`
	InitCommit string `json:"init_commit,omitempty"`
	// InitCmd is the template's setup command (like "zig init"), offered
	// once in the dev container after the first open. It comes from the
	// host's copy of the template, never from the container.
	InitCmd string `json:"init_cmd,omitempty"`
	// Adopt: this was a sandbox, and InitCommit holds its files (copied out
	// by camp). Unlike a template's, that commit is the container's
	// content, so nothing in it is trusted as camp's own, ever.
	Adopt bool `json:"adopt,omitempty"`
	// AdoptPending: /work/repo is still the sandbox's folder; the next open
	// makes it a clone of InitCommit, keeping the files.
	AdoptPending bool `json:"adopt_pending,omitempty"`
	// DeclinedPresets are languages (allowlist presets and their tools)
	// the user said no to at open.
	DeclinedPresets []string `json:"declined_presets,omitempty"`
	// Kits are the languages set up in the project: tools in its image,
	// extensions in VS Code (project/kits.go).
	Kits []string `json:"kits,omitempty"`
	// Extensions are VS Code extensions you chose to keep after installing
	// them in the window (IDs only; flow/extensions.go).
	Extensions []string `json:"extensions,omitempty"`
	// Env is whose dev container the project uses: EnvMine (your OS and
	// packages; new projects) or "" (the repo's devcontainer.json, as in
	// projects from before camp run).
	Env string `json:"env,omitempty"`
	// RunAllow is what the app camp run starts may reach.
	RunAllow []string `json:"run_allow,omitempty"`
	// Sandbox is a container to play in, with no repo: no remote, staging
	// server or token, so nothing in it can be pushed (sandbox.go).
	Sandbox bool `json:"sandbox,omitempty"`
	// Packages are other tools (tools.go) and distro packages.
	Packages []string `json:"packages,omitempty"`
	// Pending are a sandbox's tools not yet installed in its container.
	Pending []string `json:"pending,omitempty"`
	// AI are the agents that use their saved login (camp login) here.
	AI []string `json:"ai,omitempty"`
	// Code: VS Code was asked for (camp sandbox --code, camp code), so it
	// starts with the shell even without your settings on the dotfiles list.
	Code bool `json:"code,omitempty"`

	dir        string
	sidecar    string
	adoptFiles map[string]string // Promote's files, for the first commit
}

// EnvMine: the dev container is yours, whatever the repo's config says.
const EnvMine = "mine"

// StateRoot is camp's data folder: projects, bare repos, tokens.
func StateRoot() (string, error) { return stateRoot() }

func stateRoot() (string, error) {
	if d := os.Getenv("STRIKECAMP_HOME"); d != "" {
		return d, nil
	}
	if d := os.Getenv("XDG_DATA_HOME"); d != "" {
		return filepath.Join(d, "strikecamp"), nil
	}
	h, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(h, ".local", "share", "strikecamp"), nil
}

func projectDir(name string) (string, error) {
	if err := validate.ProjectName(name); err != nil {
		return "", err
	}
	root, err := stateRoot()
	if err != nil {
		return "", err
	}
	return filepath.Join(root, "projects", name), nil
}

// Paths and names derived from the project name.
func (p *Project) Dir() string           { return p.dir }
func (p *Project) BareDir() string       { return filepath.Join(p.dir, "bare.git") }
func (p *Project) Git() hostgit.Repo     { return hostgit.Repo{Dir: p.BareDir()} }
func (p *Project) ShellName() string     { return "camp-" + p.Name }
func (p *Project) StagingName() string   { return "camp-" + p.Name + "-staging" }
func (p *Project) NetworkName() string   { return p.prefix() + "-net" }
func (p *Project) WorkVolume() string    { return "camp-" + p.Name + "-work" }
func (p *Project) StagingVolume() string { return "camp-" + p.Name + "-staging" }
func (p *Project) WIPBranch() string     { return "wip/" + p.Name }
func (p *Project) ProxyName() string     { return p.prefix() + "-proxy" }
func (p *Project) EgressNetwork() string { return p.prefix() + "-egress" }
func (p *Project) BuildAnchor() string   { return p.prefix() + "-build" }

// BrokerName is the container that holds the Claude login (flow/ai.go).
func (p *Project) BrokerName() string { return p.prefix() + "-ai" }

// prefix names a sidecar's own proxy and networks.
func (p *Project) prefix() string {
	if p.sidecar != "" {
		return "camp-" + p.Name + "_" + p.sidecar
	}
	return "camp-" + p.Name
}

// Sidecar is a view of the project for a helper with its own container,
// proxy and networks (e.g. "code": camp-<name>_code, camp-<name>_code-proxy).
// The underscore can't appear in project names, so these never collide
// with another project's resources; they carry this project's label, so
// close, done and clean handle them.
func (p *Project) Sidecar(kind string) *Project {
	c := *p
	c.sidecar = kind
	return &c
}

// SidecarName is the sidecar's own container.
func (p *Project) SidecarName() string { return p.prefix() }
func (p *Project) tokenFile() string   { return filepath.Join(p.dir, "staging-token") }

// BuildTag names an image built for this project; hash identifies its inputs.
func (p *Project) BuildTag(hash string) string { return "localhost/" + p.prefix() + ":" + hash }

// ServiceName is the container for a compose service.
func (p *Project) ServiceName(svc string) string { return p.prefix() + "-svc-" + svc }

// DataVolume is the Podman volume for a compose named volume.
func (p *Project) DataVolume(vol string) string { return p.prefix() + "-vol-" + vol }

// The kinds of sidecar.
const (
	SidecarCode  = "code"  // VS Code
	SidecarRun   = "run"   // the app camp run starts
	SidecarBuild = "build" // where its image is built
)

// approvedFile holds the approved dev container config, or for the run
// sidecar the approved run config.
func (p *Project) approvedFile() string {
	if p.sidecar == SidecarRun {
		return filepath.Join(p.dir, "approved-run.json")
	}
	return filepath.Join(p.dir, "approved.json")
}

// SyncDir is the host's copy of the working files camp run builds from.
// It holds only regular files camp wrote; nothing in it is ever run.
func (p *Project) SyncDir() string { return filepath.Join(p.dir, "run") }

// CacheDir is where builds keep this project's RUN --mount=type=cache
// folders (as the builder's TMPDIR), apart from every other project's.
func (p *Project) CacheDir() string { return filepath.Join(p.dir, "build-cache") }

// LoadApproved returns the approved dev container plan, or nil if none.
func (p *Project) LoadApproved() (*config.Approved, error) {
	b, err := os.ReadFile(p.approvedFile())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var a config.Approved
	if err := json.Unmarshal(b, &a); err != nil {
		return nil, fmt.Errorf("approved.json: %w", err)
	}
	for ref, pin := range a.Pins {
		if validate.Image(pin) != nil {
			return nil, fmt.Errorf("approved.json: bad pin for %s", ref)
		}
	}
	return &a, nil
}

// SaveApproved records the approved plan.
func (p *Project) SaveApproved(a *config.Approved) error {
	b, err := json.MarshalIndent(a, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(p.approvedFile(), append(b, '\n'), 0o600)
}

// IsClosed reports whether the project has been saved down to host config.
func (p *Project) IsClosed() bool {
	if p.Sandbox {
		return false // it has no repo to come back from
	}
	_, err := os.Stat(p.BareDir())
	return err != nil
}

// Load reads a project's host config.
func Load(name string) (*Project, error) {
	dir, err := projectDir(name)
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(filepath.Join(dir, "project.json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("no project %q (run `camp new` first)", name)
	}
	if err != nil {
		return nil, err
	}
	var p Project
	if err := json.Unmarshal(b, &p); err != nil {
		return nil, fmt.Errorf("project.json: %w", err)
	}
	if p.Name != name || validate.Image(p.Image) != nil || validate.Branch(p.Branch) != nil || (p.Remote == "") != p.Sandbox {
		return nil, fmt.Errorf("project.json for %q is invalid", name)
	}
	if err := validateNetwork(append(slices.Clone(p.Allowlist), p.RunAllow...), p.Ports); err != nil {
		return nil, fmt.Errorf("project.json for %q: %w", name, err)
	}
	if p.Env != "" && p.Env != EnvMine {
		return nil, fmt.Errorf("project.json for %q: unknown env", name)
	}
	p.dir = dir
	return &p, nil
}

func validateNetwork(allow []string, ports []int) error {
	for _, a := range allow {
		if err := validate.AllowPattern(a); err != nil {
			return err
		}
	}
	for _, port := range ports {
		if err := validate.Port(port); err != nil {
			return err
		}
	}
	return nil
}

// Exists reports whether a project with this name is recorded on the host.
func Exists(name string) bool {
	dir, err := projectDir(name)
	if err != nil {
		return false
	}
	_, err = os.Stat(filepath.Join(dir, "project.json"))
	return err == nil
}

// Save writes project.json.
func (p *Project) Save() error {
	b, _ := json.MarshalIndent(p, "", "  ")
	return os.WriteFile(filepath.Join(p.dir, "project.json"), append(b, '\n'), 0o600)
}

// SetAllowlist validates and saves a new allowlist.
func (p *Project) SetAllowlist(allow []string) error {
	if err := validateNetwork(allow, nil); err != nil {
		return err
	}
	p.Allowlist = allow
	return p.Save()
}

// SetRunAllow validates and saves what camp run's app may reach.
func (p *Project) SetRunAllow(allow []string) error {
	if err := validateNetwork(allow, nil); err != nil {
		return err
	}
	p.RunAllow = allow
	return p.Save()
}

// SetImage changes the project's image (the default dev image when the repo
// names none, and the image done's checks run in). It must be pinned.
func (p *Project) SetImage(img string) error {
	if err := validate.Image(img); err != nil {
		return err
	}
	p.Image = img
	return p.Save()
}

// NewOptions are the inputs to New.
type NewOptions struct {
	Name   string
	Remote string
	Branch string
	Image  string   // pinned; overrides OS
	OS     string   // a key from OSes; default DefaultOS
	Allow  []string // proxy allowlist (domains or preset keys)
	Ports  []int    // ports to publish on 127.0.0.1
	// Template is a key from templates.List, for an empty remote's first
	// commit; its presets and ports are added to Allow and Ports.
	Template string
	// RepoEnv uses the repo's devcontainer.json for the dev container
	// instead of your own environment.
	RepoEnv bool
}

// UserHome is the home folder camp reads your configs from (git identity,
// dotfiles): your home, or $STRIKECAMP_DOTFILES_HOME (tests use a fake).
func UserHome() (string, error) {
	if d := os.Getenv("STRIKECAMP_DOTFILES_HOME"); d != "" {
		return d, nil
	}
	return os.UserHomeDir()
}

// New records a project on the host: config, staging token, bare repo, and
// (if the remote has no commits yet) an initial commit with
// .devcontainer/devcontainer.json, kept in the bare repo until the first push.
func New(ctx context.Context, o NewOptions) (*Project, error) {
	if o.Branch == "" {
		o.Branch = "main"
	}
	if o.Image == "" {
		key := o.OS
		if key == "" {
			key = DefaultOSKey()
		}
		os, err := FindOS(key)
		if err != nil {
			return nil, err
		}
		o.Image = os.Image
	}
	if o.Template == "" {
		o.Template = templates.Blank
	}
	t, err := templates.Find(o.Template)
	if err != nil {
		return nil, err
	}
	var kits []string
	if t.Key != templates.Blank {
		osInfo, ok := OSForImage(o.Image)
		if !ok {
			return nil, fmt.Errorf("the %s template needs one of camp's OS images (--os), not a custom --image", t.Key)
		}
		o.Allow = append(append(slices.Clone(t.Presets), osInfo.Distro), o.Allow...)
		for _, k := range t.Presets {
			if _, ok := FindKit(k); ok {
				kits = append(kits, k)
			}
		}
		for _, port := range t.Ports {
			if !o.RepoEnv {
				break // the app's own container publishes them (EXPOSE)
			}
			if !slices.Contains(o.Ports, port) {
				o.Ports = append(o.Ports, port)
			}
		}
	}
	if o.Allow, err = ExpandAllow(o.Allow); err != nil {
		return nil, err
	}
	if err := validate.Image(o.Image); err != nil {
		return nil, err
	}
	if err := validate.Branch(o.Branch); err != nil {
		return nil, err
	}
	if err := validateNetwork(o.Allow, o.Ports); err != nil {
		return nil, err
	}
	if err := validate.RemoteURL(o.Remote); err != nil {
		return nil, err
	}
	dir, err := projectDir(o.Name)
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(dir); err == nil {
		return nil, fmt.Errorf("project %q already exists at %s", o.Name, dir)
	}
	if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
		return nil, err
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		return nil, err
	}
	p := &Project{Name: o.Name, Remote: o.Remote, Branch: o.Branch, Image: o.Image,
		Allowlist: o.Allow, Ports: o.Ports, CreatedAt: time.Now().UTC(), Template: t.Key, Kits: kits, dir: dir}
	if !o.RepoEnv {
		p.Env = EnvMine
	}
	ok := false
	defer func() {
		if !ok {
			os.RemoveAll(dir)
		}
	}()
	if err := p.EnsureBare(ctx); err != nil {
		return nil, err
	}
	tok := make([]byte, 32)
	if _, err := rand.Read(tok); err != nil {
		return nil, err
	}
	if err := os.WriteFile(p.tokenFile(), []byte(hex.EncodeToString(tok)), 0o600); err != nil {
		return nil, err
	}
	if err := p.Save(); err != nil {
		return nil, err
	}
	ok = true
	return p, nil
}

// EnsureBare creates the host bare repo if it is missing (new project, or a
// project closed to zero disk) and fills it from the real remote. If the
// remote has no default branch yet, it gets an initial commit to push.
func (p *Project) EnsureBare(ctx context.Context) error {
	if !p.IsClosed() {
		return nil
	}
	tmp := p.BareDir() + ".tmp"
	os.RemoveAll(tmp)
	g, err := hostgit.Init(ctx, tmp, p.Branch)
	if err != nil {
		return err
	}
	err = g.FetchRemote(ctx, p.Remote)
	if err != nil {
		err = fmt.Errorf("fetch %s: %w", p.Remote, err)
	} else {
		var has string
		has, err = g.RevParse(ctx, hostgit.RemoteRefs+"heads/"+p.Branch)
		if err == nil && has == "" {
			err = p.initialCommit(ctx, g)
		}
	}
	if err != nil {
		os.RemoveAll(tmp)
		return err
	}
	if err := os.Rename(tmp, p.BareDir()); err != nil {
		return err
	}
	if p.InitCommit != "" && p.dir != "" && fileExists(filepath.Join(p.dir, "project.json")) {
		return p.Save()
	}
	return nil
}

func fileExists(path string) bool { _, err := os.Stat(path); return err == nil }

// RemoveBare deletes the host bare repo, keeping the host config.
func (p *Project) RemoveBare() error {
	if err := os.RemoveAll(p.SyncDir()); err != nil {
		return err
	}
	return os.RemoveAll(p.BareDir())
}

// RemoveAll deletes the project's whole host state folder.
func (p *Project) RemoveAll() error { return os.RemoveAll(p.dir) }

// InitialFiles are the first commit's files: the template's, rendered.
func (p *Project) InitialFiles() (map[string]string, error) {
	if p.adoptFiles != nil {
		return p.adoptFiles, nil
	}
	key := p.Template
	if key == "" {
		key = templates.Blank
	}
	t, err := templates.Find(key)
	if err != nil {
		return nil, err
	}
	v := templates.Vars{Name: p.Name, Image: p.Image}
	if o, ok := OSForImage(p.Image); ok {
		v.User = o.User
	}
	return templates.Render(t, v)
}

// initialCommit builds a commit with git plumbing in the host bare repo,
// authored by the user's git identity (camp's own if there is none).
func (p *Project) initialCommit(ctx context.Context, g hostgit.Repo) error {
	files, err := p.InitialFiles()
	if err != nil {
		return err
	}
	tree, err := writeTree(ctx, g, files)
	if err != nil {
		return err
	}
	var id hostgit.Identity
	if home, err := UserHome(); err == nil {
		if s, err := hostgit.UserConfig(ctx, home); err == nil {
			id = hostgit.IdentityFrom(s)
		}
	}
	commit, err := g.LocalInput(ctx, "", id.Env(), "commit-tree", tree, "-m", "Initial commit")
	if err != nil {
		return err
	}
	p.InitCommit = strings.TrimSpace(commit)
	if t, err := templates.Find(p.Template); err == nil && p.Template != templates.Blank {
		p.InitCmd = t.Init
	}
	_, err = g.Local(ctx, "update-ref", hostgit.InitRefs+"heads/"+p.Branch, p.InitCommit)
	return err
}

// writeTree stores files (slash paths) as blobs and trees and returns the
// root tree id.
func writeTree(ctx context.Context, g hostgit.Repo, files map[string]string) (string, error) {
	type node struct {
		blobs map[string]string // name -> content
		dirs  map[string]*node
	}
	newNode := func() *node { return &node{blobs: map[string]string{}, dirs: map[string]*node{}} }
	root := newNode()
	for path, content := range files {
		parts := strings.Split(path, "/")
		n := root
		for _, d := range parts[:len(parts)-1] {
			if n.dirs[d] == nil {
				n.dirs[d] = newNode()
			}
			n = n.dirs[d]
		}
		n.blobs[parts[len(parts)-1]] = content
	}
	var write func(n *node) (string, error)
	write = func(n *node) (string, error) {
		var lines []string
		for name, content := range n.blobs {
			id, err := g.LocalInput(ctx, content, nil, "hash-object", "-w", "--stdin")
			if err != nil {
				return "", err
			}
			mode := "100644"
			if strings.HasSuffix(name, ".sh") {
				mode = "100755"
			}
			lines = append(lines, fmt.Sprintf("%s blob %s\t%s\n", mode, strings.TrimSpace(id), name))
		}
		for name, d := range n.dirs {
			id, err := write(d)
			if err != nil {
				return "", err
			}
			lines = append(lines, fmt.Sprintf("040000 tree %s\t%s\n", id, name))
		}
		out, err := g.LocalInput(ctx, strings.Join(lines, ""), nil, "mktree")
		return strings.TrimSpace(out), err
	}
	return write(root)
}

// Token returns the project's staging token.
func (p *Project) Token() (string, error) {
	b, err := os.ReadFile(p.tokenFile())
	if err != nil {
		return "", err
	}
	t := strings.TrimSpace(string(b))
	if len(t) != 64 {
		return "", errors.New("staging token file is invalid")
	}
	return t, nil
}
