package flow

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"slices"
	"strings"

	"strikecamp/internal/config"
	"strikecamp/internal/host/hostgit"
	"strikecamp/internal/host/podman"
	"strikecamp/internal/host/project"
	"strikecamp/internal/host/review"
	"strikecamp/internal/sanitize"
	"strikecamp/internal/validate"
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
	Tools []string // languages, other tools or distro packages; nil shows the picker
	Allow []string
	Ports []int

	// Code opens VS Code beside the shell. A sandbox remembers it. If it's
	// nil and the picker is shown, camp asks.
	Code *bool

	AI []string // agents that use their saved login; nil leaves it as it is

	Remove bool // delete it at the end without asking
	UI     UI
	Shell  bool
}

// Sandbox opens a sandbox, creating it if there's none of that name, and
// returns its name. With Shell it attaches one and, as it ends, asks
// whether to save or delete.
func Sandbox(ctx context.Context, o SandboxOptions) (string, error) {
	if !podman.Supported("build") {
		return "", errors.New("`camp sandbox` doesn't work on Apptainer (`camp engine podman` switches)")
	}
	created := false
	if o.Name == "" || !project.Exists(o.Name) {
		if err := pickNew(&o); err != nil {
			return "", err
		}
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
		return o.Name, fmt.Errorf("%s is a project, not a sandbox (`camp open %s`)", o.Name, o.Name)
	}
	if !created && (o.OS != "" || len(o.Tools)+len(o.Allow)+len(o.Ports) > 0) {
		return o.Name, fmt.Errorf("%s exists already: --os, --tools, --allow and --port are for new sandboxes (`camp tools %s` adds tools, `camp allow %s <domain>` domains)", o.Name, o.Name, o.Name)
	}
	if o.AI != nil {
		if err := setAI(s.p, o.AI); err != nil {
			return o.Name, err
		}
	}
	if created {
		if err := s.newBox(o); err != nil {
			return o.Name, errors.Join(err, s.teardown(context.WithoutCancel(ctx), false))
		}
	}
	if o.Code != nil && *o.Code != s.p.Code {
		s.p.Code = *o.Code
		if err := s.p.Save(); err != nil {
			return o.Name, err
		}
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
	// Even if camp is being ended (a closed terminal), finish the job.
	bg := context.WithoutCancel(ctx)
	for {
		closeCode := s.openCodeWindow(ctx, ui, OpenOptions{Code: s.p.Code})
		stopInner := ServeInner(ctx, s.p.Name, s.p.ShellName())
		err := s.attach(ctx, ui, func() { closeCode(); stopInner() })
		if err != nil {
			return o.Name, err
		}
		header(ui, "🏖", "Leaving "+o.Name)
		choice := boxDelete
		if !o.Remove {
			if choice, err = leaveSandbox(ui, o.Name); err != nil {
				s.stopAll(bg)
				return o.Name, err
			}
		}
		if choice == boxDelete {
			return o.Name, s.deleteSandbox(bg, ui)
		}
		s.offerExtensions(ctx, ui)
		if choice == boxSave {
			break
		}
		// Tools: install them, then back to the shell. Cancelling the
		// picker goes back too.
		if _, err := s.pickMore(ui); err != nil && !errors.Is(err, review.ErrCancelled) {
			review.WarnOn(ui, err.Error())
		} else if err := s.offerLogins(ui, s.p.Packages); err != nil {
			review.WarnOn(ui, err.Error())
		} else if err := s.startSandbox(ctx, ui); err != nil {
			s.stopAll(bg)
			return o.Name, err
		}
	}
	if err := run1(ui, "Stopping it", func() error { s.stopAll(bg); return nil }); err != nil {
		return o.Name, err
	}
	info(ui, "saved "+o.Name+"; `camp sandbox "+o.Name+"` opens it again, `camp sandbox rm "+o.Name+"` deletes it")
	return o.Name, nil
}

// pickNew asks for a new sandbox's tools, and whether to open VS Code, on
// a terminal and unless they were given.
func pickNew(o *SandboxOptions) error {
	if !o.Shell || o.Tools != nil {
		return nil
	}
	header(o.UI, "🧰", "Tools for the sandbox")
	names, err := PickTools(o.UI, nil, nil)
	if errors.Is(err, ErrNoPicker) {
		return nil
	} else if err != nil {
		return err
	}
	o.Tools = names
	if o.Code == nil && codeAvailable() {
		yes, err := o.UI.Confirm("Open VS Code beside the shell?", vscodeWanted())
		if err != nil {
			return err
		}
		o.Code = &yes
	}
	return nil
}

// newBox finishes a sandbox's record before its container is made: what
// --ai added goes into its image, and picked agents may get their login.
func (s *session) newBox(o SandboxOptions) error {
	s.p.Pending = nil
	if err := s.p.Save(); err != nil {
		return err
	}
	if o.AI == nil && o.Shell {
		return s.offerLogins(o.UI, s.p.Packages)
	}
	return nil
}

func newSandbox(o SandboxOptions) (*project.Project, error) {
	kits, pkgs, err := project.SplitTools(o.Tools)
	if err != nil {
		return nil, err
	}
	return project.NewSandbox(project.SandboxOptions{Name: o.Name, OS: o.OS, Kits: kits, Packages: pkgs,
		Allow: o.Allow, Ports: o.Ports, Code: o.Code != nil && *o.Code})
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
	s.installPending(ctx, ui)
	s.copyConfigs(ctx, ui)
	s.aiStep(ctx, ui)
	if s.p.Code {
		// The sidecar runs on a fresh image with the same tools: it shares
		// /work with the sandbox, not what you installed by hand.
		if image, err := s.codeImage(ctx, ui); err != nil {
			review.WarnOn(ui, "VS Code didn't start: "+err.Error())
		} else {
			s.codeStep(ctx, ui, image)
		}
	}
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
		return s.prepareBox(ctx, u)
	})
}

