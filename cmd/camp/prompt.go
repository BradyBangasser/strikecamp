package main

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"strikecamp/internal/host/review"
	"strikecamp/internal/sanitize"
)

// prompter draws camp's line-based wizards: numbered steps, a default in
// brackets that Enter accepts, menus by number or name, and a summary box.
type prompter struct {
	t     *review.Terminal
	st    review.Style
	steps int
}

var errCancelled = errors.New("cancelled; nothing was changed")

func (w *prompter) say(format string, a ...any) { fmt.Fprintf(w.t.Out(), format+"\n", a...) }

// title opens a wizard.
func (w *prompter) title(icon, title, sub string) {
	w.say("")
	w.say("  %s  %s", icon, w.st.Bold(title))
	w.say("     %s", w.st.Rich(sub, review.DimCode))
}

// step prints a step heading.
func (w *prompter) step(n int, label, hint string) {
	w.say("")
	w.say("  %s  %s  %s", w.st.Dim(fmt.Sprintf("%d/%d", n, w.steps)), w.st.Bold(label), w.st.Rich(hint, review.DimCode))
}

func (w *prompter) ok(format string, a ...any) {
	w.say("       %s %s", w.st.Green("✓"), w.st.Rich(fmt.Sprintf(format, a...), review.Plain))
}
func (w *prompter) bad(msg string) {
	w.say("       %s %s", w.st.Red("✗"), w.st.Rich(sanitize.String(msg), review.Plain))
}
func (w *prompter) note(format string, a ...any) {
	w.say("       %s", w.st.Rich(fmt.Sprintf(format, a...), review.DimCode))
}

// read asks for one line; Ctrl-D cancels.
func (w *prompter) read(def string) (string, error) {
	prompt := "       " + w.st.Cyan("›") + " "
	if def != "" {
		prompt += w.st.Dim("["+sanitize.String(def)+"]") + " "
	}
	in, err := w.t.Ask(prompt)
	if err != nil {
		return "", errCancelled
	}
	if in == "" {
		in = def
	}
	return in, nil
}

// ask prompts until check accepts the answer. An empty answer means def.
func (w *prompter) ask(n int, label, hint, def string, check func(string) (string, error)) (string, error) {
	w.step(n, label, hint)
	for {
		in, err := w.read(def)
		if err != nil {
			return "", err
		}
		v, err := check(in)
		if err == nil {
			return v, nil
		}
		w.bad(err.Error())
	}
}

// option is a menu entry.
type option struct{ key, label string }

const indent = "       "

// spin shows a spinner while f runs (on a terminal).
func (w *prompter) spin(title string, f func() error) error {
	stop := w.t.Spin(indent, title)
	err := f()
	stop()
	return err
}

func items(opts []option) []review.MenuItem {
	out := make([]review.MenuItem, len(opts))
	for i, o := range opts {
		out[i] = review.MenuItem{Key: o.key, Note: o.label}
	}
	return out
}

// choose shows a menu (arrow keys on a terminal, else numbered) and
// returns the chosen key.
func (w *prompter) choose(n int, label, hint string, opts []option, def string) (string, error) {
	w.step(n, label, hint)
	if w.t.Interactive() {
		cur := max(0, slices.IndexFunc(opts, func(o option) bool { return o.key == def }))
		i, err := w.t.Select(indent, items(opts), cur)
		if err != nil {
			return "", errCancelled
		}
		w.ok("%s  %s", w.st.Bold(opts[i].key), w.st.Dim(opts[i].label))
		return opts[i].key, nil
	}
	defN := ""
	for i, o := range opts {
		mark := ""
		if o.key == def {
			defN, mark = strconv.Itoa(i+1), w.st.Dim("  (default)")
		}
		w.say("       %s  %-10s %s%s", w.st.Cyan(strconv.Itoa(i+1)), o.key, w.st.Dim(o.label), mark)
	}
	for {
		in, err := w.read(defN)
		if err != nil {
			return "", err
		}
		if k, ok := pick(opts, in); ok {
			return k, nil
		}
		w.bad(fmt.Sprintf("pick 1–%d", len(opts)))
	}
}

// toggle shows a checklist; numbers or names flip entries, Enter accepts.
func (w *prompter) toggle(n int, label, hint string, opts []option, on []string) ([]string, error) {
	w.step(n, label, hint)
	if w.t.Interactive() {
		ticks := make([]bool, len(opts))
		for i, o := range opts {
			ticks[i] = slices.Contains(on, o.key)
		}
		ticks, err := w.t.MultiSelect(indent, items(opts), ticks)
		if err != nil {
			return nil, errCancelled
		}
		var out []string
		for i, o := range opts {
			if ticks[i] {
				out = append(out, o.key)
			}
		}
		if len(out) == 0 {
			w.ok("(none)")
		} else {
			w.ok("%s", strings.Join(out, ", "))
		}
		return out, nil
	}
	sel := slices.Clone(on)
	for i, o := range opts {
		box := w.st.Dim("[ ]")
		if slices.Contains(sel, o.key) {
			box = w.st.Green("[x]")
		}
		w.say("       %s %s  %-8s %s", box, w.st.Cyan(strconv.Itoa(i+1)), o.key, w.st.Dim(o.label))
	}
	ordered := func() []string {
		var out []string
		for _, o := range opts { // menu order
			if slices.Contains(sel, o.key) {
				out = append(out, o.key)
			}
		}
		return out
	}
	for {
		in, err := w.t.Ask("       " + w.st.Cyan("›") + " " + w.st.Dim("numbers or names to flip, Enter to accept") + " ")
		if err != nil {
			return nil, errCancelled
		}
		if strings.TrimSpace(in) == "" {
			return ordered(), nil
		}
		for _, f := range strings.FieldsFunc(in, func(r rune) bool { return r == ',' || r == ' ' }) {
			k, ok := pick(opts, f)
			if !ok {
				w.bad(fmt.Sprintf("%q isn't on the list", f))
				continue
			}
			if i := slices.Index(sel, k); i >= 0 {
				sel = slices.Delete(sel, i, i+1)
			} else {
				sel = append(sel, k)
			}
		}
		cur := strings.Join(ordered(), ", ")
		if cur == "" {
			cur = "(none)"
		}
		w.say("       %s %s", w.st.Dim("on:"), cur)
	}
}

func pick(opts []option, in string) (string, bool) {
	in = strings.TrimSpace(strings.ToLower(in))
	if n, err := strconv.Atoi(in); err == nil && n >= 1 && n <= len(opts) {
		return opts[n-1].key, true
	}
	for _, o := range opts {
		if o.key == in {
			return o.key, true
		}
	}
	return "", false
}

// box prints a summary: a title, then key/value rows.
func (w *prompter) box(title string, rows [][2]string) {
	w.say("")
	w.say("  %s %s %s", w.st.Dim("┌"), w.st.Bold(title), w.st.Dim(strings.Repeat("─", max(4, 44-len(title)))))
	for _, r := range rows {
		w.say("  %s %-9s %s", w.st.Dim("│"), r[0], w.st.Rich(sanitize.String(r[1]), review.Plain))
	}
	w.say("  %s", w.st.Dim("└"+strings.Repeat("─", 46)))
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}
