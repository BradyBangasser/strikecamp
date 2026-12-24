package flow

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"strikecamp/internal/host/hostgit"
	"strikecamp/internal/host/review"
	"strikecamp/internal/sanitize"
	"strikecamp/internal/validate"
)

// PushResult describes what Push did.
type PushResult struct {
	Hash   string
	Branch string
	Pushed bool
}

// Push fetches branch from staging, shows its review against the real
// remote, and after approval pushes that exact commit to the remote fixed at
// creation. Anything that changes after approval (in the container, staging
// or the remote) can't change what is pushed: the hash is fixed, and the
// remote must still be at the reviewed commit.
func Push(ctx context.Context, name, branch string, ap Approver) (*PushResult, error) {
	s, err := load(name)
	if err != nil {
		return nil, err
	}
	return s.push(ctx, branch, ap)
}

func (s *session) push(ctx context.Context, branch string, ap Approver) (_ *PushResult, retErr error) {
	p, g := s.p, s.g
	if branch == "" {
		branch = p.Branch
	}
	if err := validate.Branch(branch); err != nil {
		return nil, err
	}
	ui, _ := ap.(UI)
	if err := run1(ui, "Collecting "+branch+" from staging", func() error { return s.fetchStaging(ctx) }); err != nil {
		return nil, err
	}
	h, err := g.RevParse(ctx, hostgit.StagingRefs+"heads/"+branch+"^{commit}")
	if err != nil {
		return nil, err
	}
	if h == "" {
		return nil, fmt.Errorf("staging has no branch %q; push it from the container first (git push origin %s)", branch, branch)
	}
	if err := run1(ui, "Fetching "+p.Remote, func() error { return s.fetchRemote(ctx) }); err != nil {
		return nil, err
	}
	r, err := g.RevParse(ctx, hostgit.RemoteRefs+"heads/"+branch)
	if err != nil {
		return nil, err
	}
	res := &PushResult{Hash: h, Branch: branch}
	if r == h {
		return res, nil
	}
	if r != "" {
		ff, err := g.IsAncestor(ctx, r, h)
		if err != nil {
			return nil, err
		}
		if !ff {
			return nil, fmt.Errorf("refusing: %s is not a fast-forward of the remote's %s (%s)", h[:12], branch, r[:12])
		}
	}
	report, err := review.Build(ctx, g, review.Push{Remote: p.Remote, DefaultBranch: p.Branch, Branch: branch, RemoteHash: r, Hash: h})
	if err != nil {
		return nil, err
	}
	ok, err := ap.Approve(report, h)
	if err != nil {
		return nil, err
	}
	if !ok {
		return res, errors.New("not approved; nothing pushed")
	}
	pr := step(ui, fmt.Sprintf("Pushing %s to %s", h[:12], branch))
	defer func() { pr.Done(retErr) }()
	lease := "--force-with-lease=refs/heads/" + branch + ":" + r
	if _, err := g.Remote(ctx, p.Remote, "push", "--quiet", "--no-verify", lease, p.Remote, h+":refs/heads/"+branch); err != nil {
		return res, fmt.Errorf("push failed (the remote may have changed since review): %w", err)
	}
	out, err := g.Remote(ctx, p.Remote, "ls-remote", p.Remote, "refs/heads/"+branch)
	if err != nil {
		return res, fmt.Errorf("pushed, but could not verify: %w", err)
	}
	if got, _, _ := strings.Cut(strings.TrimSpace(out), "\t"); got != h {
		return res, fmt.Errorf("after push the remote's %s is %q, expected %s", branch, sanitize.String(got), h)
	}
	res.Pushed = true
	return res, nil
}
