//go:build integration

package integration

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"strikecamp/internal/flow"
	"strikecamp/internal/host/hostgit"
	"strikecamp/internal/host/project"
	"strikecamp/internal/host/sshmux"
)

// fakeSSH stands in for OpenSSH with a security key: a master logs AUTH
// (one touch); clients log MUX, or UNMUXED if they'd need their own touch.
// Remote commands (git-upload-pack etc.) run locally.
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
  echo AUTH >> "$FAKESSH_LOG"
  trap 'rm -f "$sock"; exit 0' TERM INT
  : > "$sock"
  while :; do sleep 0.1; done
fi
[ -e "$sock" ] || echo UNMUXED >> "$FAKESSH_LOG"
echo MUX >> "$FAKESSH_LOG"
exec sh -c "$last"
`

// --- One security-key touch per camp process (shared SSH connection). ---

func TestOneTouchPerSession(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "fake-ssh")
	os.WriteFile(bin, []byte(fakeSSH), 0o755)
	log := filepath.Join(dir, "ssh.log")
	t.Setenv("FAKESSH_LOG", log)
	sockets := func() []string {
		e, _ := filepath.Glob(filepath.Join(os.Getenv("XDG_RUNTIME_DIR"), "camp-ssh-*"))
		return e
	}
	before := len(sockets())
	t.Cleanup(func() { hostgit.RemoteAuth = nil })
	process := func() *sshmux.Manager { // one camp process
		m := &sshmux.Manager{Base: bin, Notice: io.Discard}
		hostgit.RemoteAuth = m.Env
		return m
	}
	auths := func() int { b, _ := os.ReadFile(log); return strings.Count(string(b), "AUTH\n") }

	remote := filepath.Join(dir, "remote.git")
	if out, err := exec.Command("git", "init", "-q", "--bare", "-b", "main", remote).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	f := &fixture{t: t, ctx: context.Background(), name: "t" + randHex(3), remote: remote}
	url := "git@fakehost:" + remote

	// camp new: probe + fetch, one touch.
	m := process()
	if _, err := hostgit.Probe(f.ctx, url); err != nil {
		t.Fatal(err)
	}
	p, err := project.New(f.ctx, project.NewOptions{Name: f.name, Remote: url})
	if err != nil {
		t.Fatal(err)
	}
	f.p = p
	t.Cleanup(func() { deleteProject(context.Background(), p) })
	m.Close()
	if n := auths(); n != 1 {
		t.Fatalf("camp new: %d touches, want 1", n)
	}

	// camp open, work, exit flow with a push: one touch for the session.
	m = process()
	if err := flow.Open(f.ctx, f.name, flow.OpenOptions{}); err != nil {
		t.Fatal(err)
	}
	f.sh("echo work > work.txt && git add work.txt && git commit -qm work")
	f.sh("git checkout -qb feature && echo more > more.txt && git add more.txt && git commit -qm more && git checkout -q main")
	res := f.close(&scriptUI{confirm: yes})
	m.Close()
	if !res.Saved {
		t.Fatalf("close didn't save: %v", res.Problems)
	}
	if n := auths(); n != 2 {
		t.Fatalf("open + exit flow: %d touches in the session, want 1", n-1)
	}
	b, _ := os.ReadFile(log)
	if strings.Contains(string(b), "UNMUXED") || strings.Count(string(b), "MUX\n") < 5 {
		t.Fatalf("git calls didn't share the connection:\n%s", b)
	}
	for _, br := range []string{"main", "feature"} {
		if f.remoteHead(br) == "" {
			t.Errorf("branch %s not pushed", br)
		}
	}
	if n := len(sockets()); n != before {
		t.Errorf("control socket dir left: %v", sockets())
	}
}
