package review

import (
	"bytes"
	"strings"
	"testing"
)

func TestRich(t *testing.T) {
	on := Style{On: true}
	for _, c := range []struct{ in, base, color, plain string }{
		{"run `camp open x` first", Plain, "run \x1b[1;36mcamp open x\x1b[0m first", "run camp open x first"},
		{"a `b` c", DimCode, "\x1b[2ma \x1b[0m\x1b[1;36mb\x1b[0m\x1b[2m c\x1b[0m", "a b c"},
		{"one ` and ** alone", Plain, "one ` and ** alone", "one ` and ** alone"},
		{"**x** `y`", Plain, "\x1b[1mx\x1b[0m \x1b[1;36my\x1b[0m", "x y"},
	} {
		if got := on.Rich(c.in, c.base); got != c.color {
			t.Errorf("%q: %q", c.in, got)
		}
		if got := (Style{}).Rich(c.in, c.base); got != c.plain {
			t.Errorf("%q plain: %q", c.in, got)
		}
	}
	// Clipping counts what's visible and never leaves a marker behind.
	if got := (Style{}).richClip("ab `cdef` gh", Plain, 6); got != "ab cd…" {
		t.Errorf("clip: %q", got)
	}
	if got := (Style{}).richClip("ab `cd` e", Plain, 7); got != "ab cd e" {
		t.Errorf("clip of a line that fits: %q", got)
	}
}

// Every way camp prints a message shows its commands in bold.
func TestCommandsAreBoldEverywhere(t *testing.T) {
	const msg, want = "see `camp open x` now", "\x1b[1;36mcamp open x\x1b[0m"
	st := Style{On: true}
	for name, f := range map[string]func(*Terminal){
		"info":    func(t *Terminal) { t.Info(msg) },
		"warn":    func(t *Terminal) { t.Warn(msg) },
		"say":     func(t *Terminal) { t.Say(msg) },
		"banner":  func(t *Terminal) { t.Banner("t", []string{msg}) },
		"ready":   func(t *Terminal) { t.Ready("t", "", nil, []string{msg}) },
		"confirm": func(t *Terminal) { t.Confirm(msg, true) },
		"step":    func(t *Terminal) { t.Step("s").DoneWith(msg, nil) },
		"summary": func(t *Terminal) { t.write(RenderSummary(st, 80, "t", "", nil, []string{msg}, nil)) },
	} {
		var b bytes.Buffer
		term := NewTerminal(strings.NewReader("\n"), &b)
		term.st = st
		f(term)
		if o := b.String(); !strings.Contains(o, want) || strings.Contains(o, "`") {
			t.Errorf("%s: %q", name, o)
		}
	}
}
