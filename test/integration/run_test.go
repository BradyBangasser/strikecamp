//go:build integration

package integration

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"strikecamp/internal/flow"
	"strikecamp/internal/host/podman"
	"strikecamp/internal/host/project"
)

// syncBuf is an output buffer read while a run writes to it.
type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) { s.mu.Lock(); defer s.mu.Unlock(); return s.b.Write(p) }
func (s *syncBuf) String() string              { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

func (s *syncBuf) wait(t *testing.T, want string, d time.Duration) {
	t.Helper()
	for end := time.Now().Add(d); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		if strings.Contains(s.String(), want) {
			return
		}
	}
	t.Fatalf("no %q in:\n%s", want, s.String())
}

const runServer = `FROM ` + localImage + `
WORKDIR /app
COPY deps.txt .
RUN --mount=type=cache,target=/cache sh -c 'ls /cache > /seen; echo x > /cache/$(cat deps.txt)'
COPY . .
EXPOSE 18755
CMD ["python3", "-m", "http.server", "18755"]
`

func get(url string) string {
	c := http.Client{Timeout: 3 * time.Second}
	r, err := c.Get(url)
	if err != nil {
		return err.Error()
	}
	defer r.Body.Close()
	b, _ := io.ReadAll(r.Body)
	return string(b)
}

var urlRE = regexp.MustCompile(`http://127\.0\.0\.1:\d+`)

