package flow

import (
	"slices"
	"testing"

	"strikecamp/internal/host/project"
	"strikecamp/internal/host/review"
	"strikecamp/internal/validate"
)

func TestKitCatalog(t *testing.T) {
	for _, k := range project.Kits {
		if _, ok := project.FindPreset(k.Key); !ok {
			t.Errorf("kit %s has no preset (its registry and repo markers)", k.Key)
		}
		for _, p := range k.Packages {
			if !project.ValidPackage(p) {
				t.Errorf("kit %s: bad package spec %q", k.Key, p)
			}
		}
		for _, e := range k.Extensions {
			if err := validate.ExtensionID(e); err != nil {
				t.Errorf("kit %s: %v", k.Key, err)
			}
		}
	}
	for _, p := range vscodeDeps {
		if !project.ValidPackage(p) {
			t.Errorf("bad VS Code dependency spec %q", p)
		}
	}
	specs := project.ToolSpecs([]string{"rust", "go", "rust", "fd"})
	if !slices.Contains(specs, "dnf:rust-analyzer") || !slices.Contains(specs, "apt:golang-go") || !slices.Contains(specs, "dnf:fd-find") || !slices.IsSorted(specs) {
		t.Errorf("kit specs: %v", specs)
	}
	if len(project.ToolSpecs(nil)) != 0 {
		t.Error("no kits, but specs")
	}
}

func TestExtensionIDs(t *testing.T) {
	for _, ok := range []string{"golang.go", "rust-lang.rust-analyzer", "ms-python.python"} {
		if validate.ExtensionID(ok) != nil {
			t.Errorf("%s refused", ok)
		}
	}
	for _, bad := range []string{"", "golang", ".go", "a.b.c", "a.b;rm", "A.b", "a. b", "../x.y", "a.b c.d"} {
		if validate.ExtensionID(bad) == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

type confirmOnly struct{ answer bool }

func (c confirmOnly) Approve(*review.Report, string) (bool, error) { return false, nil }
func (c confirmOnly) Confirm(string, bool) (bool, error)           { return c.answer, nil }
func (c confirmOnly) Say(string)                                   {}

func TestLeaveChoiceWithoutMenu(t *testing.T) {
	// Without a terminal it's the old save question: no never discards.
	if c, _ := leaveChoice(confirmOnly{true}, "x"); c != leaveSave {
		t.Errorf("yes: %d", c)
	}
	if c, _ := leaveChoice(confirmOnly{false}, "x"); c != leaveKeep {
		t.Errorf("no: %d", c)
	}
}
