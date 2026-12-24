package flow

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"strikecamp/internal/config"
	"strikecamp/internal/host/podman"
	"strikecamp/internal/host/project"
	"strikecamp/internal/host/review"
	"strikecamp/internal/sanitize"
	"strikecamp/internal/validate"
)

// camp run: the project's working files, uncommitted ones included, built
// and run in containers of their own. They have their own networks and
// proxies (the "run" and "build" sidecars), so the app reaches neither the
// dev container nor the staging server, and no volume of the repo.

// RunOptions control Run.
type RunOptions struct {
	UI   UI        // asks about a changed run config; nil refuses one
	Out  io.Writer // progress and the app's output
	Cmd  []string  // instead of the image's command
	Live bool      // copy later edits into the running app
}

// ErrRunConfig: only a person at the host's terminal can approve one.
var ErrRunConfig = errors.New("run config not approved; nothing was started")

// runner is one use of camp run.
type runner struct {
	s     *session // the project
	rs    *session // its run sidecar: approved run config, networks, proxy
	out   io.Writer
	files *syncer
	built bool // an image was built
}

func newRunner(name string, out io.Writer) (*runner, error) {
	s, err := load(name)
	if err != nil {
		return nil, err
	}
	if s.p.IsClosed() {
		return nil, fmt.Errorf("%s is closed; run `camp open %s` first", name, name)
	}
	if !podman.Supported("build") {
		return nil, fmt.Errorf("`camp run` needs Podman or Docker: building is %w", podman.ErrUnsupported)
	}
	if out == nil {
		out = io.Discard
	}
	return &runner{s: s, rs: &session{p: s.p.Sidecar(project.SidecarRun), g: s.g}, out: out}, nil
}

func (r *runner) say(format string, a ...any) {
	fmt.Fprintln(r.out, review.Style{}.Rich("camp: "+sanitize.String(fmt.Sprintf(format, a...)), review.Plain))
}

// appName is the container camp run follows.
func (r *runner) appName(plan *config.Plan) string { return r.rs.p.ServiceName(plan.Dev.Name) }

