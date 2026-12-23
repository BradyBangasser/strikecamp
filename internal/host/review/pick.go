package review

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"syscall"
	"unsafe"

	"strikecamp/internal/sanitize"
)

// Pick is a checklist you search by typing. Space ticks, Enter accepts. If
// custom isn't nil, typed text that names no item and that custom accepts
// can be ticked too. It returns the ticked keys: items in their order,
// then the custom ones. Ctrl-C cancels.
func (t *Terminal) Pick(indent string, items []MenuItem, on []string, custom func(string) bool) ([]string, error) {
	defer t.Pause()()
	restore, err := rawMode(t.inFd)
	if err != nil {
		return nil, err
	}
	defer restore()
	fmt.Fprint(t.out, "\x1b[?25l")
	defer fmt.Fprint(t.out, "\x1b[?25h")
	p := &picker{items: slices.Clone(items), custom: custom, ticked: map[string]bool{}}
	for _, k := range on {
		p.ticked[k] = true
		p.addCustom(k)
	}
	p.filter()
	drawn := 0
	draw := func() {
		lines := p.render(t.st, indent, t.width(), min(14, t.height()-5))
		var b strings.Builder
		if drawn > 0 {
			fmt.Fprintf(&b, "\x1b[%dA\r\x1b[J", drawn)
		}
		b.WriteString(strings.Join(lines, "\n") + "\n")
		drawn = len(lines)
		fmt.Fprint(t.out, b.String())
	}
	draw()
	defer func() { fmt.Fprintf(t.out, "\x1b[%dA\r\x1b[J", drawn) }()
	for {
		b, err := t.in.ReadByte()
		if err != nil {
			return nil, ErrCancelled
		}
		switch {
		case b == 3 || b == 4:
			return nil, ErrCancelled
		case b == '\r' || b == '\n':
			return p.result(), nil
		case b == 0x1b:
			if n, _ := t.in.ReadByte(); n == '[' || n == 'O' {
				switch m, _ := t.in.ReadByte(); m {
				case 'A':
					p.move(-1)
				case 'B':
					p.move(1)
				}
			}
		case b == ' ':
			p.toggle()
		case b == 127 || b == 8:
			if p.query != "" {
				p.query = p.query[:len(p.query)-1]
				p.filter()
			}
		case b == 21: // Ctrl-U
			p.query = ""
			p.filter()
		case b > ' ' && b < 127:
			p.query += string(rune(b))
			p.filter()
		}
		draw()
	}
}

type picker struct {
	items  []MenuItem
	custom func(string) bool
	ticked map[string]bool
	query  string
	shown  []MenuItem // matches; the last may offer the typed name
	cur    int
	top    int // first visible line
}

func (p *picker) has(key string) bool {
	return slices.ContainsFunc(p.items, func(i MenuItem) bool { return i.Key == key })
}

func (p *picker) addCustom(key string) {
	if !p.has(key) {
		p.items = append(p.items, MenuItem{Key: key, Note: "package"})
	}
}

// filter lists what matches the query: names starting with it first, then
// names containing it, then descriptions.
func (p *picker) filter() {
	p.cur, p.top = 0, 0
	q := strings.ToLower(p.query)
	var ranks [3][]MenuItem
	for _, it := range p.items {
		k := strings.ToLower(it.Key)
		switch {
		case strings.HasPrefix(k, q):
			ranks[0] = append(ranks[0], it)
		case strings.Contains(k, q):
			ranks[1] = append(ranks[1], it)
		case strings.Contains(strings.ToLower(it.Note), q):
			ranks[2] = append(ranks[2], it)
		}
	}
	p.shown = slices.Concat(ranks[0], ranks[1], ranks[2])
	if q != "" && p.custom != nil && !p.has(p.query) && p.custom(p.query) {
		p.shown = append(p.shown, MenuItem{Key: p.query, Note: "add the package of this name"})
	}
}

func (p *picker) move(d int) {
	if n := len(p.shown); n > 0 {
		p.cur = (p.cur + d + n) % n
	}
}

// toggle flips the line under the cursor and clears the search, ready for
// the next one.
func (p *picker) toggle() {
	if len(p.shown) == 0 {
		return
	}
	k := p.shown[p.cur].Key
	p.ticked[k] = !p.ticked[k]
	p.addCustom(k)
	if p.query != "" {
		p.query = ""
		p.filter()
		p.cur = max(0, slices.IndexFunc(p.shown, func(i MenuItem) bool { return i.Key == k }))
	}
}

func (p *picker) result() []string {
	var out []string
	for _, it := range p.items {
		if p.ticked[it.Key] {
			out = append(out, it.Key)
		}
	}
	return out
}

func (p *picker) render(st Style, indent string, width, rows int) []string {
	rows = max(3, rows)
	if p.cur < p.top {
		p.top = p.cur
	} else if p.cur >= p.top+rows {
		p.top = p.cur - rows + 1
	}
	search := st.Dim("type to search, or any package name")
	if p.query != "" {
		search = st.Bold(p.query)
	}
	out := []string{indent + st.Cyan("› ") + search}
	keyW := 0
	for _, it := range p.items {
		keyW = max(keyW, len(it.Key))
	}
	keyW = min(keyW, 24)
	end := min(len(p.shown), p.top+rows)
	for i := p.top; i < end; i++ {
		it := p.shown[i]
		key := clip(sanitize.String(it.Key), 24)
		pad := strings.Repeat(" ", max(0, keyW-len([]rune(key)))+2)
		pointer, box := "  ", st.Dim("[ ] ")
		if p.ticked[it.Key] {
			box = st.Green("[x] ")
		}
		if i == p.cur {
			pointer, key = st.Cyan("❯ "), st.Bold(key)
		}
		// One line each, whatever the width: redrawing counts lines.
		note := clip(sanitize.String(it.Note), max(1, width-len(indent)-keyW-10))
		out = append(out, indent+pointer+box+key+pad+st.Dim(note))
	}
	if len(p.shown) == 0 {
		out = append(out, indent+st.Dim("  nothing matches"))
	}
	more := ""
	if n := len(p.shown); n > rows {
		more = fmt.Sprintf(" · %d–%d of %d", p.top+1, end, n)
	}
	picked := strings.Join(p.result(), ", ")
	if picked == "" {
		picked = "nothing yet"
	}
	return append(out,
		indent+clip("picked: "+picked, max(10, width-len(indent)-1)),
		indent+st.Dim(clip("↑/↓ move · Space tick · Enter done · Ctrl-C cancel"+more, max(10, width-len(indent)-1))))
}

// height is the terminal's height in lines (24 if unknown).
func (t *Terminal) height() int {
	if f, ok := t.out.(*os.File); ok {
		var ws struct{ Row, Col, X, Y uint16 }
		if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), syscall.TIOCGWINSZ, uintptr(unsafe.Pointer(&ws))); e == 0 && ws.Row > 0 {
			return int(ws.Row)
		}
	}
	return 24
}
