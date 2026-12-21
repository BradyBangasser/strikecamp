package main

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"strikecamp/internal/host/project"
)

func complete(t *testing.T, args ...string) string {
	t.Helper()
	root := newRoot()
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&bytes.Buffer{})
	root.SetArgs(append([]string{"__complete"}, args...))
	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

func TestCompletions(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("STRIKECAMP_HOME", filepath.Join(dir, "state"))
	remote := filepath.Join(dir, "r.git")
	if out, err := exec.Command("git", "init", "-q", "--bare", remote).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	if _, err := project.New(context.Background(), project.NewOptions{Name: "webapp", Remote: remote, Image: project.DefaultImage}); err != nil {
		t.Fatal(err)
	}
	for args, want := range map[string]string{
		"open|":                       "webapp",
		"os|":                         "webapp",
		"os|webapp|":                  "fedora\tFedora 45",
		"allow|webapp|":               "rust\tRust",
		"new|--template|":             "rust\tRust",
		"new|--os|":                   "arch\tArch",
		"completion|":                 "install\tInstall tab completion",
		"completion|install|--shell|": "zsh",
	} {
		a := strings.Split(args, "|")
		if out := complete(t, a...); !strings.Contains(out, want) {
			t.Errorf("%v: lacks %q:\n%s", a, want, out)
		}
	}
	if out := complete(t, "open", "webapp", ""); strings.Contains(out, "webapp") {
		t.Error("completes a second project name")
	}
}

func TestCompletionInstall(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_DATA_HOME", "")
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("FPATH", "")
	stdout := os.Stdout
	os.Stdout, _ = os.Open(os.DevNull)
	defer func() { os.Stdout = stdout }()
	for shell, rel := range map[string]string{
		"bash": ".local/share/bash-completion/completions/camp",
		"zsh":  ".local/share/zsh/site-functions/_camp",
		"fish": ".config/fish/completions/camp.fish",
	} {
		if err := execute("completion", "install", "--shell", shell); err != nil {
			t.Fatalf("%s: %v", shell, err)
		}
		b, err := os.ReadFile(filepath.Join(home, rel))
		if err != nil || !strings.Contains(string(b), "camp") {
			t.Errorf("%s: %v %d bytes", shell, err, len(b))
		}
	}
	_, hint, _ := installCompletion(newRoot(), "zsh")
	if !strings.Contains(hint, "fpath+=(") {
		t.Errorf("zsh hint: %q", hint)
	}
	t.Setenv("SHELL", "/bin/tcsh")
	if err := execute("completion", "install"); err == nil {
		t.Error("tcsh accepted")
	}
}
