package flow

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestUnsavedScript(t *testing.T) {
	dir := t.TempDir()
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command(args[0], args[1:]...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.invalid",
			"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.invalid")
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		return string(out)
	}
	write := func(name, text string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	look := func(remote ...string) []string {
		t.Helper()
		u, err := parseUnsaved(run(append([]string{"sh", "-c", unsavedScript, "unsaved"}, remote...)...))
		if err != nil {
			t.Fatal(err)
		}
		return u.lines()
	}
	run("git", "init", "-q")
	write("a", "1")
	run("git", "add", "a")
	run("git", "commit", "-qm", "one")
	base := strings.TrimSpace(run("git", "rev-parse", "HEAD"))
	// A commit the repo doesn't have is ignored.
	if got := look(base, strings.Repeat("1", 40)); got != nil {
		t.Fatalf("clean repo: %q", got)
	}
	write("a", "2")
	run("git", "commit", "-qam", "two")
	write("a", "3")
	run("git", "stash", "-q")
	write("a", "4")
	write("b`c", "new")
	want := []string{"UNSAVED WORK: 2 uncommitted files, 1 commit not pushed, 1 stash", "  changed a", "  new b'c"}
	if got := look(base); !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}
