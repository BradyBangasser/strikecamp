// Package flow is what the camp commands do: open, push, close and done. It
// wires host-side pieces (project, hostgit, podman, review) to the sandboxed
// ones (staging, checks, wip) and never trusts what comes back from a
// container.
package flow

import (
	"strikecamp/internal/config"
	"strikecamp/internal/host/hostgit"
	"strikecamp/internal/host/project"
	"strikecamp/internal/host/review"
)

// UI and Approver are re-exported for callers of this package.
type (
	UI       = review.UI
	Approver = review.Approver
)

// session is one command's view of a project.
type session struct {
	p          *project.Project
	g          hostgit.Repo
	stagingURL string // set once staging is verified running
	ap         *config.Approved
	rev        string // commit the approved config was read from
	fetched    bool   // the remote was fetched by this command already
}

// load is for commands about a repo, which a sandbox doesn't have.
func load(name string) (*session, error) {
	s, err := loadAny(name)
	if err != nil {
		return nil, err
	}
	return s, s.p.NotSandbox()
}

// loadAny loads a project or a sandbox.
func loadAny(name string) (*session, error) {
	p, err := project.Load(name)
	if err != nil {
		return nil, err
	}
	return &session{p: p, g: p.Git()}, nil
}
