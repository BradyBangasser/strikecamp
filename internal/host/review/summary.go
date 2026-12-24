package review

import (
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"strikecamp/internal/host/hostgit"
	"strikecamp/internal/sanitize"
)

// Ready prints the "project is ready" banner: title, ref, and the given
// lines (ports, how to leave). With s it also shows the summary (tests,
// and when there's no shell to show it in).
func (t *Terminal) Ready(title, ref string, s *hostgit.Summary, lines []string) {
	w := t.width() - 6
	var b strings.Builder
	head := "\n  " + t.st.Green("●") + " " + t.st.Bold(t.st.Green(sanitize.String(title)))
	if ref != "" {
		head += "  " + t.st.Dim(sanitize.String(ref))
	}
	b.WriteString(head + "\n")
	bar := t.st.Dim("│")
	if s != nil {
		for _, l := range SummaryLines(t.st, w, s) {
			b.WriteString("    " + bar + " " + l + "\n")
		}
		if len(lines) > 0 {
			b.WriteString("    " + bar + "\n")
		}
	}
	for _, l := range lines {
		b.WriteString("    " + bar + " " + t.st.richClip(sanitize.String(l), Plain, w) + "\n")
	}
	b.WriteString("\n")
	t.write(b.String())
}

// RenderSummary is what the dev shell prints when it starts, on a cleared
// screen: a title line, the summary (if any), then lines (ports, VS Code,
// how to leave), styled with st and fit to width. warn (unsaved work) comes
// last, next to the prompt, highlighted.
func RenderSummary(st Style, width int, title, ref string, s *hostgit.Summary, lines, warn []string) string {
	var b strings.Builder
	head := "  " + st.Green("●") + " " + st.Bold(sanitize.String(title))
	if ref != "" {
		head += "  " + st.Dim(sanitize.String(ref))
	}
	b.WriteString(head + "\n")
	bar := st.Dim("│")
	if s != nil {
		for _, l := range SummaryLines(st, width-4, s) {
			b.WriteString(strings.TrimRight("  "+bar+" "+l, " ") + "\n")
		}
		if len(lines) > 0 {
			b.WriteString("  " + bar + "\n")
		}
	}
	for _, l := range lines {
		b.WriteString("  " + bar + " " + st.richClip(sanitize.String(l), DimCode, width-4) + "\n")
	}
	if len(warn) > 0 {
		b.WriteString("\n")
	}
	for i, l := range warn {
		l = clip(sanitize.String(l), width-4)
		if i == 0 {
			b.WriteString("  " + st.BoldYellow("! "+l) + "\n")
		} else {
			b.WriteString("    " + st.Yellow(l) + "\n")
		}
	}
	return b.String()
}

// SummaryLines renders the summary in at most 2+len(Commits) lines: size
// and languages, top-level entries, recent commits. Repo text is
// sanitized and every line cut to w.
func SummaryLines(st Style, w int, s *hostgit.Summary) []string {
	var out []string
	size := fmt.Sprintf("%s %s · %s %s", count(s.Files), plural(s.Files, "file", "files"), count(s.Lines), plural(s.Lines, "line", "lines"))
	if s.Approx {
		size += "+"
	}
	var langs []string
	for _, l := range s.Langs {
		if len(langs) == 3 || s.Lines == 0 {
			break
		}
		pct := l.Lines * 100 / s.Lines
		if pct < 2 {
			break
		}
		langs = append(langs, fmt.Sprintf("%s %d%%", sanitize.String(l.Name), pct))
	}
	text := size
	if len(langs) > 0 {
		text += "   " + strings.Join(langs, " · ")
	}
	out = append(out, clip(text, w))
	out = append(out, treeLines(st, w, s)...)
	if len(s.Commits) > 0 && len(s.Top) > 0 {
		out = append(out, "")
	}
	for _, c := range s.Commits {
		when := ago(time.Since(c.When))
		subject := clip(sanitize.String(c.Subject), max(10, w-len(c.Hash)-len(when)-utf8.RuneCountInString(c.Author)-8))
		out = append(out, st.Yellow(sanitize.String(c.Hash))+"  "+st.Dim(fmt.Sprintf("%-7s", when))+" "+subject+st.Dim(" · "+sanitize.String(c.Author)))
	}
	return out
}

