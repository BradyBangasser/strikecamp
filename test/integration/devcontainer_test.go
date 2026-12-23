//go:build integration

package integration

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"strikecamp/internal/flow"
	"strikecamp/internal/host/podman"
	"strikecamp/internal/host/project"
)

// --- Dev Containers + Compose: services, seeding, ports, lifecycle. ---

func composeFiles() map[string]string {
	return map[string]string{
		".devcontainer/devcontainer.json": `{
			// comments and trailing commas are fine
			"dockerComposeFile": "compose.yml",
			"service": "app",
			"forwardPorts": ["db:18736"],
			"postCreateCommand": "echo created >> /var/tmp/lifecycle.log",
			"postStartCommand": ["sh", "-c", "echo started >> /var/tmp/lifecycle.log"],
		}`,
		".devcontainer/compose.yml": `
services:
  app:
    image: ` + localImage + `
    volumes: ["..:/workspaces/repo:cached"]
    environment:
      DB_URL: http://db:18736
    depends_on: [db]
  db:
    image: ` + localImage + `
    working_dir: /srv
    command: ["sh", "-c", "cp /seed/* /srv/ && echo $$GREETING > /srv/greeting && echo row >> /data/table && exec python3 -m http.server 18736"]
    environment: ["GREETING=${GREETING:-unset}"]
    volumes:
      - dbdata:/data
      - ./seed:/seed:ro
volumes:
  dbdata:
`,
		".devcontainer/.env":          "GREETING=hello-from-dotenv\n",
		".devcontainer/seed/seed.txt": "seeded-from-repo\n",
	}
}

func TestComposeServices(t *testing.T) {
	ui := &scriptUI{confirm: yes}
	f := newConfigFixture(t, project.NewOptions{}, composeFiles(), ui)
	db := f.p.ServiceName("db")
	// The dev container reaches the service by name, directly (not via the
	// proxy), and the service was seeded from the repo.
	var out string
	for i := 0; i < 20; i++ {
		out, _ = f.shErr("curl -s -m 2 $DB_URL/seed.txt")
		if strings.Contains(out, "seeded-from-repo") {
			break
		}
		time.Sleep(250 * time.Millisecond)
	}
	if !strings.Contains(out, "seeded-from-repo") {
		t.Fatalf("service not reachable or not seeded: %q", out)
	}
	if out := f.sh("curl -s -m 2 http://db:18736/greeting"); strings.TrimSpace(out) != "hello-from-dotenv" {
		t.Errorf("compose .env not applied: %q", out)
	}
	// The forwarded service port is on 127.0.0.1 only.
	c, err := net.DialTimeout("tcp", "127.0.0.1:18736", 2*time.Second)
	if err != nil {
		t.Errorf("forwarded port: %v", err)
	} else {
		c.Close()
	}
	if ports, _ := podman.Run(f.ctx, "port", db); strings.TrimSpace(ports) != "18736/tcp -> 127.0.0.1:18736" {
		t.Errorf("db ports: %q", ports)
	}
	// The repo mount is read-only; the service can't write the repo.
	if _, err := podman.Run(f.ctx, "exec", db, "touch", "/seed/x"); err == nil {
		t.Error("service wrote to a read-only repo mount")
	}
	// Lifecycle: create ran once, start ran once.
	if log := f.sh("cat /var/tmp/lifecycle.log"); log != "created\nstarted\n" {
		t.Errorf("lifecycle log: %q", log)
	}
	// Services share the internal network only; no proxy bypass.
	if out, err := podman.Run(f.ctx, "exec", db, "sh", "-c", "timeout 4 bash -c 'echo > /dev/tcp/1.1.1.1/443'"); err == nil {
		t.Errorf("service reached the internet directly: %s", out)
	}
	// The data volume is labeled as data, so close asks before discarding it.
	vol := f.p.DataVolume("dbdata")
	if l, err := podman.LabelsOf(f.ctx, podman.Volume, vol); err != nil || l[podman.LabelRole] != podman.RoleData {
		t.Fatalf("data volume %s: %v %v", vol, l, err)
	}
	res := f.close(&scriptUI{confirm: func(q string) bool { return !strings.Contains(q, vol) }})
	f.expectKept(res, vol)
	// Reopening keeps the data; postStart runs again, postCreate doesn't.
	if err := flow.Open(f.ctx, f.name, flow.OpenOptions{UI: ui}); err != nil {
		t.Fatal(err)
	}
	if log := f.sh("cat /var/tmp/lifecycle.log"); log != "created\nstarted\nstarted\n" {
		t.Errorf("lifecycle log after reopen: %q", log)
	}
	f.close(&scriptUI{confirm: yes})
	f.expectZeroDisk()
}

