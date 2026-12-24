package flow

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path"
	"strings"
	"sync"
	"time"

	"strikecamp/internal/config"
	"strikecamp/internal/host/hostgit"
	"strikecamp/internal/host/podman"
	"strikecamp/internal/host/project"
	"strikecamp/internal/host/review"
	"strikecamp/internal/sandbox/staging"
	"strikecamp/internal/sanitize"
)

// OpenOptions: UI answers prompts (config approval, exit flow); Shell
// attaches an interactive shell and runs the exit flow when it ends.
type OpenOptions struct {
	UI    UI
	Shell bool
	// Code opens VS Code's window beside the shell, if the VS Code sidecar
	// runs (your VS Code settings are on the dotfiles list). It closes
	// when the shell ends.
	Code bool
	// CodeBrowser and CodeExtra pass through to the window (tests).
	CodeBrowser string
	CodeExtra   []string
}

// Open approves the repo's dev container config if it changed, starts the
// proxy, staging, dev container and services, clones into a fresh work
// volume when the project was closed, and runs the config's commands.
func Open(ctx context.Context, name string, o OpenOptions) error {
	s, err := load(name)
	if err != nil {
		return err
	}
	p := s.p
	ui := o.UI
	header(ui, "⛺", "Opening "+p.Name)
	// Read the config from the remote's current default branch: a closed
	// project's bare repo is rebuilt from it; otherwise fetch. Offline, the
	// last fetched copy is used.
	if p.IsClosed() {
		pr := step(ui, "Restoring from "+p.Remote)
		err := p.EnsureBare(ctx)
		pr.Done(err)
		if err != nil {
			return err
		}
		s.fetched = true
	} else {
		pr := step(ui, "Fetching "+p.Remote)
		if err := s.fetchRemote(ctx); err != nil {
			pr.DoneWith("offline; using the last fetch", nil)
			review.WarnOn(ui, fmt.Sprintf("couldn't fetch: %v", err))
		} else {
			pr.Done(nil)
			s.fetched = true
		}
	}
	if err := s.approve(ctx, ui); err != nil {
		return err
	}
	plan := &s.approved().Plan
	if err := run1(ui, "Syncing the staging server", func() error { return s.seedStaging(ctx) }); err != nil {
		return err
	}
	if err := run1(ui, "Preparing volumes", func() error {
		if err := podman.EnsureVolume(ctx, p.WorkVolume(), p.Name, podman.RoleWork); err != nil {
			return err
		}
		return s.ensureDataVolumes(ctx)
	}); err != nil {
		return err
	}
	if err := s.suggestKits(ctx, ui); err != nil {
		return err
	}
	allow := s.allowlist()
	proxyNote := "no internet"
	if len(allow) > 0 {
		proxyNote = fmt.Sprintf("%d %s allowed", len(allow), plural(len(allow), "domain", "domains"))
	}
	pr := step(ui, "Starting the egress proxy")
	if err := s.ensureProxy(ctx); err != nil {
		pr.Done(err)
		return fmt.Errorf("proxy: %w", err)
	}
	pr.DoneWith(proxyNote, nil)
	var image string
	imgTitle := "Getting the dev image"
	if plan.Dev.Build != nil {
		imgTitle = "Building the dev image"
	}
	if err := run1(ui, imgTitle, func() (err error) { image, err = s.imageFor(ctx, &plan.Dev); return }); err != nil {
		return err
	}
	image = s.addPersonal(ctx, ui, image)
	image = s.addKits(ctx, ui, image)
	svcs := plan.ServiceNames()
	u := s.shellUser()
	if err := run1(ui, "Starting the dev container", func() error {
		create := func() error {
			return s.ensureContainer(ctx, shellArgs(p, image, &plan.Dev, svcs, u), image,
				containerVolumes(p, &plan.Dev, true), containerEnv(p, &plan.Dev, svcs))
		}
		if err := create(); err != nil {
			return err
		}
		if err := startPorts(ctx, p, p.ShellName(), create); err != nil {
			return err
		}
		return s.setupUser(ctx, u)
	}); err != nil {
		return err
	}
	var cloned bool
	pr = step(ui, "Checking out the repo")
	cloned, err = s.cloneIfNeeded(ctx)
	if err != nil {
		pr.Done(err)
		return err
	}
	if cloned {
		pr.DoneWith("fresh clone in "+config.Workspace, nil)
	} else {
		pr.DoneWith("kept from last time", nil)
	}
	s.copyConfigs(ctx, ui)
	s.aiStep(ctx, ui)
	s.codeStep(ctx, ui, image)
	// Services start after the clone: they may mount repo directories.
	if len(svcs) > 0 {
		if err := run1(ui, "Starting services: "+strings.Join(svcs, ", "), func() error { return s.startServices(ctx) }); err != nil {
			return err
		}
	}
	if cloned {
		s.runLifecycle(ctx, ui, "create", plan.Create)
	}
	s.runLifecycle(ctx, ui, "start", plan.Start)
	s.offerInit(ctx, ui, o.Shell)
	s.readyBanner(ctx, ui, o.Shell)
	if !o.Shell {
		return nil
	}
	stopCode := s.openCodeWindow(ctx, ui, o)
	stopInner := s.serveShells(ctx)
	err = s.attach(ctx, ui, func() { stopCode(); stopInner() })
	if err != nil {
		return err
	}

	header(ui, "⛺", "Leaving "+p.Name)
	s.offerExtensions(ctx, ui)
	s.sayUnsaved(ctx, ui)
	switch choice, err := leaveChoice(ui, p.Name); {
	case err != nil:
		return err
	case choice == leaveKeep:
		s.stopAll(ctx)
		info(ui, "kept "+p.Name+" (stopped); `camp open "+p.Name+"` continues it, `camp close "+p.Name+"` saves it, `camp discard "+p.Name+"` throws it away")
		return nil
	case choice == leaveTools:
		// Reopening builds the tools into the project's image and makes the
		// container again from it; /work, a volume, stays.
		if _, err := s.pickMore(ui); err != nil && !errors.Is(err, review.ErrCancelled) {
			s.stopAll(ctx)
			return err
		}
		if err := s.offerLogins(ui, s.p.Packages); err != nil {
			review.WarnOn(ui, err.Error())
		}
		return Open(ctx, name, o)
	case choice == leaveDiscard:
		return Discard(ctx, name, DiscardOptions{UI: ui})
	}
	return CloseAndReport(ctx, name, ui)
}

