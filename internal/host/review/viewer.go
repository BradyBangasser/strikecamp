package review

import (
	"fmt"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
)

// The review viewer: a full-screen list of the changed files, each of which
// opens as a scrollable diff. Long lines wrap rather than being cut off, so
// nothing can hide past the right edge.

type viewKey int

const (
	vkNone viewKey = iota
	vkUp
	vkDown
	vkPageUp
	vkPageDown
	vkTop
	vkBottom
	vkOpen
	vkBack
	vkNext
	vkPrev
	vkApprove
	vkQuit
	vkInterrupt
)

// readViewKey reads one key. An Esc with nothing behind it is Esc itself;
// otherwise it starts an arrow or paging key.
func (t *Terminal) readViewKey() (viewKey, error) {
	b, err := t.in.ReadByte()
	if err != nil {
		return vkInterrupt, err
	}
	switch b {
	case 0x1b:
		if t.in.Buffered() == 0 {
			return vkBack, nil
		}
		if n, _ := t.in.ReadByte(); n != '[' && n != 'O' {
			return vkNone, nil
		}
		var seq []byte
		for len(seq) < 8 {
			c, err := t.in.ReadByte()
			if err != nil {
				return vkInterrupt, err
			}
			seq = append(seq, c)
			if c >= 0x40 && c <= 0x7e {
				break
			}
		}
		switch string(seq) {
		case "A":
			return vkUp, nil
		case "B":
			return vkDown, nil
		case "C":
			return vkOpen, nil
		case "D":
			return vkBack, nil
		case "5~":
			return vkPageUp, nil
		case "6~":
			return vkPageDown, nil
		case "H", "1~":
			return vkTop, nil
		case "F", "4~":
			return vkBottom, nil
		}
	case 'k':
		return vkUp, nil
	case 'j':
		return vkDown, nil
	case ' ', 'f':
		return vkPageDown, nil
	case 'b':
		return vkPageUp, nil
	case 'g':
		return vkTop, nil
	case 'G':
		return vkBottom, nil
	case '\r', '\n', 'l':
		return vkOpen, nil
	case 'h', 127:
		return vkBack, nil
	case 'n':
		return vkNext, nil
	case 'p':
		return vkPrev, nil
	case 'a':
		return vkApprove, nil
	case 'q':
		return vkQuit, nil
	case 3, 4:
		return vkInterrupt, nil
	}
	return vkNone, nil
}

// viewer is the state of the review screen. Entry 0 of the list is the
// overview; entry i is r.Files[i-1].
type viewer struct {
	r             *Report
	st            Style
	width, height int
	cur, listTop  int
	open          bool // showing entry cur, not the list
	scroll        int
	lines         []string // entry cur, wrapped to width and styled
	seen          map[int]bool
}

// rows is how many lines there are between the title and the key help.
func (v *viewer) rows() int { return max(1, v.height-3) }

func (v *viewer) show(i int) {
	v.cur, v.open, v.scroll = i, true, 0
	v.seen[i] = true
	v.layout()
}

// layout wraps the open entry to the current width.
func (v *viewer) layout() {
	text, diff := v.r.Head+"\n== Commits ==\n"+v.r.Log+"\n== Files ==\n"+v.r.Stat, false
	if v.cur > 0 {
		text, diff = v.r.Files[v.cur-1].Patch, true
	}
	v.lines = v.lines[:0]
	for _, l := range strings.Split(strings.TrimRight(text, "\n"), "\n") {
		style := v.lineStyle(l, diff)
		for i, part := range wrap(strings.ReplaceAll(l, "\t", "    "), v.width-2) {
			mark := " "
			if i > 0 {
				mark = v.st.Dim("↪")
			}
			v.lines = append(v.lines, mark+style(part))
		}
	}
}

