package flow

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"strikecamp/internal/host/podman"
	"strikecamp/internal/host/project"
	"strikecamp/internal/host/review"
	"strikecamp/internal/sanitize"
)

// Picking tools: languages, command-line tools, AI agents and any distro
// package. It happens on the host only, before a container is made or
// after its shell has ended; nothing in a container can ask for it.

// ErrNoPicker: there's no terminal to show the picker on.
var ErrNoPicker = errors.New("no terminal to pick tools on")

// PickTools shows the picker with on ticked and hide left out.
func PickTools(ui UI, on, hide []string) ([]string, error) {
	m, ok := ui.(interface {
		Pick(string, []review.MenuItem, []string, func(string) bool) ([]string, error)
		Interactive() bool
	})
	if !ok || !m.Interactive() {
		return nil, ErrNoPicker
	}
	var items []review.MenuItem
	add := func(key, note string) {
		if !slices.Contains(hide, key) {
			items = append(items, review.MenuItem{Key: key, Note: note})
		}
	}
	for _, k := range project.Kits {
		add(k.Key, "language · "+k.Label)
	}
	for _, t := range project.Tools {
		if t.Agent {
			add(t.Key, "AI agent · "+t.Label)
		} else {
			add(t.Key, t.Label)
		}
	}
	return m.Pick("  ", items, on, func(s string) bool { return project.ValidPackage(s) && !slices.Contains(hide, s) })
}

// SetTools shows the picker for a project or sandbox and applies it.
func SetTools(ctx context.Context, name string, ui UI) error {
	s, err := loadAny(name)
	if err != nil {
		return err
	}
	changed, err := s.pickMore(ui)
	if err != nil {
		return err
	}
	if !changed {
		info(ui, "nothing changed")
		return nil
	}
	return s.applyTools(ctx, ui)
}

// AddTools is SetTools with the names given.
func AddTools(ctx context.Context, name string, names []string, ui UI) error {
	s, err := loadAny(name)
	if err != nil {
		return err
	}
	added, err := s.p.AddTools(names)
	if err != nil {
		return err
	}
	if len(added) == 0 && len(s.p.Pending) == 0 {
		info(ui, name+" already has "+strings.Join(names, ", "))
		return nil
	}
	return s.applyTools(ctx, ui)
}

// pickMore shows the picker and records the choice. A sandbox keeps what's
// installed in it, so there only what it lacks is offered.
func (s *session) pickMore(ui UI) (bool, error) {
	have := s.p.ToolNames()
	if s.p.Sandbox {
		names, err := PickTools(ui, nil, have)
		if err != nil || len(names) == 0 {
			return false, err
		}
		_, err = s.p.AddTools(names)
		return err == nil, err
	}
	names, err := PickTools(ui, have, nil)
	if err != nil {
		return false, err
	}
	gone := slices.DeleteFunc(slices.Clone(have), func(x string) bool { return slices.Contains(names, x) })
	if len(gone) > 0 {
		if err := s.p.RemoveTools(gone); err != nil {
			return false, err
		}
	}
	added, err := s.p.AddTools(names)
	return len(added)+len(gone) > 0, err
}

// applyTools installs into a running sandbox now. Otherwise the next open
// does it: a project's image is rebuilt, a sandbox gets what's pending.
func (s *session) applyTools(ctx context.Context, ui UI) error {
	if s.p.Sandbox {
		if up, err := podman.Running(ctx, s.p.ShellName()); err == nil && up {
			if err := s.ensureProxy(ctx); err != nil {
				return fmt.Errorf("proxy: %w", err)
			}
			s.installPending(ctx, ui)
			return nil
		}
	}
	info(ui, fmt.Sprintf("%s: %s; `camp open %s` installs what's new", s.p.Name, orNothing(s.p.ToolNames()), s.p.Name))
	return nil
}

func orNothing(names []string) string {
	if len(names) == 0 {
		return "no tools"
	}
	return strings.Join(names, ", ")
}

// installPending installs a sandbox's newly picked tools in its container,
// as root there, through its own proxy. If that fails they stay pending
// for the next open; it never stops the sandbox from opening.
func (s *session) installPending(ctx context.Context, ui UI) {
	names := s.p.Pending
	if len(names) == 0 {
		return
	}
	specs, _ := buildSpecs(project.ToolSpecs(names))
	pr := step(ui, "Installing "+strings.Join(names, ", "))
	args := append([]string{"exec", "--user", "0", s.p.ShellName(), "sh", "-c", installScript, "sh"}, specs...)
	out, err := podman.Run(ctx, args...)
	if err != nil {
		pr.Done(err)
		review.WarnOn(ui, "the tools weren't installed (the next open tries again): "+err.Error())
		return
	}
	pr.Done(nil)
	s.p.Pending = nil
	if err := s.p.Save(); err != nil {
		review.WarnOn(ui, err.Error())
	}
	var missing []string
	for _, l := range strings.Split(out, "\n") {
		if m, ok := strings.CutPrefix(strings.TrimSpace(l), "camp-missing: "); ok {
			missing = append(missing, sanitize.String(m))
		}
	}
	if len(missing) > 0 {
		review.WarnOn(ui, "couldn't be installed: "+strings.Join(missing, ", "))
	}
}
