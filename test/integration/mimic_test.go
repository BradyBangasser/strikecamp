//go:build integration

package integration

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"strikecamp/internal/flow"
	"strikecamp/internal/host/podman"
	"strikecamp/internal/host/project"
)

// The dev shell runs as you (name, UID, home), sudo works, and git uses
// your identity, with nothing from your git config but the safe keys.
func TestShellIsYouWithSudo(t *testing.T) {
	me, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	f := newFixtureWith(t, project.NewOptions{OS: "fedora"})
	out := f.sh(`id -un; id -u; printf '%s\n' "$HOME"; stat -c %U .git; sudo -n id -u; git config user.name; git st >/dev/null && echo alias-ok`)
	want := fmt.Sprintf("%s\n%s\n/home/%s\n%s\n0\nFake Dev\nalias-ok\n", me.Username, me.Uid, me.Username, me.Username)
	if out != want {
		t.Fatalf("shell identity:\n%s\nwant\n%s", out, want)
	}
	if gc := f.sh(`cat ~/.gitconfig; git config --global --list`); strings.Contains(gc, "FAKESECRET") || strings.Contains(gc, "credential") || strings.Contains(gc, "insteadof") {
		t.Errorf("unsafe git config copied:\n%s", gc)
	}
	// Other containers keep no-new-privileges.
	for _, c := range []string{f.p.ProxyName(), f.p.StagingName()} {
		if o, _ := podman.Run(f.ctx, "inspect", "--format", "{{.HostConfig.SecurityOpt}}", c); !strings.Contains(o, "no-new-privileges") {
			t.Errorf("%s lost no-new-privileges: %s", c, o)
		}
	}
	// A commit made in the shell carries your name; a WIP close keeps it.
	f.sh(`echo hi > hi.txt && git add hi.txt && env -u GIT_AUTHOR_NAME -u GIT_AUTHOR_EMAIL -u GIT_COMMITTER_NAME -u GIT_COMMITTER_EMAIL git commit -qm hi && git log -1 --format=%an`)
	if a := strings.TrimSpace(f.sh(`git log -1 --format=%an`)); a != "Fake Dev" {
		t.Errorf("author %q", a)
	}
}

// A template project: the first commit has the starter files under your
// name, the image build installs the toolchain through the proxy, no
// approval prompt appears for camp's own commit, and the built image
// survives close but not done.
func TestTemplateRust(t *testing.T) {
	ui := &scriptUI{confirm: yes}
	f := &fixture{t: t, ctx: context.Background(), name: "t" + randHex(3)}
	f.remote = filepath.Join(t.TempDir(), "remote.git")
	f.hostGit("init", "--quiet", "--bare", "--initial-branch=main", f.remote)
	p, err := project.New(f.ctx, project.NewOptions{Name: f.name, Remote: f.remote, OS: "fedora", Template: "rust", RepoEnv: true})
	if err != nil {
		t.Fatal(err)
	}
	f.p = p
	t.Cleanup(func() {
		if _, err := os.Stat(p.Dir()); err == nil {
			deleteProject(context.Background(), p)
		}
	})
	for _, d := range []string{"crates.io", "static.crates.io", "dl.fedoraproject.org"} {
		if !slices.Contains(p.Allowlist, d) {
			t.Errorf("allowlist lacks %s: %v", d, p.Allowlist)
		}
	}
	author := f.hostGit("--git-dir="+filepath.Join(p.Dir(), "bare.git"), "log", "-1", "--format=%an <%ae>", "refs/camp-init/heads/main")
	if author != "Fake Dev <fake.dev@example.invalid>" {
		t.Errorf("initial commit author %q", author)
	}
	if err := flow.Open(f.ctx, f.name, flow.OpenOptions{UI: ui}); err != nil {
		t.Fatal(err)
	}
	for _, q := range ui.asked {
		if strings.Contains(q, "dev container config") {
			t.Errorf("camp's own template commit was put up for approval: %q", q)
		}
	}
	if out := f.sh(`cargo build -q 2>&1 && ./target/debug/` + f.name); !strings.Contains(out, "Hello from "+f.name) {
		t.Fatalf("cargo: %s", out)
	}
	// The template's dev image, and its language tools image on top.
	images, _ := podman.ListOwned(f.ctx, podman.Image, f.name)
	if len(images) != 2 || !slices.ContainsFunc(images, func(i string) bool { return strings.HasPrefix(i, "localhost/camp-kit-") }) {
		t.Fatalf("built images: %v", images)
	}
	f.close(&scriptUI{confirm: yes, approve: func(string, string) bool { return true }})
	f.expectZeroDisk()
	if after, _ := podman.ListOwned(f.ctx, podman.Image, f.name); !slices.Equal(after, images) {
		t.Errorf("close removed the built image: %v", after)
	}
	if f.remoteHead("main") == "" {
		t.Error("template commit not pushed")
	}
	if err := flow.Done(f.ctx, f.name, flow.DoneOptions{}); err != nil {
		t.Fatal(err)
	}
	if after, _ := podman.ListOwned(f.ctx, podman.Image, f.name); len(after) != 0 {
		t.Errorf("done left images: %v", after)
	}
}