func (v *viewer) lineStyle(l string, diff bool) func(string) string {
	st := v.st
	switch {
	case diff && strings.HasPrefix(l, "@@"):
		return st.Cyan
	case diff && (strings.HasPrefix(l, "diff --git") || strings.HasPrefix(l, "+++") || strings.HasPrefix(l, "---")):
		return st.Bold
	case diff && strings.HasPrefix(l, "+"):
		return st.Green
	case diff && strings.HasPrefix(l, "-"):
		return st.Red
	case !diff && strings.HasPrefix(l, "!!!"):
		return st.BoldRed
	case !diff && strings.HasPrefix(l, "!!"):
		return st.BoldYellow
	case !diff && strings.HasPrefix(l, "== "):
		return st.Bold
	}
	return func(s string) string { return s }
}

// wrap cuts s into pieces at most width columns wide. Everything from
// U+1100 up counts as two columns: too many only wraps early, too few would
// cut text off.
func wrap(s string, width int) []string {
	width = max(2, width)
	var out []string
	start, col := 0, 0
	for i, r := range s {
		w := 1
		if r >= 0x1100 {
			w = 2
		}
		if col+w > width {
			out = append(out, s[start:i])
			start, col = i, 0
		}
		col += w
	}
	return append(out, s[start:])
}

// press applies a key. done means leave the viewer (declining).
func (v *viewer) press(k viewKey) (done bool) {
	n := len(v.r.Files) + 1
	if k == vkInterrupt {
		return true
	}
	if !v.open {
		switch k {
		case vkUp, vkPrev:
			v.cur = max(0, v.cur-1)
		case vkDown, vkNext:
			v.cur = min(n-1, v.cur+1)
		case vkPageUp:
			v.cur = max(0, v.cur-v.rows())
		case vkPageDown:
			v.cur = min(n-1, v.cur+v.rows())
		case vkTop:
			v.cur = 0
		case vkBottom:
			v.cur = n - 1
		case vkOpen:
			v.show(v.cur)
		case vkQuit:
			return true
		}
		return false
	}
	last := max(0, len(v.lines)-v.rows())
	switch k {
	case vkUp:
		v.scroll--
	case vkDown, vkOpen:
		v.scroll++
	case vkPageUp:
		v.scroll -= v.rows()
	case vkPageDown:
		v.scroll += v.rows()
	case vkTop:
		v.scroll = 0
	case vkBottom:
		v.scroll = last
	case vkNext:
		if v.cur < n-1 {
			v.show(v.cur + 1)
		}
		return false
	case vkPrev:
		if v.cur > 0 {
			v.show(v.cur - 1)
		}
		return false
	case vkBack, vkQuit:
		v.open = false
	}
	v.scroll = max(0, min(v.scroll, last))
	return false
}

// seenFiles is how many files have been opened.
func (v *viewer) seenFiles() int {
	n := len(v.seen)
	if v.seen[0] {
		n--
	}
	return n
}

// screen is the whole screen, at most height lines.
func (v *viewer) screen() []string {
	st := v.st
	var title, help string
	var body []string
	ci := 0
	for _, f := range v.r.Files {
		if f.CI {
			ci++
		}
	}
	if v.open {
		name := "Overview"
		if v.cur > 0 {
			name = fmt.Sprintf("%d/%d  %s", v.cur, len(v.r.Files), v.r.Files[v.cur-1].Name)
		}
		end := min(len(v.lines), v.scroll+v.rows())
		title = st.Bold(name)
		body = v.lines[v.scroll:end]
		help = fmt.Sprintf("lines %d–%d of %d · ↑/↓ scroll · Space page · n/p next/prev · a approve · q back",
			v.scroll+1, end, len(v.lines))
	} else {
		title = st.Bold(fmt.Sprintf("Review push to %s", v.r.Branch)) +
			st.Dim(fmt.Sprintf("  %d of %d %s viewed", v.seenFiles(), len(v.r.Files), plural(len(v.r.Files), "file", "files")))
		if ci > 0 {
			title = st.BoldRed("!!! CI WORKFLOWS CHANGED  ") + title
		}
		if v.cur < v.listTop {
			v.listTop = v.cur
		} else if v.cur >= v.listTop+v.rows() {
			v.listTop = v.cur - v.rows() + 1
		}
		for i := v.listTop; i < min(len(v.r.Files)+1, v.listTop+v.rows()); i++ {
			pointer, seen := "  ", " "
			if i == v.cur {
				pointer = st.Cyan("❯ ")
			}
			if v.seen[i] {
				seen = st.Green("✓")
			}
			body = append(body, pointer+seen+" "+v.entry(i))
		}
		help = "↑/↓ move · Enter view · a approve · q cancel"
	}
	out := append([]string{title, ""}, body...)
	for len(out) < v.height-1 {
		out = append(out, "")
	}
	return append(out, st.Dim(help))
}

