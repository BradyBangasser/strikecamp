//go:build linux

package review

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"strikecamp/internal/host/hostgit"
)

// openPTY opens a pseudo-terminal pair with plain syscalls.
func openPTY(t *testing.T) (master, slave *os.File) {
	t.Helper()
	m, err := os.OpenFile("/dev/ptmx", os.O_RDWR, 0)
	if err != nil {
		t.Skip("no /dev/ptmx:", err)
	}
	var unlock int32
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, m.Fd(), syscall.TIOCSPTLCK, uintptr(unsafe.Pointer(&unlock))); e != 0 {
		t.Fatal(e)
	}
	var n uint32
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, m.Fd(), syscall.TIOCGPTN, uintptr(unsafe.Pointer(&n))); e != 0 {
		t.Fatal(e)
	}
	s, err := os.OpenFile(fmt.Sprintf("/dev/pts/%d", n), os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close(); m.Close() })
	return m, s
}

func drain(m *os.File) *bytes.Buffer {
	var b bytes.Buffer
	go io.Copy(&b, m)
	return &b
}

func TestArrowMenus(t *testing.T) {
	m, s := openPTY(t)
	out := drain(m)
	term := NewTerminal(s, s)
	if !term.Interactive() {
		t.Fatal("pty not interactive")
	}
	items := []MenuItem{{Key: "fedora", Note: "Fedora 45"}, {Key: "ubuntu", Note: "Ubuntu"}, {Key: "arch", Note: "Arch"}}
	// Down, down, up, Enter: ubuntu.
	go func() { time.Sleep(50 * time.Millisecond); m.Write([]byte("\x1b[B\x1b[B\x1b[A\r")) }()
	if i, err := term.Select("  ", items, 0); err != nil || i != 1 {
		t.Fatalf("select: %d %v", i, err)
	}
	// Space on the first, down, j (down), space, Enter: first and third ticked, second untouched.
	go func() { time.Sleep(50 * time.Millisecond); m.Write([]byte(" \x1b[Bj \r")) }()
	ticks, err := term.MultiSelect("  ", items, []bool{false, true, false})
	if err != nil || fmt.Sprint(ticks) != "[true true true]" {
		t.Fatalf("multi: %v %v", ticks, err)
	}
	// q cancels; a digit jumps.
	go func() { time.Sleep(50 * time.Millisecond); m.Write([]byte("q")) }()
	if _, err := term.Select("  ", items, 0); err != ErrCancelled {
		t.Fatalf("q: %v", err)
	}
	go func() { time.Sleep(50 * time.Millisecond); m.Write([]byte("3\r")) }()
	if i, _ := term.Select("  ", items, 0); i != 2 {
		t.Fatalf("digit: %d", i)
	}
	time.Sleep(50 * time.Millisecond)
	if o := out.String(); !strings.Contains(o, "❯") || !strings.Contains(o, "Space tick") || !strings.Contains(o, "\x1b[?25h") {
		t.Errorf("drawing: %q", o)
	}
	// The terminal is back in line mode: a typed line reads whole.
	go func() { time.Sleep(50 * time.Millisecond); m.Write([]byte("hello\n")) }()
	if l, err := term.Ask(""); err != nil || l != "hello" {
		t.Errorf("line mode after menus: %q %v", l, err)
	}
}

func TestReadyBanner(t *testing.T) {
	var b bytes.Buffer
	term := NewTerminal(strings.NewReader(""), &b)
	sum := &hostgit.Summary{Files: 142, Lines: 18320,
		Langs: []hostgit.LangShare{{Name: "Go", Lines: 11000}, {Name: "TypeScript", Lines: 4000}, {Name: "Markdown", Lines: 3000}, {Name: "YAML", Lines: 200}},
		Top:   []string{"cmd/", "internal/", "docs/", "go.mod", "README.md", "evil\x1b]52;c;x\x07name"},
		Dirs: []hostgit.DirStat{{Name: "internal", Files: 100, Lines: 12000, Lang: "Go"}, {Name: "cmd", Files: 30, Lines: 3000, Lang: "Go"},
			{Name: "docs", Files: 6, Lines: 30, Lang: "Markdown"}},
		Commits: []hostgit.Commit{{Hash: "a1b2c3d", Author: "Ann", Subject: "Fix \x1b[2Jthe proxy", When: time.Now().Add(-3 * time.Hour)}}}
	term.Ready("demo is ready", "main @ a1b2c3d", sum, []string{"port 3000 → http://127.0.0.1:41000"})
	o := b.String()
	for _, want := range []string{"● demo is ready  main @ a1b2c3d", "142 files · 18k lines   Go 60% · TypeScript 21% · Markdown 16%",
		"├─ internal/  ██████████    100 files · Go", "├─ cmd/       ██▌            30 files · Go",
		"├─ docs/      ▏               6 files · Markdown", "└─ go.mod  README.md  evil", "a1b2c3d  3h ago  ", "the proxy · Ann", "port 3000"} {
		if !strings.Contains(o, want) {
			t.Errorf("lacks %q:\n%s", want, o)
		}
	}
	if strings.Contains(o, "\x1b") || strings.Contains(o, "YAML") {
		t.Errorf("control codes or a tiny language shown:\n%q", o)
	}
	if n := strings.Count(o, "\n"); n > 13 {
		t.Errorf("%d lines; keep it short:\n%s", n, o)
	}
}
