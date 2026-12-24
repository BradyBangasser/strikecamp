package project

import (
	"context"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func bare(t *testing.T, dir, name string) string {
	t.Helper()
	r := filepath.Join(dir, name)
	if out, err := exec.Command("git", "init", "-q", "--bare", r).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	return r
}

func TestPromote(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("STRIKECAMP_HOME", filepath.Join(dir, "state"))
	ctx := context.Background()
	files := map[string]string{"main.zig": "x", ".devcontainer/devcontainer.json": "{}", "src/a.txt": "y"}

	if err := (&Project{Name: "x"}).Promote(ctx, "r", "main", files); err == nil {
		t.Error("promoted a project")
	}
	sb, err := NewSandbox(SandboxOptions{Name: "play"})
	if err != nil {
		t.Fatal(err)
	}
	// A remote with commits is refused and nothing changes.
	full := bare(t, dir, "full.git")
	seed := filepath.Join(dir, "seed")
	for _, args := range [][]string{{"init", "-q", seed}, {"-C", seed, "-c", "user.name=a", "-c", "user.email=a@b", "commit", "-q", "--allow-empty", "-m", "x"},
		{"-C", seed, "push", "-q", full, "HEAD:refs/heads/main"}} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
	}
	if err := sb.Promote(ctx, full, "main", files); err == nil || !sb.Sandbox || sb.Remote != "" || sb.InitCommit != "" {
		t.Fatalf("%v %+v", err, sb)
	}
	if again, err := Load("play"); err != nil || !again.Sandbox {
		t.Fatalf("%v %+v", err, again)
	}

	empty := bare(t, dir, "empty.git")
	if err := sb.Promote(ctx, empty, "main", files); err != nil {
		t.Fatal(err)
	}
	p, err := Load("play")
	if err != nil {
		t.Fatal(err)
	}
	if p.Sandbox || p.Remote != empty || !p.Adopt || !p.AdoptPending || p.InitCommit == "" {
		t.Fatalf("%+v", p)
	}
	if _, err := p.Token(); err != nil {
		t.Error(err)
	}
	out, err := exec.Command("git", "-C", p.BareDir(), "ls-tree", "-r", "--name-only", p.InitCommit).CombinedOutput()
	if err != nil || !strings.Contains(string(out), "src/a.txt") || !strings.Contains(string(out), "main.zig") {
		t.Errorf("%v %s", err, out)
	}
	if err := p.Promote(ctx, empty, "main", files); err == nil {
		t.Error("promoted twice")
	}
}
