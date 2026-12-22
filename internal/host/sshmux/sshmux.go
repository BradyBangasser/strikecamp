// Package sshmux makes camp authenticate to an SSH remote once per camp
// process: the first remote git call opens an OpenSSH control master on the
// user's terminal (so security-key touch and PIN prompts are visible), and
// every later git call reuses it. The master is a child of camp that dies
// with it (Pdeathsig), and camp closes it on exit. Its socket is in a
// private 0700 directory under $XDG_RUNTIME_DIR, which containers never see.
package sshmux

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Target is where an SSH remote connects.
type Target struct {
	User, Host, Port string
}

func (t Target) key() string { return t.User + "@" + t.Host + ":" + t.Port }

var scpRE = regexp.MustCompile(`^(?:([A-Za-z0-9._-]+)@)?([A-Za-z0-9.-]+):([^/].*|/.*)$`)

// ParseTarget returns the SSH target of a remote, or false for remotes that
// don't use SSH (https, file, local paths).
func ParseTarget(remote string) (Target, bool) {
	if strings.HasPrefix(remote, "ssh://") || strings.HasPrefix(remote, "git+ssh://") {
		u, err := url.Parse(strings.TrimPrefix(remote, "git+"))
		if err != nil || u.Hostname() == "" {
			return Target{}, false
		}
		return Target{User: u.User.Username(), Host: u.Hostname(), Port: u.Port()}, true
	}
	if strings.Contains(remote, "://") || strings.HasPrefix(remote, "/") || strings.HasPrefix(remote, ".") || strings.HasPrefix(remote, "~") {
		return Target{}, false
	}
	m := scpRE.FindStringSubmatch(remote)
	if m == nil {
		return Target{}, false
	}
	return Target{User: m[1], Host: m[2]}, true
}

// BaseCommand is the ssh command git would use: GIT_SSH_COMMAND, then
// core.sshCommand (from the user's git config, passed in), then GIT_SSH,
// then "ssh". It is a shell string, as git treats it.
func BaseCommand(coreSSHCommand string) string {
	if c := os.Getenv("GIT_SSH_COMMAND"); c != "" {
		return c
	}
	if coreSSHCommand != "" {
		return coreSSHCommand
	}
	if c := os.Getenv("GIT_SSH"); c != "" {
		return quote(c)
	}
	return "ssh"
}

func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// Manager holds one master connection per target for this process.
type Manager struct {
	Base   string    // ssh command (shell string)
	Notice io.Writer // where "touch your key" notices go
	Wait   time.Duration
	// Pause, if set, hides other progress output while ssh may prompt
	// (security-key touch, PIN); it returns the func that resumes it.
	Pause func() (resume func())

	mu     sync.Mutex
	dir    string
	conns  map[string]*conn
	failed map[string]error // a failed login isn't retried in this process
}

type conn struct {
	sock string
	cmd  *exec.Cmd
	done chan struct{}
}

