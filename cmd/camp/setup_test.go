package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"strikecamp/internal/flow"
	"strikecamp/internal/host/project"
	"strikecamp/internal/host/review"
)

func fakeMachine(t *testing.T) (cfg, home string) {
	oldPrebuild := prebuild
	prebuild = func(context.Context, flow.UI) error { return nil } // never a real build
	t.Cleanup(func() { prebuild = oldPrebuild })
	t.Helper()
	cfg, home = t.TempDir(), t.TempDir()
	t.Setenv("STRIKECAMP_CONFIG_HOME", cfg)
	t.Setenv("STRIKECAMP_DOTFILES_HOME", home)
	t.Setenv("SHELL", "/bin/tcsh") // no completion offer, except where a test asks
	t.Setenv("HOME", t.TempDir())
	os.WriteFile(filepath.Join(home, ".bashrc"), []byte("alias ll='ls -l'\n"), 0o600)
	os.WriteFile(filepath.Join(home, ".bash_aliases"), []byte("export GITHUB_TOKEN=ghp_FAKEFAKEFAKEFAKEFAKEFAKEFAKEFAKEFAKE\n"), 0o600)
	oldC, oldD := checks, detect
	t.Cleanup(func() { checks, detect = oldC, oldD })
	checks = func(context.Context) []flow.Check {
		return []flow.Check{{Name: "Podman", OK: true, Need: true, Detail: "rootless"}, {Name: "gh", Detail: "not installed"}}
	}
	detect = func(context.Context) flow.Detection {
		return flow.Detection{Bundles: []string{"shell", flow.HostBundle}, HostPackages: []string{"htop", "typst"}}
	}
	return cfg, home
}

func runSetupInput(t *testing.T, input string, first bool) (string, error) {
	var out bytes.Buffer
	w := &prompter{t: review.NewTerminal(strings.NewReader(input), &out), st: review.Style{}, steps: 4}
	err := runSetupOn(context.Background(), w, first)
	return out.String(), err
}

func TestSetupWizard(t *testing.T) {
	cfg, _ := fakeMachine(t)
	os.WriteFile(filepath.Join(cfg, "packages"), []byte("old\n"), 0o600)
	// OS arch; start from "match" (shell + host); add tools (3); save.
	out, err := runSetupInput(t, "arch\n\ntools\n\n\n", false)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	p, _ := project.LoadProfile()
	if p == nil || p.OS != "arch" || strings.Join(p.Bundles, ",") != "shell,tools,host" {
		t.Fatalf("profile %+v\n%s", p, out)
	}
	if project.DefaultOSKey() != "arch" {
		t.Error("default OS not from the profile")
	}
	list, _ := os.ReadFile(filepath.Join(cfg, "dotfiles"))
	pkgs, _ := os.ReadFile(filepath.Join(cfg, "packages"))
	for _, want := range []string{".bashrc\n", ".bash_aliases\n"} {
		if !strings.Contains(string(list), want) {
			t.Errorf("list lacks %s:\n%s", want, list)
		}
	}
	for _, want := range []string{"ripgrep\n", "dnf:fd-find\n", "dnf:htop\n", "dnf:typst\n"} {
		if !strings.Contains(string(pkgs), want) {
			t.Errorf("packages lack %s:\n%s", want, pkgs)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(cfg, "packages.bak")); string(b) != "old\n" {
		t.Errorf("no backup: %q", b)
	}
	for _, want := range []string{"✓ Podman", "! gh", "found here: shell, host", "(2: htop, typst)", "· not found here",
		"│ configs   1 file", "skipped ~/.bash_aliases: line 1 looks like a GitHub token", "previous version kept"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q\n%s", want, out)
		}
	}
	if strings.Contains(out, "ghp_") {
		t.Error("secret shown")
	}
	// Running again offers the current profile first.
	out, err = runSetupInput(t, "\n\n\n\n\n", false)
	if err != nil || !strings.Contains(out, "Keep your current profile: shell, tools, host") {
		t.Fatalf("%v\n%s", err, out)
	}
}

func TestSetupFirstRunSkip(t *testing.T) {
	fakeMachine(t)
	out, err := runSetupInput(t, "", true)
	if err != nil || !strings.Contains(out, "skipped; camp setup runs it any time") {
		t.Fatalf("%v\n%s", err, out)
	}
	if p, _ := project.LoadProfile(); p == nil || !p.Skipped {
		t.Fatalf("skip not saved: %+v", p)
	}
	// A blocking check stops setup before anything is saved.
	fakeMachine(t)
	checks = func(context.Context) []flow.Check {
		return []flow.Check{{Name: "Podman", Need: true, Detail: "not rootless"}}
	}
	if _, err := runSetupInput(t, "", false); err == nil || errors.Is(err, errCancelled) {
		t.Fatalf("blocked check: %v", err)
	}
	if p, _ := project.LoadProfile(); p != nil {
		t.Error("saved despite a failed check")
	}
}

func TestSetupOffersCompletion(t *testing.T) {
	fakeMachine(t)
	t.Setenv("SHELL", "/bin/fish")
	t.Setenv("XDG_CONFIG_HOME", "")
	out, err := runSetupInput(t, "\n\n\n\ny\n", false)
	if err != nil || !strings.Contains(out, "Install tab completion for fish?") || !strings.Contains(out, "✓ tab completion:") {
		t.Fatalf("%v\n%s", err, out)
	}
	home, _ := os.UserHomeDir()
	if _, err := os.Stat(filepath.Join(home, ".config/fish/completions/camp.fish")); err != nil {
		t.Error(err)
	}
	// Installed: not offered again.
	if out, _ := runSetupInput(t, "\n\n\n\n", false); strings.Contains(out, "tab completion") {
		t.Errorf("offered again:\n%s", out)
	}
}
