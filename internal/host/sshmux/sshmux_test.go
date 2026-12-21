package sshmux

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestParseTarget(t *testing.T) {
	for in, want := range map[string]Target{
		"git@github.com:me/app.git":         {User: "git", Host: "github.com"},
		"ssh://git@gitlab.com:2222/x/y.git": {User: "git", Host: "gitlab.com", Port: "2222"},
		"git+ssh://h.example/r":             {Host: "h.example"},
		"myhost:repos/r.git":                {Host: "myhost"},
	} {
		got, ok := ParseTarget(in)
		if !ok || got != want {
			t.Errorf("%s: %+v %v", in, got, ok)
		}
	}
	for _, in := range []string{"https://github.com/me/app.git", "/srv/r.git", "./r", "file:///r", "~/r.git"} {
		if _, ok := ParseTarget(in); ok {
			t.Errorf("%s treated as ssh", in)
		}
	}
}

func TestBaseCommand(t *testing.T) {
	t.Setenv("GIT_SSH_COMMAND", "")
	t.Setenv("GIT_SSH", "")
	if BaseCommand("") != "ssh" || BaseCommand("ssh -i ~/.ssh/yk") != "ssh -i ~/.ssh/yk" {
		t.Fatal(BaseCommand(""))
	}
	t.Setenv("GIT_SSH", "/opt/my ssh")
	if BaseCommand("") != `'/opt/my ssh'` {
		t.Fatal(BaseCommand(""))
	}
	t.Setenv("GIT_SSH_COMMAND", "ssh -o IdentitiesOnly=yes")
	if BaseCommand("ignored") != "ssh -o IdentitiesOnly=yes" {
		t.Fatal(BaseCommand(""))
	}
}

// fakeSSH behaves like OpenSSH for what camp uses: a master (-N,
// ControlMaster=yes) "authenticates" (logs AUTH) and creates its socket;
// -O check/exit use the socket; clients log MUX (or UNMUXED if the socket
// is missing) and run the remote command locally.
const fakeSSH = `#!/bin/sh
mode=client; sock=""; op=""; prev=""; dest=""; cmd=""; ddash=""
for a in "$@"; do
  if [ -n "$dest" ]; then cmd="$a"; prev="$a"; continue; fi
  case "$prev" in
    -o) case "$a" in ControlMaster=yes) mode=master;; ControlPath=*) sock="${a#ControlPath=}";; esac; prev=""; continue;;
    -O) op="$a"; prev=""; continue;;
    -p|-l) prev=""; continue;;
  esac
  case "$a" in
    --) ddash=1;;
    -*) [ -n "$ddash" ] && dest="$a" || prev="$a";;
    *) dest="$a";;
  esac
done
[ -n "$dest" ] || { echo "usage: ssh [...] destination [command]" >&2; exit 255; }
last="$cmd"
case "$op" in
  check) [ -e "$sock" ] && exit 0; exit 255;;
  exit) rm -f "$sock"; exit 0;;
esac
if [ "$mode" = master ]; then
  echo AUTH >> "$FAKESSH_LOG"; echo $$ > "$FAKESSH_LOG.pid"
  trap 'rm -f "$sock"; exit 0' TERM INT
  sleep 0.3; : > "$sock"
  while :; do sleep 0.1; done
fi
[ -e "$sock" ] || echo UNMUXED >> "$FAKESSH_LOG"
echo MUX >> "$FAKESSH_LOG"
exec sh -c "$last"
`

func setup(t *testing.T) (*Manager, string) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "fake-ssh")
	os.WriteFile(bin, []byte(fakeSSH), 0o755)
	log := filepath.Join(dir, "log")
	t.Setenv("FAKESSH_LOG", log)
	t.Setenv("XDG_RUNTIME_DIR", dir)
	return &Manager{Base: bin, Notice: io.Discard, Wait: 10 * time.Second}, log
}

func count(log, word string) int {
	b, _ := os.ReadFile(log)
	return strings.Count(string(b), word+"\n")
}

// gitLike runs a client the way git does: GIT_SSH_COMMAND host command.
func gitLike(t *testing.T, env []string, cmd string) string {
	t.Helper()
	sshCmd := strings.TrimPrefix(env[0], "GIT_SSH_COMMAND=")
	out, err := exec.Command("sh", "-c", sshCmd+` "$@"`, "sh", "git@example.com", cmd).CombinedOutput()
	if err != nil {
		t.Fatalf("%v %s", err, out)
	}
	return string(out)
}