// prepareBox does what a new sandbox container needs as root (the shell
// user's home and sudo, /work and the workspace, the package mirror) in one
// exec: each exec costs a round trip through the container engine.
func (s *session) prepareBox(ctx context.Context, u *project.HostUser) error {
	if !podman.Supported("sudo") { // Apptainer: no root to do it as
		if err := s.setupUser(ctx, u); err != nil {
			return err
		}
		if err := s.ownWork(ctx); err != nil {
			return err
		}
		args := append([]string{"exec"}, s.execUser()...)
		if _, err := podman.Run(ctx, append(args, s.p.ShellName(), "mkdir", "-p", config.Workspace)...); err != nil {
			return err
		}
		_, err := podman.Run(ctx, "exec", "--user", "0", s.p.ShellName(), "sh", "-c", mirrorScript)
		return err
	}
	var b strings.Builder
	b.WriteString(userScript(u) + "\n")
	b.WriteString("mkdir -p " + config.Workspace + "\n")
	if owner := s.workOwner(); owner != "" {
		b.WriteString("chown " + owner + " /work " + config.Workspace + "\n")
	}
	b.WriteString(mirrorScript)
	_, err := podman.Run(ctx, "exec", "--user", "0", s.p.ShellName(), "sh", "-c", b.String())
	return err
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
	if ok, _ := podman.Running(ctx, s.p.Sidecar(project.SidecarCode).SidecarName()); ok {
		lines = append(lines, "VS Code: its own window (`camp code "+s.p.Name+"` reopens it), with the files in "+config.Workspace)
	}
	install := "sudo dnf install"
	if o, ok := project.OSForImage(s.p.Image); ok {
		switch o.Distro {
		case "ubuntu", "debian":
			install = "sudo apt update && sudo apt install"
		case "arch":
			install = "sudo pacman -Sy"
		}
	}
	lines = append(lines, "add packages with `"+install+"`",
		"on your computer, `camp allow "+s.p.Name+" <domain>` lets it reach more",
		"exit the shell to add tools, save or delete it")
	s.putSummary(ctx, ui, "sandbox", nil, lines, nil)
}

const (
	boxSave = iota
	boxTools
	boxDelete
)

