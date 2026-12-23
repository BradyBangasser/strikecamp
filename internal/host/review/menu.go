package review

import (
	"errors"
	"fmt"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"strikecamp/internal/sanitize"
)

// ErrCancelled: the user pressed Ctrl-C, Ctrl-D or q in a menu.
var ErrCancelled = errors.New("cancelled")

// Interactive reports whether arrow-key menus work: both ends are a terminal.
func (t *Terminal) Interactive() bool { return t.live && t.inFd >= 0 }

// MenuItem is one menu line.
type MenuItem struct{ Key, Note string }

type key int

const (
	keyOther key = iota
	keyUp
	keyDown
	keyEnter
	keySpace
	keyCancel
	keyDigit
)

// rawMode turns off line buffering and echo until restore.
func rawMode(fd int) (restore func(), err error) {
	return setMode(fd, func(raw *syscall.Termios) {
		raw.Lflag &^= syscall.ICANON | syscall.ECHO | syscall.ISIG | syscall.IEXTEN
		raw.Iflag &^= syscall.ICRNL | syscall.IXON
		raw.Cc[syscall.VMIN], raw.Cc[syscall.VTIME] = 1, 0
	})
}

// noEcho hides what's typed until restore. Ctrl-C arrives as a character
// (ending the line), not a signal, so the terminal can't stay without echo.
func noEcho(fd int) (restore func(), err error) {
	return setMode(fd, func(m *syscall.Termios) {
		m.Lflag &^= syscall.ECHO | syscall.ISIG
		m.Cc[syscall.VEOL] = 3
	})
}

func setMode(fd int, change func(*syscall.Termios)) (restore func(), err error) {
	var old syscall.Termios
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), ioctlGetTermios, uintptr(unsafe.Pointer(&old))); e != 0 {
		return nil, e
	}
	m := old
	change(&m)
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), ioctlSetTermios, uintptr(unsafe.Pointer(&m))); e != 0 {
		return nil, e
	}
	return func() {
		syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), ioctlSetTermios, uintptr(unsafe.Pointer(&old)))
	}, nil
}

func (t *Terminal) readKey() (key, byte, error) {
	b, err := t.in.ReadByte()
	if err != nil {
		return keyCancel, 0, err
	}
	switch b {
	case 0x1b:
		if n, _ := t.in.ReadByte(); n == '[' || n == 'O' {
			switch m, _ := t.in.ReadByte(); m {
			case 'A':
				return keyUp, 0, nil
			case 'B':
				return keyDown, 0, nil
			}
		}
		return keyOther, 0, nil
	case '\r', '\n':
		return keyEnter, 0, nil
	case ' ':
		return keySpace, 0, nil
	case 3, 4, 'q':
		return keyCancel, 0, nil
	case 'k':
		return keyUp, 0, nil
	case 'j':
		return keyDown, 0, nil
	}
	if b >= '1' && b <= '9' {
		return keyDigit, b, nil
	}
	return keyOther, 0, nil
}

// menu runs an arrow-key list at indent. With checks it's a checklist
// (Space ticks); otherwise Enter picks the line under the cursor. The menu
// is erased when done; the caller prints the result.
func (t *Terminal) menu(indent string, items []MenuItem, cur int, checks []bool) (int, []bool, error) {
	defer t.Pause()()
	restore, err := rawMode(t.inFd)
	if err != nil {
		return 0, nil, err
	}
	defer restore()
	fmt.Fprint(t.out, "\x1b[?25l") // hide the cursor
	defer fmt.Fprint(t.out, "\x1b[?25h")
	width := 0
	for _, it := range items {
		width = max(width, len(it.Key))
	}
	help := "↑/↓ move · Enter choose · q cancel"
	if checks != nil {
		help = "↑/↓ move · Space tick · Enter done · q cancel"
	}
	lines := len(items) + 1
	draw := func(first bool) {
		var b strings.Builder
		if !first {
			fmt.Fprintf(&b, "\x1b[%dA", lines)
		}
		for i, it := range items {
			pointer, label := "  ", sanitize.String(it.Key)
			if i == cur {
				pointer, label = t.st.Cyan("❯ "), t.st.Bold(label)
			}
			box := ""
			if checks != nil {
				box = t.st.Dim("[ ] ")
				if checks[i] {
					box = t.st.Green("[x] ")
				}
			}
			pad := strings.Repeat(" ", width-len(it.Key)+2)
			fmt.Fprintf(&b, "\r\x1b[2K%s%s%s%s%s%s\n", indent, pointer, box, label, pad, t.st.Rich(sanitize.String(it.Note), DimCode))
		}
		fmt.Fprintf(&b, "\r\x1b[2K%s%s\n", indent, t.st.Dim(help))
		fmt.Fprint(t.out, b.String())
	}
	erase := func() { fmt.Fprintf(t.out, "\x1b[%dA\r\x1b[J", lines) }
	draw(true)
	for {
		k, b, err := t.readKey()
		switch {
		case err != nil || k == keyCancel:
			erase()
			return 0, nil, ErrCancelled
		case k == keyUp:
			cur = (cur - 1 + len(items)) % len(items)
		case k == keyDown:
			cur = (cur + 1) % len(items)
		case k == keyDigit && int(b-'1') < len(items):
			cur = int(b - '1')
		case k == keySpace && checks != nil:
			checks[cur] = !checks[cur]
		case k == keyEnter:
			erase()
			return cur, checks, nil
		}
		draw(false)
	}
}

// Select is an arrow-key menu; it returns the chosen index.
func (t *Terminal) Select(indent string, items []MenuItem, def int) (int, error) {
	i, _, err := t.menu(indent, items, def, nil)
	return i, err
}

// MultiSelect is an arrow-key checklist; it returns the ticks.
func (t *Terminal) MultiSelect(indent string, items []MenuItem, on []bool) ([]bool, error) {
	_, out, err := t.menu(indent, items, 0, append([]bool(nil), on...))
	return out, err
}

// Spin shows a spinner with title at indent until the returned stop is
// called (on a terminal; otherwise nothing).
func (t *Terminal) Spin(indent, title string) (stop func()) {
	if !t.live {
		return func() {}
	}
	done := make(chan struct{})
	finished := make(chan struct{})
	title = sanitize.String(title)
	go func() {
		defer close(finished)
		tk := time.NewTicker(80 * time.Millisecond)
		defer tk.Stop()
		for i := 0; ; i++ {
			t.disp.mu.Lock()
			fmt.Fprintf(t.out, "\r\x1b[2K%s%s %s", indent, t.st.Cyan(spinFrames[i%len(spinFrames)]), t.st.Dim(clip(title, t.width()-len(indent)-4)))
			t.disp.mu.Unlock()
			select {
			case <-done:
				t.disp.mu.Lock()
				fmt.Fprint(t.out, "\r\x1b[2K")
				t.disp.mu.Unlock()
				return
			case <-tk.C:
			}
		}
	}()
	return func() { close(done); <-finished }
}
