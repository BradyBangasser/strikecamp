package review

import (
	"os"
	"syscall"
	"unsafe"
)

// Style colors text for a terminal; it is a no-op when color is off
// (not a terminal, NO_COLOR set, or TERM=dumb). Only camp's own fixed
// escape codes are added, around text that is already sanitized.
type Style struct{ On bool }

// StyleFor returns the style for writing to f.
func StyleFor(f *os.File) Style {
	if os.Getenv("NO_COLOR") != "" || os.Getenv("TERM") == "dumb" {
		return Style{}
	}
	return Style{On: IsTerminal(f.Fd())}
}

func (s Style) wrap(code, text string) string {
	if !s.On || text == "" {
		return text
	}
	return "\x1b[" + code + "m" + text + "\x1b[0m"
}

func (s Style) Bold(t string) string   { return s.wrap("1", t) }
func (s Style) Dim(t string) string    { return s.wrap("2", t) }
func (s Style) Green(t string) string  { return s.wrap("32", t) }
func (s Style) Red(t string) string    { return s.wrap("31", t) }
func (s Style) Yellow(t string) string { return s.wrap("33", t) }
func (s Style) Cyan(t string) string   { return s.wrap("36", t) }
func (s Style) BoldRed(t string) string {
	return s.wrap("1;31", t)
}

// Command styles a command to type, as Rich does for `...`.
func (s Style) Command(t string) string    { return s.wrap(codeCmd, t) }
func (s Style) BoldYellow(t string) string { return s.wrap("1;33", t) }

// IsTerminal reports whether fd is a terminal (TCGETS succeeds only on a
// tty, not on /dev/null or other character devices).
func IsTerminal(fd uintptr) bool {
	var t syscall.Termios
	_, _, e := syscall.Syscall(syscall.SYS_IOCTL, fd, ioctlGetTermios, uintptr(unsafe.Pointer(&t)))
	return e == 0
}
