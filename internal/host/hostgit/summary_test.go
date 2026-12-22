package hostgit

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestSummarize(t *testing.T) {
	dir := t.TempDir()
	work := filepath.Join(dir, "w")
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_AUTHOR_NAME=Ann", "GIT_AUTHOR_EMAIL=a@x",
			"GIT_COMMITTER_NAME=Ann", "GIT_COMMITTER_EMAIL=a@x")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q", "-b", "main", work)
	files := map[string]string{
		"main.go":       "package main\n\nfunc main() {}\n",
		"lib/util.go":   "package lib\n\nfunc A() {}\nfunc B() {}\n",
		"README.md":     "# hi\nno newline at end",
		"web/app.ts":    "export {}\n",
		"logo.png":      "\x89PNG\x00\x01binary\n",
		"Containerfile": "FROM x\n",
		"notes":         "no extension\n",
	}
	for p, c := range files {
		os.MkdirAll(filepath.Dir(filepath.Join(work, p)), 0o755)
		os.WriteFile(filepath.Join(work, p), []byte(c), 0o644)
	}
	git("-C", work, "add", "-A")
	git("-C", work, "commit", "-qm", "first")
	git("-C", work, "commit", "-q", "--allow-empty", "-m", "second \x1b[31mred")
	bare := filepath.Join(dir, "b.git")
	git("clone", "-q", "--bare", work, bare)
	rev := git("--git-dir="+bare, "rev-parse", "HEAD")
	s, err := Repo{Dir: bare}.Summarize(context.Background(), rev, 3)
	if err != nil {
		t.Fatal(err)
	}
	// Go 3+4, Markdown 2, TypeScript 1, Dockerfile 1; png binary; notes uncounted.
	if s.Files != 7 || s.Lines != 11 || s.Langs[0].Name != "Go" || s.Langs[0].Lines != 7 || s.Approx {
		t.Errorf("%+v", s)
	}
	if strings.Join(s.Top, " ") != "lib/ web/ Containerfile README.md logo.png main.go notes" {
		t.Errorf("top %q", s.Top)
	}
	// lib/ has 4 Go lines, web/ 1 TypeScript line: biggest first.
	if len(s.Dirs) != 2 || s.Dirs[0] != (DirStat{Name: "lib", Files: 1, Lines: 4, Lang: "Go"}) ||
		s.Dirs[1] != (DirStat{Name: "web", Files: 1, Lines: 1, Lang: "TypeScript"}) {
		t.Errorf("dirs %+v", s.Dirs)
	}
	if len(s.Commits) != 2 || s.Commits[0].Author != "Ann" || !strings.HasPrefix(s.Commits[0].Subject, "second") || s.Commits[1].Subject != "first" {
		t.Errorf("commits %+v", s.Commits)
	}
	if _, err := (Repo{Dir: bare}).Summarize(context.Background(), "HEAD; rm -rf", 3); err == nil {
		t.Error("non-hash rev accepted")
	}
}
