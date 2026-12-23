//go:build integration

package integration

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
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
		{"os", name, "ubuntu"}, {"env", name, "repo"}} {
		if o, err := camp(t, c...); err == nil || !strings.Contains(o, "is a sandbox") {
			t.Errorf("camp %v: %v %s", c, err, o)
		}
	}
	if o, err := camp(t, "sandbox", "list"); err != nil || !strings.Contains(o, name) || !strings.Contains(o, "open") {
		t.Errorf("list: %v %s", err, o)
	}
	// Tools go into the open container, which keeps what's in it.
	if o, err := camp(t, "tools", name, "jq", "claude", "no-such-package-x"); err != nil || !strings.Contains(o, "couldn't be installed: no-such-package-x") {
		t.Errorf("tools: %v %s", err, o)
	}
	if o, err := sh("jq --version && claude --version && cat /work/repo/f"); err != nil || !strings.Contains(o, "mine") || id() != before {
		t.Errorf("added tools: %v %s", err, o)
	}
	if o, err := camp(t, "tools", name, "--remove", "jq"); err == nil {
		t.Errorf("removed from a sandbox: %s", o)
	}
	if p, err = project.Load(name); err != nil || len(p.Pending) != 0 || !slices.Contains(p.Allowlist, "api.anthropic.com") {
		t.Errorf("after tools: %+v %v", p, err)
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

// VS Code runs beside a sandbox with the same tools and files, without your
// settings on the dotfiles list.
func TestSandboxCode(t *testing.T) {
	ctx, name := context.Background(), "t"+randHex(3)
	// The license question is answered once, in the profile.
	prof, _ := project.LoadProfile()
	t.Cleanup(func() {
		if prof != nil {
			project.SaveProfile(prof)
		} else if d, err := project.ConfigDir(); err == nil {
			os.Remove(filepath.Join(d, "profile.json"))
		}
	})
	if err := project.SaveProfile(&project.Profile{VSCodeLicense: "accepted"}); err != nil {
		t.Fatal(err)
	}
	yes := true
	if _, err := flow.Sandbox(ctx, flow.SandboxOptions{Name: name, OS: "fedora", Tools: []string{"tree"}, Code: &yes}); err != nil {
		t.Fatal(err)
	}
	p, err := project.Load(name)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { deleteProject(ctx, p) })
	url, err := flow.Code(ctx, name, flow.CodeOptions{NoOpen: true})
	if err != nil || !strings.HasPrefix(url, "http://127.0.0.1:") {
		t.Fatalf("%q %v", url, err)
	}
	side := p.Sidecar(project.SidecarCode).SidecarName()
	if _, err := podman.Run(ctx, "exec", "--workdir", "/work/repo", p.ShellName(), "sh", "-c", "echo hi > shared"); err != nil {
		t.Fatal(err)
	}
	if o, err := podman.Run(ctx, "exec", side, "sh", "-c", "cat /work/repo/shared && tree --version"); err != nil || !strings.Contains(o, "hi") {
		t.Errorf("sidecar: %v %s", err, o)
	}
	// A picked tool reaches both.
	if err := flow.AddTools(ctx, name, []string{"jq"}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := flow.Sandbox(ctx, flow.SandboxOptions{Name: name}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []string{p.ShellName(), side} {
		if o, err := podman.Run(ctx, "exec", c, "jq", "--version"); err != nil {
			t.Errorf("%s: %v %s", c, err, o)
		}
	}
	if err := flow.DeleteSandbox(ctx, name, nil); err != nil {
		t.Fatal(err)
	}
	for _, k := range podman.Kinds {
		if left, err := podman.ListOwned(ctx, k, name); err != nil || len(left) != 0 {
			t.Errorf("left %s %v (%v)", k, left, err)
		}
	}
}

// Tools from their own releases work on a distro that doesn't package them.
func TestSandboxReleases(t *testing.T) {
	ctx, name := context.Background(), "t"+randHex(3)
	if _, err := flow.Sandbox(ctx, flow.SandboxOptions{Name: name, OS: "ubuntu", Tools: []string{"zig", "copilot"}}); err != nil {
		t.Fatal(err)
	}
	p, err := project.Load(name)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { deleteProject(ctx, p) })
	if o, err := podman.Run(ctx, "exec", p.ShellName(), "sh", "-c", "zig version && zls --version && copilot --version"); err != nil || strings.Count(o, "0.17.1") != 2 {
		t.Errorf("%v %s", err, o)
	}
}
