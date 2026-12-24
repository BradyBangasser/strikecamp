package flow

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"strikecamp/internal/host/podman"
	"strikecamp/internal/host/project"
)

// shellUser is who the dev shell runs as: the host user, unless the config
// names a user (remoteUser or containerUser, e.g. vscode) or
// STRIKECAMP_SHELL_USER=root.
func (s *session) shellUser() *project.HostUser {
	pl := &s.approved().Plan
	if pl.User != "" || pl.Dev.User != "" || os.Getenv("STRIKECAMP_SHELL_USER") == "root" {
		return nil
	}
	return project.CurrentUser()
}

// setupUser gives the host user a home and passwordless sudo in the dev
// container (idempotent; runs as the container's root).
func (s *session) setupUser(ctx context.Context, u *project.HostUser) error {
	script := userScript(u)
	if script == "" { // Apptainer: you already, with a home of its own
		return nil
	}
	if _, err := podman.Run(ctx, "exec", "--user", "0", s.p.ShellName(), "sh", "-c", script); err != nil {
		return fmt.Errorf("set up user %s: %w", u.Name, err)
	}
	return nil
}

// userScript is the root script that gives u a home and sudo ("" if there's
// nothing to do).
func userScript(u *project.HostUser) string {
	if u == nil || !podman.Supported("sudo") {
		return ""
	}
	return fmt.Sprintf(`set -e
mkdir -p %[1]s && chown %[2]d:%[3]d %[1]s
if [ -d /etc/sudoers.d ]; then
  echo '%[4]s ALL=(ALL) NOPASSWD: ALL' > /etc/sudoers.d/camp-user
  # sudo dnf install needs the proxy too: it's the only way out.
  echo 'Defaults env_keep += "HTTP_PROXY HTTPS_PROXY NO_PROXY http_proxy https_proxy no_proxy"' >> /etc/sudoers.d/camp-user && chmod 0440 /etc/sudoers.d/camp-user
fi`, u.Home(), u.UID, u.GID, u.Name)
}

// shellEnvKeys are the host variables the interactive shell gets, so it
// feels like home: language, time zone, editor and terminal. Nothing else
// from the host environment reaches a container.
var shellEnvKeys = []string{"LANG", "LANGUAGE", "LC_ALL", "LC_CTYPE", "LC_MESSAGES", "LC_COLLATE", "LC_NUMERIC",
	"LC_TIME", "LC_MONETARY", "LC_PAPER", "LC_MEASUREMENT", "EDITOR", "VISUAL", "COLORTERM"}

var envValueRE = regexp.MustCompile(`^[A-Za-z0-9_./:@+, -]{1,100}$`)

// knownTerms have terminfo in every catalog image; others fall back.
var knownTerms = map[string]bool{"xterm": true, "xterm-256color": true, "screen": true, "screen-256color": true,
	"tmux": true, "tmux-256color": true, "linux": true, "vt100": true, "vt220": true}

// hostShellEnv returns KEY=value pairs for the dev shell from the host.
func hostShellEnv() []string {
	var env []string
	for _, k := range shellEnvKeys {
		if v := os.Getenv(k); envValueRE.MatchString(v) {
			env = append(env, k+"="+v)
		}
	}
	if tz := hostTZ(); tz != "" {
		env = append(env, "TZ="+tz)
	}
	t := os.Getenv("TERM")
	if !knownTerms[t] {
		t = "xterm-256color"
	}
	return append(env, "TERM="+t)
}

var tzRE = regexp.MustCompile(`^[A-Za-z0-9_+-]+(/[A-Za-z0-9_+-]+)*$`)

// hostTZ is $TZ, or the zone /etc/localtime points to.
func hostTZ() string {
	tz := strings.TrimPrefix(os.Getenv("TZ"), ":")
	if tz == "" {
		if l, err := os.Readlink("/etc/localtime"); err == nil {
			if _, after, ok := strings.Cut(filepath.Clean(l), "zoneinfo/"); ok {
				tz = after
			}
		}
	}
	if !tzRE.MatchString(tz) || len(tz) > 64 {
		return ""
	}
	return tz
}
