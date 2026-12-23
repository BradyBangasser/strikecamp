package flow

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"strikecamp/internal/config"
	"strikecamp/internal/host/podman"
	"strikecamp/internal/host/project"
	"strikecamp/internal/host/review"
)

// A sandbox is a container to play in: your OS, packages and configs, sudo,
// and a way out only through its proxy, like a dev container, but with no
// repo, staging server or token. Saving it keeps the container itself, so
// what you installed is still there; deleting it leaves nothing.

// SandboxOptions control Sandbox.
type SandboxOptions struct {
	// Name of a saved sandbox to open, or of a new one ("" picks box-N).
	Name string
	// For a new one:
	OS    string
	Tools []string // languages (project.Kits) or distro packages
	Allow []string
	Ports []int

	Remove bool // delete it at the end without asking
	UI     UI
	Shell  bool
}

// Sandbox opens a sandbox, creating it if there's none of that name, and
// returns its name. With Shell it attaches one and, as it ends, asks
// whether to save or delete.
func Sandbox(ctx context.Context, o SandboxOptions) (string, error) {
	if !podman.Supported("build") {
		return "", errors.New("camp sandbox doesn't work on Apptainer (camp engine podman switches)")
	}
	created := false
	if o.Name == "" || !project.Exists(o.Name) {
		p, err := newSandbox(o)
		if err != nil {
			return "", err
		}
		o.Name, created = p.Name, true
	}
	s, err := loadAny(o.Name)
	if err != nil {
		return o.Name, err
	}
	if !s.p.Sandbox {
		return o.Name, fmt.Errorf("%s is a project, not a sandbox (camp open %s)", o.Name, o.Name)
	}
	if !created && (o.OS != "" || len(o.Tools)+len(o.Allow)+len(o.Ports) > 0) {
		return o.Name, fmt.Errorf("%s exists already: --os, --tools, --allow and --port are for new sandboxes (install packages inside it; camp allow %s <domain>)", o.Name, o.Name)
	}
	verb := "Opening sandbox "
	if created {
		verb = "Making sandbox "
	}
	ui := o.UI
	header(ui, "🏖", verb+o.Name)
	if err := s.startSandbox(ctx, ui); err != nil {
		if created { // nothing of yours is in it yet
			if derr := s.teardown(context.WithoutCancel(ctx), false); derr != nil {
				return o.Name, errors.Join(err, derr)
			}
		}
		return o.Name, err
	}
	if !o.Shell {
		return o.Name, nil
	}
	if err := s.attach(ctx, ui, func() {}); err != nil {
		return o.Name, err
	}
	// Even if camp is being ended (a closed terminal), finish the job.
	bg := context.WithoutCancel(ctx)
	header(ui, "🏖", "Leaving "+o.Name)
	keep := !o.Remove
	if keep {
		if keep, err = keepSandbox(ui, o.Name); err != nil {
			s.stopAll(bg)
			return o.Name, err
		}
	}
	if !keep {
		return o.Name, s.deleteSandbox(bg, ui)
	}
	if err := run1(ui, "Stopping it", func() error { s.stopAll(bg); return nil }); err != nil {
		return o.Name, err
	}
	info(ui, "saved "+o.Name+"; camp sandbox "+o.Name+" opens it again, camp sandbox rm "+o.Name+" deletes it")
	return o.Name, nil
}

func newSandbox(o SandboxOptions) (*project.Project, error) {
	n := project.SandboxOptions{Name: o.Name, OS: o.OS, Allow: o.Allow, Ports: o.Ports}
	for _, t := range o.Tools {
		if _, ok := project.FindKit(t); ok {
			n.Kits = append(n.Kits, t)
		} else if pkgRE.MatchString(t) {
			n.Packages = append(n.Packages, t)
		} else {
			return nil, fmt.Errorf("%q is neither a language (%s) nor a package name", t, project.KitKeys())
		}
	}
	return project.NewSandbox(n)
}

// startSandbox starts the sandbox's proxy and container. An existing
// container is started as it is, never replaced: it holds the user's work.
func (s *session) startSandbox(ctx context.Context, ui UI) error {
	p := s.p
	err := podman.CheckOwned(ctx, podman.Container, p.ShellName(), p.Name)
	exists := err == nil
	if err != nil && !errors.Is(err, podman.ErrNotFound) {
		return err
	}
	if !exists {
		if err := s.mine(ctx, ui); err != nil {
			return err
		}
	}
	pr := step(ui, "Starting the egress proxy")
	if err := s.ensureProxy(ctx); err != nil {
		pr.Done(err)
		return fmt.Errorf("proxy: %w", err)
	}
	pr.DoneWith(fmt.Sprintf("%d %s allowed", len(s.allowlist()), plural(len(s.allowlist()), "domain", "domains")), nil)
	if exists {
		if err := run1(ui, "Starting the container", func() error { return s.restartSandbox(ctx) }); err != nil {
			return err
		}
	} else if err := s.createSandbox(ctx, ui); err != nil {
		return err
	}
	s.copyConfigs(ctx, ui)
	s.sandboxBanner(ctx, ui)
	return nil
}

