//go:build integration

package integration

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"strikecamp/internal/flow"
	"strikecamp/internal/host/hostgit"
	"strikecamp/internal/host/podman"
	"strikecamp/internal/host/project"
)

func TestDoneRefusesPlantedLosses(t *testing.T) {
	cases := []struct {
		name  string
		plant func(f *fixture)
		opts  flow.DoneOptions
		want  string
	}{
		{"uncommitted", func(f *fixture) { f.sh("echo changed >> .devcontainer/devcontainer.json") }, flow.DoneOptions{}, "uncommitted change"},
		{"staged", func(f *fixture) { f.sh("echo n > new.txt && git add new.txt") }, flow.DoneOptions{}, "uncommitted change"},
		{"untracked", func(f *fixture) { f.sh("echo n > notes.txt") }, flow.DoneOptions{}, "untracked file: notes.txt"},
		{"ignored", func(f *fixture) { f.sh("echo '*.log' >> .git/info/exclude && echo l > debug.log") }, flow.DoneOptions{}, "ignored file: debug.log"},
		{"stash", func(f *fixture) { f.sh("echo s >> .devcontainer/devcontainer.json && git stash -q") }, flow.DoneOptions{}, "stashed changes"},
		{"unpushed branch", func(f *fixture) {
			f.sh("git checkout -qb feature && git commit -q --allow-empty -m wip && git checkout -q main")
		}, flow.DoneOptions{}, "volume refs/heads/feature"},
		{"on staging only", func(f *fixture) {
			f.sh("git commit -q --allow-empty -m staged-only && git push -q origin main")
		}, flow.DoneOptions{}, "staging heads/main has commits not on the remote"},
		{"hidden assume-unchanged", func(f *fixture) {
			f.sh("sed -i s/image/IMAGE/ .devcontainer/devcontainer.json && git update-index --assume-unchanged .devcontainer/devcontainer.json")
		}, flow.DoneOptions{}, "by content"},
		{"hidden skip-worktree + mtime", func(f *fixture) {
			f.sh("touch -r .devcontainer/devcontainer.json /tmp/ref && sed -i s/image/IMAGE/ .devcontainer/devcontainer.json && touch -r /tmp/ref .devcontainer/devcontainer.json && git update-index --skip-worktree .devcontainer/devcontainer.json")
		}, flow.DoneOptions{}, "by content"},
		{"hostile config hides untracked", func(f *fixture) {
			f.sh("git config status.showUntrackedFiles no && git config core.excludesFile /dev/null && git config core.worktree /tmp && echo s > secret-work.txt")
		}, flow.DoneOptions{}, "untracked file: secret-work.txt"},
		{"hostile filter hides edit", func(f *fixture) {
			// The repo's clean filter returns the committed content, so git
			// status inside the container reports the edited file as clean.
			f.sh(`git config filter.hide.clean 'git cat-file blob HEAD:%f'
echo '.devcontainer/devcontainer.json filter=hide' > .git/info/attributes
sed -i s/image/IMAGE/ .devcontainer/devcontainer.json
test -z "$(git status --porcelain)"`)
		}, flow.DoneOptions{}, ".devcontainer/devcontainer.json"},
		{"file outside repo", func(f *fixture) { f.sh("echo x > /work/scratch.txt") }, flow.DoneOptions{}, "outside the repo"},
		{"remote rewound", func(f *fixture) {
			// The real remote loses the commit; host must compare with it,
			// not with what it pushed earlier.
			f.hostGit("--git-dir="+f.remote, "update-ref", "-d", "refs/heads/main")
			f.hostGit("--git-dir="+f.remote, "commit-tree", "-m", "x", hostgit.EmptyTree)
		}, flow.DoneOptions{}, "not on the remote"},
		{"corrupt repo", func(f *fixture) { f.sh("echo garbage > .git/HEAD") }, flow.DoneOptions{}, "check failed"},
		{"alternates", func(f *fixture) { f.sh("echo /elsewhere > .git/objects/info/alternates") }, flow.DoneOptions{}, "cannot verify"},
		{"data volume", func(f *fixture) { f.plantDataVolume() }, flow.DoneOptions{}, "data volume camp-"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFixture(t)
			f.pushAll()
			c.plant(f)
			f.expectRefused(c.opts, c.want)
		})
	}
}

func TestDoneDeletesOnlyThisProjectWhenClean(t *testing.T) {
	a := newFixture(t)
	b := newFixture(t)
	a.sh("echo work > w.txt && git add w.txt && git commit -qm work")
	a.pushAll()
	vol := a.plantDataVolume()
	// Explicitly accepting the data volume loss lets done proceed.
	start := time.Now()
	if err := flow.Done(a.ctx, a.name, flow.DoneOptions{DiscardVolumes: []string{vol}}); err != nil {
		t.Fatal(err)
	}
	t.Logf("done took %v", time.Since(start))
	for _, kind := range []podman.Kind{podman.Container, podman.Volume, podman.Network} {
		if left, _ := podman.ListOwned(a.ctx, kind, a.name); len(left) != 0 {
			t.Errorf("%s left behind: %v", kind, left)
		}
		if left, _ := podman.ListOwned(b.ctx, kind, b.name); len(left) == 0 {
			t.Errorf("other project's %ss were deleted", kind)
		}
	}
	if _, err := os.Stat(a.p.Dir()); !os.IsNotExist(err) {
		t.Error("host state not removed")
	}
	if a.remoteHead("main") == "" {
		t.Error("remote lost its commits")
	}
}

func TestSeedsFromExistingRemote(t *testing.T) {
	ctx := context.Background()
	src := t.TempDir()
	remote := filepath.Join(t.TempDir(), "remote.git")
	for _, a := range [][]string{
		{"init", "-q", "-b", "main", src},
		{"-C", src, "commit", "-q", "--allow-empty", "-m", "existing"},
		{"clone", "-q", "--bare", src, remote},
	} {
		if out, err := exec.Command("git", a...).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	name := "t" + randHex(3)
	p, err := project.New(ctx, project.NewOptions{Name: name, Remote: remote})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { deleteProject(context.Background(), p) })
	if err := flow.Open(ctx, name, flow.OpenOptions{}); err != nil {
		t.Fatal(err)
	}
	out, err := podman.Run(ctx, "exec", "-w", "/work/repo", p.ShellName(), "git", "log", "--format=%s")
	if err != nil || strings.TrimSpace(out) != "existing" {
		t.Fatalf("clone did not come from the remote: %q %v", out, err)
	}
	if err := flow.Done(ctx, name, flow.DoneOptions{}); err != nil {
		t.Fatalf("fresh clone of the remote should be safe to delete: %v", err)
	}
}
