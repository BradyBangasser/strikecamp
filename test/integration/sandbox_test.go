//go:build integration

package integration

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"

	"strikecamp/internal/flow"
	"strikecamp/internal/host/podman"
	"strikecamp/internal/host/project"
)

// A sandbox keeps what's installed when saved, survives a changed allowlist
// and camp clean, can't get past its proxy or be pushed, and leaves nothing
// when deleted.
func TestSandbox(t *testing.T) {
	ctx, name := context.Background(), "t"+randHex(3)
	open := func(o flow.SandboxOptions) error { o.Name = name; _, err := flow.Sandbox(ctx, o); return err }
	if err := open(flow.SandboxOptions{OS: "fedora", Tools: []string{"tree"}}); err != nil {
		t.Fatal(err)
	}
	p, err := project.Load(name)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { deleteProject(ctx, p) })
	sh := func(script string) (string, error) {
		return podman.Run(ctx, "exec", "--workdir", "/work/repo", p.ShellName(), "sh", "-c", script)
	}
	if o, err := sh("tree --version && sudo dnf install -y -q cowsay 2>&1 && rpm -q cowsay && echo mine > /work/repo/f && echo home > ~/h"); err != nil {
		t.Fatalf("%v\n%s", err, o)
	}
	for _, u := range []string{"https://example.com", "--noproxy '*' http://1.1.1.1"} {
		if o, err := sh("curl -sf -m 5 " + u); err == nil {
			t.Errorf("reached %s: %q", u, o)
		}
	}
	id := func() string {
		o, _ := podman.Run(ctx, "container", "inspect", "--format", "{{.Id}}", p.ShellName())
		return strings.TrimSpace(o)
	}
	before := id()
	// Commands about a repo refuse it.
	for _, c := range [][]string{{"push", name}, {"close", name}, {"done", name}, {"discard", name, "--yes"}, {"run", name},
		{"code", name}, {"tools", name, "go"}, {"os", name, "ubuntu"}, {"env", name, "repo"}} {
		if o, err := camp(t, c...); err == nil || !strings.Contains(o, "is a sandbox") {
			t.Errorf("camp %v: %v %s", c, err, o)
		}
	}
	if o, err := camp(t, "sandbox", "list"); err != nil || !strings.Contains(o, name) || !strings.Contains(o, "open") {
		t.Errorf("list: %v %s", err, o)
	}
	// Saved: stopped, then opened again with a new allowlist.
	podman.Run(ctx, "stop", "--time", "1", p.ShellName())
	podman.Run(ctx, "stop", "--time", "1", p.ProxyName())
	if err := flow.SetAllowlist(ctx, name, append(p.Allowlist, "example.com")); err != nil {
		t.Fatal(err)
	}
	if err := open(flow.SandboxOptions{Tools: []string{"go"}}); err == nil {
		t.Error("tools for an existing sandbox were ignored without a word")
	}
	if err := open(flow.SandboxOptions{}); err != nil {
		t.Fatal(err)
	}
	if o, err := sh("rpm -q cowsay && cat /work/repo/f ~/h && curl -sf -m 10 https://example.com >/dev/null && echo allowed"); err != nil || !strings.Contains(o, "mine\nhome\nallowed") || id() != before {
		t.Errorf("reopened: %v %s", err, o)
	}
	// clean keeps it.
	res, err := flow.Clean(ctx, flow.CleanOptions{DryRun: true})
	if err != nil || len(res.Kept[name]) == 0 {
		t.Errorf("clean: %+v %v", res, err)
	}
	if o, err := camp(t, "sandbox", "rm", name); err == nil {
		t.Errorf("deleted without asking: %s", o)
	}
	if o, err := camp(t, "sandbox", "rm", name, "--yes"); err != nil {
		t.Fatalf("%v %s", err, o)
	}
	for _, k := range podman.Kinds {
		if left, err := podman.ListOwned(ctx, k, name); err != nil || len(left) != 0 {
			t.Errorf("left %s %v (%v)", k, left, err)
		}
	}
	if o, _ := exec.Command("podman", "images", "-aq", "--filter", "label="+podman.LabelProject+"="+name).Output(); len(bytes.TrimSpace(o)) != 0 {
		t.Errorf("left images: %s", o)
	}
	if _, err := os.Stat(p.Dir()); err == nil {
		t.Error("left the state folder")
	}
}
