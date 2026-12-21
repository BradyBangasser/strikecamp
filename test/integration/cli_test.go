//go:build integration

package integration

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"strikecamp/internal/host/podman"
	"strikecamp/internal/host/project"
)

// camp runs the built binary with no terminal.
func camp(t *testing.T, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command(os.Getenv("STRIKECAMP_SERVER_BIN"), args...)
	cmd.Stdin = nil // /dev/null: never a terminal
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func TestOpenByURL(t *testing.T) {
	dir := t.TempDir()
	name := "u" + randHex(3)
	url := filepath.Join(dir, name+".git")
	other := filepath.Join(dir, "elsewhere", name+".git")
	for _, r := range []string{url, other} {
		if out, err := exec.Command("git", "init", "-q", "--bare", "-b", "main", r).CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
	}
	t.Cleanup(func() {
		for _, n := range []string{name, name + "-b"} {
			if p, err := project.Load(n); err == nil {
				deleteProject(context.Background(), p)
			}
		}
	})
	// open <url> creates the project (named after the repo) and starts it.
	if out, err := camp(t, "open", url, "--no-shell"); err != nil {
		t.Fatalf("open url: %v\n%s", err, out)
	}
	p, err := project.Load(name)
	if err != nil || p.Remote != url {
		t.Fatalf("project not created from url: %v %+v", err, p)
	}
	if ok, _ := podman.Running(context.Background(), p.ShellName()); !ok {
		t.Fatal("shell container not running")
	}
	// Again: the same project is opened, not a second one.
	if out, err := camp(t, "open", url, "--no-shell"); err != nil {
		t.Fatalf("reopen url: %v\n%s", err, out)
	}
	// Same name, different remote: refused; with --name, a new project.
	if out, err := camp(t, "open", other, "--no-shell"); err == nil || !strings.Contains(out, "already exists and pushes to") {
		t.Fatalf("other remote with same name: %v\n%s", err, out)
	}
	if out, err := camp(t, "new", other, "--name", name+"-b"); err != nil {
		t.Fatalf("new url --name: %v\n%s", err, out)
	}
	if p, err := project.Load(name + "-b"); err != nil || p.Remote != other {
		t.Fatalf("new url: %v %+v", err, p)
	}
	// The default OS is Fedora (toolbx); --os picks another.
	if p.Image != project.OSes[0].Image {
		t.Errorf("default image %s", p.Image)
	}
	if out, err := camp(t, "new", other, "--name", name+"-c", "--os", "devcontainer-debian"); err != nil {
		t.Fatalf("new --os: %v\n%s", err, out)
	}
	t.Cleanup(func() {
		if p, err := project.Load(name + "-c"); err == nil {
			deleteProject(context.Background(), p)
		}
	})
	if dc, _ := project.FindOS("devcontainer-debian"); func() bool { p, err := project.Load(name + "-c"); return err != nil || p.Image != dc.Image }() {
		t.Error("--os not applied")
	}
	if out, err := camp(t, "new", other, "--name", name+"-d", "--os", "bogus"); err == nil || !strings.Contains(out, "unknown OS") {
		t.Errorf("bogus --os: %v\n%s", err, out)
	}
	// A name with no terminal can't prompt for the remote.
	if out, err := camp(t, "new", "needs-remote"); err == nil || !strings.Contains(out, "needs a remote URL") {
		t.Fatalf("new name without tty: %v\n%s", err, out)
	}
	if project.Exists("needs-remote") {
		t.Error("project created without a remote")
	}
}
