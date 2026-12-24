// Package review builds the text shown before a push is approved, and the
// terminal UI that asks for approval. Everything that came from the project
// (log, file names, diff) is sanitized.
package review

import (
	"context"
	"fmt"
	"strings"

	"strikecamp/internal/host/hostgit"
	"strikecamp/internal/sanitize"
	"strikecamp/internal/validate"
)

// CIPaths are paths whose changes run code on the git host's CI with access
// to its secrets. Changes to them are highlighted before approval.
var CIPaths = []string{".github/workflows/", ".gitea/workflows/", ".forgejo/workflows/", ".gitlab-ci.yml", ".circleci/", "Jenkinsfile"}

// ConfigPaths hold the dev container config. A change is applied only after
// it is approved at the next open, but it is pointed out here too.
var ConfigPaths = []string{".devcontainer/", ".devcontainer.json"}

// Push describes one push to review.
type Push struct {
	Remote        string // push destination URL
	DefaultBranch string // used as the diff base for new branches
	Branch        string
	RemoteHash    string // the remote's current commit, "" for a new branch
	Hash          string // the commit to push
}

// Report is the review of one push. Every string in it is already
// sanitized.
type Report struct {
	Branch string
	Head   string // destination, commit and warnings
	Log    string // full messages of the commits
	Stat   string // git's --stat
	Diff   string // the whole diff
	Recap  string // short summary, shown next to the approval question
	// Files splits Diff by file for the viewer, CI and config files first.
	// It is nil if the diff couldn't be split: then only the whole review
	// can be shown.
	Files []File
}

// String is the whole review as one text.
func (r *Report) String() string {
	return r.Head + "\n== Commits ==\n" + r.Log + "\n== Files ==\n" + r.Stat + "\n== Diff ==\n" + r.Diff + r.Recap
}

// Build builds the review. Commits shown are everything the remote doesn't
// have. The diff is against the remote branch or, for a new branch, its
// merge base with the remote's default branch (else the empty tree).
func Build(ctx context.Context, g hostgit.Repo, p Push) (*Report, error) {
	base := p.RemoteHash
	var b strings.Builder
	fmt.Fprintf(&b, "Push to:  %s\nBranch:   %s\nCommit:   %s\n", sanitize.String(p.Remote), p.Branch, p.Hash)
	if base == "" {
		base = hostgit.EmptyTree
		def, err := g.RevParse(ctx, hostgit.RemoteRefs+"heads/"+p.DefaultBranch)
		if err != nil {
			return nil, err
		}
		if def != "" {
			if mb, err := g.Local(ctx, "merge-base", def, p.Hash); err == nil && validate.IsHash(strings.TrimSpace(mb)) {
				base = strings.TrimSpace(mb)
			}
		}
		if base == hostgit.EmptyTree {
			b.WriteString("Remote:   (new branch; diff shows every file)\n")
		} else {
			fmt.Fprintf(&b, "Remote:   (new branch; diff against %s at %s)\n", p.DefaultBranch, base[:12])
		}
	} else {
		fmt.Fprintf(&b, "Remote:   %s\n", base)
	}
	diffArgs := func(extra ...string) []string {
		args := append([]string{"diff", "--no-color", "--no-ext-diff", "--no-textconv"}, extra...)
		return append(args, base, p.Hash)
	}
	status, err := g.Local(ctx, diffArgs("--name-status", "-z")...)
	if err != nil {
		return nil, err
	}
	changed := parseStatus(status)
	// Old names too: moving a workflow away changes CI as well.
	var all []string
	for _, f := range changed {
		if f.old != "" {
			all = append(all, f.old)
		}
		all = append(all, f.name)
	}
	ci := matching(strings.Join(all, "\x00"), CIPaths)
	if len(ci) > 0 {
		b.WriteString("\n!!! WARNING: CI WORKFLOW FILES CHANGED. These run on the git host with its secrets:\n")
		for _, n := range ci {
			fmt.Fprintf(&b, "!!!   %s\n", oneLine(n))
		}
	}
	if dc := matching(strings.Join(all, "\x00"), ConfigPaths); len(dc) > 0 {
		b.WriteString("\n!!  Dev container config changed (you'll be asked to approve it at the next camp open):\n")
		for _, n := range dc {
			fmt.Fprintf(&b, "!!    %s\n", oneLine(n))
		}
	}
	log, err := g.Local(ctx, "log", "--no-color", "--format=commit %H%nAuthor: %an <%ae>%n%n%w(0,4,4)%B",
		p.Hash, "--not", "--glob="+hostgit.RemoteRefs+"*")
	if err != nil {
		return nil, err
	}
	stat, err := g.Local(ctx, diffArgs("--stat")...)
	if err != nil {
		return nil, err
	}
	diff, err := g.Local(ctx, diffArgs()...)
	if err != nil {
		return nil, err
	}
	short, err := g.Local(ctx, "log", "--no-color", "--format=%h %s", p.Hash, "--not", "--glob="+hostgit.RemoteRefs+"*")
	if err != nil {
		return nil, err
	}
	total, err := g.Local(ctx, diffArgs("--shortstat")...)
	if err != nil {
		return nil, err
	}
	var recap strings.Builder
	writeRecap(&recap, p.Branch, sanitize.String(short), sanitize.String(total), ci)
	return &Report{
		Branch: p.Branch,
		Head:   b.String(),
		Log:    sanitize.String(log),
		Stat:   sanitize.String(stat),
		Diff:   sanitize.String(diff),
		Recap:  recap.String(),
		Files:  splitFiles(changed, diff),
	}, nil
}

// Limits of the recap, so it stays on one screen.
const (
	recapCommits = 10
	recapWidth   = 76
)

// writeRecap ends the review with what matters most, next to the approval
// question: a long diff scrolls the top away. short is "<hash> <subject>"
// lines, total is git's --shortstat line; both are already sanitized.
func writeRecap(b *strings.Builder, branch, short, total string, ci []string) {
	var commits []string
	if s := strings.TrimSpace(short); s != "" {
		commits = strings.Split(s, "\n")
	}
	fmt.Fprintf(b, "\n== Summary: %d %s to %s ==\n", len(commits), plural(len(commits), "commit", "commits"), branch)
	for i, c := range commits {
		if i == recapCommits {
			fmt.Fprintf(b, "  ... and %d more (listed above)\n", len(commits)-i)
			break
		}
		fmt.Fprintf(b, "  %s\n", clip(c, recapWidth))
	}
	if t := strings.TrimSpace(total); t != "" {
		fmt.Fprintf(b, "  %s\n", t)
	}
	if len(ci) > 0 {
		b.WriteString("!!! CI WORKFLOW FILES CHANGED:\n")
		for _, n := range ci {
			fmt.Fprintf(b, "!!!   %s\n", oneLine(n))
		}
	}
}

// matching picks file names under any of paths out of NUL-separated names.
func matching(names string, paths []string) []string {
	var out []string
	for _, n := range strings.Split(names, "\x00") {
		for _, c := range paths {
			if n == c || strings.HasPrefix(n, c) {
				out = append(out, n)
				break
			}
		}
	}
	return out
}
