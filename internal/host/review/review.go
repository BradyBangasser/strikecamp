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

// Text builds the review. Commits shown are everything the remote doesn't
// have. The diff is against the remote branch or, for a new branch, its
// merge base with the remote's default branch (else the empty tree).
func Text(ctx context.Context, g hostgit.Repo, p Push) (string, error) {
	base := p.RemoteHash
	var b strings.Builder
	fmt.Fprintf(&b, "Push to:  %s\nBranch:   %s\nCommit:   %s\n", sanitize.String(p.Remote), p.Branch, p.Hash)
	if base == "" {
		base = hostgit.EmptyTree
		def, err := g.RevParse(ctx, hostgit.RemoteRefs+"heads/"+p.DefaultBranch)
		if err != nil {
			return "", err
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
	names, err := g.Local(ctx, "diff", "--no-ext-diff", "--no-textconv", "--name-only", "-z", base, p.Hash)
	if err != nil {
		return "", err
	}
	if ci := matching(names, CIPaths); len(ci) > 0 {
		b.WriteString("\n!!! WARNING: CI WORKFLOW FILES CHANGED. These run on the git host with its secrets:\n")
		for _, n := range ci {
			fmt.Fprintf(&b, "!!!   %s\n", sanitize.String(n))
		}
	}
	if dc := matching(names, ConfigPaths); len(dc) > 0 {
		b.WriteString("\n!!  Dev container config changed (you'll be asked to approve it at the next camp open):\n")
		for _, n := range dc {
			fmt.Fprintf(&b, "!!    %s\n", sanitize.String(n))
		}
	}
	log, err := g.Local(ctx, "log", "--no-color", "--format=commit %H%nAuthor: %an <%ae>%n%n%w(0,4,4)%B",
		p.Hash, "--not", "--glob="+hostgit.RemoteRefs+"*")
	if err != nil {
		return "", err
	}
	stat, err := g.Local(ctx, "diff", "--no-color", "--no-ext-diff", "--no-textconv", "--stat", base, p.Hash)
	if err != nil {
		return "", err
	}
	diff, err := g.Local(ctx, "diff", "--no-color", "--no-ext-diff", "--no-textconv", base, p.Hash)
	if err != nil {
		return "", err
	}
	short, err := g.Local(ctx, "log", "--no-color", "--format=%h %s", p.Hash, "--not", "--glob="+hostgit.RemoteRefs+"*")
	if err != nil {
		return "", err
	}
	total, err := g.Local(ctx, "diff", "--no-color", "--no-ext-diff", "--no-textconv", "--shortstat", base, p.Hash)
	if err != nil {
		return "", err
	}
	b.WriteString("\n== Commits ==\n")
	b.WriteString(sanitize.String(log))
	b.WriteString("\n== Files ==\n")
	b.WriteString(sanitize.String(stat))
	b.WriteString("\n== Diff ==\n")
	b.WriteString(sanitize.String(diff))
	writeRecap(&b, p.Branch, sanitize.String(short), sanitize.String(total), matching(names, CIPaths))
	return b.String(), nil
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
			fmt.Fprintf(b, "!!!   %s\n", sanitize.String(n))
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
