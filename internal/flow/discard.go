package flow

import (
	"context"
	"fmt"
	"strings"

	"strikecamp/internal/host/review"
	"strikecamp/internal/sandbox/checks"
)

// DiscardOptions control Discard.
type DiscardOptions struct {
	UI UI
	// Yes skips the typed confirmation (the user passed --yes).
	Yes bool
}

// Discard throws away everything of the project that isn't on its remote
// (uncommitted files, unpushed commits, data volumes) and frees its disk,
// as close does. The remote is untouched: camp open starts again from it.
// What's listed as lost comes from the check container, so it's shown
// for information only; nothing depends on it.
func Discard(ctx context.Context, name string, o DiscardOptions) error {
	s, err := load(name)
	if err != nil {
		return err
	}
	ui := o.UI
	if s.p.IsClosed() {
		info(ui, name+" is closed; there's nothing on disk to discard")
		return nil
	}
	pr := step(ui, "Looking for unsaved work")
	probs, err := s.checkAll(ctx, DoneOptions{})
	switch {
	case err != nil:
		pr.DoneWith("couldn't check: "+err.Error(), nil)
		review.WarnOn(ui, "camp couldn't list what's unsaved; discarding deletes it all the same")
	case len(probs) == 0:
		pr.DoneWith("nothing unsaved", nil)
	default:
		pr.DoneWith(problemNote(probs), nil)
		review.WarnOn(ui, "this is lost for good:")
		for _, k := range []checks.Kind{checks.Dirty, checks.Stash, checks.Unpushed, checks.Ignored, checks.Data, checks.Other} {
			sayProblems(ui, probs, k)
		}
	}
	if !o.Yes {
		info(ui, "the remote ("+s.p.Remote+") isn't touched; `camp open "+name+"` starts again from it")
		asker, ok := ui.(interface{ Ask(string) (string, error) })
		if !ok {
			return fmt.Errorf("not discarded: confirm with --yes")
		}
		ans, err := asker.Ask("  " + review.Strong("?") + " Type " + review.Strong(name) + " to discard its unsaved work and free its disk: ")
		if err != nil {
			return err
		}
		if strings.TrimSpace(ans) != name {
			info(ui, "not discarded; "+name+" is kept (stopped)")
			s.stopAll(ctx)
			return nil
		}
	}
	if err := run1(ui, "Deleting containers and volumes", func() error { return s.teardown(ctx, true) }); err != nil {
		return err
	}
	if b, ok := ui.(interface{ Banner(string, []string) }); ok {
		b.Banner(name+" is discarded", []string{
			"only its host config remains on disk",
			"`camp open " + name + "` starts again from the remote",
		})
	} else {
		ui.Say(fmt.Sprintf("Discarded %s. `camp open %s` starts again from the remote.", name, name))
	}
	return nil
}
