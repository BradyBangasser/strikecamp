package sanitize

import (
	"io"
	"sync/atomic"
)

// Term filters a live terminal stream from a container. It passes what
// interactive programs need (text, colors, cursor movement, screen and mouse
// modes) and drops what a malicious program could use against the terminal
// emulator or the user:
//   - OSC strings except window titles (OSC 52 clipboard, OSC 8 links,
//     color and font queries, notifications, vendor extensions)
//   - DCS, APC, PM and SOS strings (DECRQSS and similar queries, sixel,
//     kitty/iTerm graphics and file transfer)
//   - CSI ... t window operations (title reports and window moves)
//   - C1 control characters, raw or UTF-8 encoded
//
// Oversized sequences are dropped too. Term is safe for one writer at a time.
type Term struct {
	w       io.Writer
	state   int
	seq     []byte // the sequence being collected
	c2      bool   // previous byte was 0xC2 (UTF-8 lead of U+0080..U+00BF)
	need    int    // UTF-8 continuation bytes still expected
	dropped atomic.Int64
}

const (
	ground = iota
	escape
	csi
	osc
	str      // DCS/APC/PM/SOS: swallowed
	escInter // ESC with intermediates
	maxSeq   = 4096
)

// NewTerm returns a filter writing to w.
func NewTerm(w io.Writer) *Term { return &Term{w: w} }

// Dropped is the number of sequences removed so far.
func (t *Term) Dropped() int64 { return t.dropped.Load() }

func (t *Term) Write(p []byte) (int, error) {
	out := make([]byte, 0, len(p))
	for _, b := range p {
		out = t.step(out, b)
	}
	if _, err := t.w.Write(out); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (t *Term) drop() {
	t.dropped.Add(1)
	t.seq = t.seq[:0]
	t.state = ground
}

func (t *Term) step(out []byte, b byte) []byte {
	if t.state != ground && len(t.seq) >= maxSeq {
		t.drop()
	}
	switch t.state {
	case ground:
		if t.c2 {
			t.c2 = false
			if b >= 0x80 && b <= 0x9f { // U+0080..U+009F: C1 controls
				t.dropped.Add(1)
				return out
			}
			out = append(out, 0xc2)
			t.need = 1
		}
		switch {
		case b == 0x1b:
			t.need = 0
			t.state = escape
			t.seq = append(t.seq[:0], b)
		case t.need > 0 && b >= 0x80 && b <= 0xbf: // UTF-8 continuation
			t.need--
			out = append(out, b)
		case b == 0xc2:
			t.c2 = true
		case b >= 0xc0:
			t.need = 1
			if b >= 0xe0 {
				t.need = 2
			}
			if b >= 0xf0 {
				t.need = 3
			}
			out = append(out, b)
		case b >= 0x80 && b <= 0x9f: // raw C1 byte outside a UTF-8 sequence
			t.need = 0
			t.dropped.Add(1)
		default:
			t.need = 0
			out = append(out, b)
		}
	case escape:
		t.seq = append(t.seq, b)
		switch {
		case b == '[':
			t.state = csi
		case b == ']':
			t.state = osc
		case b == 'P' || b == '_' || b == '^' || b == 'X':
			t.state = str
		case b == 0x1b:
			t.seq = t.seq[:1]
		case b >= 0x20 && b <= 0x2f:
			t.state = escInter
		case b >= 0x30 && b <= 0x7e:
			out = append(out, t.seq...)
			t.seq, t.state = t.seq[:0], ground
		default:
			t.drop()
		}
	case escInter:
		t.seq = append(t.seq, b)
		switch {
		case b >= 0x20 && b <= 0x2f:
		case b >= 0x30 && b <= 0x7e:
			out = append(out, t.seq...)
			t.seq, t.state = t.seq[:0], ground
		default:
			t.drop()
		}
	case csi:
		t.seq = append(t.seq, b)
		switch {
		case b >= 0x20 && b <= 0x3f: // parameters and intermediates
		case b >= 0x40 && b <= 0x7e:
			if b == 't' {
				t.drop()
			} else {
				out = append(out, t.seq...)
				t.seq, t.state = t.seq[:0], ground
			}
		default:
			t.drop()
		}
	case osc:
		if b == 0x07 || b == '\\' && t.seq[len(t.seq)-1] == 0x1b {
			body := t.seq[2:]
			if b == '\\' {
				body = body[:len(body)-1]
			}
			if title(body) {
				out = append(out, t.seq[:2]...)
				out = append(out, body...)
				out = append(out, 0x07)
				t.seq, t.state = t.seq[:0], ground
			} else {
				t.drop()
			}
			return out
		}
		t.seq = append(t.seq, b)
	case str:
		if b == 0x07 || b == '\\' && t.seq[len(t.seq)-1] == 0x1b {
			t.drop()
			return out
		}
		t.seq = append(t.seq, b)
	}
	return out
}

// title accepts OSC 0/1/2 (window and icon titles) with printable ASCII.
func title(body []byte) bool {
	if len(body) < 2 || body[1] != ';' || body[0] < '0' || body[0] > '2' {
		return false
	}
	for _, c := range body[2:] {
		if c < 0x20 || c > 0x7e {
			return false
		}
	}
	return true
}
