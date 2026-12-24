package review

import (
	"slices"
	"strings"

	"strikecamp/internal/sanitize"
)

// File is one changed file in a Report. Its strings are sanitized.
type File struct {
	Name    string
	Old     string // the previous name of a renamed or copied file
	Status  byte   // git's letter: A, M, D, R, C or T
	Added   int
	Removed int
	Binary  bool
	CI      bool // under CIPaths
	Config  bool // under ConfigPaths
	Patch   string
}

type change struct {
	status    byte
	old, name string // raw, as git has them
}

// parseStatus reads git diff --name-status -z.
func parseStatus(s string) []change {
	f := strings.Split(strings.TrimSuffix(s, "\x00"), "\x00")
	var out []change
	for i := 0; i+1 < len(f) && f[i] != ""; i += 2 {
		c := change{status: f[i][0], name: f[i+1]}
		if (c.status == 'R' || c.status == 'C') && i+2 < len(f) {
			c.old, c.name = f[i+1], f[i+2]
			i++
		}
		out = append(out, c)
	}
	return out
}

// splitFiles gives each change its part of the diff, CI and config files
// first. It returns nil unless the two match exactly, so that the viewer
// never shows a diff under the wrong name or leaves one out.
func splitFiles(changed []change, diff string) []File {
	// Lines of content start with space, + or -, so only git's own headers
	// match.
	const header = "diff --git "
	var parts []string
	for diff != "" {
		if !strings.HasPrefix(diff, header) {
			return nil
		}
		n := strings.Index(diff, "\n"+header)
		if n < 0 {
			n = len(diff) - 1
		}
		parts, diff = append(parts, diff[:n+1]), diff[n+1:]
	}
	var out []File
	for _, c := range changed {
		n := 1
		if c.status == 'T' { // a type change is a removal and an addition
			n = 2
		}
		if len(parts) < n {
			return nil
		}
		patch := strings.Join(parts[:n], "")
		parts = parts[n:]
		names := c.name
		if c.old != "" {
			names = c.old + "\x00" + c.name
		}
		f := File{Name: oneLine(c.name), Status: c.status, Patch: sanitize.String(patch),
			CI: len(matching(names, CIPaths)) > 0, Config: len(matching(names, ConfigPaths)) > 0}
		if c.old != "" {
			f.Old = oneLine(c.old)
		}
		f.count(patch)
		out = append(out, f)
	}
	if len(parts) > 0 {
		return nil
	}
	rank := func(f File) int {
		switch {
		case f.CI:
			return 0
		case f.Config:
			return 1
		}
		return 2
	}
	slices.SortStableFunc(out, func(a, b File) int { return rank(a) - rank(b) })
	return out
}

// count counts the lines added and removed, which only hunks have.
func (f *File) count(patch string) {
	hunk := false
	for _, l := range strings.Split(patch, "\n") {
		switch {
		case strings.HasPrefix(l, "diff --git "):
			hunk = false
		case strings.HasPrefix(l, "@@"):
			hunk = true
		case !hunk && (strings.HasPrefix(l, "Binary files ") || l == "GIT binary patch"):
			f.Binary = true
		case hunk && strings.HasPrefix(l, "+"):
			f.Added++
		case hunk && strings.HasPrefix(l, "-"):
			f.Removed++
		}
	}
}

// oneLine sanitizes a file name, which may hold newlines and tabs, so it
// can't pose as other lines of the review.
func oneLine(s string) string {
	return strings.NewReplacer("\n", `\x0a`, "\t", `\x09`).Replace(sanitize.String(s))
}