// Env returns the environment additions for a git call to remote: for SSH
// remotes, a GIT_SSH_COMMAND that rides on the master, which is opened (or
// reopened) first if needed. Non-SSH remotes get nothing.
func (m *Manager) Env(ctx context.Context, remote string) ([]string, error) {
	t, ok := ParseTarget(remote)
	if !ok {
		return nil, nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	c, err := m.ensure(ctx, t)
	if err != nil {
		return nil, err
	}
	return []string{"GIT_SSH_COMMAND=" + m.Base + " -o ControlMaster=no -o ControlPath=" + quote(c.sock)}, nil
}

func (m *Manager) ensure(ctx context.Context, t Target) (*conn, error) {
	if m.conns == nil {
		m.conns = map[string]*conn{}
		m.failed = map[string]error{}
	}
	if err := m.failed[t.key()]; err != nil {
		return nil, err
	}
	if c := m.conns[t.key()]; c != nil {
		if m.alive(ctx, c, t) {
			return c, nil
		}
		m.stop(c, t)
		delete(m.conns, t.key())
		fmt.Fprintf(m.Notice, "  🔑 The connection to %s closed; reconnecting.\n", t.Host)
	}
	if m.dir == "" {
		dir, err := privateDir()
		if err != nil {
			return nil, err
		}
		m.dir = dir
	}
	if m.Pause != nil {
		defer m.Pause()()
	}
	c := &conn{sock: filepath.Join(m.dir, randName()), done: make(chan struct{})}
	fmt.Fprintf(m.Notice, "  🔑 Connecting to %s once for this session; touch your security key if it blinks.\n", t.Host)
	args := append(m.targetArgs(t), "-N",
		"-o", "ControlMaster=yes", "-o", "ControlPath="+c.sock, "-o", "ControlPersist=no",
		"-o", "ServerAliveInterval=30", "-o", "ServerAliveCountMax=3", "-o", "LogLevel=ERROR",
		"--", t.Host)
	started := make(chan error, 1)
	// The master is started from a locked OS thread that lives until the
	// master exits: Pdeathsig fires when that thread dies, so the master
	// can't outlive camp.
	go func() {
		runtime.LockOSThread()
		c.cmd = exec.Command("sh", append([]string{"-c", "exec " + m.Base + ` "$@"`, "sh"}, args...)...)
		c.cmd.Stdin = nil // prompts use /dev/tty
		c.cmd.Stdout, c.cmd.Stderr = os.Stderr, os.Stderr
		// Same process group as camp: the terminal's foreground job, so
		// ssh can use /dev/tty for security-key and PIN prompts. In its own
		// group it would be a background job and get stopped (SIGTTOU).
		c.cmd.SysProcAttr = masterAttr()
		err := c.cmd.Start()
		started <- err
		if err == nil {
			c.cmd.Wait()
		}
		close(c.done)
	}()
	if err := <-started; err != nil {
		return nil, fmt.Errorf("start ssh: %w", err)
	}
	wait := m.Wait
	if wait == 0 {
		wait = 3 * time.Minute
	}
	deadline := time.After(wait)
	for {
		if m.alive(ctx, c, t) {
			m.conns[t.key()] = c
			return c, nil
		}
		select {
		case <-c.done:
			err := fmt.Errorf("ssh to %s failed (see ssh's message above)", t.Host)
			m.failed[t.key()] = err
			os.Remove(c.sock)
			return nil, err
		case <-deadline:
			m.stop(c, t)
			return nil, fmt.Errorf("ssh to %s didn't authenticate within %s", t.Host, wait)
		case <-ctx.Done():
			m.stop(c, t)
			return nil, ctx.Err()
		case <-time.After(150 * time.Millisecond):
		}
	}
}

func (m *Manager) targetArgs(t Target) []string {
	var a []string
	if t.Port != "" {
		a = append(a, "-p", t.Port)
	}
	if t.User != "" {
		a = append(a, "-l", t.User)
	}
	return a
}

// alive asks the master whether it's up (ssh -O check).
func (m *Manager) alive(ctx context.Context, c *conn, t Target) bool {
	select {
	case <-c.done:
		return false
	default:
	}
	if _, err := os.Stat(c.sock); err != nil {
		return false
	}
	args := append(m.targetArgs(t), "-O", "check", "-o", "ControlPath="+c.sock, "--", t.Host)
	cmd := exec.CommandContext(ctx, "sh", append([]string{"-c", m.Base + ` "$@"`, "sh"}, args...)...)
	return cmd.Run() == nil
}

func (m *Manager) stop(c *conn, t Target) {
	args := append(m.targetArgs(t), "-O", "exit", "-o", "ControlPath="+c.sock, "--", t.Host)
	exec.Command("sh", append([]string{"-c", "exec " + m.Base + ` "$@"`, "sh"}, args...)...).Run()
	if c.cmd != nil && c.cmd.Process != nil {
		c.cmd.Process.Signal(syscall.SIGTERM)
	}
	select {
	case <-c.done:
	case <-time.After(3 * time.Second):
		if c.cmd != nil && c.cmd.Process != nil {
			c.cmd.Process.Kill()
		}
	}
	os.Remove(c.sock)
}

// Close ends every master and removes the socket directory.
func (m *Manager) Close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for k, c := range m.conns {
		t := targetFromKey(k)
		m.stop(c, t)
	}
	m.conns = nil
	if m.dir != "" {
		os.RemoveAll(m.dir)
		m.dir = ""
	}
}

func targetFromKey(k string) Target {
	user, rest, _ := strings.Cut(k, "@")
	i := strings.LastIndex(rest, ":")
	return Target{User: user, Host: rest[:i], Port: rest[i+1:]}
}

// privateDir is a fresh 0700 directory for control sockets, under
// $XDG_RUNTIME_DIR when set. Paths stay short (sockets are limited to 108
// bytes).
func privateDir() (string, error) {
	base := os.Getenv("XDG_RUNTIME_DIR")
	if fi, err := os.Stat(base); base == "" || err != nil || !fi.IsDir() {
		base = ""
		if runtime.GOOS == "darwin" {
			// macOS's $TMPDIR is long and sockets are limited to 104
			// bytes; the folder made in /tmp is still 0700 and random.
			base = "/tmp"
		}
	}
	dir, err := os.MkdirTemp(base, "camp-ssh-")
	if err != nil {
		return "", err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return "", err
	}
	return dir, nil
}

func randName() string {
	b := make([]byte, 6)
	rand.Read(b)
	return hex.EncodeToString(b)
}
