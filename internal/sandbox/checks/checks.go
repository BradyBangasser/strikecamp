// Package checks holds the script done runs in a fresh, read-only, offline
// container, and the host-side parser and evaluation of its report. The
// report is untrusted: any malformation, missing section or failed command
// is an error ("unclear"), never "clean".
package checks

import (
	"bytes"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"strikecamp/internal/validate"
)

// Kind classifies a problem so the exit flow knows what it can fix.
type Kind int

const (
	Other    Kind = iota
	Dirty         // uncommitted, staged, untracked or hidden changes
	Ignored       // git-ignored files
	Stash         // stash entries
	Unpushed      // commits not on the remote
	Data          // non-empty data volume
)

// Problem is one reason not to delete.
type Problem struct {
	Kind   Kind
	Msg    string
	Volume string // for Data
}

// Problems is a list of problems.
type Problems []Problem

// Messages returns each problem's message.
func (ps Problems) Messages() []string {
	out := make([]string, len(ps))
	for i, p := range ps {
		out[i] = p.Msg
	}
	return out
}

// Has reports whether any problem is of kind k.
func (ps Problems) Has(k Kind) bool {
	for _, p := range ps {
		if p.Kind == k {
			return true
		}
	}
	return false
}

// Ref is a ref name and the object it points at.
type Ref struct {
	Hash string
	Name string
}

// Report is the evaluated state of a work volume. Refs must still be compared
// with the remote by the host.
type Report struct {
	Problems Problems
	Refs     []Ref
}

// Script runs in a fresh container from the project's pinned image,
// with the work volume mounted read-only and no network.
//
// The repo's own .git/config is hostile: it can define filters, fsmonitor,
// pagers or status settings that hide changes or run code. So git never reads
// it. The script builds a shadow GIT_DIR in /tmp with a config we write,
// a copy of HEAD and the index, and read-only links to objects and refs.
// Hooks, filters, info/attributes and every other repo setting are absent.
// A second status against a fresh index built from HEAD compares file
// content, so stat tricks (assume-unchanged, skip-worktree, restored mtimes)
// cannot hide edits.
//
// Output is a sequence of sections: "@@<name> <rc> <len>\n" + <len> bytes.
const Script = `
set -u
export GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null GIT_OPTIONAL_LOCKS=0 \
  GIT_NO_REPLACE_OBJECTS=1 HOME=/tmp LC_ALL=C GIT_PAGER=cat GIT_TERMINAL_PROMPT=0 GIT_ATTR_NOSYSTEM=1
sec() {
  name=$1; shift
  "$@" >/tmp/out 2>/tmp/err; rc=$?
  printf '@@%s %d %d\n' "$name" "$rc" "$(wc -c </tmp/out)"
  cat /tmp/out
}
G() {
  git -c core.fsmonitor=false -c core.hooksPath=/dev/null -c core.untrackedCache=false \
      -c core.ignoreStat=false -c core.checkStat=default -c core.trustctime=true \
      -c core.sparseCheckout=false -c core.quotePath=false -c safe.directory='*' \
      -c status.showUntrackedFiles=all -c core.autocrlf=false "$@"
}
sec entries find /work -mindepth 1 -maxdepth 1 -printf '%f\0'
if [ ! -e /work/repo ] && [ ! -L /work/repo ]; then exit 0; fi
R=/work/repo
SRC=$R/.git
sec repotype stat -c '%F' "$R" "$SRC"
sec flags sh -c 'for f in objects/info/alternates info/grafts shallow worktrees modules commondir; do
  if [ -e "$1/$f" ]; then printf "%s\n" "$f"; fi; done
  if [ -e "$2/.gitmodules" ]; then echo .gitmodules; fi
  git config --file "$1/config" --name-only --get-regexp "^extensions\." | grep -vx extensions.objectformat | sed "s/^/config:/"
  exit 0' flags "$SRC" "$R"
# Shadow GIT_DIR: nothing from the repo's config, hooks or info/attributes.
D=/tmp/gitdir
mkdir -p "$D/info"
fmt=$(git config --file "$SRC/config" --get extensions.objectformat || echo sha1)
if [ "$fmt" = sha1 ]; then
  printf '[core]\n\trepositoryformatversion = 0\n\tbare = false\n' > "$D/config"
else
  printf '[core]\n\trepositoryformatversion = 1\n\tbare = false\n[extensions]\n\tobjectformat = %s\n' "$fmt" > "$D/config"
fi
cp "$SRC/HEAD" "$D/HEAD"
if [ -e "$SRC/index" ]; then cp "$SRC/index" "$D/index"; fi
ln -s "$SRC/objects" "$D/objects"
ln -s "$SRC/refs" "$D/refs"
if [ -e "$SRC/packed-refs" ]; then ln -s "$SRC/packed-refs" "$D/packed-refs"; fi
if [ -f "$SRC/info/exclude" ]; then cp "$SRC/info/exclude" "$D/info/exclude"; fi
export GIT_DIR="$D" GIT_WORK_TREE="$R"
sec status G status --porcelain=v1 -z --untracked-files=all --ignored=matching --ignore-submodules=none
sec lsfiles G ls-files -v -z
sec stage G ls-files -s -z
sec refs G for-each-ref --format='%(objectname) %(refname)'
sec head G rev-parse --verify -q HEAD
sec fresh sh -c 'export GIT_INDEX_FILE=/tmp/fresh-index
  git -c safe.directory="*" read-tree HEAD || exit 3
  git -c core.fsmonitor=false -c core.untrackedCache=false -c safe.directory="*" \
    -c core.autocrlf=false -c core.quotePath=false status --porcelain=v1 -z --untracked-files=no'
`

