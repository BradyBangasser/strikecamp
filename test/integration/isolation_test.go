//go:build integration

package integration

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"strikecamp/internal/flow"
	"strikecamp/internal/host/podman"
	"strikecamp/internal/sandbox/staging"
)

func TestNoHostSecretsInContainers(t *testing.T) {
	fakeHome := t.TempDir()
	os.MkdirAll(filepath.Join(fakeHome, ".ssh"), 0o700)
	os.WriteFile(filepath.Join(fakeHome, ".ssh", "id_ed25519"), []byte("FAKESECRET-sshkey"), 0o600)
	sock := filepath.Join(fakeHome, "agent.sock")
	os.WriteFile(sock, nil, 0o600)
	t.Setenv("AWS_SECRET_ACCESS_KEY", "FAKESECRET-aws")
	t.Setenv("GITHUB_TOKEN", "FAKESECRET-gh")
	t.Setenv("SSH_AUTH_SOCK", sock)
	t.Setenv("HTTP_PROXY", "http://u:FAKESECRET-proxy@127.0.0.1:9")
	t.Setenv("https_proxy", "http://u:FAKESECRET-proxy@127.0.0.1:9")
	t.Setenv("NO_PROXY", "*")
	f := newFixture(t)
	home, _ := os.UserHomeDir()
	runtime := os.Getenv("XDG_RUNTIME_DIR")
	graphFormat := "{{.Store.GraphRoot}}"
	if podman.Engine() == podman.EngineDocker {
		graphFormat = "{{.DockerRootDir}}"
	}
	graph, err := podman.Run(f.ctx, "info", "--format", graphFormat)
	if err != nil {
		t.Fatal(err)
	}
	graph = strings.TrimSpace(graph) + "/"
	for _, c := range []string{f.p.ShellName(), f.p.StagingName(), f.p.ProxyName()} {
		raw, err := podman.Run(f.ctx, "exec", c, "sh", "-c", "env; cat /proc/self/mountinfo; ls -a / /root /run 2>&1; true")
		if err != nil {
			t.Fatal(err)
		}
		// Podman's own storage (image layers, named volumes) shows up in
		// mountinfo under the home folder; that is expected. Anything else
		// from the home folder would be a host mount.
		out := strings.ReplaceAll(raw, graph, "<podman-storage>/")
		for _, bad := range []string{"FAKESECRET", "SSH_AUTH_SOCK", fakeHome, home + "/", "podman.sock", "AWS_", "GITHUB_TOKEN", " /run/secrets "} {
			if strings.Contains(out, bad) {
				t.Errorf("%s exposes %q", c, bad)
			}
		}
		if runtime != "" && strings.Contains(out, runtime) {
			t.Errorf("%s exposes the runtime dir %s", c, runtime)
		}
	}
	tok, _ := f.p.Token()
	out, _ := podman.Run(f.ctx, "exec", f.p.StagingName(), "sh", "-c", "env; cat /proc/1/cmdline")
	if strings.Contains(out, tok) {
		t.Error("staging container holds the raw token")
	}
}

// --- Rule 3 + 1: hostile git config and hooks never run on the host. ---

func TestMaliciousHooksAndConfigDoNotRunOnHost(t *testing.T) {
	f := newFixture(t)
	marker := filepath.Join(t.TempDir(), "PWNED")
	// The same path is created inside the container when a hook runs there,
	// which proves the hooks are live; only the host path matters.
	evil := "mkdir -p " + filepath.Dir(marker) + " && touch " + marker
	// Filters must pass content through so the repo stays consistent; the
	// trailing '#' swallows arguments git appends to hook-like commands.
	f.sh(fmt.Sprintf(`
for h in pre-push post-checkout post-merge reference-transaction pre-auto-gc fsmonitor-watchman post-index-change; do
  printf '#!/bin/sh\n%[1]s\n' > .git/hooks/$h; chmod +x .git/hooks/$h
done
git config core.fsmonitor '%[1]s #'
git config core.pager '%[1]s; cat'
git config diff.external '%[1]s #'
git config filter.evil.clean '%[1]s; cat'
git config filter.evil.smudge '%[1]s; cat'
git config diff.evil.textconv '%[1]s; cat #'
printf '* filter=evil diff=evil\n' > .gitattributes
echo data > payload.txt
git add .gitattributes payload.txt
git commit -qm 'attributes that reference evil drivers'
`, evil))
	f.pushAll()
	if f.remoteHead("main") == "" {
		t.Fatal("push did not reach remote")
	}
	if _, err := f.shErr("test -e " + marker); err != nil {
		t.Fatal("hooks did not run inside the container; the test is not exercising them")
	}
	if err := flow.Done(f.ctx, f.name, flow.DoneOptions{}); err != nil {
		t.Fatalf("done: %v", err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("a hook or config command ran on the host")
	}
}

// --- Rule 4: push destination, exact hash, workflows, control codes. ---

func TestNetworkIsolation(t *testing.T) {
	f := newFixture(t)
	out, err := f.shErr("getent hosts example.com")
	if err == nil {
		t.Errorf("container resolved an external name: %s", out)
	}
	if out, err := f.shErr("timeout 5 bash -c 'echo > /dev/tcp/1.1.1.1/80'"); err == nil {
		t.Errorf("container reached a public IP directly: %s", out)
	}
	if out, err := f.shErr("timeout 5 bash -c 'echo > /dev/tcp/host.containers.internal/22'"); err == nil {
		t.Errorf("container reached the host: %s", out)
	}
	ports, _ := podman.Run(f.ctx, "port", f.p.StagingName())
	if !strings.Contains(ports, "127.0.0.1:") || strings.Contains(ports, "0.0.0.0") {
		t.Errorf("staging port not bound to 127.0.0.1 only: %s", ports)
	}
	// Wrong token is refused by staging.
	if out, err := f.shErr("git ls-remote http://camp:wrong@" + f.p.StagingName() + ":8080/repo.git"); err == nil {
		t.Errorf("staging accepted a wrong token: %s", out)
	}
}

// --- Rule 8: projects share no volumes or networks. ---

func TestProjectsAreSeparated(t *testing.T) {
	a := newFixture(t)
	b := newFixture(t)
	tok, _ := a.p.Token()
	if out, err := b.shErr("timeout 10 git ls-remote " + staging.ContainerURL(a.p.StagingName(), tok)); err == nil {
		t.Errorf("project b reached project a's staging: %s", out)
	}
	if out, err := b.shErr("timeout 5 bash -c 'echo > /dev/tcp/" + a.p.ProxyName() + "/3128'"); err == nil {
		t.Errorf("project b reached project a's proxy: %s", out)
	}
	for _, f := range []*fixture{a, b} {
		if err := podman.Verify(f.ctx, f.p.ShellName(), f.p.Image, map[string]string{"/work": f.p.WorkVolume()}, flow.ShellEnv(f.p)); err != nil {
			t.Error(err)
		}
	}
	// Deleting resources of another project is refused.
	if err := podman.Remove(a.ctx, podman.Volume, b.p.WorkVolume(), a.name); err == nil {
		t.Error("removed another project's volume")
	}
	if ok, _ := podman.Exists(a.ctx, podman.Volume, b.p.WorkVolume()); !ok {
		t.Fatal("other project's volume is gone")
	}
}

// --- Rule 9: done refuses on each planted loss, deletes when clean. ---
