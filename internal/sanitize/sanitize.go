// Package sanitize makes untrusted bytes safe to print to a terminal.
package sanitize

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// Text returns b with every terminal control code replaced by a visible
// escape. Only newline and tab pass through. Invalid UTF-8 becomes U+FFFD.
// C1 controls and Unicode bidi overrides (Trojan Source) are also escaped.
func Text(b []byte) string {
	var sb strings.Builder
	sb.Grow(len(b))
	for len(b) > 0 {
		r, size := utf8.DecodeRune(b)
		if r == utf8.RuneError && size == 1 {
			fmt.Fprintf(&sb, "\\x%02x", b[0])
			b = b[1:]
			continue
		}
		b = b[size:]
		if unsafe(r) {
			if r < 0x100 {
				fmt.Fprintf(&sb, "\\x%02x", r)
			} else {
				fmt.Fprintf(&sb, "\\u%04x", r)
			}
			continue
		}
		sb.WriteRune(r)
	}
	return sb.String()
}

// String is Text for strings.
func String(s string) string { return Text([]byte(s)) }

func unsafe(r rune) bool {
	switch {
	case r == '\n' || r == '\t':
		return false
	case r < 0x20, r == 0x7f, r >= 0x80 && r <= 0x9f:
		return true
	case r == 0x061c, r == 0x200e, r == 0x200f,
		r >= 0x202a && r <= 0x202e,
		r >= 0x2066 && r <= 0x2069,
		r == 0x2028, r == 0x2029, r == 0xfeff:
		return true
	}
	return false
}