// camp run on uncommitted files: approval, isolation from the dev
// container, live edits, cleanup, and nothing left for close or done to
// trip over.
func TestRunWorkingFiles(t *testing.T) {
	f := newConfigFixture(t, project.NewOptions{}, map[string]string{"README.md": "hi\n"}, nil)
	f.sh(`cat > Containerfile <<'EOF'
` + runServer + `EOF
echo one > deps.txt; echo v1 > page.txt; echo .env > .gitignore; echo SECRET > .env; ln -s /etc/passwd link`)
	head := f.sh("git rev-parse HEAD; git status --porcelain")
	// Nothing is approved without a person at the host.
	if _, err := flow.Run(f.ctx, f.name, flow.RunOptions{}); err == nil || !strings.Contains(err.Error(), "in a terminal on your computer") {
		t.Fatalf("unapproved config: %v", err)
	}
	if _, err := flow.Run(f.ctx, f.name, flow.RunOptions{UI: &scriptUI{confirm: no}}); !errors.Is(err, flow.ErrRunConfig) {
		t.Fatalf("declined: %v", err)
	}
	if l, _ := podman.ListOwned(f.ctx, podman.Container, f.name); slices.ContainsFunc(l, func(n string) bool { return strings.Contains(n, "_run") }) {
		t.Errorf("containers after declining: %v", l)
	}
	ui, out := &scriptUI{confirm: yes}, &syncBuf{}
	ctx, cancel := context.WithCancel(f.ctx)
	done := make(chan int, 1)
	go func() { code, _ := flow.Run(ctx, f.name, flow.RunOptions{UI: ui, Out: out, Live: true}); done <- code }()
	defer cancel()
	out.wait(t, "live: edits are copied", 90*time.Second)
	url := urlRE.FindString(out.String())
	time.Sleep(500 * time.Millisecond)
	if got := get(url + "/page.txt"); got != "v1\n" {
		t.Fatalf("page: %q\n%s", got, out)
	}
	for _, p := range []string{"/.env", "/link", "/.git/config"} {
		if got := get(url + p); strings.Contains(got, "SECRET") || strings.Contains(got, "root:") || strings.Contains(got, "[core]") {
			t.Errorf("%s reached the app: %q", p, got)
		}
	}
	// Live edits, and deletions.
	f.sh("echo v2 > page.txt; echo new > added.txt; rm deps.txt")
	out.wait(t, "2 files updated", 10*time.Second)
	if got := get(url+"/page.txt") + get(url+"/added.txt"); got != "v2\nnew\n" {
		t.Errorf("after edit: %q", got)
	}
	if got := get(url + "/deps.txt"); !strings.Contains(got, "404") {
		t.Errorf("deleted file still there: %q", got)
	}
	// The app is alone: no volumes, no way to the dev container, staging
	// or the internet, no token, no-new-privileges.
	app := f.p.Sidecar(project.SidecarRun).ServiceName("app")
	insp, _ := podman.Run(f.ctx, "container", "inspect", "--format", "{{json .Mounts}} {{json .Config.Env}} {{.HostConfig.SecurityOpt}} {{json .NetworkSettings.Networks}}", app)
	tok, _ := f.p.Token()
	if !strings.HasPrefix(insp, "[] ") || strings.Contains(insp, tok) || !strings.Contains(insp, "no-new-privileges") || strings.Contains(insp, `"`+f.p.NetworkName()+`"`) {
		t.Errorf("app container: %s", insp)
	}
	dev, _ := podman.Run(f.ctx, "container", "inspect", "--format", `{{(index .NetworkSettings.Networks "`+f.p.NetworkName()+`").IPAddress}}`, f.p.ShellName())
	stg, _ := podman.Run(f.ctx, "container", "inspect", "--format", `{{(index .NetworkSettings.Networks "`+f.p.NetworkName()+`").IPAddress}}`, f.p.StagingName())
	go f.shErr("timeout 20 python3 -m http.server 18799")
	time.Sleep(700 * time.Millisecond)
	if o, err := podman.Run(f.ctx, "exec", f.p.ShellName(), "curl", "-s", "-m", "3", "--noproxy", "*", "http://127.0.0.1:18799/"); err != nil {
		t.Fatalf("dev server isn't up, so the next check means nothing: %v %s", err, o)
	}
	for _, u := range []string{"http://" + strings.TrimSpace(dev) + ":18799", "http://" + strings.TrimSpace(stg) + ":8080", "http://" + f.p.StagingName() + ":8080", "http://1.1.1.1"} {
		if o, err := podman.Run(f.ctx, "exec", app, "curl", "-s", "-m", "3", "--noproxy", "*", u); err == nil {
			t.Errorf("the app reached %s: %q", u, o)
		}
	}
	if o, err := podman.Run(f.ctx, "exec", app, "curl", "-sf", "-m", "5", "https://example.com"); err == nil {
		t.Errorf("empty run allowlist let the app out: %q", o)
	}
	// Browsing uses the app's own port and proxy.
	if tg, err := flow.Target(f.ctx, f.name); err != nil || len(tg.Ports) != 1 || !strings.HasSuffix(url, fmt.Sprint(tg.Ports[0])) {
		t.Errorf("browse target %+v %v", tg, err)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("run didn't stop")
	}
	if on, _ := podman.Running(f.ctx, app); on {
		t.Error("app still running")
	}
	// No commit, ref or change in the repo came from running it.
	if now := f.sh("git rev-parse HEAD; git status --porcelain"); !strings.HasPrefix(now, strings.SplitN(head, "\n", 2)[0]) || strings.Contains(f.sh("git for-each-ref"), "camp-run") {
		t.Errorf("repo changed:\n%s", now)
	}
	// A changed Containerfile needs a yes again; code doesn't; the exit
	// status and command are passed on.
	f.sh("echo one > deps.txt; echo v3 > page.txt")
	out = &syncBuf{}
	start := time.Now()
	if code, err := flow.Run(f.ctx, f.name, flow.RunOptions{Out: out, Cmd: []string{"sh", "-c", "cat page.txt; exit 7"}}); err != nil || code != 7 || !strings.Contains(out.String(), "v3") {
		t.Fatalf("command: %d %v\n%s", code, err, out)
	}
	t.Logf("code-only edit to exit: %v\n%s", time.Since(start), out)
	start = time.Now()
	if code, err := flow.Run(f.ctx, f.name, flow.RunOptions{Cmd: []string{"true"}}); err != nil || code != 0 {
		t.Fatalf("unchanged: %d %v", code, err)
	}
	t.Logf("unchanged to exit: %v", time.Since(start))
	f.sh(`echo 'RUN true' >> Containerfile`)
	if _, err := flow.Run(f.ctx, f.name, flow.RunOptions{}); err == nil || !strings.Contains(err.Error(), "changed") {
		t.Errorf("changed config ran: %v", err)
	}
	// close keeps only host config and the build caches; done leaves nothing.
	f.sh("rm link .env")
	res := f.close(&scriptUI{confirm: yes})
	if !res.Saved {
		t.Fatalf("close: %v", res.Problems)
	}
	if _, err := os.Stat(f.p.SyncDir()); err == nil {
		t.Error("close left the copied files on disk")
	}
	if err := flow.Done(f.ctx, f.name, flow.DoneOptions{}); err != nil {
		t.Fatal(err)
	}
	for _, k := range podman.Kinds {
		if left, err := podman.ListOwned(f.ctx, k, f.name); err != nil || len(left) != 0 {
			t.Errorf("done left %s %v (%v)", k, left, err)
		}
	}
	if o, _ := exec.Command("podman", "images", "-aq", "--filter", "label="+podman.LabelProject+"="+f.name).Output(); len(bytes.TrimSpace(o)) != 0 {
		t.Errorf("done left layers: %s", o)
	}
	if _, err := os.Stat(f.p.Dir()); err == nil {
		t.Error("done left the state folder")
	}
}

