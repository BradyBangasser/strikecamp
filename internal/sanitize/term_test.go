package sanitize

import (
	"bytes"
	"testing"
)

func filter(chunks ...string) (string, int64) {
	var b bytes.Buffer
	t := NewTerm(&b)
	for _, c := range chunks {
		t.Write([]byte(c))
	}
	return b.String(), t.Dropped()
}

func TestTermPassesNormalOutput(t *testing.T) {
	for _, s := range []string{
		"plain text\r\n\ttabs",
		"\x1b[1;31mred\x1b[0m",            // SGR
		"\x1b[2J\x1b[H\x1b[10;20H",        // clear, cursor
		"\x1b[?1049h\x1b[?1000h\x1b[?25l", // alt screen, mouse, cursor hide
		"\x1b(B\x1b)0\x1b7\x1b8\x1b=",     // charsets, save/restore, keypad
		"\x1b]0;my title\x07",             // title
		"héllo ✓ 日本 🎉  nbsp",
		"\x1b[6n", // cursor position query: response is harmless
	} {
		if got, n := filter(s); got != s || n != 0 {
			t.Errorf("%q -> %q (dropped %d)", s, got, n)
		}
	}
	// ST-terminated titles are passed BEL-terminated.
	if got, _ := filter("\x1b]2;t\x1b\\"); got != "\x1b]2;t\x07" {
		t.Errorf("%q", got)
	}
}

func TestTermDropsDangerousSequences(t *testing.T) {
	for _, s := range []string{
		"\x1b]52;c;aGVsbG8=\x07",                            // clipboard write
		"\x1b]52;c;?\x07",                                   // clipboard read
		"\x1b]8;;https://evil.example\x1b\\x\x1b]8;;\x1b\\", // hyperlink
		"\x1b]10;?\x07",                                     // color query
		"\x1b]777;notify;a;b\x07",                           // notification
		"\x1b]1337;File=inline=1:AAAA\x07",                  // iTerm file
		"\x1bP$qm\x1b\\",                                    // DECRQSS
		"\x1b_Gf=100;AAAA\x1b\\",                            // kitty graphics
		"\x1b[21t", "\x1b[3;0;0t", "\x1b[8;100;100t",        // window ops/reports
		"\x1b]0;title\x1b[31m\x07", // control chars in title
		"\xc2\x9b31m",              // UTF-8 encoded C1 CSI
		"\x9d0;x\x07",              // raw C1 OSC
	} {
		got, n := filter("a" + s + "b")
		if n == 0 || bytes.ContainsAny([]byte(got), "\x9b\x9d") || bytes.Contains([]byte(got), []byte("]52")) ||
			bytes.Contains([]byte(got), []byte("evil")) || bytes.Contains([]byte(got), []byte("\x1bP")) || bytes.Contains([]byte(got), []byte("t")) && s[len(s)-1] == 't' {
			t.Errorf("%q -> %q (dropped %d)", s, got, n)
		}
		if got[0] != 'a' || got[len(got)-1] != 'b' {
			t.Errorf("%q: surrounding text lost: %q", s, got)
		}
	}
}

func TestTermSplitWrites(t *testing.T) {
	got, n := filter("x\x1b]5", "2;c;aGk=", "\x07y\x1b[3", "1mz\xc2", "\x9b\xc2", "\xa0\xe6", "\x97\xa5")
	if got != "xy\x1b[31mz\xc2\xa0日" || n != 2 {
		t.Fatalf("%q dropped %d", got, n)
	}
}

func TestTermOversized(t *testing.T) {
	got, n := filter("\x1b]0;" + string(bytes.Repeat([]byte("a"), 5000)) + "\x07ok")
	if n == 0 || len(got) > 1000 {
		t.Fatalf("oversized title passed (%d bytes)", len(got))
	}
}