// lock keeps two camp processes (a terminal's, and the one serving the dev
// container) from preparing the same project's run at once.
func (r *runner) lock(ctx context.Context) (func(), error) {
	if err := os.MkdirAll(r.s.p.SyncDir(), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(r.s.p.SyncDir(), "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	for said := false; ; {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return func() { f.Close() }, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			f.Close()
			return nil, err
		}
		if !said {
			said = true
			r.say("waiting for another build of this project")
		}
		select {
		case <-ctx.Done():
			f.Close()
			return nil, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// sync copies the working files out of the dev container.
func (r *runner) sync(ctx context.Context) error {
	p := r.s.p
	if pid, err := podman.Pid(ctx, p.ShellName(), p.Name); err != nil && !errors.Is(err, podman.ErrNotFound) {
		return err
	} else if pid == 0 {
		return fmt.Errorf("%s isn't open; run `camp open %s` first", p.Name, p.Name)
	}
	y, err := openSync(p.SyncDir())
	if err != nil {
		return err
	}
	r.files = y
	if err := y.connect(ctx, p.ShellName(), r.s.execUser()); err != nil {
		return err
	}
	if _, _, err := y.round(ctx, false); err != nil {
		// Most likely camp isn't in the container yet.
		if ierr := installInner(ctx, p.ShellName()); ierr != nil {
			return fmt.Errorf("put camp in the dev container: %w", ierr)
		}
		y.disconnect()
		if err := y.connect(ctx, p.ShellName(), r.s.execUser()); err != nil {
			return err
		}
		if _, _, err := y.round(ctx, false); err != nil {
			return err
		}
	}
	if y.links > 0 {
		r.say("left out %d %s (only regular files are copied)", y.links, plural(y.links, "symlink or submodule", "symlinks and submodules"))
	}
	return nil
}

func (r *runner) close() {
	if r.files != nil {
		r.files.Close()
	}
}

// plan reads the run config from the copied files and gets it approved.
func (r *runner) plan(ctx context.Context, ui UI) (*config.Plan, error) {
	plan, err := config.LoadRun(r.files, r.s.p.Name)
	if err != nil {
		return nil, err
	}
	old, err := r.rs.p.LoadApproved()
	if err != nil {
		return nil, err
	}
	if old != nil && config.Equal(&old.Plan, plan) {
		r.rs.ap = old
		return plan, r.rs.pullPinned(ctx)
	}
	if !r.ours(plan) {
		if ui == nil {
			what := "changed"
			if old == nil {
				what = "is new"
			}
			return nil, fmt.Errorf("the run config (%s) %s and needs a look: type `camp run %s` in a terminal on your computer", plan.Source, what, r.s.p.Name)
		}
		if ok, err := r.rs.review(ui, "Run config for "+r.s.p.Name+" (from its working files)", "Build and run it this way?", old, plan); err != nil {
			return nil, err
		} else if !ok {
			return nil, ErrRunConfig
		}
	}
	return plan, r.rs.accept(ctx, old, plan)
}

// ours: the run config of the template camp itself wrote on the host.
func (r *runner) ours(plan *config.Plan) bool {
	if r.s.p.InitCommit == "" || r.s.p.Adopt {
		return false
	}
	files, err := r.s.p.InitialFiles()
	if err != nil {
		return false
	}
	p, err := config.LoadRun(mapRepo(files), r.s.p.Name)
	return err == nil && config.Equal(p, plan)
}

type mapRepo map[string]string

func (m mapRepo) ReadFile(p string) ([]byte, bool, error) { s, ok := m[p]; return []byte(s), ok, nil }

// prepare builds what plan needs, with the run network and proxy started
// alongside. It returns the images by container name.
func (r *runner) prepare(ctx context.Context, plan *config.Plan) (map[string]string, error) {
	proxy := make(chan error, 1)
	go func() { proxy <- r.rs.ensureProxyAllow(ctx, r.s.p.RunAllow) }()
	images := map[string]string{}
	var err error
	for _, c := range plan.All() {
		if images[c.Name], err = r.image(ctx, c); err != nil {
			break
		}
	}
	if perr := <-proxy; err == nil && perr != nil {
		err = fmt.Errorf("proxy: %w", perr)
	}
	return images, err
}

// image returns c's image, building it from the copied files if needed.
func (r *runner) image(ctx context.Context, c *config.Container) (string, error) {
	pins := r.rs.approved().Pins
	if c.Build == nil {
		if pin := pins[c.Image]; pin != "" {
			return pin, nil
		}
		return "", fmt.Errorf("%s: image %s has no approved pin", c.Name, c.Image)
	}
	text, err := rewriteBuild(c, pins, podman.LabelList(r.s.p.Name, podman.RoleImage))
	if err != nil {
		return "", err
	}
	dir, err := r.files.contextDir(c.Build.Context)
	if err != nil {
		return "", err
	}
	tag := r.rs.p.BuildTag(buildHash(text, r.files.treeID(c.Build.Context), c.Build))
	switch err := podman.CheckOwned(ctx, podman.Image, tag, r.s.p.Name); {
	case err == nil:
		return tag, nil
	case !errors.Is(err, podman.ErrNotFound):
		return "", err
	}
	r.built = true
	r.say("building %s", c.Name)
	start := time.Now()
	// Builds get the dev container's allowlist (package registries), the
	// app only its own (camp allow --run), from a network of their own.
	bs := &session{p: r.s.p.Sidecar(project.SidecarBuild), g: r.s.g, ap: &config.Approved{}}
	allow := slices.Clone(r.s.allowlist())
	for _, a := range r.s.p.RunAllow {
		if !slices.Contains(allow, a) {
			allow = append(allow, a)
		}
	}
	netns, ip, err := bs.buildNet(ctx, allow, true)
	if err != nil {
		return "", err
	}
	out := &lineWriter{w: r.out, prefix: "  "}
	err = buildImage(ctx, bs.p, netns, ip, tag, text, dir, c.Build, true, out)
	out.flush()
	if err != nil {
		return "", fmt.Errorf("build %s: %w", c.Name, err)
	}
	r.say("built %s in %.1fs", c.Name, time.Since(start).Seconds())
	return tag, nil
}

// Warm builds a project's run image and starts its networks ahead of the
// first camp run, if the run config is already approved.
func Warm(ctx context.Context, name string) error {
	r, err := newRunner(name, nil)
	if err != nil {
		return err
	}
	defer r.close()
	unlock, err := r.lock(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	if err := r.sync(ctx); err != nil {
		return err
	}
	plan, err := r.plan(ctx, nil)
	if err != nil {
		return err
	}
	_, err = r.prepare(ctx, plan)
	return err
}

// Run builds and runs the project and follows it until it exits or ctx
// ends. It returns the app's exit status.
func Run(ctx context.Context, name string, o RunOptions) (int, error) {
	r, err := newRunner(name, o.Out)
	if err != nil {
		return 1, err
	}
	defer r.close()
	begin := time.Now()
	unlock, err := r.lock(ctx)
	if err != nil {
		return 1, err
	}
	var once sync.Once
	release := func() { once.Do(unlock) }
	defer release()
	if on, _ := r.running(ctx); on != "" {
		return 1, errors.New("already running; `camp stop` stops it")
	}
	if err := r.sync(ctx); err != nil {
		return 1, err
	}
	plan, err := r.plan(ctx, o.UI)
	if err != nil {
		return 1, err
	}
	images, err := r.prepare(ctx, plan)
	if err != nil {
		return 1, err
	}
	// From here on, whatever happens, nothing stays running.
	defer func() {
		r.stop(context.WithoutCancel(ctx), false)
		if r.built {
			r.dropOldImages(context.WithoutCancel(ctx), images)
		}
	}()
	if len(o.Cmd) > 0 {
		plan.Dev.Command = o.Cmd
	}
	if err := r.start(ctx, plan, images); err != nil {
		return 1, err
	}
	app := r.appName(plan)
	urls, _ := loopbackPorts(ctx, app)
	where := ""
	for _, p := range urls {
		where += "  http://127.0.0.1:" + strconv.Itoa(p)
	}
	r.say("running after %.1fs%s", time.Since(begin).Seconds(), where)
	release()
	if o.Live {
		lctx, stop := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() { defer close(done); r.live(lctx, plan, app) }()
		defer func() { stop(); r.files.kill(); <-done }()
	}
	return r.follow(ctx, app)
}

// start creates and starts the containers: services in order, then the app.
func (r *runner) start(ctx context.Context, plan *config.Plan, images map[string]string) error {
	for _, v := range plan.Volumes() {
		if err := podman.EnsureVolume(ctx, r.rs.p.DataVolume(v), r.s.p.Name, podman.RoleData); err != nil {
			return err
		}
	}
	names := []string{}
	for _, c := range plan.All() {
		names = append(names, c.Name)
	}
	started := map[string]bool{}
	var up func(c *config.Container, depth int) error
	up = func(c *config.Container, depth int) error {
		if started[c.Name] {
			return nil
		}
		if depth > len(names) {
			return fmt.Errorf("services depend on each other in a cycle (%s)", c.Name)
		}
		for _, d := range c.DependsOn {
			for _, dc := range plan.All() {
				if dc.Name == d {
					if err := up(dc, depth+1); err != nil {
						return err
					}
				}
			}
		}
		started[c.Name] = true
		return r.startOne(ctx, *c, images[c.Name], names)
	}
	for i := range plan.Services {
		if err := up(&plan.Services[i], 0); err != nil {
			return err
		}
	}
	return up(&plan.Dev, 0)
}

func (r *runner) startOne(ctx context.Context, c config.Container, image string, names []string) error {
	name := r.rs.p.ServiceName(c.Name)
	// Repo folders a compose file mounts are copied in: the app never
	// gets the work volume.
	var copies []config.Mount
	var mounts []config.Mount
	for _, m := range c.Mounts {
		if m.Volume == "" {
			copies = append(copies, m)
		} else {
			mounts = append(mounts, m)
		}
	}
	c.Mounts = mounts
	c.Ports = slices.Clone(c.Ports)
	for i := range c.Ports {
		free, err := freePort(c.Ports[i].Host)
		if err != nil {
			return err
		}
		c.Ports[i].Host = free
	}
	create := func() error {
		if err := podman.Remove(ctx, podman.Container, name, r.s.p.Name); err != nil {
			return err
		}
		args := slices.Insert(serviceArgs(r.rs.p, image, &c, names), 3, "--init",
			// Files, not the journal: complete as soon as the app ends.
			"--log-driver", "json-file", "--log-opt", "max-size=50m")
		if _, err := podman.Run(ctx, args...); err != nil {
			return err
		}
		if err := podman.Verify(ctx, name, image, containerVolumes(r.rs.p, &c, false), containerEnv(r.rs.p, &c, names)); err != nil {
			return err
		}
		for _, m := range copies {
			if err := r.copyIn(ctx, name, m); err != nil {
				return err
			}
		}
		return nil
	}
	if err := create(); err != nil {
		return fmt.Errorf("%s: %w", c.Name, err)
	}
	if err := startPorts(ctx, r.rs.p, name, create); err != nil {
		return fmt.Errorf("start %s: %w", c.Name, err)
	}
	return nil
}

// copyIn puts a repo folder (or file) at m.Target of a container that
// hasn't started.
func (r *runner) copyIn(ctx context.Context, name string, m config.Mount) error {
	files := r.files.under(m.RepoPath)
	if len(files) == 0 {
		return fmt.Errorf("%q isn't in the repo's files", m.RepoPath)
	}
	pr, pw := io.Pipe()
	go func() {
		pw.CloseWithError(r.files.tarTo(pw, files, func(p string) string {
			return strings.TrimPrefix(path.Join(m.Target, strings.TrimPrefix(p, m.RepoPath)), "/")
		}))
	}()
	_, err := podman.RunInput(ctx, pr, "cp", "-", name+":/")
	pr.Close()
	return err
}

// freePort is port, or the next free one: the dev container may publish
// the same port.
func freePort(port int) (int, error) {
	for p := port; p < port+50 && p < 65536; p++ {
		l, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(p))
		if err == nil {
			l.Close()
			return p, nil
		}
	}
	return 0, fmt.Errorf("no free port on 127.0.0.1 near %d", port)
}

// follow copies the app's output to out until it exits.
func (r *runner) follow(ctx context.Context, app string) (int, error) {
	cmd, err := podman.Command(ctx, "logs", "--follow", app)
	if err != nil {
		return 1, err
	}
	term := sanitize.NewTerm(r.out)
	cmd.Stdout, cmd.Stderr = term, term
	cmd.Run()
	if ctx.Err() != nil {
		return 130, nil
	}
	out, err := podman.Run(ctx, "wait", app)
	if ctx.Err() != nil {
		return 130, nil
	}
	if err != nil {
		return 1, fmt.Errorf("the app was stopped")
	}
	code, err := strconv.Atoi(strings.TrimSpace(out))
	if err != nil {
		return 1, err
	}
	if code != 0 {
		r.say("exited with status %d", code)
	}
	return code, nil
}

// live copies edits into the running app as they're made. The files go in
// through a program in the app's container, never by the host writing into
// a running container's files.
func (r *runner) live(ctx context.Context, plan *config.Plan, app string) {
	b := plan.Dev.Build
	out, err := podman.Run(ctx, "container", "inspect", "--format", "{{.Config.WorkingDir}}", app)
	dir := path.Clean(strings.TrimSpace(out))
	if err != nil || b == nil || dir == "." || dir == "/" {
		r.say("--live needs a WORKDIR in the Containerfile; edits won't be copied")
		return
	}
	r.say("live: edits are copied to %s", dir)
	for {
		changed, deleted, err := r.files.round(ctx, true)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			r.say("live: stopped copying edits: %v", err)
			return
		}
		if p, err := config.LoadRun(r.files, r.s.p.Name); err != nil || !config.Equal(p, &r.rs.approved().Plan) {
			r.say("live: the run config changed; stop this and run `camp run` again")
		}
		in := func(files []string) (rel, all []string) {
			for _, f := range files {
				if b.Context == "" || strings.HasPrefix(f, b.Context+"/") {
					all = append(all, f)
					rel = append(rel, strings.TrimPrefix(strings.TrimPrefix(f, b.Context), "/"))
				}
			}
			return rel, all
		}
		if rel, _ := in(deleted); len(rel) > 0 {
			args := []string{"exec", "--user", "0", "--workdir", dir, app, "rm", "-f", "--"}
			for len(rel) > 0 {
				n := min(len(rel), 500)
				if _, err := podman.Run(ctx, append(slices.Clone(args), rel[:n]...)...); err != nil && ctx.Err() == nil {
					r.say("live: couldn't delete files: %v", err)
				}
				rel = rel[n:]
			}
		}
		if _, all := in(changed); len(all) > 0 {
			pr, pw := io.Pipe()
			go func() {
				pw.CloseWithError(r.files.tarTo(pw, all, func(p string) string {
					return strings.TrimPrefix(strings.TrimPrefix(p, b.Context), "/")
				}))
			}()
			_, err := podman.RunInput(ctx, pr, "exec", "-i", "--user", "0", "--workdir", dir, app, "tar", "-xf", "-")
			pr.Close()
			switch {
			case ctx.Err() != nil:
				return
			case err != nil:
				r.say("live: couldn't copy the edits (the image needs tar): %v", err)
				return
			}
			r.say("live: %d %s updated", len(all), plural(len(all), "file", "files"))
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(300 * time.Millisecond):
		}
	}
}

// kill ends the container's side, which unblocks a waiting round.
func (y *syncer) kill() {
	if y.cmd != nil {
		y.cmd.Process.Kill()
	}
}

// runContainers are the project's run containers (app and services).
func (r *runner) runContainers(ctx context.Context) ([]string, error) {
	names, err := podman.ListOwned(ctx, podman.Container, r.s.p.Name)
	return slices.DeleteFunc(names, func(n string) bool {
		return !strings.HasPrefix(n, r.rs.p.ServiceName(""))
	}), err
}

// running returns a running run container, or "".
func (r *runner) running(ctx context.Context) (string, error) {
	names, err := podman.RunningOwned(ctx, r.s.p.Name)
	for _, n := range names {
		if strings.HasPrefix(n, r.rs.p.ServiceName("")) {
			return n, err
		}
	}
	return "", err
}

// stop stops the run containers, all at once. They stay for camp logs
// until the next run, or are removed.
func (r *runner) stop(ctx context.Context, remove bool) error {
	names, err := r.runContainers(ctx)
	if err != nil {
		return err
	}
	var wg sync.WaitGroup
	errs := make([]error, len(names))
	for i, n := range names {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = podman.Run(ctx, "stop", "--time", "5", n)
			if remove {
				errs[i] = podman.Remove(ctx, podman.Container, n, r.s.p.Name)
			}
		}()
	}
	wg.Wait()
	return errors.Join(errs...)
}

// StopRun stops the project's app and services.
func StopRun(ctx context.Context, name string, out io.Writer) error {
	r, err := newRunner(name, out)
	if err != nil {
		return err
	}
	on, err := r.running(ctx)
	if err != nil {
		return err
	}
	if on == "" {
		r.say("nothing is running")
		return nil
	}
	if err := r.stop(ctx, false); err != nil {
		return err
	}
	r.say("stopped")
	return nil
}

// RunStatus says what runs and where.
func RunStatus(ctx context.Context, name string, out io.Writer) error {
	r, err := newRunner(name, out)
	if err != nil {
		return err
	}
	names, err := r.runContainers(ctx)
	if err != nil {
		return err
	}
	n := 0
	for _, c := range names {
		if on, _ := podman.Running(ctx, c); !on {
			continue
		}
		n++
		line := strings.TrimPrefix(c, r.rs.p.ServiceName("")) + ": running"
		ports, _ := loopbackPorts(ctx, c)
		for _, p := range ports {
			line += "  http://127.0.0.1:" + strconv.Itoa(p)
		}
		r.say("%s", line)
	}
	if n == 0 {
		r.say("nothing is running")
	}
	return nil
}

// RunLogs prints the last output of the app, or of one service.
func RunLogs(ctx context.Context, name, service string, out io.Writer) error {
	r, err := newRunner(name, out)
	if err != nil {
		return err
	}
	ap, err := r.rs.p.LoadApproved()
	if err != nil {
		return err
	}
	if ap == nil {
		return errors.New("nothing has run yet")
	}
	if service == "" {
		service = ap.Plan.Dev.Name
	}
	if !slices.ContainsFunc(ap.Plan.All(), func(c *config.Container) bool { return c.Name == service }) {
		return fmt.Errorf("no service %q", clipTo(service, 40))
	}
	c := r.rs.p.ServiceName(service)
	if err := podman.CheckOwned(ctx, podman.Container, c, r.s.p.Name); err != nil {
		if errors.Is(err, podman.ErrNotFound) {
			return errors.New("nothing has run yet")
		}
		return err
	}
	cmd, err := podman.Command(ctx, "logs", "--tail", "500", c)
	if err != nil {
		return err
	}
	term := sanitize.NewTerm(r.out)
	cmd.Stdout, cmd.Stderr = term, term
	return cmd.Run()
}

// keepLayers is how many unnamed layers (the caches of earlier build
// stages) a project keeps.
const keepLayers = 12

// dropOldImages deletes images of earlier runs. The layers the current ones
// share stay: they are the build cache.
func (r *runner) dropOldImages(ctx context.Context, current map[string]string) {
	keep := map[string]bool{}
	for _, i := range current {
		keep[i] = true
	}
	names, err := podman.ListOwned(ctx, podman.Image, r.s.p.Name)
	if err != nil {
		return
	}
	unnamed := 0
	for _, n := range names { // newest first
		switch {
		case strings.HasPrefix(n, r.rs.p.BuildTag("")):
			if !keep[n] {
				podman.Remove(ctx, podman.Image, n, r.s.p.Name)
			}
		case !strings.Contains(n, "/"):
			if unnamed++; unnamed > keepLayers {
				podman.Remove(ctx, podman.Image, n, r.s.p.Name)
			}
		}
	}
}

func buildHash(text, tree string, b *config.Build) string {
	h := sha256.New()
	fmt.Fprintf(h, "%s\x00%s\x00%s\x00", text, tree, b.Target)
	for _, k := range sortedKeys(b.Args) {
		fmt.Fprintf(h, "%s=%s\x00", k, b.Args[k])
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// lineWriter passes on whole sanitized lines.
type lineWriter struct {
	w      io.Writer
	prefix string
	part   []byte
}

func (l *lineWriter) Write(p []byte) (int, error) {
	l.part = append(l.part, p...)
	for {
		i := slices.Index(l.part, '\n')
		if i < 0 {
			break
		}
		l.line(string(l.part[:i]))
		l.part = l.part[i+1:]
	}
	if len(l.part) > 4096 {
		l.flush()
	}
	return len(p), nil
}

func (l *lineWriter) line(s string) {
	if i := strings.LastIndex(strings.TrimRight(s, "\r"), "\r"); i >= 0 {
		s = s[i+1:] // the last state of a progress bar
	}
	s = strings.TrimSpace(sanitize.String(s))
	// The builder's bookkeeping: layer IDs, tags, camp's labels.
	for _, noise := range []string{"-->", "COMMIT ", "Successfully tagged "} {
		if strings.HasPrefix(s, noise) {
			return
		}
	}
	if s != "" && !validate.IsHash256(s) && !strings.Contains(s, podman.LabelManaged) {
		io.WriteString(l.w, l.prefix+clipTo(s, 300)+"\n")
	}
}

func (l *lineWriter) flush() {
	if len(l.part) > 0 {
		l.line(string(l.part))
		l.part = nil
	}
}