// DataScript lists data volumes (mounted under /data) that are not empty.
const DataScript = `
for d in /data/*; do
  [ -d "$d" ] || continue
  if [ -n "$(find "$d" -mindepth 1 -print -quit)" ]; then printf '%s\n' "${d#/data/}"; fi
done
`

type Section struct {
	rc   int
	data []byte
}

// ParseSections parses Script output. Any malformation is an error:
// done treats an unparseable report as unclear and refuses.
func ParseSections(b []byte) (map[string]Section, error) {
	out := map[string]Section{}
	for len(b) > 0 {
		nl := bytes.IndexByte(b, '\n')
		if nl < 0 || !bytes.HasPrefix(b, []byte("@@")) {
			return nil, fmt.Errorf("malformed check report")
		}
		f := strings.Fields(string(b[2:nl]))
		if len(f) != 3 {
			return nil, fmt.Errorf("malformed section header")
		}
		rc, err1 := strconv.Atoi(f[1])
		n, err2 := strconv.Atoi(f[2])
		if err1 != nil || err2 != nil || n < 0 || nl+1+n > len(b) {
			return nil, fmt.Errorf("malformed section %q", f[0])
		}
		if _, dup := out[f[0]]; dup {
			return nil, fmt.Errorf("duplicate section %q", f[0])
		}
		out[f[0]] = Section{rc: rc, data: b[nl+1 : nl+1+n]}
		b = b[nl+1+n:]
	}
	return out, nil
}

// statusEntry is one record from git status --porcelain=v1 -z.
type statusEntry struct {
	xy   string
	path string
}

func parseStatus(b []byte) ([]statusEntry, error) {
	var out []statusEntry
	recs := strings.Split(string(b), "\x00")
	if len(recs) > 0 && recs[len(recs)-1] == "" {
		recs = recs[:len(recs)-1]
	}
	for i := 0; i < len(recs); i++ {
		r := recs[i]
		if len(r) < 4 || r[2] != ' ' {
			return nil, fmt.Errorf("malformed status record")
		}
		e := statusEntry{xy: r[:2], path: r[3:]}
		out = append(out, e)
		if e.xy[0] == 'R' || e.xy[0] == 'C' {
			i++ // skip the rename/copy source path
			if i >= len(recs) {
				return nil, fmt.Errorf("malformed rename record")
			}
		}
	}
	return out, nil
}

func splitNul(b []byte) []string {
	s := strings.Split(string(b), "\x00")
	if len(s) > 0 && s[len(s)-1] == "" {
		s = s[:len(s)-1]
	}
	return s
}

// ParseRefs parses "<hash> <refname>" lines.
func ParseRefs(b []byte) ([]Ref, error) {
	var out []Ref
	for _, line := range strings.Split(strings.TrimRight(string(b), "\n"), "\n") {
		if line == "" {
			continue
		}
		h, n, ok := strings.Cut(line, " ")
		if !ok || !validate.IsHash(h) || n == "" {
			return nil, fmt.Errorf("malformed ref line")
		}
		out = append(out, Ref{h, n})
	}
	return out, nil
}