// attach runs the interactive shell until the user leaves it, then ended.
func (s *session) attach(ctx context.Context, ui UI, ended func()) error {
	defer ended()
	code, quick, dropped := s.shell(ctx, false)
	if quick && code != 0 && code != 130 && ctx.Err() == nil {
		// The shell died as it started: almost always a startup file
		// (exec of a missing program, set -e, exit). Don't treat it as
		// the user leaving.
		review.WarnOn(ui, fmt.Sprintf("your shell closed as it started (exit status %d); a startup file such as ~/.bashrc probably ran something the dev image doesn't have", code))
		if ok, err := ui.Confirm("Open a plain shell without your startup files?", true); err != nil {
			return err
		} else if ok {
			_, _, d := s.shell(ctx, true)
			dropped += d
		}
	}
	if dropped > 0 {
		review.WarnOn(ui, fmt.Sprintf("camp blocked %d terminal control %s from the container (clipboard, links, terminal queries)", dropped, plural(int(dropped), "sequence", "sequences")))
	}
	return nil
}

// serveShells answers the camp command in the dev container and the VS Code
// sidecar while the shell is up, and builds the run image ahead of the
// first camp run. The returned func ends all of it.
func (s *session) serveShells(ctx context.Context) func() {
	if !podman.Supported("build") {
		return func() {}
	}
	stops := []func(){ServeInner(ctx, s.p.Name, s.p.ShellName())}
	if code := s.p.Sidecar(project.SidecarCode).SidecarName(); podman.CheckOwned(ctx, podman.Container, code, s.p.Name) == nil {
		stops = append(stops, ServeInner(ctx, s.p.Name, code))
	}
	wctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		Warm(wctx, s.p.Name) // camp run reports what's wrong, if anything is
	}()
	return func() {
		cancel()
		<-done
		var wg sync.WaitGroup
		for _, stop := range stops {
			wg.Add(1)
			go func() { defer wg.Done(); stop() }()
		}
		wg.Wait()
	}
}

const (
	leaveSave = iota
	leaveKeep
	leaveDiscard
	leaveTools
)

