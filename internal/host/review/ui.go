package review

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"strings"

	"strikecamp/internal/sanitize"
)

// Approver asks the user to approve pushing hash, reviewed as r.
type Approver interface {
	Approve(r *Report, hash string) (bool, error)
}

// UI is everything camp asks the user. Say's messages are sanitized by the
// implementation.
type UI interface {
	Approver
	Confirm(question string, def bool) (bool, error)
	Say(msg string)
}

// Terminal talks to the user on a terminal. One reader is shared so no
// typed-ahead input is lost between prompts.
type Terminal struct {
	in   *bufio.Reader
	out  io.Writer
	st   Style
	live bool // out is a terminal: spinners and line redraws
	inFd int  // in's fd if it is a terminal (arrow-key menus), else -1
	disp display
}

// NewTerminal returns a UI reading from in and writing to out. Color and
// spinners are on only when out is a terminal.
func NewTerminal(in io.Reader, out io.Writer) *Terminal {
	t := &Terminal{in: bufio.NewReader(in), out: out, inFd: -1}
	if f, ok := in.(*os.File); ok && IsTerminal(f.Fd()) {
		t.inFd = int(f.Fd())
	}
	if f, ok := out.(*os.File); ok {
		t.st = StyleFor(f)
		t.live = IsTerminal(f.Fd())
	}
	return t
}

// Style is the terminal's color style.
func (t *Terminal) Style() Style { return t.st }

func (t *Terminal) line() (string, error) {
	l, err := t.in.ReadString('\n')
	if err != nil && l == "" {
		return "", err
	}
	return strings.TrimSpace(l), nil
}

// Ask prints prompt (written as is; callers sanitize what they echo) and
// returns the trimmed answer line. **Strong** text in it is bold: use it
// for what the user must type.
func (t *Terminal) Ask(prompt string) (string, error) {
	defer t.Pause()()
	fmt.Fprint(t.out, t.emph(prompt))
	return t.line()
}

// Secret asks for a line without showing what's typed.
func (t *Terminal) Secret(prompt string) (string, error) {
	defer t.Pause()()
	fmt.Fprint(t.out, t.emph(prompt))
	if t.inFd >= 0 {
		restore, err := noEcho(t.inFd)
		if err != nil {
			return "", err
		}
		defer func() { restore(); fmt.Fprintln(t.out) }()
	}
	var b []byte
	for {
		switch c, err := t.in.ReadByte(); {
		case err != nil, c == 3: // Ctrl-D, Ctrl-C
			return "", ErrCancelled
		case c == '\n':
			return strings.TrimSpace(string(b)), nil
		default:
			b = append(b, c)
		}
	}
}

// Strong marks text for bold in anything Rich renders.
func Strong(s string) string { return "**" + s + "**" }

// emph renders camp's markers (rich.go) in otherwise plain text.
func (t *Terminal) emph(s string) string { return t.st.Rich(s, Plain) }

// Out is where the terminal writes.
func (t *Terminal) Out() io.Writer { return t.out }

// approveWord is what the user types to approve a push. A whole word, so a
// stray Enter or "y" can't approve.
const approveWord = "push"

// Approve shows the review and asks the user to type approveWord. A
// mistype asks again. hash is what will be pushed; there is nothing of it
// to copy. On a terminal the review is browsed file by file (viewer.go);
// otherwise it is printed whole, and an empty line, n, no or q declines.
func (t *Terminal) Approve(r *Report, hash string) (bool, error) {
	defer t.Pause()()
	if t.Interactive() && os.Getenv("TERM") != "dumb" && len(r.Files) > 0 {
		return t.browse(r, hash)
	}
	fmt.Fprint(t.out, t.colorReview(r.String()))
	ok, err := t.askPush(hash, "as reviewed above", "cancel")
	if err == nil && !ok {
		t.declined()
	}
	return ok, err
}

// askPush asks for approveWord; false means the user didn't give it. back
// says what an empty line does.
func (t *Terminal) askPush(hash, what, back string) (bool, error) {
	fmt.Fprintf(t.out, "\n%s To push commit %s %s, type %s (Enter to %s): ",
		t.st.Cyan("›"), t.st.Yellow(hash[:min(len(hash), 7)]), what, t.st.Bold(approveWord), back)
	for {
		l, err := t.line()
		if err != nil {
			return false, err
		}
		switch strings.ToLower(l) {
		case approveWord:
			return true, nil
		case "", "n", "no", "q":
			return false, nil
		}
		fmt.Fprintf(t.out, "%s Type %s to push, or press Enter to %s: ", t.st.Cyan("›"), t.st.Bold(approveWord), back)
	}
}

