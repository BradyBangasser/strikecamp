package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"strikecamp/internal/flow"
	"strikecamp/internal/host/dotfiles"
	"strikecamp/internal/host/project"
	"strikecamp/internal/host/review"
)

func setupCmd() *cobra.Command {
	var ifNeeded bool
	c := &cobra.Command{
		Use:   "setup",
		Short: "Set your defaults: OS, configs, packages",
		Long: `Walks through your defaults: checks what camp needs, picks the OS new projects
use, and builds a profile from bundles (shell, prompt, CLI tools, editors,
Claude skills, your dnf packages). It writes ~/.config/strikecamp/profile.json,
the dotfiles list and the packages file (old versions are kept as .bak).
It runs by itself the first time you create or open a project.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if !review.IsTerminal(os.Stdin.Fd()) {
				return errors.New("`camp setup` needs a terminal")
			}
			if ifNeeded {
				return firstRun(cmd.Context())
			}
			return runSetup(cmd.Context(), false)
		},
	}
	c.Flags().BoolVar(&ifNeeded, "if-needed", false, "only if it has never run (what install.sh does)")
	return c
}

// firstRun starts setup when it has never run (or been skipped) and camp
// can prompt. Ctrl-D skips it for good; camp setup runs it later.
func firstRun(ctx context.Context) error {
	if !review.IsTerminal(os.Stdin.Fd()) || os.Getenv("STRIKECAMP_NO_SETUP") != "" {
		return nil
	}
	if p, err := project.LoadProfile(); err != nil || p != nil {
		return err
	}
	return runSetup(ctx, true)
}

func runSetup(ctx context.Context, first bool) error {
	return runSetupOn(ctx, &prompter{t: term, st: term.Style(), steps: 4}, first)
}

func runSetupOn(ctx context.Context, w *prompter, first bool) error {
	sub := "Your defaults for every project. Enter takes [defaults]; Ctrl-D cancels."
	if first {
		sub = "First time here: set your defaults (a minute). Ctrl-D skips; run `camp setup` any time."
	}
	w.title("🏕 ", "Set up camp", sub)
	err := setupSteps(ctx, w)
	if errors.Is(err, errCancelled) && first {
		w.say("")
		w.note("skipped; `camp setup` runs it any time")
		w.say("")
		return project.SaveProfile(&project.Profile{Skipped: true})
	}
	return err
}

// checks and detect look at the machine; tests replace them.
var (
	checks = flow.Checks
	detect = flow.Detect
)

func setupSteps(ctx context.Context, w *prompter) error {
	// 1. What camp relies on.
	w.step(1, "Checks", "what camp needs on this machine")
	blocked := false
	var cs []flow.Check
	w.spin("checking podman, git and gh", func() error { cs = checks(ctx); return nil })
	for _, c := range cs {
		switch {
		case c.OK:
			w.say("       %s %-13s %s", w.st.Green("✓"), c.Name, w.st.Rich(c.Detail, review.DimCode))
		case c.Need:
			blocked = true
			w.say("       %s %-13s %s", w.st.Red("✗"), c.Name, w.st.Rich(c.Detail, review.Plain))
		default:
			w.say("       %s %-13s %s", w.st.Yellow("!"), c.Name, w.st.Rich(c.Detail, review.Plain))
		}
	}
	if blocked {
		return errors.New("fix the ✗ items above, then run `camp setup` again")
	}

	prof, _ := project.LoadProfile()
	// 2. Default OS.
	var opts []option
	for _, o := range project.OSes {
		if o.Family == "Toolbx" {
			opts = append(opts, option{o.Key, o.Label})
		}
	}
	def := project.HostOS()
	if prof != nil && prof.OS != "" {
		def = prof.OS
	}
	osKey, err := w.choose(2, "Default OS", "for new projects (yours: "+project.HostOS()+"); `--os` or `camp os` picks per project", opts, def)
	if err != nil {
		return err
	}

	// 3. Starting point, then bundles.
	var det flow.Detection
	w.spin("looking at your home folder and packages", func() error { det = detect(ctx); return nil })
	w.note("found here: %s", orNone(strings.Join(det.Bundles, ", ")))
	var starts []option
	for _, s := range flow.Starters {
		starts = append(starts, option{s.Key, s.Label})
	}
	startDef := "match"
	if prof != nil && len(prof.Bundles) > 0 {
		starts = append([]option{{"current", "Keep your current profile: " + strings.Join(prof.Bundles, ", ")}}, starts...)
		startDef = "current"
	}
	start, err := w.choose(3, "Profile", "a starting point; you can adjust it next", starts, startDef)
	if err != nil {
		return err
	}
	var on []string
	switch start {
	case "current":
		on = prof.Bundles
	case "match":
		on = det.Bundles
	default:
		for _, s := range flow.Starters {
			if s.Key == start {
				on = s.Bundles
			}
		}
	}
	var bopts []option
	for _, b := range flow.Bundles {
		label := b.Label
		if b.Key == flow.HostBundle {
			switch {
			case det.HostErr != nil:
				continue // not a dnf host
			case len(det.HostPackages) == 0:
				label += " (none found)"
			default:
				label += fmt.Sprintf(" (%d: %s)", len(det.HostPackages), short(det.HostPackages, 5))
			}
		} else if !slices.Contains(det.Bundles, b.Key) {
			label += " · not found here"
		}
		bopts = append(bopts, option{b.Key, label})
	}
	bundles, err := w.toggle(4, "Bundles", "copied into every dev container; toolchains belong in project templates", bopts, on)
	if err != nil {
		return err
	}

	// Preview, then save.
	plan := flow.PlanSetup(osKey, bundles, det.HostPackages)
	var b *dotfiles.Bundle
	if err := w.spin("reading your configs", func() (err error) { b, err = plan.Preview(); return }); err != nil {
		return err
	}
	pkgs := plan.PackageEntries()
	rows := [][2]string{{"os", osLabel(project.NewOptions{OS: osKey})}, {"bundles", orNone(strings.Join(bundles, ", "))},
		{"configs", fmt.Sprintf("%d %s, %s", len(b.Files), plural(len(b.Files), "file", "files"), humanBytes(b.Size))},
		{"packages", orNone(short(pkgs, 8))}}
	w.box("Your profile", rows)
	for _, sk := range b.Skipped {
		w.say("  %s %s", w.st.Yellow("!"), w.st.Dim("skipped ~/"+sk.Path+": "+sk.Reason))
	}
	ok, err := w.t.Confirm("  Save it?", true)
	if err != nil || !ok {
		return errCancelled
	}
	backups, err := plan.Apply()
	if err != nil {
		return err
	}
	w.say("")
	w.ok("saved %s", w.st.Dim("(applies the next time you open each project)"))
	for _, bk := range backups {
		w.note("previous version kept: %s", bk)
	}
	offerCompletion(w)
	offerLogin(w)
	offerPrebuild(ctx, w)
	w.say("")
	return nil
}

// prebuild builds your dev image; tests replace it.
var prebuild = flow.Prebuild

// offerPrebuild builds the image every new project's dev container uses,
// so the first `camp open` doesn't have to.
func offerPrebuild(ctx context.Context, w *prompter) {
	ok, err := w.t.Confirm("  Build your dev image now? (every project uses it; the first `camp open` does it otherwise)", true)
	if err != nil || !ok {
		return
	}
	if err := prebuild(ctx, term); err != nil {
		w.bad(err.Error())
	}
}

// offerCompletion asks to install tab completion if it isn't yet.
func offerCompletion(w *prompter) {
	shell := userShell()
	path, err := completionTarget(shell)
	if err != nil || fileExists(path) {
		return
	}
	ok, err := w.t.Confirm("  Install tab completion for "+shell+"?", true)
	if err != nil || !ok {
		w.note("`camp completion install` does it later")
		return
	}
	path, hint, err := installCompletion(newRoot(), shell)
	if err != nil {
		w.bad(err.Error())
		return
	}
	w.ok("tab completion: %s %s", path, w.st.Dim("(open a new shell)"))
	if hint != "" {
		w.say("       %s %s", w.st.Yellow("!"), hint)
	}
}

func orNone(s string) string {
	if s == "" {
		return "(none)"
	}
	return s
}

// short joins up to n items, then "and k more".
func short(items []string, n int) string {
	if len(items) <= n {
		return strings.Join(items, ", ")
	}
	return strings.Join(items[:n], ", ") + fmt.Sprintf(" and %d more", len(items)-n)
}

func humanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}
