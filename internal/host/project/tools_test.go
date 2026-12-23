package project

import (
	"slices"
	"testing"
)

func TestToolCatalog(t *testing.T) {
	for _, x := range Tools {
		if _, ok := FindKit(x.Key); ok {
			t.Errorf("%s is a language too", x.Key)
		}
		if _, ok := FindPreset(x.Preset); x.Preset != "" && !ok {
			t.Errorf("%s: no preset %q", x.Key, x.Preset)
		}
		for _, s := range append(x.Packages, x.Key) {
			if !ValidPackage(s) {
				t.Errorf("%s: bad package %q", x.Key, s)
			}
		}
	}
	for _, bad := range []string{"", "-y", "--installroot=/", "a b", "x;y", "$(x)", "bin:a=b", "dnf:", "dnf:-y"} {
		if ValidPackage(bad) {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestAddTools(t *testing.T) {
	p := &Project{Name: "x", dir: t.TempDir(), DeclinedPresets: []string{"go"}}
	added, err := p.AddTools([]string{"go", "claude", "cowsay", "go"})
	if err != nil || !slices.Equal(added, []string{"go", "claude", "cowsay"}) {
		t.Fatalf("%v %v", added, err)
	}
	for _, d := range []string{"proxy.golang.org", "api.anthropic.com"} {
		if !slices.Contains(p.Allowlist, d) {
			t.Errorf("%s not allowed", d)
		}
	}
	if len(p.DeclinedPresets) != 0 || p.Pending != nil {
		t.Errorf("%+v", p)
	}
	if added, _ := p.AddTools([]string{"go"}); len(added) != 0 {
		t.Errorf("added again: %v", added)
	}
	if err := p.RemoveTools([]string{"rust"}); err == nil {
		t.Error("removed what it lacks")
	}
	if err := p.RemoveTools([]string{"go", "cowsay"}); err != nil || !slices.Equal(p.ToolNames(), []string{"claude"}) {
		t.Errorf("%v %v", err, p.ToolNames())
	}
	// In a sandbox they wait to be installed in its container.
	p.Sandbox = true
	if _, err := p.AddTools([]string{"rust", "claude"}); err != nil || !slices.Equal(p.Pending, []string{"rust"}) {
		t.Errorf("%v %v", err, p.Pending)
	}
	if _, err := p.AddTools([]string{"--bad"}); err == nil {
		t.Error("bad name accepted")
	}
}