// Opening a repo with a Cargo.toml offers to set up Rust (tools and
// domains); a no is kept.
func TestPresetSuggestion(t *testing.T) {
	ui := &scriptUI{confirm: func(q string) bool { return !strings.Contains(q, "Set up") }}
	f := newConfigFixture(t, project.NewOptions{}, map[string]string{"Cargo.toml": "[package]\nname = \"x\"\n", "package.json": "{}"}, ui)
	asked := strings.Join(ui.asked, "\n")
	if !strings.Contains(asked, "has Cargo.toml. Set up Rust?") || !strings.Contains(asked, "has package.json. Set up Node?") {
		t.Fatalf("not offered:\n%s", asked)
	}
	p, _ := project.Load(f.name)
	if len(p.Allowlist) != 0 || len(p.Kits) != 0 || !slices.Equal(p.DeclinedPresets, []string{"rust", "node"}) {
		t.Fatalf("after no: %v %v %v", p.Allowlist, p.Kits, p.DeclinedPresets)
	}
	ui2 := &scriptUI{confirm: yes}
	if err := flow.Open(f.ctx, f.name, flow.OpenOptions{UI: ui2}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.Join(ui2.asked, "\n"), "Set up") {
		t.Errorf("asked again after no: %v", ui2.asked)
	}
	// Yes on a fresh project adds the domains and the tools.
	g := newConfigFixture(t, project.NewOptions{}, map[string]string{"go.mod": "module x\n"}, &scriptUI{confirm: yes})
	p, _ = project.Load(g.name)
	if !slices.Contains(p.Allowlist, "proxy.golang.org") || !slices.Contains(p.Kits, "go") {
		t.Errorf("go not set up: %v %v", p.Allowlist, p.Kits)
	}
}

// camp new --create runs gh on the host (a fake here) and pushes to the
// repo it made; --template writes the starter into the first commit.
func TestCreateWithGH(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	os.Mkdir(bin, 0o755)
	repos := filepath.Join(dir, "gh-repos")
	log := filepath.Join(dir, "gh.log")
	script := `#!/bin/sh
echo "$*" >> ` + log + `
case "$1 $2" in
  "repo create") git init -q --bare -b main ` + repos + `/"$3".git ;;
  "repo view") printf '{"sshUrl":"%s","url":"https://github.com/me/%s"}\n' ` + repos + `/"$3".git "$3" ;;
  "config get") echo ssh ;;
esac
`
	os.WriteFile(filepath.Join(bin, "gh"), []byte(script), 0o755)
	name := "g" + randHex(3)
	t.Cleanup(func() {
		if p, err := project.Load(name); err == nil {
			deleteProject(context.Background(), p)
		}
	})
	cmd := exec.Command(os.Getenv("STRIKECAMP_SERVER_BIN"), "new", name, "--create", "--template", "go", "--os", "fedora")
	cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"))
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	p, err := project.Load(name)
	if err != nil || p.Remote != filepath.Join(repos, name+".git") || p.Template != "go" {
		t.Fatalf("%v %+v\n%s", err, p, out)
	}
	calls, _ := os.ReadFile(log)
	if !strings.Contains(string(calls), "repo create "+name+" --private") {
		t.Errorf("gh calls:\n%s", calls)
	}
	if files := exec.Command("git", "--git-dir="+filepath.Join(p.Dir(), "bare.git"), "ls-tree", "-r", "--name-only", "refs/camp-init/heads/main"); true {
		o, _ := files.Output()
		for _, want := range []string{"go.mod", "main.go", ".devcontainer/Containerfile", ".devcontainer/devcontainer.json"} {
			if !strings.Contains(string(o), want) {
				t.Errorf("first commit lacks %s:\n%s", want, o)
			}
		}
	}
	// --create with a URL is refused before gh runs.
	if o, err := camp(t, "new", "--create", "https://example.invalid/x.git"); err == nil || !strings.Contains(o, "don't also give a remote URL") {
		t.Errorf("--create with URL: %v %s", err, o)
	}
}
