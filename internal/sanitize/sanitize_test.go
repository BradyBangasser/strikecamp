package sanitize

import (
	"strings"
	"testing"
)

func TestTextStripsControlCodes(t *testing.T) {
	in := "ok\x1b[2J\x1b]0;pwned\x07\r\x9b31m‮evil\xff\tend\n"
	out := Text([]byte(in))
	for _, bad := range []string{"\x1b", "\x07", "\r", "\u009b", "‮", "\xff"} {
		if strings.Contains(out, bad) {
			t.Fatalf("output still contains %q: %q", bad, out)
		}
	}
	if !strings.Contains(out, "\\x1b[2J") || !strings.Contains(out, "\\u202e") {
		t.Fatalf("escapes not made visible: %q", out)
	}
	if !strings.HasSuffix(out, "\tend\n") {
		t.Fatalf("tab/newline should pass: %q", out)
	}
}

func TestTextKeepsUnicode(t *testing.T) {
	if got := String("héllo 世界"); got != "héllo 世界" {
		t.Fatal(got)
	}
}
