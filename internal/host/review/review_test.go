package review

import (
	"slices"
	"strings"
	"testing"
)

func TestCIChanges(t *testing.T) {
	got := matching(strings.Join([]string{"src/a.go", ".github/workflows/ci.yml", ".gitlab-ci.yml", "docs/.github/workflows/x", ""}, "\x00"), CIPaths)
	want := []string{".github/workflows/ci.yml", ".gitlab-ci.yml"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestTerminalApproveNeedsTheWord(t *testing.T) {
	hash := "0123456789abcdef0123456789abcdef01234567"
	for in, want := range map[string]bool{"push\n": true, "PUSH\n": true, "pus\npush\n": true, "y\npush\n": true,
		"\n": false, "n\npush\n": false, "pus\n\n": false} {
		var out strings.Builder
		ok, err := NewTerminal(strings.NewReader(in), &out).Approve(&Report{Head: "review"}, hash)
		if err != nil || ok != want {
			t.Errorf("input %q: got %v %v", in, ok, err)
		}
	}
}

func TestTerminalSaySanitizes(t *testing.T) {
	var out strings.Builder
	NewTerminal(strings.NewReader(""), &out).Say("x\x1b[2Jy")
	if strings.Contains(out.String(), "\x1b") {
		t.Fatal("control code passed through")
	}
}
