//go:build integration

package integration

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"strikecamp/internal/flow"
	"strikecamp/internal/host/podman"
)

func TestCloseFreesDiskAndReopens(t *testing.T) {
	f := newFixture(t)
	f.sh("echo hello > hello.txt && git add hello.txt && git commit -qm hello && git push -q origin main")
	ui := &scriptUI{}
	if res := f.close(ui); !res.Saved {
		t.Fatalf("not saved: %v", res.Problems)
	}
	if len(ui.reviews) != 1 {
		t.Fatalf("expected one review, got %d", len(ui.reviews))
	}
	if !strings.Contains(f.hostGit("--git-dir="+f.remote, "log", "--format=%s", "main"), "hello") {
		t.Fatal("commit not on remote")
	}
	f.expectZeroDisk()

	// Reopen restores everything from the remote.
	if err := flow.Open(f.ctx, f.name, flow.OpenOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(f.sh("cat hello.txt")); got != "hello" {
		t.Fatalf("reopened repo lacks pushed work: %q", got)
	}
	// Nothing new: closing needs no approval.
	ui = &scriptUI{}
	if res := f.close(ui); !res.Saved || len(ui.reviews) != 0 {
		t.Fatalf("clean close: saved=%v reviews=%d %v", res.Saved, len(ui.reviews), res.Problems)
	}
	f.expectZeroDisk()
}

func TestCloseCommitsWIPAndKeepsOlderWIP(t *testing.T) {
	f := newFixture(t)
	f.pushAll()
	// Unpushed commit on main, plus modified, staged and untracked files.
	f.sh(`git commit -q --allow-empty -m local-only
echo edit >> .devcontainer/devcontainer.json
echo staged > staged.txt && git add staged.txt
echo draft > draft.txt`)
	ui := &scriptUI{confirm: yes}
	if res := f.close(ui); !res.Saved {
		t.Fatalf("not saved: %v", res.Problems)
	}
	wip := f.p.WIPBranch()
	first := f.remoteHead(wip)
	if first == "" {
		t.Fatal("no WIP branch on remote")
	}
	for _, file := range []string{"draft.txt", "staged.txt"} {
		f.hostGit("--git-dir="+f.remote, "cat-file", "-e", wip+":"+file)
	}
	if !strings.Contains(f.hostGit("--git-dir="+f.remote, "log", "--format=%s", wip), "local-only") {
		t.Fatal("unpushed main commit not included in WIP")
	}
	f.expectZeroDisk()

	// Second session on main (not switching to WIP): new work must not
	// overwrite the first WIP.
	if err := flow.Open(f.ctx, f.name, flow.OpenOptions{}); err != nil {
		t.Fatal(err)
	}
	f.sh("echo more > second.txt")
	if res := f.close(&scriptUI{confirm: yes}); !res.Saved {
		t.Fatalf("second close not saved: %v", res.Problems)
	}
	second := f.remoteHead(wip)
	f.hostGit("--git-dir="+f.remote, "merge-base", "--is-ancestor", first, second)
	f.hostGit("--git-dir="+f.remote, "cat-file", "-e", wip+":second.txt")
}

func TestCloseKeepsProjectWhenDeclined(t *testing.T) {
	cases := []struct {
		name  string
		plant string
		ui    *scriptUI
		want  string
	}{
		{"decline WIP", "echo d > draft.txt", &scriptUI{confirm: no}, "untracked file: draft.txt"},
		{"decline push", "git commit -q --allow-empty -m x && git push -q origin main",
			&scriptUI{approve: func(string, string) bool { return false }}, "not approved"},
		{"keep ignored", "echo '*.env' >> .git/info/exclude && echo SECRET=1 > local.env",
			&scriptUI{confirm: no}, "ignored file: local.env"},
		{"stash", "echo s >> .devcontainer/devcontainer.json && git stash -q", &scriptUI{confirm: yes}, "stashed"},
		{"diverged staging", "git commit -q --allow-empty -m a && git push -q origin main && git reset -q --hard HEAD~ && git commit -q --allow-empty -m b",
			&scriptUI{confirm: yes}, "diverged"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFixture(t)
			f.pushAll()
			before := f.remoteHead("main")
			f.sh(c.plant)
			f.expectKept(f.close(c.ui), c.want)
			if f.remoteHead("main") != before {
				t.Fatal("remote changed although the project was kept")
			}
		})
	}
}

func TestCloseDiscardsIgnoredAndDataOnlyWhenAsked(t *testing.T) {
	f := newFixture(t)
	f.pushAll()
	f.sh("echo 'node_modules/' >> .git/info/exclude && mkdir node_modules && echo x > node_modules/a.js")
	vol := f.plantDataVolume()
	ui := &scriptUI{confirm: yes}
	if res := f.close(ui); !res.Saved {
		t.Fatalf("not saved: %v", res.Problems)
	}
	joined := strings.Join(ui.asked, "\n")
	if !strings.Contains(joined, "ignored") || !strings.Contains(joined, vol) {
		t.Fatalf("user was not asked about ignored files and %s: %q", vol, ui.asked)
	}
	f.expectZeroDisk()
}

// A hostile clean filter can make the container's own WIP commit store
// something other than the working tree. done's checks (which never read
// the repo config) must catch the mismatch and keep the project.

func TestCloseHostileFilterCannotFakeWIP(t *testing.T) {
	f := newFixture(t)
	f.pushAll()
	f.sh(`git config filter.blank.clean 'cat >/dev/null'
echo '* filter=blank' > .git/info/attributes
echo 'precious' > work.txt`)
	f.expectKept(f.close(&scriptUI{confirm: yes}), "by content")
	if got := strings.TrimSpace(f.sh("cat work.txt")); got != "precious" {
		t.Fatalf("work file changed: %q", got)
	}
}

func TestCloseIsLabelScoped(t *testing.T) {
	a := newFixture(t)
	b := newFixture(t)
	if res := a.close(&scriptUI{}); !res.Saved {
		t.Fatalf("not saved: %v", res.Problems)
	}
	if left, _ := podman.ListOwned(b.ctx, podman.Volume, b.name); len(left) == 0 {
		t.Fatal("closing a deleted b's volumes")
	}
	if _, err := os.Stat(filepath.Join(b.p.Dir(), "bare.git")); err != nil {
		t.Fatal("closing a touched b's host state")
	}
}