// Two projects with the same Containerfile share neither cache folders nor
// layers, and one can't build from the other's image.
func TestRunBuildsAreSeparate(t *testing.T) {
	files := map[string]string{"Containerfile": runServer, "deps.txt": "same\n"}
	var fs [2]*fixture
	var ids [2]string
	for i := range fs {
		f := newConfigFixture(t, project.NewOptions{}, files, nil)
		fs[i] = f
		out := &syncBuf{}
		if code, err := flow.Run(f.ctx, f.name, flow.RunOptions{UI: &scriptUI{confirm: yes}, Out: out, Cmd: []string{"cat", "/seen"}}); err != nil || code != 0 {
			t.Fatalf("%d %v\n%s", code, err, out)
		}
		if strings.Contains(out.String(), "\nsame") {
			t.Errorf("project %d saw another project's cache:\n%s", i, out)
		}
		names, _ := podman.ListOwned(f.ctx, podman.Image, f.name)
		for _, n := range names {
			if strings.Contains(n, "/") {
				id, _ := podman.Run(f.ctx, "image", "inspect", "--format", "{{.Id}}", n)
				ids[i] = n
				if h, _ := podman.Run(f.ctx, "history", "-q", "--no-trunc", n); i == 1 && strings.Contains(h, strings.TrimSpace(id)) && id == "" {
					t.Error("no image id")
				}
			}
		}
	}
	// Same project, second build: its own cache is there.
	fs[0].sh("echo other > deps.txt")
	out := &syncBuf{}
	if _, err := flow.Run(fs[0].ctx, fs[0].name, flow.RunOptions{Out: out, Cmd: []string{"cat", "/seen"}}); err != nil || !strings.Contains(out.String(), "same") {
		t.Errorf("own cache not reused: %v\n%s", err, out)
	}
	for name, line := range map[string]string{
		"copy":    "COPY --from=" + ids[0] + " /app /stolen",
		"mount":   "RUN --mount=type=bind,from=" + ids[0] + ",target=/x cp -r /x /stolen",
		"onbuild": "ONBUILD COPY --from=" + ids[0] + " /app /stolen",
	} {
		fs[1].sh("cat > Containerfile <<'EOF'\nFROM " + localImage + "\n" + line + "\nEOF")
		if _, err := flow.Run(fs[1].ctx, fs[1].name, flow.RunOptions{UI: &scriptUI{confirm: yes}}); err == nil {
			t.Errorf("%s: built from another project's image", name)
		}
	}
}