// leaveChoice asks what to do with the project as the shell ends: an
// arrow-key menu on a terminal, else the save question.
func leaveChoice(ui UI, name string) (int, error) {
	if m, ok := ui.(interface {
		Select(string, []review.MenuItem, int) (int, error)
		Interactive() bool
	}); ok && m.Interactive() {
		items := []review.MenuItem{
			{Key: "Save", Note: "review and push your work, then free the disk"},
			{Key: "Keep", Note: "leave it on disk, stopped, to continue later"},
			{Key: "Discard", Note: "throw away what isn't pushed, then free the disk"},
		}
		if podman.Supported("build") {
			items = append(items, review.MenuItem{Key: "Add tools", Note: "pick languages, tools or AI agents, then return to the shell"})
		}
		i, err := m.Select("  ", items, leaveSave)
		if errors.Is(err, review.ErrCancelled) {
			return leaveKeep, nil // q or Ctrl-C: the safe choice
		}
		return i, err
	}
	ok, err := ui.Confirm("Save "+name+" (review and push) and delete it from disk?", true)
	if err != nil || ok {
		return leaveSave, err
	}
	return leaveKeep, nil
}

// sayUnsaved shows what isn't on the remote, above the leave menu.
func (s *session) sayUnsaved(ctx context.Context, ui UI) {
	u, err := s.unsaved(ctx)
	if err != nil {
		review.WarnOn(ui, "couldn't check for unsaved work")
		return
	}
	lines := u.lines()
	if lines == nil {
		info(ui, "no unsaved work: everything here is on the remote")
	}
	for _, l := range lines {
		review.WarnOn(ui, l)
	}
}

// shellQuick is how soon an exit counts as the shell failing to start.
const shellQuick = 5 * time.Second

// shell attaches an interactive shell in the dev container and returns its
// exit status, whether it ended within shellQuick, and how many terminal
// sequences the output filter dropped. plain skips startup files.
func (s *session) shell(ctx context.Context, plain bool) (int, bool, int64) {
	args := []string{"exec", "-it", "--workdir", config.Workspace, "--env", "STRIKECAMP=1"}
	for _, kv := range hostShellEnv() {
		args = append(args, "--env", kv)
	}
	login := "bash"
	if u := s.shellUser(); u != nil {
		login = u.Shell
	}
	args = append(args, "--env", "CAMP_SHELL="+login)
	// By name only: a token in the arguments would show in ps.
	ai, err := s.aiEnv()
	if err != nil {
		fmt.Fprintln(os.Stderr, "camp: "+err.Error())
	}
	for _, kv := range ai {
		k, _, _ := strings.Cut(kv, "=")
		args = append(args, "--env", k)
	}
	args = append(args, s.execUser()...)
	// Your login shell if the image has it, else bash, else sh.
	script := claudeFirstRun + `[ -r ` + summaryPath() + ` ] && cat ` + summaryPath() + ` && echo; for s in "$CAMP_SHELL" bash; do p=$(command -v "$s") && export SHELL="$p" && exec "$p" -l; done; exec sh -l`
	if plain {
		script = "command -v bash >/dev/null && exec bash --noprofile --norc || exec sh"
	}
	args = append(args, s.p.ShellName(), "sh", "-c", script)
	if fi, err := os.Stdout.Stat(); err == nil && fi.Mode()&os.ModeCharDevice != 0 && !plain {
		// A clean screen for the shell; camp's progress stays in scrollback.
		os.Stdout.WriteString("\x1b[H\x1b[2J")
	}
	cmd, err := podman.Command(ctx, args...)
	if err != nil {
		fmt.Fprintln(os.Stderr, "camp: "+err.Error())
		return -1, true, 0
	}
	if len(ai) > 0 {
		cmd.Env = append(cmd.Environ(), ai...)
	}
	// Output goes through a filter that drops terminal sequences a
	// malicious program could abuse (clipboard, links, queries). Window
	// size still reaches the container: podman reads it from stdin.
	term := sanitize.NewTerm(os.Stdout)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, term, term
	start := time.Now()
	err = cmd.Run() // the shell's exit status is the user's, not ours
	code := 0
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		code = ee.ExitCode()
	} else if err != nil {
		code = -1
	}
	return code, time.Since(start) < shellQuick, term.Dropped()
}

// run1 runs f as one step.
func run1(ui UI, title string, f func() error) error {
	pr := step(ui, title)
	err := f()
	pr.Done(err)
	return err
}

// header prints a section title.
func header(ui UI, icon, title string) {
	if h, ok := ui.(interface{ Header(icon, title string) }); ok {
		h.Header(icon, title)
	}
}