// entry is line i of the list.
func (v *viewer) entry(i int) string {
	st := v.st
	if i == 0 {
		return "Overview" + st.Dim("  commit messages, warnings, stats")
	}
	f := v.r.Files[i-1]
	// The counts and flags come first: a long name can't push them off.
	changes := st.Green(fmt.Sprintf("%6s", "+"+count(f.Added))) + " " + st.Red(fmt.Sprintf("%-6s", "-"+count(f.Removed)))
	if f.Binary {
		changes = st.Dim(fmt.Sprintf("%-13s", "  binary"))
	}
	line := string(f.Status) + " " + changes + " "
	switch {
	case f.CI:
		line += st.BoldRed("CI ")
	case f.Config:
		line += st.BoldYellow("devcontainer ")
	}
	if f.Old != "" {
		line += st.Dim(f.Old + " → ")
	}
	return line + f.Name
}

// browse runs the viewer until the user approves or quits. Approving leaves
// it for the summary and the same typed word as the plain review.
func (t *Terminal) browse(r *Report, hash string) (bool, error) {
	v := &viewer{r: r, st: t.st, seen: map[int]bool{}}
	for {
		approve, err := t.fullScreen(v)
		if err != nil {
			return false, err
		}
		if !approve {
			t.declined()
			return false, nil
		}
		head, _, _ := strings.Cut(r.Head, "\n\n")
		fmt.Fprint(t.out, t.colorReview(strings.TrimRight(head, "\n")+"\n"+r.Recap))
		what := fmt.Sprintf("(%d of %d %s viewed)", v.seenFiles(), len(r.Files), plural(len(r.Files), "file", "files"))
		ok, err := t.askPush(hash, what, "go back")
		if ok || err != nil {
			return ok, err
		}
	}
}

// fullScreen shows v on the alternate screen until a or quit.
func (t *Terminal) fullScreen(v *viewer) (approve bool, err error) {
	restore, err := rawMode(t.inFd)
	if err != nil {
		return false, err
	}
	defer restore()
	// Alternate screen, no cursor, no autowrap (layout wraps itself).
	fmt.Fprint(t.out, "\x1b[?1049h\x1b[?25l\x1b[?7l")
	defer fmt.Fprint(t.out, "\x1b[?7h\x1b[?25h\x1b[?1049l")

	var mu sync.Mutex // v and the screen, shared with resizing
	draw := func() {
		w, h := t.width(), t.height()
		if w != v.width || h != v.height {
			v.width, v.height = w, h
			if v.open {
				v.layout()
				v.press(vkNone) // keeps scroll in range
			}
		}
		fmt.Fprint(t.out, "\x1b[H\x1b[2J"+strings.Join(v.screen(), "\r\n"))
	}
	resized := make(chan os.Signal, 1)
	stop := make(chan struct{})
	var wg sync.WaitGroup
	signal.Notify(resized, syscall.SIGWINCH)
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-resized:
				mu.Lock()
				draw()
				mu.Unlock()
			case <-stop:
				return
			}
		}
	}()
	defer func() {
		signal.Stop(resized)
		close(stop)
		wg.Wait()
	}()

	mu.Lock()
	draw()
	mu.Unlock()
	for {
		k, err := t.readViewKey()
		if err != nil {
			return false, err
		}
		mu.Lock()
		if k == vkApprove {
			mu.Unlock()
			return true, nil
		}
		if v.press(k) {
			mu.Unlock()
			return false, nil
		}
		draw()
		mu.Unlock()
	}
}
