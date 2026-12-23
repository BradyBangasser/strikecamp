package review

import (
	"strings"
	"unicode/utf8"
)

// Camp marks up its own messages: `camp open x` is a command to type (bold
// cyan) and **x** is strong (bold). The markers survive sanitizing, so
// they work in lines that also carry repo text, which can at most make
// itself bold. Without color the markers are dropped.

// Codes for Rich's base style.
const (
	Plain     = ""
	DimCode   = "2"
	YellowOn  = "33"
	codeCmd   = "1;36"
	codeBold  = "1"
	cmdMark   = "`"
	boldMark  = "**"
	clipNever = 1 << 30
)

type span struct{ text, code string }

// spans splits s at its paired markers; an unpaired one stays as text.
func spans(s, base string) []span {
	var out []span
	add := func(text, code string) {
		if text != "" {
			out = append(out, span{text, code})
		}
	}
	strong := codeBold
	if base != "" && base != DimCode { // dim and bold cancel each other
		strong = base + ";" + codeBold
	}
	for {
		i, mark, code := len(s), "", ""
		if j := strings.Index(s, cmdMark); j >= 0 {
			i, mark, code = j, cmdMark, codeCmd
		}
		if j := strings.Index(s, boldMark); j >= 0 && j < i {
			i, mark, code = j, boldMark, strong
		}
		if mark == "" {
			add(s, base)
			return out
		}
		rest := s[i+len(mark):]
		n := strings.Index(rest, mark)
		if n <= 0 || strings.Contains(rest[:n], "\n") {
			add(s[:i+len(mark)], base)
			s = rest
			continue
		}
		add(s[:i], base)
		add(rest[:n], code)
		s = rest[n+len(mark):]
	}
}

// Rich renders camp's markers in s, with everything else in the base style.
func (s Style) Rich(text, base string) string { return s.richClip(text, base, clipNever) }

// richClip is Rich cut to n visible columns.
func (s Style) richClip(text, base string, n int) string {
	var b strings.Builder
	sp := spans(text, base)
	total := 0
	for _, p := range sp {
		total += utf8.RuneCountInString(p.text)
	}
	left := n
	for _, p := range sp {
		t := p.text
		if total > n { // the last column is for the …
			if r := []rune(t); len(r) >= left {
				b.WriteString(s.wrapIf(p.code, string(r[:max(0, left-1)])+"…"))
				break
			}
		}
		left -= utf8.RuneCountInString(t)
		b.WriteString(s.wrapIf(p.code, t))
	}
	return b.String()
}

func (s Style) wrapIf(code, text string) string {
	if code == "" {
		return text
	}
	return s.wrap(code, text)
}