// A compose project: services by name, a repo folder copied in (never the
// volume), a data volume that close asks about.
func TestRunCompose(t *testing.T) {
	f := newConfigFixture(t, project.NewOptions{}, map[string]string{
		"compose.yaml": `
services:
  web:
    build: .
    command: ["sh", "-c", "for i in 1 2 3 4 5 6 7 8 9 10; do curl -sf -m 2 http://db:18736/seed.txt && exit 0; sleep 0.5; done; exit 1"]
    depends_on: [db]
  db:
    image: ` + localImage + `
    working_dir: /seed
    command: ["sh", "-c", "echo row > /data/t; exec python3 -m http.server 18736"]
    volumes: ["d:/data", "./seed:/seed:ro"]
volumes:
  d:
`,
		"Dockerfile": "FROM " + localImage + "\n", "seed/seed.txt": "from-the-repo\n"}, nil)
	out := &syncBuf{}
	code, err := flow.Run(f.ctx, f.name, flow.RunOptions{UI: &scriptUI{confirm: yes}, Out: out})
	if err != nil || code != 0 || !strings.Contains(out.String(), "from-the-repo") {
		rs := f.p.Sidecar(project.SidecarRun)
		for _, c := range []string{"web", "db"} {
			l, _ := exec.Command("podman", "logs", rs.ServiceName(c)).CombinedOutput()
			i, _ := podman.Run(f.ctx, "container", "inspect", "--format", "{{json .Config.Cmd}} {{json .State.ExitCode}} {{.HostConfig.LogConfig}}", rs.ServiceName(c))
			t.Logf("%s logs: %q %s", c, l, i)
		}
		t.Fatalf("%d %v\n%s", code, err, out)
	}
	rs := f.p.Sidecar(project.SidecarRun)
	m, _ := podman.Run(f.ctx, "container", "inspect", "--format", "{{range .Mounts}}{{.Name}} {{end}}", rs.ServiceName("db"))
	if strings.TrimSpace(m) != rs.DataVolume("d") {
		t.Errorf("db mounts %q", m)
	}
	f.expectRefused(flow.DoneOptions{}, rs.DataVolume("d"))
}

