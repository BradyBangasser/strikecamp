package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"strikecamp/internal/host/hostgit"
	"strikecamp/internal/host/project"
	"strikecamp/internal/host/review"
	"strikecamp/internal/host/templates"
)

func runWizard(t *testing.T, input string, pre project.NewOptions) (project.NewOptions, bool, string, error) {
	o, _, open, out, err := runWizardGH(t, input, pre, false)
	return o, open, out, err
}

func runWizardGH(t *testing.T, input string, pre project.NewOptions, haveGH bool) (project.NewOptions, ghOptions, bool, string, error) {
	t.Helper()
	t.Setenv("STRIKECAMP_CONFIG_HOME", t.TempDir()) // no saved profile: default OS is the host's
	var out bytes.Buffer
	w := &wizard{
		prompter: prompter{t: review.NewTerminal(strings.NewReader(input), &out), st: review.Style{}},
		probe: func(_ context.Context, url string) (*hostgit.RemoteInfo, error) {
			switch {
			case strings.Contains(url, "down"):
				return nil, errors.New("fatal: could not read from remote\nmore")
			case strings.Contains(url, "empty"):
				return &hostgit.RemoteInfo{}, nil
			}
			return &hostgit.RemoteInfo{DefaultBranch: "trunk", Branches: 3}, nil
		},
		exists: func(n string) bool { return n == "taken" },
		gh:     haveGH,
	}
	o, g, open, err := w.run(context.Background(), pre, ghOptions{})
	return o, g, open, out.String(), err
}

func TestWizardDefaults(t *testing.T) {
	// Remote, then Enter for name, OS and the confirmation.
	o, open, out, err := runWizard(t, "git@github.com:me/Cool_App.git\n\n\n\n", project.NewOptions{})
	if err != nil || !open {
		t.Fatalf("%v %v\n%s", err, open, out)
	}
	if o.Name != "cool-app" || o.Branch != "trunk" || o.OS != project.HostOS() || o.Template != "" || len(o.Allow) != 0 {
		t.Fatalf("%+v", o)
	}
	for _, want := range []string{"Pitch a new camp", "3 branches · default trunk", "skipped: the repo already has commits",
		"│ os        " + osLabel(project.NewOptions{OS: project.HostOS()}), "│ remote    git@github.com:me/Cool_App.git", "│ internet  none"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "\x1b[") {
		t.Error("colors without a terminal")
	}
}

func TestWizardValidatesAndRetries(t *testing.T) {
	input := strings.Join([]string{
		"",                    // remote required
		"not a url",           // invalid
		"https://h/down.git",  // unreachable
		"https://h/empty.git", // ok, empty repo
		"Taken!",              // invalid name
		"taken",               // exists
		"",                    // default name: empty
		"9",                   // no such template
		"rust",                // template by key
		"bogus",               // no such OS
		"arch",                // OS by key
		"y",
	}, "\n") + "\n"
	o, open, out, err := runWizard(t, input, project.NewOptions{})
	if err != nil || !open {
		t.Fatalf("%v\n%s", err, out)
	}
	if o.Remote != "https://h/empty.git" || o.Name != "empty" || o.Template != "rust" || o.OS != "arch" {
		t.Fatalf("%+v", o)
	}
	for _, want := range []string{"a remote is required", "invalid remote", "can't reach it: fatal: could not read from remote",
		"reachable · empty", "invalid project name", "camp named taken already exists", fmt.Sprintf("pick 1–%d", len(templates.All())), "pick 1–4",
		"│ template  Rust: cargo", "│ internet  rust (and the OS's package mirrors)", "│ branch    main"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q\n%s", want, out)
		}
	}
	if strings.Contains(out, "more") {
		t.Error("multi-line error not trimmed")
	}
}

func TestWizardPrefilledNameAndCancel(t *testing.T) {
	o, _, out, err := runWizard(t, "https://h/x.git\n\n2\nn\n", project.NewOptions{Name: "myapp"})
	if !errors.Is(err, errCancelled) || o.Name != "myapp" || o.OS != "ubuntu" || !strings.Contains(out, "[myapp]") {
		t.Fatalf("%v %+v\n%s", err, o, out)
	}
	if _, _, _, err := runWizard(t, "https://h/x.git\n", project.NewOptions{}); !errors.Is(err, errCancelled) {
		t.Fatalf("EOF: %v", err)
	}
}

func TestSplitArg(t *testing.T) {
	var o project.NewOptions
	if err := splitArg("git@github.com:me/app.git", &o); err != nil || o.Remote != "git@github.com:me/app.git" {
		t.Fatal(err, o)
	}
	o = project.NewOptions{}
	if err := splitArg("myapp", &o); err != nil || o.Name != "myapp" {
		t.Fatal(err, o)
	}
	for _, bad := range []string{"My App", "-x", "ext::sh"} {
		if err := splitArg(bad, &project.NewOptions{}); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	if err := splitArg("https://a/b", &project.NewOptions{Remote: "https://c/d"}); err == nil {
		t.Error("two remotes accepted")
	}
}

func TestWizardCreatesWithGH(t *testing.T) {
	o, g, open, out, err := runWizardGH(t, "\nnewapp\ngo\n1\ny\n", project.NewOptions{}, true)
	if err != nil || !open {
		t.Fatalf("%v\n%s", err, out)
	}
	if !g.create || o.Remote != "" || o.Name != "newapp" || o.Template != "go" || o.OS != "fedora" {
		t.Fatalf("%+v %+v", o, g)
	}
	for _, want := range []string{"Enter to create a private GitHub repo", "a new private GitHub repo", "│ remote    new private GitHub repo newapp (gh)", "│ template  Go"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	// Without gh an empty remote is still refused.
	if _, _, _, out, _ := runWizardGH(t, "\n", project.NewOptions{}, false); !strings.Contains(out, "install gh") {
		t.Errorf("no gh hint:\n%s", out)
	}
}

func TestToggle(t *testing.T) {
	var out bytes.Buffer
	w := &prompter{t: review.NewTerminal(strings.NewReader("2 tools\nnope\n1\n\n"), &out), st: review.Style{}, steps: 1}
	opts := []option{{"shell", "Shell"}, {"prompt", "Prompt"}, {"tools", "Tools"}}
	got, err := w.toggle(1, "Bundles", "", opts, []string{"shell", "tools"})
	// 2 and tools flip prompt on and tools off; nope is refused; 1 flips shell off.
	if err != nil || strings.Join(got, ",") != "prompt" {
		t.Fatalf("%v %v\n%s", got, err, out.String())
	}
	if !strings.Contains(out.String(), `"nope" isn't on the list`) {
		t.Error(out.String())
	}
}
