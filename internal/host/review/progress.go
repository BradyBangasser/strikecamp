package review

import (
	"fmt"
	"os"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"
	"unsafe"

	"strikecamp/internal/sanitize"
)

// Progress is one running step: Detail shows its latest activity, Done
// ends it (nil error means success).
type Progress interface {
	Detail(text string)
	Done(err error)
	DoneWith(note string, err error)
}

// Stepper is a UI that shows steps as they run.
type Stepper interface {
	Step(title string) Progress
}

// Warner is a UI that can show warnings distinctly.
type Warner interface {
	Warn(msg string)
}

var spinFrames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

// display serializes everything the terminal writes and owns the spinner.
type display struct {
	mu     sync.Mutex
	steps  []*step // running, innermost last
	paused int
	drawn  bool // a spinner line is on screen
	ticker *time.Ticker
	stop   chan struct{}
	frame  int
}

type step struct {
	t      *Terminal
	title  string
	detail string
	start  time.Time
	done   bool
}

// Step starts a step. On a terminal it shows a spinner until Done.
func (t *Terminal) Step(title string) Progress {
	d := &t.disp
	d.mu.Lock()
	defer d.mu.Unlock()
	s := &step{t: t, title: sanitize.String(title), start: time.Now()}
	d.steps = append(d.steps, s)
	if t.live && d.ticker == nil {
		d.ticker = time.NewTicker(100 * time.Millisecond)
		d.stop = make(chan struct{})
		go t.spin(d.ticker, d.stop)
	}
	t.drawLocked()
	return s
}

func (t *Terminal) spin(tk *time.Ticker, stop chan struct{}) {
	for {
		select {
		case <-stop:
			return
		case <-tk.C:
			t.disp.mu.Lock()
			t.disp.frame++
			t.drawLocked()
			t.disp.mu.Unlock()
		}
	}
}

// clearLocked removes the spinner line so other output can be written.
func (t *Terminal) clearLocked() {
	if t.disp.drawn {
		fmt.Fprint(t.out, "\r\x1b[2K")
		t.disp.drawn = false
	}
}

func (t *Terminal) drawLocked() {
	d := &t.disp
	if !t.live || d.paused > 0 || len(d.steps) == 0 {
		return
	}
	s := d.steps[len(d.steps)-1]
	line := fmt.Sprintf("  %s %s %s", t.st.Cyan(spinFrames[d.frame%len(spinFrames)]), s.title,
		t.st.Dim(elapsed(time.Since(s.start))))
	if s.detail != "" {
		line += "  " + t.st.Dim(clip(s.detail, max(10, t.width()-utf8.RuneCountInString(s.title)-20)))
	}
	fmt.Fprint(t.out, "\r\x1b[2K"+line)
	d.drawn = true
}

func (t *Terminal) width() int {
	if f, ok := t.out.(*os.File); ok {
		var ws struct{ Row, Col, X, Y uint16 }
		if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), syscall.TIOCGWINSZ, uintptr(unsafe.Pointer(&ws))); e == 0 && ws.Col > 20 {
			return int(ws.Col)
		}
	}
	return 80
}

func (s *step) Detail(text string) {
	d := &s.t.disp
	d.mu.Lock()
	defer d.mu.Unlock()
	s.detail = strings.TrimSpace(sanitize.String(text))
}

func (s *step) Done(err error) { s.DoneWith("", err) }

// DoneWith ends the step with a short note shown after its title.
func (s *step) DoneWith(note string, err error) {
	t := s.t
	d := &t.disp
	d.mu.Lock()
	defer d.mu.Unlock()
	if s.done {
		return
	}
	s.done = true
	for i, x := range d.steps {
		if x == s {
			d.steps = append(d.steps[:i], d.steps[i+1:]...)
			break
		}
	}
	t.clearLocked()
	mark, title := t.st.Green("✓"), s.title
	if err != nil {
		mark, title = t.st.Red("✗"), t.st.Red(s.title)
	}
	line := fmt.Sprintf("  %s %s", mark, title)
	if note != "" {
		line += "  " + t.emph(sanitize.String(note))
	}
	if took := time.Since(s.start); took >= 500*time.Millisecond {
		line += " " + t.st.Dim(elapsed(took))
	}
	fmt.Fprintln(t.out, line)
	if len(d.steps) == 0 && d.ticker != nil {
		d.ticker.Stop()
		close(d.stop)
		d.ticker = nil
	}
	t.drawLocked()
}

// Pause hides the spinner until the returned func is called: for output
// camp doesn't control (ssh's security-key and PIN prompts).
func (t *Terminal) Pause() (resume func()) {
	d := &t.disp
	d.mu.Lock()
	d.paused++
	t.clearLocked()
	d.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			d.mu.Lock()
			d.paused--
			t.drawLocked()
			d.mu.Unlock()
		})
	}
}

// write prints msg on its own lines, above any spinner.
func (t *Terminal) write(msg string) {
	d := &t.disp
	d.mu.Lock()
	defer d.mu.Unlock()
	t.clearLocked()
	fmt.Fprint(t.out, msg)
	t.drawLocked()
}

func elapsed(d time.Duration) string {
	if d < time.Minute {
		return fmt.Sprintf("%.1fs", d.Seconds())
	}
	return fmt.Sprintf("%dm%02ds", int(d.Minutes()), int(d.Seconds())%60)
}

func clip(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n-1]) + "…"
}

// nopProgress is used when the UI doesn't show steps.
type nopProgress struct{}

func (nopProgress) Detail(string)          {}
func (nopProgress) Done(error)             {}
func (nopProgress) DoneWith(string, error) {}

// StartStep starts a step on ui if it shows steps.
func StartStep(ui any, title string) Progress {
	if s, ok := ui.(Stepper); ok && s != nil {
		return s.Step(title)
	}
	return nopProgress{}
}

// WarnOn shows a warning on ui (as a plain message if ui has no Warn).
func WarnOn(ui UI, msg string) {
	if ui == nil {
		return
	}
	if w, ok := ui.(Warner); ok {
		w.Warn(msg)
		return
	}
	ui.Say(msg)
}
