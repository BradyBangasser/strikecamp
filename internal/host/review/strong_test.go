package review

import (
	"bytes"
	"strings"
	"testing"
)

func TestStrongSurvivesSanitizing(t *testing.T) {
	var out bytes.Buffer
	term := NewTerminal(strings.NewReader("x\n"), &out)
	term.st = Style{On: true}
	term.Banner("t", []string{"freed " + Strong("1.9 GiB") + " (podman)", "repo text \x1b[31mred"})
	got := out.String()
	if !strings.Contains(got, "\x1b[1m1.9 GiB\x1b[0m") || strings.Contains(got, "**") {
		t.Errorf("not bold: %q", got)
	}
	if strings.Contains(got, "\x1b[31m") {
		t.Errorf("repo text's color got through: %q", got)
	}
	out.Reset()
	if _, err := term.Ask("Type " + Strong("demo") + " to go on: "); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "\x1b[1mdemo\x1b[0m") {
		t.Errorf("prompt not bold: %q", out.String())
	}
	term.st = Style{}
	out.Reset()
	term.Info("a " + Strong("b") + " c ** d")
	if got := out.String(); !strings.Contains(got, "a b c ** d") {
		t.Errorf("plain: %q", got)
	}
}