func TestOneAuthPerProcess(t *testing.T) {
	m, log := setup(t)
	defer m.Close()
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		env, err := m.Env(ctx, "git@example.com:me/app.git")
		if err != nil {
			t.Fatal(err)
		}
		if out := gitLike(t, env, "echo remote-ok"); out != "remote-ok\n" {
			t.Fatalf("%q", out)
		}
	}
	if n := count(log, "AUTH"); n != 1 {
		t.Fatalf("authenticated %d times, want 1", n)
	}
	// The master must be in camp's process group (the terminal's
	// foreground job) or reading /dev/tty for a key prompt stops it.
	if pg, err := syscall.Getpgid(pidOf(t, log)); err != nil || pg != syscall.Getpgrp() {
		t.Fatalf("master in process group %d, camp in %d (%v)", pg, syscall.Getpgrp(), err)
	}
	if count(log, "UNMUXED") != 0 || count(log, "MUX") != 3 {
		t.Fatalf("clients not multiplexed:\n%s", must(os.ReadFile(log)))
	}
	// Non-SSH remotes are left alone.
	if env, err := m.Env(ctx, "https://example.com/r.git"); err != nil || env != nil {
		t.Fatal(env, err)
	}
	// A dropped master is reopened (one more authentication).
	pid := pidOf(t, log)
	syscall.Kill(pid, syscall.SIGKILL)
	time.Sleep(200 * time.Millisecond)
	if _, err := m.Env(ctx, "git@example.com:me/app.git"); err != nil {
		t.Fatal(err)
	}
	if n := count(log, "AUTH"); n != 2 {
		t.Fatalf("after drop: %d auths", n)
	}
	// Close ends the master and removes the socket directory.
	pid = pidOf(t, log)
	m.Close()
	time.Sleep(200 * time.Millisecond)
	if syscall.Kill(pid, 0) == nil {
		t.Error("master still running after Close")
	}
	if ents, _ := filepath.Glob(filepath.Join(os.Getenv("XDG_RUNTIME_DIR"), "camp-ssh-*")); len(ents) != 0 {
		t.Errorf("socket dir left: %v", ents)
	}
}

func TestSocketDirIsPrivate(t *testing.T) {
	m, _ := setup(t)
	defer m.Close()
	if _, err := m.Env(context.Background(), "git@example.com:r"); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(m.dir)
	if err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("socket dir %v %v", fi.Mode(), err)
	}
}

// The master must not outlive camp, even if camp is killed.
func TestMasterDiesWithCamp(t *testing.T) {
	if os.Getenv("SSHMUX_HELPER") == "1" {
		m := &Manager{Base: os.Getenv("SSHMUX_BIN"), Notice: io.Discard, Wait: 10 * time.Second}
		if _, err := m.Env(context.Background(), "git@example.com:r"); err != nil {
			os.Exit(3)
		}
		syscall.Kill(os.Getpid(), syscall.SIGKILL) // no cleanup runs
	}
	_, log := setup(t)
	cmd := exec.Command(os.Args[0], "-test.run=^TestMasterDiesWithCamp$")
	cmd.Env = append(os.Environ(), "SSHMUX_HELPER=1", "SSHMUX_BIN="+filepath.Join(filepath.Dir(log), "fake-ssh"))
	cmd.Run()
	pid := pidOf(t, log)
	deadline := time.Now().Add(3 * time.Second)
	for syscall.Kill(pid, 0) == nil {
		if time.Now().After(deadline) {
			syscall.Kill(pid, syscall.SIGKILL)
			t.Fatal("master outlived a killed camp")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func pidOf(t *testing.T, log string) int {
	t.Helper()
	b, err := os.ReadFile(log + ".pid")
	if err != nil {
		t.Fatal(err)
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	return pid
}

func must(b []byte, _ error) string { return string(b) }

// A login that fails isn't retried (no second round of key prompts).
func TestFailedLoginNotRetried(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "fail-ssh")
	os.WriteFile(bin, []byte("#!/bin/sh\necho try >> \"$FAKESSH_LOG\"\nexit 255\n"), 0o755)
	log := filepath.Join(dir, "log")
	t.Setenv("FAKESSH_LOG", log)
	t.Setenv("XDG_RUNTIME_DIR", dir)
	m := &Manager{Base: bin, Notice: io.Discard, Wait: 5 * time.Second}
	defer m.Close()
	for i := 0; i < 3; i++ {
		if _, err := m.Env(context.Background(), "git@example.com:r"); err == nil {
			t.Fatal("no error")
		}
	}
	if n := count(log, "try"); n != 1 {
		t.Fatalf("ssh tried %d times", n)
	}
}
