//go:build integration

// Package integration holds the Podman tests (go test -tags integration).
// They need rootless Podman and the pinned default image. Every resource
// carries a strikecamp.test=<run id> label; cleanup deletes only resources
// with it. All remotes are temporary local bare repos; all credentials fake.
package integration

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"strikecamp/internal/flow"
	"strikecamp/internal/host/podman"
	"strikecamp/internal/host/project"
	"strikecamp/internal/host/review"
)

var testRoot string

func TestMain(m *testing.M) {
	var err error
	testRoot, err = os.MkdirTemp("", "strikecamp-test-")
	if err != nil {
		panic(err)
	}
	if err := podman.SetEngine("", testRoot); err != nil {
		panic(err)
	}
	id := randHex(4)
	bin := filepath.Join(testRoot, "camp")
	build := exec.Command("go", "build", "-o", bin, "strikecamp/cmd/camp")
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		panic(fmt.Sprintf("build: %v\n%s", err, out))
	}
	// Host git config with fake credentials. Tests never read real ones.
	gitcfg := filepath.Join(testRoot, "gitconfig")
	os.WriteFile(filepath.Join(testRoot, "fake-git-credentials"), []byte("https://u:FAKESECRET-gitcred@example.com\n"), 0o600)
	os.WriteFile(gitcfg, []byte("[credential]\n\thelper = store --file "+filepath.Join(testRoot, "fake-git-credentials")+
		"\n[user]\n\tname = Test\n\temail = test@example.invalid\n"), 0o600)
	// A fake home for config copying: personal configs, plus fake secrets
	// that must never reach a container.
	fakeHome := filepath.Join(testRoot, "home")
	for rel, data := range map[string]string{
		// The crash a user hit: .bashrc execs a program the image lacks.
		".bashrc":                      "alias campt='echo camp-alias-ok'\nexec camp-missing-tool -s x\nalias campt2='echo camp-after-exec'\n",
		".tmux.conf":                   "set -g mouse on\n",
		".bash_aliases":                "export GITHUB_TOKEN=ghp_FAKEFAKEFAKEFAKEFAKEFAKEFAKEFAKEFAKE\n",
		".config/nvim/init.lua":        "vim.opt.number = true\n",
		".config/starship.toml":        "add_newline = false\n",
		".claude/skills/demo/SKILL.md": "# demo skill\n",
		".claude/.credentials.json":    `{"token":"FAKESECRET-claude"}`,
		".ssh/id_ed25519":              "-----BEGIN OPENSSH PRIVATE KEY-----\nFAKESECRET-ssh\n",
		// Global git config: identity and an alias are copied in (and
		// author camp's commits); the credential helper and token aren't.
		".gitconfig": "[user]\n\tname = Fake Dev\n\temail = fake.dev@example.invalid\n[alias]\n\tst = status\n" +
			"[credential]\n\thelper = store --file /tmp/FAKESECRET-helper\n" +
			"[url \"https://FAKESECRET-token@example.com/\"]\n\tinsteadOf = https://example.com/\n",
	} {
		p := filepath.Join(fakeHome, rel)
		os.MkdirAll(filepath.Dir(p), 0o700)
		os.WriteFile(p, []byte(data), 0o600)
	}
	os.Symlink(filepath.Join(fakeHome, ".ssh", "id_ed25519"), filepath.Join(fakeHome, ".claude", "skills", "demo", "key.md"))
	// A container-only version, which replaces the home one.
	overlay := filepath.Join(testRoot, "config", "home", ".inputrc")
	os.MkdirAll(filepath.Dir(overlay), 0o700)
	os.WriteFile(overlay, []byte("set bell-style none # camp-overlay\n"), 0o600)
	os.WriteFile(filepath.Join(fakeHome, ".inputrc"), []byte("set bell-style audible\n"), 0o600)
	for k, v := range map[string]string{
		"STRIKECAMP_DOTFILES_HOME": fakeHome,
		"STRIKECAMP_CONFIG_HOME":   filepath.Join(testRoot, "config"),
		"STRIKECAMP_TEST_ID":       id,
		"STRIKECAMP_PACKAGES":      "off", // TestPersonalPackages turns it on
		"STRIKECAMP_HOME":          filepath.Join(testRoot, "state"),
		"STRIKECAMP_SERVER_BIN":    bin,
		"GIT_CONFIG_GLOBAL":        gitcfg,
		"GIT_CONFIG_NOSYSTEM":      "1",
	} {
		os.Setenv(k, v)
	}
	code := m.Run()
	cleanupTestResources(id)
	os.RemoveAll(testRoot)
	os.Exit(code)
}

// cleanupTestResources removes whatever this run left, by test label only.
func cleanupTestResources(id string) {
	ctx := context.Background()
	for _, kind := range podman.Kinds {
		found, _ := podman.ListByTestID(ctx, kind, id)
		for name, proj := range found {
			podman.Remove(ctx, kind, name, proj)
		}
	}
}

