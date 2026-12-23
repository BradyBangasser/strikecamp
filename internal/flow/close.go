package flow

import (
	"context"
	"errors"
	"fmt"
	"strikecamp/internal/host/review"
	"strings"

	"strikecamp/internal/host/hostgit"
	"strikecamp/internal/host/podman"
	"strikecamp/internal/sandbox/checks"
	"strikecamp/internal/sandbox/wip"
	"strikecamp/internal/validate"
)

// CloseResult says whether the project was saved down to host config only.
type CloseResult struct {
	Saved    bool
	Problems []string // why the project was kept, if it was
}

// Close is the exit flow: commit leftover work (if the user agrees), push
// every branch the remote lacks (each with the normal review and approval),
// verify with done's checks, and delete everything but the host config. If
// anything is declined or unclear, the project is kept, stopped.
func Close(ctx context.Context, name string, ui UI) (*CloseResult, error) {
	s, err := load(name)
	if err != nil {
		return nil, err
	}
	if s.p.IsClosed() {
		info(ui, name+" is already closed")
		return &CloseResult{Saved: true}, nil
	}
	keep := func(probs checks.Problems) (*CloseResult, error) {
		s.stopAll(ctx)
		return &CloseResult{Problems: probs.Messages()}, nil
	}
	keepMsg := func(msg string) (*CloseResult, error) { return keep(checks.Problems{{Msg: msg}}) }

	pr := step(ui, "Checking for unsaved work")
	probs, err := s.checkAll(ctx, DoneOptions{})
	if err != nil {
		pr.Done(err)
		return keepMsg("check failed: " + err.Error())
	}
	pr.DoneWith(problemNote(probs), nil)
	var o DoneOptions

	if probs.Has(checks.Dirty) {
		review.WarnOn(ui, "uncommitted work in "+name+":")
		sayProblems(ui, probs, checks.Dirty)
		ok, err := ui.Confirm("Commit it all (untracked files included) to branch "+s.p.WIPBranch()+"?", true)
		if err != nil {
			return nil, err
		}
		if !ok {
			return keep(probs)
		}
		if err := run1(ui, "Committing it to "+s.p.WIPBranch(), func() error { return s.commitWIP(ctx) }); err != nil {
			return keepMsg("WIP commit failed: " + err.Error())
		}
	}
	if probs.Has(checks.Ignored) {
		review.WarnOn(ui, "ignored files that would be deleted:")
		sayProblems(ui, probs, checks.Ignored)
		ok, err := ui.Confirm("Discard these ignored files?", false)
		if err != nil {
			return nil, err
		}
		if !ok {
			return keep(probs)
		}
		o.DiscardIgnored = true
	}
	for _, pr := range probs {
		if pr.Kind != checks.Data {
			continue
		}
		ok, err := ui.Confirm("Data volume "+pr.Volume+" is not empty. Discard it?", false)
		if err != nil {
			return nil, err
		}
		if !ok {
			return keep(probs)
		}
		o.DiscardVolumes = append(o.DiscardVolumes, pr.Volume)
	}

	// Container → staging: push every local branch (no force).
	if err := run1(ui, "Collecting branches from the container", func() error { return s.pushBranchesToStaging(ctx) }); err != nil {
		return keepMsg(err.Error())
	}
	// Staging → remote: review and approve each branch the remote lacks.
	pr = step(ui, "Comparing with "+s.p.Remote)
	branches, err := s.branchesAheadOfRemote(ctx)
	if err != nil {
		pr.Done(err)
		return keepMsg(err.Error())
	}
	if len(branches) == 0 {
		pr.DoneWith("nothing new to push", nil)
	} else {
		pr.DoneWith(fmt.Sprintf("%d %s to review: %s", len(branches), plural(len(branches), "branch", "branches"), strings.Join(branches, ", ")), nil)
	}
	for _, b := range branches {
		if _, err := s.push(ctx, b, ui); err != nil {
			return keepMsg(fmt.Sprintf("branch %s not pushed: %v", b, err))
		}
	}

	pr = step(ui, "Final check before deleting")
	final, err := s.checkAll(ctx, o)
	if err != nil {
		pr.Done(err)
		return keepMsg("check failed: " + err.Error())
	}
	if len(final) > 0 {
		pr.Done(errors.New("unsaved work"))
		return keep(final)
	}
	pr.DoneWith("everything is on the remote", nil)
	if err := run1(ui, "Deleting containers and volumes", func() error { return s.teardown(ctx, true) }); err != nil {
		return nil, err
	}
	return &CloseResult{Saved: true}, nil
}