// leaveSandbox asks what to do as the shell ends. Anything but a clear
// "delete" keeps it.
func leaveSandbox(ui UI, name string) (int, error) {
	if m, ok := ui.(interface {
		Select(string, []review.MenuItem, int) (int, error)
		Interactive() bool
	}); ok && m.Interactive() {
		i, err := m.Select("  ", []review.MenuItem{
			{Key: "Save", Note: "keep it on disk, stopped, with everything you installed"},
			{Key: "Add tools", Note: "pick languages, tools or AI agents to install, then return to the shell"},
			{Key: "Delete", Note: "delete it and every file in it"},
		}, boxSave)
		if errors.Is(err, review.ErrCancelled) {
			return boxSave, nil
		}
		return i, err
	}
	save, err := ui.Confirm("Save "+name+" (No deletes it and every file in it)?", true)
	if err != nil || save {
		return boxSave, err
	}
	return boxDelete, nil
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

// AttachOptions are the inputs to AttachSandbox.
type AttachOptions struct {
	Remote string // an empty git repo; the push destination, fixed now
	Branch string // default main
	UI     UI
}

// maxAttach is the most a sandbox may hand over to become a first commit
// (it's held in memory while camp builds the commit on the host).
const maxAttach = 64 << 20

// AttachSandbox gives a sandbox a remote, which makes it a project. Its
// working files (/work/repo) are copied out the way `camp run` copies them
// (regular files, checked names, never .git, never run) and become the
// first commit in the host's bare repo; the push destination is fixed here,
// as at `camp new`. Its container is replaced at the next `camp open`, which
// also makes /work/repo a clone of that commit and keeps the files.
func AttachSandbox(ctx context.Context, name string, o AttachOptions) (*project.Project, error) {
	s, err := loadAny(name)
	if err != nil {
		return nil, err
	}
	p, ui := s.p, o.UI
	if !p.Sandbox {
		return nil, fmt.Errorf("%s is a project already, pushing to %s", name, p.Remote)
	}
	if o.Branch == "" {
		o.Branch = "main"
	}
	if err := validate.RemoteURL(o.Remote); err != nil {
		return nil, err
	}
	if err := validate.Branch(o.Branch); err != nil {
		return nil, err
	}
	var files map[string]string
	if err := run1(ui, "Checking that the remote is empty", func() error {
		info, err := hostgit.Probe(ctx, o.Remote)
		if err != nil {
			return err
		}
		if info.Branches > 0 {
			return fmt.Errorf("%s already has commits; attach needs an empty repo", o.Remote)
		}
		return nil
	}); err != nil {
		return nil, err
	}
	if err := run1(ui, "Copying the files out of "+name, func() (err error) { files, err = s.copyOut(ctx); return }); err != nil {
		return nil, err
	}
	var total int
	for _, b := range files {
		total += len(b)
	}
	ui.Say(fmt.Sprintf("%d %s, %s, from %s:", len(files), plural(len(files), "file", "files"), sizeText(total), config.Workspace))
	ui.Say(sanitize.String("  " + topLevel(files, 12)))
	ui.Say("They become the first commit of " + sanitize.String(o.Remote) + " (branch " + o.Branch + "), shown for review before anything is pushed.")
	ui.Say("Only /work stays: what you installed in the container itself is gone when `camp open " + name + "` replaces it.")
	if ok, err := ui.Confirm("Attach "+name+" to that remote?", false); err != nil {
		return nil, err
	} else if !ok {
		return nil, review.ErrCancelled
	}
	if err := p.Promote(ctx, o.Remote, o.Branch, files); err != nil {
		return nil, err
	}
	s.stopAll(context.WithoutCancel(ctx))
	return p, nil
}

// copyOut copies the sandbox's working files to the host and reads them.
// Starting the container (not its proxy, so no way out) is all it needs.
func (s *session) copyOut(ctx context.Context) (map[string]string, error) {
	p := s.p
	pid, err := podman.Pid(ctx, p.ShellName(), p.Name)
	if err != nil {
		return nil, err
	}
	if pid == 0 {
		if _, err := podman.Run(ctx, "start", p.ShellName()); err != nil {
			return nil, err
		}
		defer podman.Run(context.WithoutCancel(ctx), "stop", "--time", "5", p.ShellName())
	}
	y, err := openSync(p.SyncDir())
	if err != nil {
		return nil, err
	}
	defer func() { y.Close(); os.RemoveAll(p.SyncDir()) }()
	if err := y.connect(ctx, p.ShellName(), s.execUser()); err != nil {
		return nil, err
	}
	if _, _, err := y.round(ctx, false); err != nil {
		// Most likely camp isn't in the container yet.
		if ierr := installInner(ctx, p.ShellName()); ierr != nil {
			return nil, fmt.Errorf("put camp in the container: %w", ierr)
		}
		y.disconnect()
		if err := y.connect(ctx, p.ShellName(), s.execUser()); err != nil {
			return nil, err
		}
		if _, _, err := y.round(ctx, false); err != nil {
			return nil, err
		}
	}
	files := map[string]string{}
	total := 0
	err = fs.WalkDir(y.root.FS(), syncFiles, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if !d.Type().IsRegular() {
			return nil
		}
		b, err := y.root.ReadFile(path)
		if err != nil {
			return err
		}
		if total += len(b); total > maxAttach {
			return fmt.Errorf("more than %s of files; delete what the repo shouldn't have (build output, dependencies) and try again", sizeText(maxAttach))
		}
		files[strings.TrimPrefix(path, syncFiles+"/")] = string(b)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("no files in %s to commit", config.Workspace)
	}
	return files, nil
}

// topLevel lists the first n top-level names in files, folders with a slash.
func topLevel(files map[string]string, n int) string {
	seen := map[string]bool{}
	for f := range files {
		top, _, nested := strings.Cut(f, "/")
		if nested {
			top += "/"
		}
		seen[top] = true
	}
	names := slices.Sorted(maps.Keys(seen))
	more := ""
	if len(names) > n {
		more = fmt.Sprintf(", and %d more", len(names)-n)
		names = names[:n]
	}
	return strings.Join(names, ", ") + more
}

func sizeText(n int) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d bytes", n)
}
