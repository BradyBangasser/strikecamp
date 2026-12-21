package review

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

func TestStepsWithoutTerminal(t *testing.T) {
	var out bytes.Buffer
	term := NewTerminal(strings.NewReader("y\n"), &out)
	a := term.Step("Fetching \x1b]52;c;evil\x07remote")
	a.Detail("progress")
	term.Say("a note")
	a.DoneWith("3 files", nil)
	term.Step("Starting proxy").Done(errors.New("boom"))
	ok, _ := term.Confirm("Continue?", false)
	term.Warn("careful")
	got := out.String()
	for _, want := range []string{"a note\n", `  ✓ Fetching \x1b]52;c;evil\x07remote  3 files` + "\n", "  ✗ Starting proxy\n", "? Continue? [y/N] ", "  ! careful\n"} {
		if !strings.Contains(got, want) {
			t.Errorf("output lacks %q:\n%q", want, got)
		}
	}
	if !ok || strings.Contains(got, "\x1b") || strings.Contains(got, "⠋") {
		t.Errorf("escape codes or spinner without a terminal:\n%q", got)
	}
}

func TestColorReview(t *testing.T) {
	term := &Terminal{st: Style{On: true}}
	r := "Push to:  x\n\n!!! WARNING: CI\n== Diff ==\n+added\n-removed\n@@ -1 +1 @@\n== Files ==\n+notdiff\n"
	got := term.colorReview(r)
	for _, want := range []string{"\x1b[1;31m!!! WARNING: CI\x1b[0m", "\x1b[32m+added\x1b[0m", "\x1b[31m-removed\x1b[0m", "\x1b[36m@@ -1 +1 @@\x1b[0m"} {
		if !strings.Contains(got, want) {
			t.Errorf("lacks %q in %q", want, got)
		}
	}
	if strings.Contains(got, "\x1b[32m+notdiff") {
		t.Error("colored a + line outside the diff")
	}
	if (&Terminal{}).colorReview(r) != r {
		t.Error("colored with color off")
	}
}