// CloseAndReport runs Close for the CLI and reports the outcome.
func CloseAndReport(ctx context.Context, name string, ui UI) error {
	res, err := Close(ctx, name, ui)
	if err != nil {
		return err
	}
	if !res.Saved {
		return &Refused{Problems: res.Problems}
	}
	if b, ok := ui.(interface{ Banner(string, []string) }); ok {
		b.Banner(name+" is saved", []string{
			"only its host config remains on disk",
			"`camp open " + name + "` restores it from the remote",
		})
	} else {
		ui.Say("Saved " + name + ". Only its host config remains on disk; `camp open " + name + "` restores it from the remote.")
	}
	return nil
}

func sayProblems(ui UI, probs checks.Problems, k checks.Kind) {
	n := 0
	for _, pr := range probs {
		if pr.Kind != k {
			continue
		}
		if n++; n > 10 {
			info(ui, "...")
			return
		}
		info(ui, pr.Msg)
	}
}

func (s *session) startShell(ctx context.Context) error {
	if err := podman.CheckOwned(ctx, podman.Container, s.p.ShellName(), s.p.Name); err != nil {
		return err
	}
	_, err := podman.Run(ctx, "start", s.p.ShellName())
	return err
}

func (s *session) commitWIP(ctx context.Context) error {
	if err := s.startShell(ctx); err != nil {
		return err
	}
	args := append([]string{"exec", "--workdir", "/work/repo", "--env", "WIP_BRANCH=" + s.p.WIPBranch()}, s.execUser()...)
	_, err := podman.Run(ctx, append(args, s.p.ShellName(), "sh", "-c", wip.Script)...)
	return err
}

func (s *session) pushBranchesToStaging(ctx context.Context) error {
	if ok, err := podman.Exists(ctx, podman.Volume, s.p.WorkVolume()); err != nil || !ok {
		return err
	}
	if _, err := s.ensureStaging(ctx); err != nil {
		return err
	}
	if err := s.startShell(ctx); err != nil {
		return err
	}
	args := append([]string{"exec", "--workdir", "/work/repo"}, s.execUser()...)
	if _, err := podman.Run(ctx, append(args, s.p.ShellName(),
		"git", "push", "--quiet", "--no-verify", "origin", "refs/heads/*:refs/heads/*")...); err != nil {
		return fmt.Errorf("pushing branches to staging failed (a branch may have diverged): %w", err)
	}
	return nil
}

// branchesAheadOfRemote lists staging branches with commits the real remote
// doesn't have. Branch names come from staging and are validated.
func (s *session) branchesAheadOfRemote(ctx context.Context) ([]string, error) {
	if err := s.fetchStaging(ctx); err != nil {
		return nil, err
	}
	if err := s.fetchRemote(ctx); err != nil {
		return nil, err
	}
	out, err := s.g.Local(ctx, "for-each-ref", "--format=%(objectname) %(refname)", hostgit.StagingRefs+"heads/")
	if err != nil {
		return nil, err
	}
	refs, err := checks.ParseRefs([]byte(out))
	if err != nil {
		return nil, err
	}
	var ahead []string
	for _, r := range refs {
		b := strings.TrimPrefix(r.Name, hostgit.StagingRefs+"heads/")
		if validate.Branch(b) != nil {
			return nil, errors.New("staging has a branch with an invalid name")
		}
		left, err := s.g.NotOnRemote(ctx, r.Hash)
		if err != nil {
			return nil, err
		}
		if left {
			ahead = append(ahead, b)
		}
	}
	return ahead, nil
}

// problemNote summarizes check findings for the step line.
func problemNote(probs checks.Problems) string {
	if len(probs) == 0 {
		return "nothing unsaved"
	}
	var parts []string
	for _, k := range []struct {
		kind checks.Kind
		name string
	}{{checks.Dirty, "uncommitted"}, {checks.Ignored, "ignored"}, {checks.Data, "data volumes"}} {
		n := 0
		for _, p := range probs {
			if p.Kind == k.kind {
				n++
			}
		}
		if n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", n, k.name))
		}
	}
	if len(parts) == 0 {
		return "branches to push"
	}
	return "found " + strings.Join(parts, ", ")
}
