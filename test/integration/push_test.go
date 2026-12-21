//go:build integration

package integration

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"strikecamp/internal/flow"
)

func TestPushOnlyApprovedHash(t *testing.T) {
	f := newFixture(t)
	f.sh("echo one > a.txt && git add a.txt && git commit -qm one && git push -q origin main")
	var approved string
	res, err := flow.Push(f.ctx, f.name, "main", approveFunc(func(review, hash string) (bool, error) {
		approved = hash
		// Attack: while the user is reading, the container adds a commit
		// and pushes it to staging.
		f.sh("echo two > b.txt && git add b.txt && git commit -qm sneaky && git push -q origin main")
		return true, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	if got := f.remoteHead("main"); got != approved || res.Hash != approved {
		t.Fatalf("remote has %s, approved %s", got, approved)
	}
	if strings.Contains(f.hostGit("--git-dir="+f.remote, "log", "--format=%s", "main"), "sneaky") {
		t.Fatal("commit added after approval reached the remote")
	}
}

func TestPushFailsIfRemoteMovedAfterReview(t *testing.T) {
	f := newFixture(t)
	f.pushAll()
	f.sh("echo x > x.txt && git add x.txt && git commit -qm x && git push -q origin main")
	other := filepath.Join(t.TempDir(), "other")
	_, err := flow.Push(f.ctx, f.name, "main", approveFunc(func(string, string) (bool, error) {
		// Someone else pushes to the remote while the user reviews.
		f.hostGit("clone", "-q", f.remote, other)
		f.hostGit("-C", other, "commit", "-q", "--allow-empty", "-m", "theirs")
		f.hostGit("-C", other, "push", "-q", "origin", "main")
		return true, nil
	}))
	if err == nil {
		t.Fatal("push should fail when the remote moved")
	}
	if f.remoteHead("main") != f.hostGit("-C", other, "rev-parse", "HEAD") {
		t.Fatal("their commit was overwritten")
	}
}

func TestPushIgnoresChangedRemote(t *testing.T) {
	f := newFixture(t)
	evil := filepath.Join(t.TempDir(), "evil.git")
	f.hostGit("init", "-q", "--bare", evil)
	// Attack: the repo and container both try to redirect the push.
	f.sh(fmt.Sprintf(`
printf '{"image":"x","remote":"%[1]s"}\n' > .strikecamp.json
git add .strikecamp.json && git commit -qm redirect
git remote add upstream '%[1]s'
git config remote.pushDefault upstream
git config branch.main.pushRemote upstream
git push -q origin main`, evil))
	res, err := flow.Push(f.ctx, f.name, "main", approveAll)
	if err != nil {
		t.Fatal(err)
	}
	if f.remoteHead("main") != res.Hash {
		t.Fatal("approved commit not on the real remote")
	}
	if refs := f.hostGit("--git-dir="+evil, "for-each-ref"); refs != "" {
		t.Fatalf("evil remote received refs: %s", refs)
	}
}

func TestPushReviewHighlightsWorkflowsAndStripsControlCodes(t *testing.T) {
	f := newFixture(t)
	f.sh(`mkdir -p .github/workflows
printf 'on: push\n# \033]0;owned\007 \033[2J\n' > .github/workflows/ci.yml
git add .github && git commit -qm "$(printf 'ci \033[31mred\033[0m \342\200\256rtl')" && git push -q origin main`)
	var review string
	before := f.remoteHead("main")
	_, err := flow.Push(f.ctx, f.name, "main", approveFunc(func(r, h string) (bool, error) {
		review = r
		return false, nil
	}))
	if err == nil {
		t.Fatal("declined push should report not approved")
	}
	if f.remoteHead("main") != before {
		t.Fatal("declined push changed the remote")
	}
	if !strings.Contains(review, "CI WORKFLOW FILES CHANGED") || !strings.Contains(review, ".github/workflows/ci.yml") {
		t.Fatalf("workflow change not highlighted:\n%s", review)
	}
	for _, bad := range []string{"\x1b", "\x07", "\u202e"} {
		if strings.Contains(review, bad) {
			t.Fatalf("review contains raw control code %q", bad)
		}
	}
}

func TestPushRefusesNonFastForward(t *testing.T) {
	f := newFixture(t)
	f.pushAll()
	f.sh("git commit -q --amend --allow-empty -m rewritten && git push -q -f origin main")
	if _, err := flow.Push(f.ctx, f.name, "main", approveAll); err == nil || !strings.Contains(err.Error(), "fast-forward") {
		t.Fatalf("expected fast-forward refusal, got %v", err)
	}
}

// --- Rule 5 + 6: no outside route; staging only on 127.0.0.1. ---
