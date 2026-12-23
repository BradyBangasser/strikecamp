package main

import (
	"bytes"
	"strings"
	"testing"

	"strikecamp/internal/host/review"
)

func TestHelpStyle(t *testing.T) {
	var b bytes.Buffer
	root := newRoot()
	root.SetOut(&b)
	root.SetArgs([]string{"sandbox", "--help"})
	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}
	plain := b.String()
	if strings.Contains(plain, "\x1b") || !strings.Contains(plain, "camp sandbox demo ") {
		t.Errorf("piped help: %q", plain)
	}
	o := styleHelp(review.Style{On: true}, plain)
	for _, want := range []string{"\x1b[1;36mcamp sandbox demo\x1b[0m ", "\x1b[1;36mlist\x1b[0m ", "\x1b[1mUsage:\x1b[0m"} {
		if !strings.Contains(o, want) {
			t.Errorf("lacks %q:\n%q", want, o)
		}
	}
}