// readyBanner says the project is up, with its ports and how to leave.
func (s *session) readyBanner(ctx context.Context, ui UI, shell bool) {
	if ui == nil {
		return
	}
	var lines []string
	names := []string{s.p.ShellName()}
	for _, svc := range s.approved().Plan.ServiceNames() {
		names = append(names, s.p.ServiceName(svc))
	}
	n := 0
	for _, c := range names {
		out, err := podman.Run(ctx, "port", c)
		if err != nil {
			continue
		}
		for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
			cport, hostPart, ok := strings.Cut(l, " -> ")
			host, hport, err := net.SplitHostPort(strings.TrimSpace(hostPart))
			if !ok || err != nil || host != "127.0.0.1" {
				continue
			}
			who := ""
			if c != s.p.ShellName() {
				who = " (" + strings.TrimPrefix(c, s.p.ServiceName("")) + ")"
			}
			lines = append(lines, fmt.Sprintf("port %s%s → http://127.0.0.1:%s", strings.TrimSuffix(cport, "/tcp"), who, hport))
			n++
		}
	}
	if n > 0 {
		lines = append(lines, "`camp browse "+s.p.Name+"` opens them in a throwaway browser profile")
	}
	if ok, _ := podman.Running(ctx, s.p.Sidecar("code").SidecarName()); ok {
		lines = append(lines, "VS Code: its own window (`camp code "+s.p.Name+"` reopens it)")
	}
	if shell && podman.Supported("build") {
		lines = append(lines, "`camp run` builds and runs your working files in a container of their own (also `camp run "+s.p.Name+"` on your computer)")
	}
	if shell {
		if wip, _ := s.g.RevParse(ctx, hostgit.RemoteRefs+"heads/"+s.p.WIPBranch()); wip != "" {
			lines = append(lines, "work saved by a previous exit is on "+s.p.WIPBranch()+": `git switch "+s.p.WIPBranch()+"`")
		}
		lines = append(lines, "exit the shell to add tools, or to save, keep or discard it")
	}
	if r, ok := ui.(interface {
		Ready(title, ref string, s *hostgit.Summary, lines []string)
	}); ok {
		// Summarized on the host from the bare repo (the commit opened),
		// never from the volume. With a shell it goes into the container,
		// which prints it as the shell starts; otherwise it's shown here.
		var sum *hostgit.Summary
		ref := ""
		if s.rev != "" {
			sum, _ = s.g.Summarize(ctx, s.rev, 3)
			ref = s.p.Branch + " @ " + s.rev[:7]
		}
		// With a shell, all of it goes into the container, which prints it
		// on the cleared screen as the shell starts.
		var warn []string
		if u, err := s.unsaved(ctx); err == nil {
			warn = u.lines()
		}
		if shell && s.putSummary(ctx, ui, ref, sum, lines, warn) {
			return
		}
		r.Ready(s.p.Name+" is ready", ref, sum, lines)
		for _, l := range warn {
			review.WarnOn(ui, l)
		}
		return
	}
	if b, ok := ui.(interface {
		Banner(title string, lines []string)
	}); ok {
		b.Banner(s.p.Name+" is ready", lines)
		return
	}
	ui.Say(s.p.Name + " is ready")
}

// cloneIfNeeded clones staging into a fresh work volume, as the shell user.
// This runs git inside the project container, where the project's git lives.
func (s *session) cloneIfNeeded(ctx context.Context) (bool, error) {
	p := s.p
	if _, err := podman.Run(ctx, "exec", p.ShellName(), "test", "-e", config.Workspace); err == nil {
		if p.AdoptPending {
			return false, s.adoptWork(ctx)
		}
		return false, nil
	}
	if err := s.ownWork(ctx); err != nil {
		return false, err
	}
	tok, err := p.Token()
	if err != nil {
		return false, err
	}
	args := append([]string{"exec"}, s.execUser()...)
	args = append(args, p.ShellName(), "git", "clone", "--quiet", staging.ContainerURL(p.StagingName(), tok), config.Workspace)
	if _, err := podman.Run(ctx, args...); err != nil {
		return false, fmt.Errorf("clone into work volume: %w", err)
	}
	return true, nil
}

// ownWork gives the shell user the work volume.
func (s *session) ownWork(ctx context.Context) error {
	owner := s.workOwner()
	if owner != "" && podman.Supported("sudo") { // on Apptainer /work is already yours
		if _, err := podman.Run(ctx, "exec", "--user", "0", s.p.ShellName(), "chown", owner, "/work"); err != nil {
			return fmt.Errorf("give /work to %s: %w", owner, err)
		}
	}
	return nil
}