// Width is the terminal's width in columns (80 if unknown).
func (t *Terminal) Width() int { return t.width() }

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// count prints 18320 as 18.3k.
func count(n int) string {
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1e6)
	case n >= 10_000:
		return fmt.Sprintf("%dk", n/1000)
	case n >= 1000:
		return fmt.Sprintf("%.1fk", float64(n)/1000)
	}
	return fmt.Sprint(n)
}

// ago prints a duration like "3h ago".
func ago(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	case d < 14*24*time.Hour:
		return fmt.Sprintf("%dd ago", int(d.Hours()/24))
	case d < 60*24*time.Hour:
		return fmt.Sprintf("%dw ago", int(d.Hours()/24/7))
	case d < 365*24*time.Hour:
		return fmt.Sprintf("%dmo ago", int(d.Hours()/24/30))
	}
	return fmt.Sprintf("%dy ago", int(d.Hours()/24/365))
}

// treeMaxDirs is how many root folders the tree shows.
const treeMaxDirs = 6

// treeLines draws the root of the repo as a small tree: the biggest
// folders, each with a bar for its share of the lines, its file count and
// main language, then the root's files on one line.
func treeLines(st Style, w int, s *hostgit.Summary) []string {
	var files []string
	for _, e := range s.Top {
		if !strings.HasSuffix(e, "/") {
			files = append(files, sanitize.String(e))
		}
	}
	dirs := s.Dirs
	more := 0
	if len(dirs) > treeMaxDirs {
		dirs, more = dirs[:treeMaxDirs], len(dirs)-treeMaxDirs
	}
	nameW, maxLines, maxFiles := 0, 0, 0
	for _, d := range dirs {
		nameW = max(nameW, min(utf8.RuneCountInString(sanitize.String(d.Name))+1, 18))
		maxLines, maxFiles = max(maxLines, d.Lines), max(maxFiles, d.Files)
	}
	rows := len(dirs)
	if more > 0 {
		rows++
	}
	if len(files) > 0 {
		rows++
	}
	var out []string
	branch := func() string {
		rows--
		if rows == 0 {
			return st.Dim("└─ ")
		}
		return st.Dim("├─ ")
	}
	for _, d := range dirs {
		name := clip(sanitize.String(d.Name), nameW-1) + "/"
		share, of := d.Lines, maxLines
		if maxLines == 0 {
			share, of = d.Files, maxFiles
		}
		line := branch() + st.Cyan(name) + strings.Repeat(" ", nameW-utf8.RuneCountInString(name)) + "  " +
			st.Green(bar(share, of, 10)) + "  " + st.Dim(fmt.Sprintf("%5s %s", count(d.Files), plural(d.Files, "file ", "files")))
		if d.Lang != "" {
			line += st.Dim(" · " + sanitize.String(d.Lang))
		}
		out = append(out, line)
	}
	if more > 0 {
		out = append(out, branch()+st.Dim(fmt.Sprintf("+%d more %s", more, plural(more, "folder", "folders"))))
	}
	if len(files) > 0 {
		line, used := branch(), 3
		for i, f := range files {
			n := utf8.RuneCountInString(f) + 2
			if i < len(files)-1 && used+n > w-10 {
				line += st.Dim(fmt.Sprintf("+%d more", len(files)-i))
				break
			}
			line += f + "  "
			used += n
		}
		out = append(out, strings.TrimRight(line, " "))
	}
	return out
}

// bar is n/of as a bar of width cells (eighths of a cell), at least a
// sliver for anything above zero, padded to width.
func bar(n, of, width int) string {
	if of <= 0 {
		return strings.Repeat(" ", width)
	}
	eighths := n * width * 8 / of
	if n > 0 && eighths == 0 {
		eighths = 1
	}
	b := strings.Repeat("█", eighths/8)
	if r := eighths % 8; r > 0 {
		b += string([]rune("▏▎▍▌▋▊▉")[r-1])
	}
	return b + strings.Repeat(" ", width-utf8.RuneCountInString(b))
}