// The camp command in the dev container, against a running camp open: run,
// status, exit status, refusal of an unapproved config.
func TestRunFromInside(t *testing.T) {
	f := newConfigFixture(t, project.NewOptions{}, map[string]string{"Containerfile": "FROM " + localImage + "\nWORKDIR /app\nCOPY . .\nCMD [\"cat\", \"msg\"]\n", "msg": "committed\n"}, nil)
	stop := flow.ServeInner(f.ctx, f.name, f.p.ShellName())
	defer stop()
	for i := 0; i < 50; i++ {
		if _, err := f.shErr("test -S /tmp/.camp-inner/sock"); err == nil {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if o, err := f.shErr("camp run"); err == nil || !strings.Contains(o, "camp run "+f.name+" in a terminal on your computer") {
		t.Fatalf("unapproved: %v\n%s", err, o)
	}
	if _, err := flow.Run(f.ctx, f.name, flow.RunOptions{UI: &scriptUI{confirm: yes}}); err != nil {
		t.Fatal(err)
	}
	f.sh("echo not-committed > msg")
	if o := f.sh("camp run"); !strings.Contains(o, "not-committed") {
		t.Errorf("camp run: %s", o)
	}
	if o := f.sh("camp logs"); !strings.Contains(o, "not-committed") {
		t.Errorf("camp logs: %s", o)
	}
	if o, err := f.shErr(`camp run -- sh -c "exit 5" || echo "status=$?"`); err != nil || !strings.Contains(o, "status=5") {
		t.Errorf("exit status: %v %s", err, o)
	}
	if o, _ := f.shErr("camp push || true; camp status"); !strings.Contains(o, "runs on your computer") || !strings.Contains(o, "nothing is running") {
		t.Errorf("push/status: %s", o)
	}
	// Ctrl-C in the container stops the run.
	app := f.p.Sidecar(project.SidecarRun).ServiceName("app")
	if o, err := f.shErr("timeout -s INT 6 camp run -- sleep 100 || true"); err != nil {
		t.Fatalf("%v %s", err, o)
	}
	time.Sleep(3 * time.Second)
	if on, _ := podman.Running(f.ctx, app); on {
		t.Error("Ctrl-C left the app running")
	}
}

// Your own environment: the repo's devcontainer.json is neither used nor
// asked about, and camp env switches.
func TestMineEnv(t *testing.T) {
	mineEnv = true
	ui := &scriptUI{confirm: no}
	f := newConfigFixture(t, project.NewOptions{}, map[string]string{".devcontainer/devcontainer.json": `{"image": "alpine:3", "postCreateCommand": "touch /tmp/repo-ran"}`}, ui)
	mineEnv = false
	if len(ui.asked) != 0 {
		t.Errorf("asked %q", ui.asked)
	}
	img, _ := podman.Run(f.ctx, "container", "inspect", "--format", "{{.ImageName}}", f.p.ShellName())
	if strings.TrimSpace(img) != project.DefaultImage {
		t.Errorf("dev container runs %s", img)
	}
	if _, err := f.shErr("test -e /tmp/repo-ran"); err == nil {
		t.Error("the repo's postCreateCommand ran")
	}
	if o, err := camp(t, "env", f.name, "repo"); err != nil {
		t.Fatalf("%v %s", err, o)
	}
	if err := flow.Open(f.ctx, f.name, flow.OpenOptions{UI: ui}); !errors.Is(err, flow.ErrNotApproved) || len(ui.asked) != 1 {
		t.Errorf("after camp env repo: %v %q", err, ui.asked)
	}
}

// The templates' Containerfile runs as is, without an approval prompt.
func TestRunTemplate(t *testing.T) {
	for _, key := range []string{"go", "rust", "zig", "node", "python"} {
		t.Run(key, func(t *testing.T) {
			f := &fixture{t: t, ctx: context.Background(), name: "t" + randHex(3)}
			f.remote = filepath.Join(t.TempDir(), "remote.git")
			f.hostGit("init", "--quiet", "--bare", "--initial-branch=main", f.remote)
			p, err := project.New(f.ctx, project.NewOptions{Name: f.name, Remote: f.remote, OS: "fedora", Template: key})
			if err != nil {
				t.Fatal(err)
			}
			f.p = p
			t.Cleanup(func() { deleteProject(context.Background(), p) })
			p.Kits = nil // the dev container's tools aren't what's tested
			p.Save()
			if err := flow.Open(f.ctx, f.name, flow.OpenOptions{}); err != nil {
				t.Fatal(err)
			}
			out := &syncBuf{}
			ctx, cancel := context.WithTimeout(f.ctx, 8*time.Minute)
			defer cancel()
			hello := "Hello from " + f.name
			if key == "node" || key == "python" { // servers
				done := make(chan error, 1)
				go func() { _, err := flow.Run(ctx, f.name, flow.RunOptions{Out: out}); done <- err }()
				for !strings.Contains(out.String(), "listening on") {
					select {
					case err := <-done:
						t.Fatalf("%v\n%s", err, out)
					case <-time.After(200 * time.Millisecond):
					}
				}
				if got := get(urlRE.FindString(out.String())); !strings.Contains(got, hello) {
					t.Errorf("page %q\n%s", got, out)
				}
				cancel()
				<-done
				return
			}
			if code, err := flow.Run(ctx, f.name, flow.RunOptions{Out: out}); err != nil || code != 0 || !strings.Contains(out.String(), hello) {
				t.Fatalf("%d %v\n%s", code, err, out)
			}
		})
	}
}
