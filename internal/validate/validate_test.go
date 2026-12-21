package validate

import "testing"

func TestImageMustBePinned(t *testing.T) {
	for _, img := range []string{"docker.io/library/debian:12", "debian", "debian@sha256:abc", ""} {
		if Image(img) == nil {
			t.Errorf("accepted unpinned image %q", img)
		}
	}
	if Image("docker.io/library/x@sha256:"+h64) != nil {
		t.Fatal("rejected pinned image")
	}
}

func TestBranch(t *testing.T) {
	for _, b := range []string{"-x", "a..b", "", "a b", "a\nb"} {
		if Branch(b) == nil {
			t.Errorf("accepted %q", b)
		}
	}
	for _, b := range []string{"main", "wip/proj", "release-1.2"} {
		if Branch(b) != nil {
			t.Errorf("rejected %q", b)
		}
	}
}

const h64 = "7f1df9258f51f0379175ec1c069f66b5b93b4b86c8a2e796a084cfc689262160"

func TestIsHash(t *testing.T) {
	if !IsHash(h64) || !IsHash(h64[:40]) || IsHash("zz") || IsHash(h64[:39]) {
		t.Fatal("IsHash wrong")
	}
}

func TestAllowPattern(t *testing.T) {
	for _, ok := range []string{"example.com", "*.example.com", "registry.npmjs.org", "localhost", "a-b.c-d.io"} {
		if AllowPattern(ok) != nil {
			t.Errorf("rejected %q", ok)
		}
	}
	for _, bad := range []string{"", "*", "*.com.", "1.1.1.1", "10.0.0.1", "EXAMPLE.com", "exa mple.com", "*.*.x.com", "x.com:443", "-x.com", "::1", "com"} {
		if AllowPattern(bad) == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestRemoteURL(t *testing.T) {
	for _, ok := range []string{"https://github.com/me/app.git", "ssh://git@host/x", "git@github.com:me/app.git",
		"file:///srv/r.git", "/srv/r.git", "./r.git", "~/r.git", "git://host/r"} {
		if !IsRemoteURL(ok) {
			t.Errorf("rejected %q", ok)
		}
	}
	for _, bad := range []string{"", "myapp", "my-app", "-u", "ext::sh -c x", "https://", "ftp://x/y", "a b", "host:path", "fd::x"} {
		if IsRemoteURL(bad) {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestNameFromRemote(t *testing.T) {
	for in, want := range map[string]string{"git@github.com:me/My_App.git": "my-app", "https://h/x/strikecamp/": "strikecamp",
		"/srv/repos/web.git": "web", "https://h/--/": "", "~/a.b.c.git": "a-b-c"} {
		if got := NameFromRemote(in); got != want {
			t.Errorf("%s: %q, want %q", in, got, want)
		}
	}
}