func (s *session) restartSandbox(ctx context.Context) error {
	p := s.p
	image, err := podman.Run(ctx, "container", "inspect", "--format", "{{.Image}}", p.ShellName())
	if err != nil {
		return err
	}
	dev := &s.approved().Plan.Dev
	if err := podman.Verify(ctx, p.ShellName(), strings.TrimSpace(image), containerVolumes(p, dev, true), containerEnv(p, dev, nil)); err != nil {
		return err
	}
	_, err = podman.Run(ctx, "start", p.ShellName())
	if err != nil && portTaken(err) {
		return fmt.Errorf("a port it publishes %v is in use; stop what uses it and try again: %w", p.Ports, err)
	}
	return err
}

func (s *session) createSandbox(ctx context.Context, ui UI) error {
	p, dev := s.p, &s.approved().Plan.Dev
	var image string
	if err := run1(ui, "Getting the image", func() (err error) { image, err = s.imageFor(ctx, dev); return }); err != nil {
		return err
	}
	image = s.addPersonal(ctx, ui, image)
	image = s.addKits(ctx, ui, image)
	u := s.shellUser()
	return run1(ui, "Starting the container", func() error {
		if err := podman.EnsureVolume(ctx, p.WorkVolume(), p.Name, podman.RoleWork); err != nil {
			return err
		}
		create := func() error {
			return s.ensureContainer(ctx, shellArgs(p, image, dev, nil, u), image, containerVolumes(p, dev, true), containerEnv(p, dev, nil))
		}
		if err := create(); err != nil {
			return err
		}
		if err := startPorts(ctx, p, p.ShellName(), create); err != nil {
			return err
		}
		if err := s.setupUser(ctx, u); err != nil {
			return err
		}
		if err := s.ownWork(ctx); err != nil {
			return err
		}
		args := append([]string{"exec"}, s.execUser()...)
		if _, err := podman.Run(ctx, append(args, p.ShellName(), "mkdir", "-p", config.Workspace)...); err != nil {
			return err
		}
		_, err := podman.Run(ctx, "exec", "--user", "0", p.ShellName(), "sh", "-c", mirrorScript)
		return err
	})
}

// mirrorScript lets the package manager work through the proxy, which
// allows one mirror, not the arbitrary ones distros pick.
const mirrorScript = `if command -v dnf >/dev/null 2>&1; then
` + dnfMirror + `elif command -v pacman >/dev/null 2>&1; then
` + pacmanMirror + `fi
exit 0
`

func (s *session) sandboxBanner(ctx context.Context, ui UI) {
	if ui == nil {
		return
	}
	var lines []string
	if ports, err := loopbackPorts(ctx, s.p.ShellName()); err == nil {
		for _, port := range ports {
			lines = append(lines, fmt.Sprintf("port %d → http://127.0.0.1:%d", port, port))
		}
	}
	install := "sudo dnf install"
	if o, ok := project.OSForImage(s.p.Image); ok {
		switch o.Distro {
		case "ubuntu", "debian":
			install = "sudo apt update, then sudo apt install"
		case "arch":
			install = "sudo pacman -Sy"
		}
	}
	lines = append(lines, "add packages with "+install,
		"on your computer, camp allow "+s.p.Name+" <domain> lets it reach more",
		"exit the shell to save or delete it")
	s.putSummary(ctx, ui, "sandbox", nil, lines)
}

// keepSandbox asks what to do as the shell ends. Anything but a clear
// "delete" keeps it.
func keepSandbox(ui UI, name string) (bool, error) {
	if m, ok := ui.(interface {
		Select(string, []review.MenuItem, int) (int, error)
		Interactive() bool
	}); ok && m.Interactive() {
		i, err := m.Select("  ", []review.MenuItem{
			{Key: "Save", Note: "keep it on disk, stopped, with everything you installed"},
			{Key: "Delete", Note: "delete it and every file in it"},
		}, 0)
		if errors.Is(err, review.ErrCancelled) {
			return true, nil
		}
		return i != 1, err
	}
	return ui.Confirm("Save "+name+" (No deletes it and every file in it)?", true)
}

func (s *session) deleteSandbox(ctx context.Context, ui UI) error {
	return run1(ui, "Deleting "+s.p.Name, func() error { return s.teardown(ctx, false) })
}

// DeleteSandbox deletes a sandbox and everything in it.
func DeleteSandbox(ctx context.Context, name string, ui UI) error {
	s, err := loadAny(name)
	if err != nil {
		return err
	}
	if !s.p.Sandbox {
		return fmt.Errorf("%s is a project, not a sandbox", name)
	}
	return s.deleteSandbox(ctx, ui)
}

// SandboxInfo describes a sandbox for camp sandbox list.
type SandboxInfo struct {
	P       *project.Project
	Running bool
}

// Sandboxes lists the sandboxes, newest first.
func Sandboxes(ctx context.Context) ([]SandboxInfo, error) {
	names, err := project.Names()
	if err != nil {
		return nil, err
	}
	var out []SandboxInfo
	for _, n := range names {
		p, err := project.Load(n)
		if err != nil || !p.Sandbox {
			continue
		}
		up, _ := podman.Running(ctx, p.ShellName())
		out = append(out, SandboxInfo{p, up})
	}
	slices.SortFunc(out, func(a, b SandboxInfo) int { return b.P.CreatedAt.Compare(a.P.CreatedAt) })
	return out, nil
}
