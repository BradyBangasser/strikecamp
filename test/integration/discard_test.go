//go:build integration

package integration

import (
	"strings"
	"testing"

	"strikecamp/internal/flow"
)

// askUI answers Discard's "type the name" question.
type askUI struct {
	scriptUI
	answer string
	typed  int
}

func (a *askUI) Ask(string) (string, error) { a.typed++; return a.answer, nil }

func TestDiscardThrowsAwayOnlyLocalWork(t *testing.T) {
	f := newFixture(t)
	f.pushAll()
	before := f.remoteHead("main")
	f.sh(`git commit -q --allow-empty -m local-only
echo draft > draft.txt`)

	// A wrong name keeps everything.
	ui := &askUI{answer: "not-" + f.name}
	if err := flow.Discard(f.ctx, f.name, flow.DiscardOptions{UI: ui}); err != nil {
		t.Fatal(err)
	}
	if ui.typed != 1 || f.p.IsClosed() {
		t.Fatalf("asked %d times; closed=%v", ui.typed, f.p.IsClosed())
	}
	said := strings.Join(ui.messages, "\n")
	if !strings.Contains(said, "draft.txt") {
		t.Errorf("didn't list the untracked file as lost:\n%s", said)
	}

	// The right name discards: nothing on disk, and the remote untouched.
	ui = &askUI{answer: f.name}
	if err := flow.Discard(f.ctx, f.name, flow.DiscardOptions{UI: ui}); err != nil {
		t.Fatal(err)
	}
	f.expectZeroDisk()
	if got := f.remoteHead("main"); got != before {
		t.Fatalf("remote moved: %s -> %s", before, got)
	}
	if f.remoteHead(f.p.WIPBranch()) != "" {
		t.Fatal("discard pushed a WIP branch")
	}

	// Reopening starts again from the remote.
	if err := flow.Open(f.ctx, f.name, flow.OpenOptions{}); err != nil {
		t.Fatal(err)
	}
	if out, _ := f.shErr("test -e draft.txt && echo there; git log --format=%s -1"); strings.Contains(out, "there") || strings.Contains(out, "local-only") {
		t.Fatalf("discarded work came back: %q", out)
	}
}
