package project

import (
	"bufio"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// HostUser is who the dev shell runs as: the user's own name and IDs, so
// files in the work volume are theirs and prompts look like home.
type HostUser struct {
	Name  string
	Gecos string // full name
	UID   int
	GID   int
	Shell string // login shell's base name (bash, zsh, fish)
}

var userNameRE = regexp.MustCompile(`^[a-z_][a-z0-9_.-]{0,31}$`)

// CurrentUser describes the host user, or nil if camp runs as root or the
// name isn't usable in a container's passwd file.
func CurrentUser() *HostUser {
	u, err := user.Current()
	if err != nil {
		return nil
	}
	uid, err1 := strconv.Atoi(u.Uid)
	gid, err2 := strconv.Atoi(u.Gid)
	if err1 != nil || err2 != nil || uid == 0 || !userNameRE.MatchString(u.Username) {
		return nil
	}
	gecos := strings.Map(func(r rune) rune {
		if r == ':' || r == ',' || r < ' ' || r == 0x7f {
			return -1
		}
		return r
	}, u.Name)
	return &HostUser{Name: u.Username, Gecos: gecos, UID: uid, GID: gid, Shell: loginShell(u.Username)}
}

// loginShell reads the user's shell from /etc/passwd; only bash, zsh and
// fish are passed on.
func loginShell(name string) string {
	f, err := os.Open("/etc/passwd")
	if err != nil {
		return "bash"
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fs := strings.Split(sc.Text(), ":")
		if len(fs) == 7 && fs[0] == name {
			switch b := filepath.Base(fs[6]); b {
			case "bash", "zsh", "fish":
				return b
			}
		}
	}
	return "bash"
}

// Home is the user's home folder in the container.
func (u *HostUser) Home() string { return "/home/" + u.Name }

// PasswdEntry is the container's /etc/passwd line for the user.
func (u *HostUser) PasswdEntry() string {
	return u.Name + ":*:" + strconv.Itoa(u.UID) + ":" + strconv.Itoa(u.GID) + ":" + u.Gecos + ":" + u.Home() + ":/bin/bash"
}