func (t *Terminal) declined() {
	fmt.Fprintln(t.out, "  "+t.st.Yellow("Not approved; nothing pushed."))
}

// colorReview colors an already-sanitized review line by line.
func (t *Terminal) colorReview(r string) string {
	if !t.st.On {
		return r
	}
	lines := strings.SplitAfter(r, "\n")
	inDiff := false
	for i, l := range lines {
		body := strings.TrimRight(l, "\n")
		nl := l[len(body):]
		switch {
		case strings.HasPrefix(body, "!!!"):
			body = t.st.BoldRed(body)
		case strings.HasPrefix(body, "!!"):
			body = t.st.BoldYellow(body)
		case strings.HasPrefix(body, "== "):
			inDiff = body == "== Diff =="
			body = t.st.Bold(body)
		case strings.HasPrefix(body, "Push to:") || strings.HasPrefix(body, "Branch:") ||
			strings.HasPrefix(body, "Commit:") || strings.HasPrefix(body, "Remote:"):
			k, v, _ := strings.Cut(body, ":")
			body = t.st.Dim(k+":") + t.st.Bold(v)
		case inDiff && strings.HasPrefix(body, "diff --git"):
			body = t.st.Bold(body)
		case inDiff && (strings.HasPrefix(body, "+++") || strings.HasPrefix(body, "---")):
			body = t.st.Bold(body)
		case inDiff && strings.HasPrefix(body, "@@"):
			body = t.st.Cyan(body)
		case inDiff && strings.HasPrefix(body, "+"):
			body = t.st.Green(body)
		case inDiff && strings.HasPrefix(body, "-"):
			body = t.st.Red(body)
		}
		lines[i] = body + nl
	}
	return strings.Join(lines, "")
}

// Confirm asks a yes/no question; an empty answer means def.
func (t *Terminal) Confirm(q string, def bool) (bool, error) {
	defer t.Pause()()
	hint := "[y/N]"
	if def {
		hint = "[Y/n]"
	}
	fmt.Fprintf(t.out, "%s %s %s ", t.st.Cyan("?"), t.st.Rich(sanitize.String(strings.TrimSpace(q)), codeBold), t.st.Dim(hint))
	l, err := t.line()
	if err != nil {
		return false, err
	}
	switch strings.ToLower(l) {
	case "":
		return def, nil
	case "y", "yes":
		return true, nil
	}
	return false, nil
}

// Say prints a sanitized message.
func (t *Terminal) Say(msg string) { t.write(t.emph(sanitize.String(msg)) + "\n") }

// Warn prints a sanitized warning.
func (t *Terminal) Warn(msg string) {
	t.write(t.st.Yellow("  ! ") + t.st.Rich(sanitize.String(msg), YellowOn) + "\n")
}

// Info prints a sanitized note in the step list.
func (t *Terminal) Info(msg string) { t.write(t.st.Rich("  · "+sanitize.String(msg), DimCode) + "\n") }

// Header prints a section title, like "⛺ Opening zkrp".
func (t *Terminal) Header(icon, title string) {
	t.write("\n  " + icon + "  " + t.st.Bold(sanitize.String(title)) + "\n\n")
}

// Banner prints a highlighted status with detail lines.
func (t *Terminal) Banner(title string, lines []string) {
	var b strings.Builder
	b.WriteString("\n  " + t.st.Green("●") + " " + t.st.Bold(t.st.Green(sanitize.String(title))) + "\n")
	for _, l := range lines {
		b.WriteString("    " + t.st.Dim("│") + " " + t.emph(sanitize.String(l)) + "\n")
	}
	b.WriteString("\n")
	t.write(b.String())
}

// ShowDiff prints a sanitized config review with +/- lines colored.
func (t *Terminal) ShowDiff(text string) {
	var b strings.Builder
	for _, l := range strings.SplitAfter(sanitize.String(text), "\n") {
		body := strings.TrimRight(l, "\n")
		switch {
		case strings.HasPrefix(body, "+"):
			body = t.st.Green(body)
		case strings.HasPrefix(body, "-"):
			body = t.st.Red(body)
		case strings.HasPrefix(body, "Dev container config"), strings.HasPrefix(body, "These images"):
			body = t.st.Bold(body)
		}
		b.WriteString("  " + body + l[len(strings.TrimRight(l, "\n")):])
	}
	t.write(b.String())
}