// workOwner is who owns /work: the shell user ("" if root).
func (s *session) workOwner() string {
	if u := s.execUser(); u != nil {
		return u[1]
	} else if hu := s.shellUser(); hu != nil {
		return fmt.Sprintf("%d:%d", hu.UID, hu.GID)
	}
	return ""
}

// summaryFile is where the dev shell finds the project summary. On
// Apptainer nothing runs as root, so it lives in the shell's home.
var summaryFile = "/etc/camp/summary"

func summaryPath() string {
	if !podman.Supported("sudo") {
		return `"$HOME/.cache/camp-summary"`
	}
	return summaryFile
}

// putSummary writes the summary, rendered for the user's terminal, into
// the dev container for the shell to print. It reports success.
func (s *session) putSummary(ctx context.Context, ui UI, ref string, sum *hostgit.Summary, lines, warn []string) bool {
	st, width := review.Style{}, 80
	if t, ok := ui.(interface {
		Style() review.Style
		Width() int
	}); ok {
		st, width = t.Style(), t.Width()
	}
	text := review.RenderSummary(st, width, s.p.Name, ref, sum, lines, warn)
	f := summaryPath()
	dir := path.Dir(summaryFile)
	if f != summaryFile {
		dir = `"$HOME/.cache"`
	}
	_, err := podman.RunInput(ctx, strings.NewReader(text), "exec", "-i", "--user", "0", s.p.ShellName(),
		"sh", "-c", "mkdir -p "+dir+" && cat > "+f+" && chmod 644 "+f)
	return err == nil
}

// offerInit offers the template's setup command (zig init, say) once, in
// the dev container, in the project's folder. What it writes is ordinary
// uncommitted work to review before it's pushed. Nothing is asked unless a
// person is there, and the offer is made once whatever the answer.
func (s *session) offerInit(ctx context.Context, ui UI, shell bool) {
	cmd := s.p.InitCmd
	if cmd == "" || !shell {
		return
	}
	if ok, err := ui.Confirm("Run `"+sanitize.String(cmd)+"` to set up the project (the "+s.p.Template+" template)?", true); err != nil {
		return // keep the offer for next time
	} else if ok {
		s.runLifecycle(ctx, ui, "setup", []config.Command{{Shell: cmd}})
	}
	s.p.InitCmd = ""
	if err := s.p.Save(); err != nil {
		review.WarnOn(ui, err.Error())
	}
}

// adoptWork makes /work/repo, a promoted sandbox's folder, a clone of the
// project's first commit without touching its files: git init, fetch from
// staging, then a mixed reset (the index follows the commit; the files stay
// as they are, and match it, since camp made the commit from them). Like
// the clone, it runs git in the project container. Any .git a sandbox had
// there is the container's own business: it's moved aside here, never read on
// the host.
func (s *session) adoptWork(ctx context.Context) error {
	p := s.p
	tok, err := p.Token()
	if err != nil {
		return err
	}
	url := staging.ContainerURL(p.StagingName(), tok)
	git := func(args ...string) error {
		a := append([]string{"exec", "--workdir", config.Workspace}, s.execUser()...)
		a = append(a, p.ShellName(), "git")
		_, err := podman.Run(ctx, append(a, args...)...)
		return err
	}
	remote := "origin/" + p.Branch
	steps := [][]string{
		{"init", "--quiet", "--initial-branch", p.Branch},
		{"remote", "add", "origin", url},
		{"fetch", "--quiet", "origin"},
		{"reset", "--quiet", remote},
		{"branch", "--quiet", "--set-upstream-to", remote},
	}
	// A repo of the sandbox's own is kept under another name (its history is
	// yours), where git no longer reads its config or hooks.
	mv := append([]string{"exec", "--workdir", config.Workspace}, s.execUser()...)
	mv = append(mv, p.ShellName(), "sh", "-c", `if [ -e .git ] || [ -L .git ]; then mv .git .git-from-sandbox; fi`)
	if _, err := podman.Run(ctx, mv...); err != nil {
		return fmt.Errorf("adopt %s: %w", config.Workspace, err)
	}
	for _, st := range steps {
		if err := git(st...); err != nil {
			return fmt.Errorf("adopt %s (git %s): %w", config.Workspace, st[0], err)
		}
	}
	p.AdoptPending = false
	return p.Save()
}