// deleteProject removes a project's labeled resources and host state.
func deleteProject(ctx context.Context, p *project.Project) error {
	for _, kind := range podman.Kinds {
		names, err := podman.ListOwned(ctx, kind, p.Name)
		if err != nil {
			return err
		}
		for _, n := range names {
			if err := podman.Remove(ctx, kind, n, p.Name); err != nil {
				return err
			}
		}
	}
	return p.RemoveAll()
}

func randHex(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// mineEnv makes newConfigFixture's projects use your own environment.
var mineEnv bool

type fixture struct {
	t      *testing.T
	ctx    context.Context
	name   string
	remote string
	p      *project.Project
}

func newFixture(t *testing.T) *fixture { return newFixtureWith(t, project.NewOptions{}) }

// newFixtureWith creates and opens a project; o.Name and o.Remote are set here.
func newFixtureWith(t *testing.T, o project.NewOptions) *fixture {
	return newConfigFixture(t, o, nil, nil)
}

// newConfigFixture is newFixtureWith, with files committed to the remote
// first (e.g. a dev container config) and ui answering open's prompts.
func newConfigFixture(t *testing.T, o project.NewOptions, files map[string]string, ui flow.UI) *fixture {
	f := &fixture{t: t, ctx: context.Background(), name: "t" + randHex(3)}
	f.remote = filepath.Join(t.TempDir(), "remote.git")
	f.hostGit("init", "--quiet", "--bare", "--initial-branch=main", f.remote)
	if files != nil {
		f.commitRemote(files)
	}
	o.Name, o.Remote = f.name, f.remote
	o.RepoEnv = !mineEnv // most tests are about the repo's config; run_test.go covers your own
	if o.Image == "" && o.OS == "" {
		o.Image = project.DefaultImage // small and fast; TestOSChoices covers the others
	}
	p, err := project.New(f.ctx, o)
	if err != nil {
		t.Fatal(err)
	}
	f.p = p
	t.Cleanup(func() {
		if _, err := os.Stat(p.Dir()); err == nil {
			if err := deleteProject(context.Background(), p); err != nil {
				t.Errorf("cleanup: %v", err)
			}
		}
	})
	if err := flow.Open(f.ctx, f.name, flow.OpenOptions{UI: ui}); err != nil {
		t.Fatal(err)
	}
	return f
}

// commitRemote commits files to the remote's main branch from a scratch
// clone (the test's own repos, never a project volume). "" deletes a file.
func (f *fixture) commitRemote(files map[string]string) {
	f.t.Helper()
	dir := filepath.Join(f.t.TempDir(), "w")
	f.hostGit("clone", "--quiet", f.remote, dir)
	for name, body := range files {
		p := filepath.Join(dir, name)
		if body == "" {
			os.Remove(p)
			continue
		}
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			f.t.Fatal(err)
		}
	}
	f.hostGit("-C", dir, "add", "-A")
	f.hostGit("-C", dir, "commit", "--quiet", "--allow-empty", "-m", "config")
	f.hostGit("-C", dir, "push", "--quiet", "origin", "HEAD:main")
}

// hostGit runs git on the test's own temporary repos (never a project volume).

