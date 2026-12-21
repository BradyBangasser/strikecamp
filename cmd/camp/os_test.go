package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"strikecamp/internal/config"
	"strikecamp/internal/host/project"
)

func TestOSCommand(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("STRIKECAMP_HOME", filepath.Join(dir, "state"))
	remote := filepath.Join(dir, "r.git")
	if out, err := exec.Command("git", "init", "-q", "--bare", remote).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	if _, err := project.New(context.Background(), project.NewOptions{Name: "osx", Remote: remote, Image: project.DefaultImage}); err != nil {
		t.Fatal(err)
	}
	stdout := os.Stdout
	os.Stdout, _ = os.Open(os.DevNull)
	defer func() { os.Stdout = stdout }()
	image := func() string {
		p, err := project.Load("osx")
		if err != nil {
			t.Fatal(err)
		}
		return p.Image
	}
	if err := execute("os"); err != nil {
		t.Fatalf("list: %v", err)
	}
	if err := execute("os", "osx"); err != nil || image() != project.DefaultImage {
		t.Fatalf("show changed it: %v", err)
	}
	if err := execute("os", "osx", "arch"); err != nil {
		t.Fatal(err)
	}
	if a, _ := project.FindOS("arch"); image() != a.Image {
		t.Errorf("not switched: %s", image())
	}
	for name, args := range map[string][]string{
		"unknown OS":    {"os", "osx", "bogus"},
		"unpinned":      {"os", "osx", "--image", "fedora:latest"},
		"both":          {"os", "osx", "fedora", "--image", project.DefaultImage},
		"no project":    {"os", "nope", "fedora"},
		"image no name": {"os", "--image", project.DefaultImage},
	} {
		if err := execute(args...); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if a, _ := project.FindOS("arch"); image() != a.Image {
		t.Errorf("a refused change still changed it: %s", image())
	}
	if err := execute("os", "osx", "--image", project.DefaultImage); err != nil || image() != project.DefaultImage {
		t.Errorf("--image: %v %s", err, image())
	}
	// A repo devcontainer.json naming its image wins; camp os says so.
	p, _ := project.Load("osx")
	if repoImageNote(p) {
		t.Error("warned with no approved config")
	}
	if err := p.SaveApproved(&config.Approved{Plan: config.Plan{Source: ".devcontainer/devcontainer.json",
		Dev: config.Container{Name: "dev", Image: project.DefaultImage}}}); err != nil {
		t.Fatal(err)
	}
	if !repoImageNote(p) {
		t.Error("no warning when the repo names its image")
	}
}
