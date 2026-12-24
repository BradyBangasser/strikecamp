package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"strikecamp/internal/host/hostgit"
	"strikecamp/internal/host/project"
	"strikecamp/internal/host/templates"
	"strikecamp/internal/sanitize"
	"strikecamp/internal/validate"
)

// wizard walks through creating a project: remote, name, template (for an
// empty repo) and OS. Branch, allowlist and ports come from the remote,
// the template and flags; camp open suggests presets later.
type wizard struct {
	prompter
	probe  func(ctx context.Context, url string) (*hostgit.RemoteInfo, error)
	exists func(name string) bool
	gh     bool // gh is installed: an empty remote answer creates a GitHub repo
}

// run asks for everything pre doesn't settle and returns the options and
// whether to open the project afterwards.
func (w *wizard) run(ctx context.Context, pre project.NewOptions, g ghOptions) (project.NewOptions, ghOptions, bool, error) {
	o := pre
	w.steps = 4
	w.title("⛺", "Pitch a new camp", "A disposable, sandboxed home for one repo. Enter takes [defaults]; Ctrl-D cancels.")

	var info *hostgit.RemoteInfo
	hint := "where your code is pushed; fixed once the camp exists"
	if w.gh {
		hint = "a git URL, or Enter to create a private GitHub repo with gh"
	}
	remote, err := w.ask(1, "Remote", hint, o.Remote, func(s string) (string, error) {
		if s == "" {
			if !w.gh {
				return "", errors.New("a remote is required (https://…, git@host:path, or a local path); install gh to have camp create one")
			}
			info = &hostgit.RemoteInfo{}
			w.ok("a new private GitHub repo %s", w.st.Dim("(created when you confirm)"))
			return "", nil
		}
		if err := validate.RemoteURL(s); err != nil {
			return "", err
		}
		var i *hostgit.RemoteInfo
		err := w.spin("checking "+sanitize.String(s), func() (err error) { i, err = w.probe(ctx, s); return })
		if err != nil {
			msg := err.Error()
			if i := strings.Index(msg, "fatal: "); i >= 0 {
				msg = msg[i:] // git's own message, not camp's command line
			}
			first, _, _ := strings.Cut(msg, "\n")
			return "", fmt.Errorf("can't reach it: %s", first)
		}
		info = i
		if i.Branches == 0 {
			w.ok("reachable · empty %s", w.st.Dim("(camp makes the first commit)"))
		} else {
			w.ok("reachable · %d %s · default %s", i.Branches, plural(i.Branches, "branch", "branches"), sanitize.String(i.DefaultBranch))
		}
		return s, nil
	})
	if err != nil {
		return o, g, false, err
	}
	o.Remote, g.create = remote, remote == ""
	if o.Branch == "" {
		o.Branch = info.DefaultBranch
	}

	nameDef := o.Name
	if nameDef == "" {
		nameDef = validate.NameFromRemote(remote)
	}
	if o.Name, err = w.ask(2, "Name", "lowercase letters, digits and dashes", nameDef, func(s string) (string, error) {
		if err := validate.ProjectName(s); err != nil {
			return "", err
		}
		if w.exists(s) {
			return "", fmt.Errorf("a camp named %s already exists", s)
		}
		return s, nil
	}); err != nil {
		return o, g, false, err
	}

	if info.Branches == 0 {
		var opts []option
		for _, t := range templates.All() {
			opts = append(opts, option{t.Key, t.Label})
		}
		def := o.Template
		if def == "" {
			def = templates.Blank
		}
		if o.Template, err = w.choose(3, "Template", "the empty repo's first commit", opts, def); err != nil {
			return o, g, false, err
		}
	} else {
		o.Template = ""
		w.step(3, "Template", "")
		w.note("skipped: the repo already has commits")
	}

	if o.Image == "" {
		var opts []option
		for _, os := range project.OSes {
			if os.Family == "Toolbx" {
				opts = append(opts, option{os.Key, os.Label})
			}
		}
		def := o.OS
		if def == "" {
			def = project.DefaultOSKey()
		}
		if !slices.ContainsFunc(opts, func(x option) bool { return x.key == def }) {
			opts = append(opts, option{def, osLabel(project.NewOptions{OS: def})})
		}
		if o.OS, err = w.choose(4, "OS", "the dev container's base; `camp os` changes it later", opts, def); err != nil {
			return o, g, false, err
		}
	}

	w.summary(o, g)
	ok, err := w.t.Confirm("  Pitch it?", true)
	if err != nil || !ok {
		return o, g, false, errCancelled
	}
	return o, g, true, nil
}

func (w *wizard) summary(o project.NewOptions, g ghOptions) {
	remote := o.Remote
	if g.create {
		remote = "new private GitHub repo " + o.Name + " (gh)"
	}
	branch := o.Branch
	if branch == "" {
		branch = "main"
	}
	rows := [][2]string{{"remote", remote}, {"branch", branch}, {"os", osLabel(o)}}
	allow, ports := slices.Clone(o.Allow), slices.Clone(o.Ports)
	if t, err := templates.Find(o.Template); err == nil && t.Key != templates.Blank {
		rows = append(rows, [2]string{"template", t.Label})
		allow = append(slices.Clone(t.Presets), allow...)
		ports = append(slices.Clone(t.Ports), ports...)
	}
	if len(allow) == 0 {
		rows = append(rows, [2]string{"internet", "none (`camp allow` adds domains or presets)"})
	} else {
		rows = append(rows, [2]string{"internet", strings.Join(allow, ", ") + " (and the OS's package mirrors)"})
	}
	if len(ports) > 0 {
		rows = append(rows, [2]string{"ports", joinInts(ports) + " on 127.0.0.1"})
	}
	w.box(o.Name, rows)
}

func osLabel(o project.NewOptions) string {
	if o.Image != "" {
		if os, ok := project.OSForImage(o.Image); ok {
			return os.Label + " (" + os.Family + ")"
		}
		return o.Image
	}
	key := o.OS
	if key == "" {
		key = project.DefaultOSKey()
	}
	os, err := project.FindOS(key)
	if err != nil {
		return key
	}
	return os.Label + " (" + os.Family + ")"
}

func parsePorts(s string) ([]int, error) {
	var out []int
	for _, f := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' }) {
		n, err := strconv.Atoi(f)
		if err != nil || validate.Port(n) != nil {
			return nil, fmt.Errorf("invalid port %q", f)
		}
		if !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return out, nil
}

func joinInts(ns []int) string {
	var s []string
	for _, n := range ns {
		s = append(s, strconv.Itoa(n))
	}
	return strings.Join(s, ", ")
}