func (f *fixture) hostGit(args ...string) string {
	f.t.Helper()
	out, err := exec.Command("git", args...).CombinedOutput()
	if err != nil {
		f.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// sh runs a script inside the project container, as the developer would.

func (f *fixture) sh(script string) string {
	f.t.Helper()
	out, err := f.shErr(script)
	if err != nil {
		f.t.Fatalf("in container: %v\n%s", err, out)
	}
	return out
}

func (f *fixture) shErr(script string) (string, error) {
	f.t.Helper()
	if _, err := podman.Run(f.ctx, "start", f.p.ShellName()); err != nil {
		f.t.Fatal(err)
	}
	cmd, err := podman.Command(f.ctx, "exec", "-w", "/work/repo",
		"-e", "GIT_AUTHOR_NAME=dev", "-e", "GIT_AUTHOR_EMAIL=dev@example.invalid",
		"-e", "GIT_COMMITTER_NAME=dev", "-e", "GIT_COMMITTER_EMAIL=dev@example.invalid",
		f.p.ShellName(), "sh", "-ec", script)
	if err != nil {
		f.t.Fatal(err)
	}
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (f *fixture) remoteHead(branch string) string {
	out, _ := exec.Command("git", "--git-dir="+f.remote, "rev-parse", "--verify", "-q", "refs/heads/"+branch).Output()
	return strings.TrimSpace(string(out))
}

type approveFunc func(review, hash string) (bool, error)

func (a approveFunc) Approve(r *review.Report, hash string) (bool, error) {
	return a(r.String(), hash)
}

func (s *scriptUI) Approve(r *review.Report, hash string) (bool, error) {
	s.reviews = append(s.reviews, r.String())
	if s.approve == nil {
		return true, nil
	}
	return s.approve(r.String(), hash), nil
}

var approveAll = approveFunc(func(string, string) (bool, error) { return true, nil })

// pushAll commits nothing; it pushes main from the container to staging and
// from staging to the remote, giving a clean baseline.

func (f *fixture) pushAll() string {
	f.t.Helper()
	f.sh("git push -q origin HEAD:main")
	res, err := flow.Push(f.ctx, f.name, "main", approveAll)
	if err != nil {
		f.t.Fatal(err)
	}
	return res.Hash
}

func (f *fixture) expectRefused(o flow.DoneOptions, want string) {
	f.t.Helper()
	err := flow.Done(f.ctx, f.name, o)
	var dr *flow.Refused
	if !errors.As(err, &dr) {
		f.t.Fatalf("done should refuse (%q), got %v", want, err)
	}
	if !strings.Contains(err.Error(), want) {
		f.t.Fatalf("done refused, but without %q:\n%v", want, err)
	}
	for _, v := range []string{f.p.WorkVolume(), f.p.StagingVolume()} {
		if ok, _ := podman.Exists(f.ctx, podman.Volume, v); !ok {
			f.t.Fatalf("volume %s was deleted despite refusal", v)
		}
	}
	if _, err := os.Stat(f.p.BareDir()); err != nil {
		f.t.Fatal("host bare repo deleted despite refusal")
	}
}

// --- Rule 2: no host credentials, env, home, agent or Podman socket. ---

func (f *fixture) plantDataVolume() string {
	f.t.Helper()
	vol := "camp-" + f.name + "-db"
	if err := podman.EnsureVolume(f.ctx, vol, f.name, podman.RoleData); err != nil {
		f.t.Fatal(err)
	}
	args := append([]string{"run", "--rm"}, podman.LabelArgs(f.name, podman.RoleCheck)...)
	args = append(args, "--network", "none", "-v", vol+":/data", "--entrypoint", "sh", project.DefaultImage, "-c", "echo row > /data/table")
	if _, err := podman.Run(f.ctx, args...); err != nil {
		f.t.Fatal(err)
	}
	return vol
}

// scriptUI answers prompts from the test.
type scriptUI struct {
	confirm  func(q string) bool
	approve  func(review, hash string) bool
	reviews  []string
	asked    []string
	messages []string
}

func (s *scriptUI) Confirm(q string, def bool) (bool, error) {
	s.asked = append(s.asked, q)
	if s.confirm == nil {
		return def, nil
	}
	return s.confirm(q), nil
}

func (s *scriptUI) Say(m string) { s.messages = append(s.messages, m) }

func yes(string) bool { return true }

func no(string) bool { return false }

func (f *fixture) close(ui *scriptUI) *flow.CloseResult {
	f.t.Helper()
	res, err := flow.Close(f.ctx, f.name, ui)
	if err != nil {
		f.t.Fatal(err)
	}
	return res
}

// expectZeroDisk checks that nothing but the small host config remains.

func (f *fixture) expectZeroDisk() {
	f.t.Helper()
	for _, kind := range podman.Kinds {
		if kind == podman.Image {
			continue // built dev images stay until camp done (TestTemplateRust)
		}
		if left, _ := podman.ListOwned(f.ctx, kind, f.name); len(left) != 0 {
			f.t.Errorf("%s left after close: %v", kind, left)
		}
	}
	ents, err := os.ReadDir(f.p.Dir())
	if err != nil {
		f.t.Fatal(err)
	}
	var names []string
	var size int64
	for _, e := range ents {
		names = append(names, e.Name())
		info, _ := e.Info()
		if e.IsDir() {
			f.t.Errorf("directory %s left in host state", e.Name())
		}
		size += info.Size()
	}
	slices.Sort(names)
	want := []string{"approved.json", "project.json", "staging-token"}
	if !slices.Equal(names, want) {
		f.t.Errorf("host state has %v, want %v", names, want)
	}
	if size > 4096 {
		f.t.Errorf("host state is %d bytes", size)
	}
}

func (f *fixture) expectKept(res *flow.CloseResult, want string) {
	f.t.Helper()
	if res.Saved {
		f.t.Fatalf("close saved the project; expected it kept for %q", want)
	}
	if !strings.Contains(strings.Join(res.Problems, "\n"), want) {
		f.t.Fatalf("kept, but problems %q lack %q", res.Problems, want)
	}
	if ok, _ := podman.Exists(f.ctx, podman.Volume, f.p.WorkVolume()); !ok {
		f.t.Fatal("work volume deleted although project was kept")
	}
	out, _ := podman.Run(f.ctx, "ps", "--filter", "label="+podman.LabelProject+"="+f.name, "--format", "{{.Names}}")
	if strings.TrimSpace(out) != "" {
		f.t.Errorf("kept project still has running containers: %s", out)
	}
}
