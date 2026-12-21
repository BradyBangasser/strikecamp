package flow

import (
	"strings"
	"testing"
)

func TestParseHistory(t *testing.T) {
	text := `Transaction ID : 57
Description    : dnf update
Packages altered:
  Install  kernel-core-0:7.3.9-300.fc45.x86_64   User   updates
  Install  newdep-0:1-1.fc45.x86_64              User   updates
Transaction ID : 46
Description    : dnf install fd-find
Packages altered:
  Install fd-find-0:10.5.2-1.fc45.x86_64  User       updates
  Install jemalloc-0:5.3.0-14.fc44.x86_64 Dependency fedora
Transaction ID : 29
Description    : sudo /usr/bin/dnf -y install docker-ce python3-numpy kernel-devel
  Install docker-ce-3:29.1-1.fc45.x86_64        User   docker-ce-stable
  Install python3-numpy-1:2.3.0-1.fc45.x86_64  User   fedora
  Install kernel-devel-0:7.3.9-300.fc45.x86_64  User   fedora
Description    : dnf install ./local.rpm
  Install local-0:1-1.x86_64  User  @commandline
`
	got := strings.Join(parseHistory(text), " ")
	if got != "fd-find python3-numpy" {
		t.Errorf("got %q", got)
	}
	for cmd, want := range map[string]bool{" dnf install x": true, " dnf5 install x": true, " sudo dnf -y install x": true,
		" dnf update": false, " dnf reinstall x": false, " echo dnf": false, " dnf --refresh upgrade": false} {
		if isInstallCommand(cmd) != want {
			t.Errorf("%q: %v", cmd, !want)
		}
	}
}

func TestHostShellEnv(t *testing.T) {
	t.Setenv("LANG", "en_US.UTF-8")
	t.Setenv("EDITOR", "nvim")
	t.Setenv("VISUAL", "code --wait")
	t.Setenv("COLORTERM", "truecolor\n$(evil)")
	t.Setenv("TZ", "America/Chicago")
	t.Setenv("TERM", "xterm-kitty")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "fake")
	env := strings.Join(hostShellEnv(), "|")
	for _, want := range []string{"LANG=en_US.UTF-8", "EDITOR=nvim", "VISUAL=code --wait", "TZ=America/Chicago", "TERM=xterm-256color"} {
		if !strings.Contains(env, want) {
			t.Errorf("missing %s in %s", want, env)
		}
	}
	for _, bad := range []string{"COLORTERM", "AWS", "evil"} {
		if strings.Contains(env, bad) {
			t.Errorf("%s passed: %s", bad, env)
		}
	}
	t.Setenv("TZ", "../../etc/passwd")
	if strings.Contains(strings.Join(hostShellEnv(), "|"), "passwd") {
		t.Error("bad TZ passed")
	}
}