// --- Rule 7: the approved config stays on the host; changes need a yes. ---

func TestConfigApproval(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "initialize-ran")
	t.Setenv("CAMP_FAKE_HOST_SECRET", "FAKESECRET-localenv")
	files := map[string]string{".devcontainer/devcontainer.json": `{
		"image": "` + localImage + `",
		"initializeCommand": "touch ` + marker + `",
		"containerEnv": {"FROM_HOST": "${localEnv:CAMP_FAKE_HOST_SECRET}", "PLAIN": "1"}
	}`}
	// Declining starts nothing.
	decline := &scriptUI{confirm: no}
	f := newDeclinedFixture(t, files, decline)
	if len(decline.messages) == 0 || !strings.Contains(strings.Join(decline.messages, "\n"), "+ dev container:") {
		t.Fatalf("approval screen not shown: %q", decline.messages)
	}
	if left, _ := podman.ListOwned(f.ctx, podman.Container, f.name); len(left) != 0 {
		t.Errorf("containers created despite decline: %v", left)
	}
	// Approving starts it; the host env and initializeCommand never apply.
	ui := &scriptUI{confirm: yes}
	if err := flow.Open(f.ctx, f.name, flow.OpenOptions{UI: ui}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("initializeCommand ran on the host")
	}
	if out := f.sh("env"); strings.Contains(out, "FAKESECRET") || !strings.Contains(out, "PLAIN=1") {
		t.Errorf("container env: %s", out)
	}
	screen := strings.Join(ui.messages, "\n")
	for _, want := range []string{"initializeCommand ignored", "${localEnv:CAMP_FAKE_HOST_SECRET}", "pinned to their current digest"} {
		if !strings.Contains(screen, want) {
			t.Errorf("approval screen lacks %q:\n%s", want, screen)
		}
	}
	// Unchanged config: no prompt.
	again := &scriptUI{confirm: no}
	if err := flow.Open(f.ctx, f.name, flow.OpenOptions{UI: again}); err != nil {
		t.Fatalf("unchanged config was asked about again: %v %q", err, again.asked)
	}
	// A change pushed to the remote shows as a diff; declining keeps the old.
	f.commitRemote(map[string]string{".devcontainer/devcontainer.json": `{"image": "` + localImage + `",
		"containerEnv": {"PLAIN": "2"}, "forwardPorts": [18737],
		"customizations": {"strikecamp": {"allowlist": ["evil.example"]}}}`})
	changed := &scriptUI{confirm: no}
	if err := flow.Open(f.ctx, f.name, flow.OpenOptions{UI: changed}); !errors.Is(err, flow.ErrNotApproved) {
		t.Fatalf("changed config: %v", err)
	}
	diff := strings.Join(changed.messages, "\n")
	for _, want := range []string{"-   env PLAIN=1", "+   env PLAIN=2", "+ outbound allowlist: evil.example", "+   port 127.0.0.1:18737 -> 18737"} {
		if !strings.Contains(diff, want) {
			t.Errorf("diff lacks %q:\n%s", want, diff)
		}
	}
	if out := f.sh("env"); !strings.Contains(out, "PLAIN=1") {
		t.Error("declined change was applied")
	}
	// Without a terminal, a changed config is refused, not applied.
	if err := flow.Open(f.ctx, f.name, flow.OpenOptions{}); err == nil || !strings.Contains(err.Error(), "review it") {
		t.Errorf("open without UI: %v", err)
	}
	// Refused configs never start anything.
	f.commitRemote(map[string]string{".devcontainer/devcontainer.json": `{"image": "a", "runArgs": ["--privileged"]}`})
	if err := flow.Open(f.ctx, f.name, flow.OpenOptions{UI: ui}); err == nil || !strings.Contains(err.Error(), "runArgs") {
		t.Errorf("refused config: %v", err)
	}
}

// newDeclinedFixture creates a project whose first open is declined.
func newDeclinedFixture(t *testing.T, files map[string]string, ui *scriptUI) *fixture {
	f := &fixture{t: t, ctx: context.Background(), name: "t" + randHex(3)}
	f.remote = filepath.Join(t.TempDir(), "remote.git")
	f.hostGit("init", "--quiet", "--bare", "--initial-branch=main", f.remote)
	f.commitRemote(files)
	p, err := project.New(f.ctx, project.NewOptions{Name: f.name, Remote: f.remote, RepoEnv: true})
	if err != nil {
		t.Fatal(err)
	}
	f.p = p
	t.Cleanup(func() { deleteProject(context.Background(), p) })
	if err := flow.Open(f.ctx, f.name, flow.OpenOptions{UI: ui}); !errors.Is(err, flow.ErrNotApproved) {
		t.Fatalf("declined open: %v", err)
	}
	return f
}
