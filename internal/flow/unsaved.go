package flow

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"strikecamp/internal/config"
	"strikecamp/internal/host/hostgit"
	"strikecamp/internal/host/podman"
	"strikecamp/internal/sanitize"
	"strikecamp/internal/validate"
)

// unsavedScript runs in the dev container, in the workspace, with the
// remote's commits as arguments. It prints the number of commits that are
// on none of them, the number of stashes, then git status.
const unsavedScript = `
set -eu
export GIT_OPTIONAL_LOCKS=0
git rev-list --count --ignore-missing HEAD --branches --not "$@" 2>/dev/null || echo 0
git rev-list --walk-reflogs --count refs/stash 2>/dev/null || echo 0
git status --porcelain=v1 -z --untracked-files=normal
`

// unsaved is what's in the workspace but not on the remote. It is only for
// telling the user: the container reports it, so nothing is deleted on the
// strength of it (checkAll decides that).
type unsaved struct {
	commits, stashes int
	files            []string // "new src/a.go"
}

func parseUnsaved(out string) (unsaved, error) {
	var u unsaved
	f := strings.SplitN(out, "\n", 3)
	if len(f) != 3 {
		return u, errors.New("unexpected git output")
	}
	var err1, err2 error
	u.commits, err1 = strconv.Atoi(f[0])
	u.stashes, err2 = strconv.Atoi(f[1])
	if err1 != nil || err2 != nil {
		return u, errors.New("unexpected git output")
	}
	recs := strings.Split(f[2], "\x00")
	for i := 0; i < len(recs); i++ {
		r := recs[i]
		if len(r) < 4 {
			continue
		}
		what := "changed"
		switch {
		case r[:2] == "??" || r[0] == 'A':
			what = "new"
		case r[0] == 'D' || r[1] == 'D':
			what = "deleted"
		case r[0] == 'R' || r[0] == 'C':
			what = "renamed"
		}
		if r[0] == 'R' || r[0] == 'C' {
			i++ // the source path
		}
		u.files = append(u.files, what+" "+r[3:])
	}
	return u, nil
}

// unsavedFiles is how many files lines() names.
const unsavedFiles = 5

// lines describes the unsaved work, nil if there is none.
func (u unsaved) lines() []string {
	var parts []string
	for _, c := range []struct {
		n         int
		one, many string
	}{
		{len(u.files), "uncommitted file", "uncommitted files"},
		{u.commits, "commit not pushed", "commits not pushed"},
		{u.stashes, "stash", "stashes"},
	} {
		if c.n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", c.n, plural(c.n, c.one, c.many)))
		}
	}
	if len(parts) == 0 {
		return nil
	}
	out := []string{"UNSAVED WORK: " + strings.Join(parts, ", ")}
	// File names are the container's: one line each, no markup.
	clean := strings.NewReplacer("\n", " ", "\t", " ", "`", "'", "**", "*")
	for i, f := range u.files {
		if i == unsavedFiles {
			out = append(out, fmt.Sprintf("  and %d more", len(u.files)-i))
			break
		}
		out = append(out, "  "+clean.Replace(sanitize.String(f)))
	}
	return out
}

// unsavedTimeout bounds the look, which only informs.
const unsavedTimeout = 15 * time.Second

// unsaved asks the running dev container what isn't on the remote yet.
func (s *session) unsaved(ctx context.Context) (unsaved, error) {
	ctx, cancel := context.WithTimeout(ctx, unsavedTimeout)
	defer cancel()
	refs, err := s.g.Local(ctx, "for-each-ref", "--format=%(objectname)", hostgit.RemoteRefs)
	if err != nil {
		return unsaved{}, err
	}
	args := append([]string{"exec", "--workdir", config.Workspace}, s.execUser()...)
	args = append(args, s.p.ShellName(), "sh", "-c", unsavedScript, "unsaved")
	for _, h := range strings.Fields(refs) {
		if validate.IsHash(h) {
			args = append(args, h)
		}
	}
	out, err := podman.Run(ctx, args...)
	if err != nil {
		return unsaved{}, err
	}
	return parseUnsaved(out)
}
