package project

import (
	"os"
	"slices"
	"strings"
	"testing"

	"strikecamp/internal/validate"
)

func TestOSCatalog(t *testing.T) {
	seen := map[string]bool{}
	for _, o := range OSes {
		if err := validate.Image(o.Image); err != nil {
			t.Errorf("%s: not pinned: %v", o.Key, err)
		}
		if seen[o.Key] {
			t.Errorf("duplicate key %s", o.Key)
		}
		seen[o.Key] = true
	}
	if OSes[0].Key != DefaultOS {
		t.Error("default isn't first")
	}
	if _, err := FindOS("bogus"); err == nil || !strings.Contains(err.Error(), "fedora") {
		t.Errorf("bogus: %v", err)
	}
	dc, _ := FindOS("devcontainer-debian")
	dcj := func(img string) string {
		f, err := (&Project{Name: "x", Image: img}).initialFiles()
		if err != nil {
			t.Fatal(err)
		}
		return f[".devcontainer/devcontainer.json"]
	}
	if j := dcj(dc.Image); !strings.Contains(j, `"remoteUser": "vscode"`) || !strings.Contains(j, dc.Image) {
		t.Errorf("devcontainer.json %s", j)
	}
	fed, _ := FindOS("fedora")
	if j := dcj(fed.Image); strings.Contains(j, "remoteUser") {
		t.Errorf("toolbx gets a user: %s", j)
	}
}

func TestHostOS(t *testing.T) {
	dir := t.TempDir()
	defer func(old string) { osRelease = old }(osRelease)
	for content, want := range map[string]string{
		"NAME=Fedora\nID=fedora\nVERSION_ID=45\n": "fedora",
		"ID=ubuntu\n":   "ubuntu",
		"ID=\"arch\"\n": "arch",
		"ID=nixos\n":    DefaultOS,
	} {
		osRelease = dir + "/os-release"
		os.WriteFile(osRelease, []byte(content), 0o600)
		if got := HostOS(); got != want {
			t.Errorf("%q: %s, want %s", content, got, want)
		}
	}
	osRelease = dir + "/missing"
	if HostOS() != DefaultOS {
		t.Error("missing file")
	}
}

func TestExpandAllow(t *testing.T) {
	got, err := ExpandAllow([]string{"rust", "Example.com", "crates.io", "*.x.org"})
	if err != nil {
		t.Fatal(err)
	}
	if got[0] != "crates.io" || !slices.Contains(got, "static.rust-lang.org") || !slices.Contains(got, "example.com") || !slices.Contains(got, "*.x.org") {
		t.Errorf("%v", got)
	}
	if c := len(slices.DeleteFunc(slices.Clone(got), func(d string) bool { return d != "crates.io" })); c != 1 {
		t.Errorf("duplicate crates.io: %v", got)
	}
	for _, bad := range []string{"rustlang", "1.2.3.4", "*"} {
		if _, err := ExpandAllowStrict([]string{bad}); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestOSesForArch(t *testing.T) {
	arm := forArch(allOSes, "arm64")
	for _, o := range arm {
		if o.Key == "arch" {
			t.Error("Arch offered on arm64")
		}
	}
	if len(forArch(allOSes, "amd64")) != len(allOSes) || len(arm) != len(allOSes)-1 {
		t.Error("filter")
	}
	for arch, img := range defaultImages {
		if !strings.Contains(img, "@sha256:") {
			t.Errorf("%s helper image not pinned", arch)
		}
	}
}
