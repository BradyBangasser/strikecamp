//go:build linux

package review

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestPick(t *testing.T) {
	m, s := openPTY(t)
	out := drain(m)
	term := NewTerminal(s, s)
	items := []MenuItem{{Key: "go", Note: "language"}, {Key: "jq", Note: "JSON"}, {Key: "claude", Note: "AI agent"}, {Key: "quiz", Note: "x"}}
	pkg := func(s string) bool { return !strings.Contains(s, "!") }
	pick := func(keys string, on []string) string {
		t.Helper()
		go func() { time.Sleep(50 * time.Millisecond); m.Write([]byte(keys)) }()
		got, err := term.Pick("  ", items, on, pkg)
		if err != nil {
			return err.Error()
		}
		return fmt.Sprint(got)
	}
	for _, c := range []struct {
		keys string
		on   []string
		want string
	}{
		{"\r", nil, "[]"},
		{"\r", []string{"jq", "cowsay"}, "[jq cowsay]"}, // what's on stays, also a package not on the list
		{"jq \r", nil, "[jq]"},                          // j and q are text here, not movement or quit
		{"cla go \r", nil, "[go claude]"},               // a tick clears the search
		{"agent \r", nil, "[claude]"},                   // found by its description
		{"cowsay \r", nil, "[cowsay]"},                  // any package name
		{"no! \r", nil, "[]"},                           // not a package name
		{"\x1b[B \x1b[A \r", nil, "[go jq]"},            // arrows
		{"jqx\x7f \r", []string{"jq"}, "[]"},            // backspace; space unticks
		{"go\r", nil, "[]"},                             // Enter accepts without ticking the search
		{"go \x03", nil, ErrCancelled.Error()},
	} {
		if got := pick(c.keys, c.on); got != c.want {
			t.Errorf("%q on %v: %s, want %s", c.keys, c.on, got, c.want)
		}
	}
	time.Sleep(50 * time.Millisecond)
	if o := out.String(); !strings.Contains(o, "picked: ") || !strings.HasSuffix(o, "\x1b[?25h") {
		t.Errorf("drawing: %q", o)
	}
}

// Every line fits the terminal: a wrapped one would break redrawing.
func TestPickFits(t *testing.T) {
	var items []MenuItem
	for i := range 40 {
		items = append(items, MenuItem{Key: fmt.Sprintf("tool%d", i), Note: strings.Repeat("long ", 40)})
	}
	p := &picker{items: items, ticked: map[string]bool{}}
	for _, it := range items {
		p.ticked[it.Key] = true
	}
	p.filter()
	p.cur = 39
	lines := p.render(Style{}, "  ", 60, 10)
	if len(lines) != 13 || !strings.Contains(strings.Join(lines, "\n"), "tool39") {
		t.Errorf("%d lines:\n%s", len(lines), strings.Join(lines, "\n"))
	}
	for _, l := range lines {
		if n := len([]rune(l)); n > 60 {
			t.Errorf("%d columns: %q", n, l)
		}
	}
}

func TestSecret(t *testing.T) {
	m, s := openPTY(t)
	out := drain(m)
	term := NewTerminal(s, s)
	send := func(k string) { go func() { time.Sleep(50 * time.Millisecond); m.Write([]byte(k)) }() }
	send(" hush-hush \n")
	if got, err := term.Secret("Token: "); got != "hush-hush" || err != nil {
		t.Errorf("%q %v", got, err)
	}
	send("half\x03")
	if got, err := term.Secret("Token: "); got != "" || err != ErrCancelled {
		t.Errorf("Ctrl-C: %q %v", got, err)
	}
	send("shown\n")
	if got, _ := term.Ask(""); got != "shown" {
		t.Errorf("after: %q", got)
	}
	time.Sleep(50 * time.Millisecond)
	if o := out.String(); strings.Contains(o, "hush") || !strings.Contains(o, "shown") {
		t.Errorf("echo: %q", o)
	}
}