// Evaluate turns the check container's report into problems. Missing or
// failed sections are errors (unclear), never "clean".
func Evaluate(secs map[string]Section, discardIgnored bool) (*Report, error) {
	rep := &Report{}
	need := func(name string) (Section, error) {
		s, ok := secs[name]
		if !ok {
			return s, fmt.Errorf("check report is missing %q", name)
		}
		if s.rc != 0 {
			return s, fmt.Errorf("check %q failed (exit %d)", name, s.rc)
		}
		return s, nil
	}
	entries, err := need("entries")
	if err != nil {
		return nil, err
	}
	names := splitNul(entries.data)
	hasRepo := false
	for _, n := range names {
		if n == "repo" {
			hasRepo = true
			continue
		}
		rep.Problems = append(rep.Problems, Problem{Msg: fmt.Sprintf("file outside the repo in the work volume: /work/%s", n)})
	}
	if !hasRepo {
		if len(secs) != 1 {
			return nil, errors.New("check report has repo sections but no repo")
		}
		return rep, nil
	}
	rt, err := need("repotype")
	if err != nil {
		return nil, err
	}
	if string(rt.data) != "directory\ndirectory\n" {
		return nil, fmt.Errorf("/work/repo or its .git is not a plain directory: %q", rt.data)
	}
	flags, err := need("flags")
	if err != nil {
		return nil, err
	}
	for _, f := range strings.Fields(string(flags.data)) {
		return nil, fmt.Errorf("repo uses %s, which done cannot verify safely", f)
	}

	status, err := need("status")
	if err != nil {
		return nil, err
	}
	ents, err := parseStatus(status.data)
	if err != nil {
		return nil, err
	}
	for _, e := range ents {
		switch e.xy {
		case "??":
			rep.Problems = append(rep.Problems, Problem{Kind: Dirty, Msg: "untracked file: " + e.path})
		case "!!":
			if !discardIgnored {
				rep.Problems = append(rep.Problems, Problem{Kind: Ignored, Msg: "ignored file: " + e.path})
			}
		default:
			rep.Problems = append(rep.Problems, Problem{Kind: Dirty, Msg: fmt.Sprintf("uncommitted change (%s): %s", e.xy, e.path)})
		}
	}

	ls, err := need("lsfiles")
	if err != nil {
		return nil, err
	}
	for _, r := range splitNul(ls.data) {
		if len(r) < 3 {
			return nil, errors.New("malformed ls-files record")
		}
		tag := r[0]
		if tag == 'S' || (tag >= 'a' && tag <= 'z') {
			rep.Problems = append(rep.Problems, Problem{Kind: Dirty, Msg: "file hidden from git status (assume-unchanged/skip-worktree): " + r[2:]})
		}
	}
	stage, err := need("stage")
	if err != nil {
		return nil, err
	}
	for _, r := range splitNul(stage.data) {
		if strings.HasPrefix(r, "160000 ") {
			return nil, errors.New("repo has submodules, which done cannot verify")
		}
	}

	refs, err := need("refs")
	if err != nil {
		return nil, err
	}
	if rep.Refs, err = ParseRefs(refs.data); err != nil {
		return nil, err
	}
	for _, r := range rep.Refs {
		if r.Name == "refs/stash" {
			rep.Problems = append(rep.Problems, Problem{Kind: Stash, Msg: "stashed changes exist (git stash list)"})
		}
	}
	head, ok := secs["head"]
	if !ok {
		return nil, errors.New("check report is missing \"head\"")
	}
	hh := strings.TrimSpace(string(head.data))
	switch {
	case head.rc == 0 && validate.IsHash(hh):
		rep.Refs = append(rep.Refs, Ref{hh, "HEAD"})
	case head.rc == 1 && hh == "" && len(rep.Refs) == 0:
		// Unborn HEAD in a repo with no refs at all: nothing committed.
	default:
		return nil, errors.New("could not read HEAD")
	}

	if len(rep.Refs) > 0 {
		fresh, err := need("fresh")
		if err != nil {
			return nil, err
		}
		fe, err := parseStatus(fresh.data)
		if err != nil {
			return nil, err
		}
		for _, e := range fe {
			rep.Problems = append(rep.Problems, Problem{Kind: Dirty, Msg: fmt.Sprintf("file differs from HEAD by content (%s): %s", e.xy, e.path)})
		}
	}
	return rep, nil
}
