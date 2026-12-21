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
		b.WriteString("    " + bar + " " + clip(sanitize.String(l), w) + "\n")
	}
	b.WriteString("\n")
	t.write(b.String())
}

// RenderSummary is what the dev shell prints when it starts, on a cleared
// screen: a title line, the summary (if any), then lines (ports, VS Code,
// how to leave), styled with st and fit to width.
func RenderSummary(st Style, width int, title, ref string, s *hostgit.Summary, lines []string) string {
	var b strings.Builder
	head := "  " + st.Green("●") + " " + st.Bold(sanitize.String(title))
	if ref != "" {
		head += "  " + st.Dim(sanitize.String(ref))
	}
	b.WriteString(head + "\n")
	bar := st.Dim("│")
	if s != nil {
		for _, l := range SummaryLines(st, width-4, s) {
			b.WriteString("  " + bar + " " + l + "\n")
		}
		if len(lines) > 0 {
			b.WriteString("  " + bar + "\n")
		}
	}
	for _, l := range lines {
		b.WriteString("  " + bar + " " + st.Dim(clip(sanitize.String(l), width-4)) + "\n")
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
	if len(s.Top) > 0 {
		var parts []string
		used := 0
		for i, e := range s.Top {
			e = sanitize.String(e)
			n := utf8.RuneCountInString(e) + 2
			if i < len(s.Top)-1 && used+n > w-12 { // leave room for "+N more"
				parts = append(parts, st.Dim(fmt.Sprintf("+%d more", len(s.Top)-i)))
				break
			}
			used += n
			if strings.HasSuffix(e, "/") {
				e = st.Cyan(e)
			}
			parts = append(parts, e)
		}
		out = append(out, strings.Join(parts, "  "))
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
