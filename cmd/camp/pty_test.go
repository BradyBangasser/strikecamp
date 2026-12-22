//go:build linux

package main

import (
	"os"
	"strings"
	"testing"
)

func TestRunOnPtyGivesATerminal(t *testing.T) {
	r, w, _ := os.Pipe()
	old := os.Stdout
	os.Stdout = w
	code, err := runOnPty([]string{"sh", "-c", "test -t 0 && test -t 1 && echo on-a-tty; exit 3"})
	w.Close()
	os.Stdout = old
	out := make([]byte, 4096)
	n, _ := r.Read(out)
	if err != nil || code != 3 || !strings.Contains(string(out[:n]), "on-a-tty") {
		t.Fatalf("code %d err %v out %q", code, err, out[:n])
	}
}
