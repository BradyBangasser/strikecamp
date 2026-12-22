// Package run starts host processes. Programs are always run with an argument
// list, never through a shell, and their output is capped because some of it
// comes from hostile sources (the staging server, the project volume).
package run

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"

	"strikecamp/internal/sanitize"
)

const maxOutput = 64 << 20

// Debug prints each child process and its duration to stderr
// (STRIKECAMP_DEBUG=1).
var Debug = os.Getenv("STRIKECAMP_DEBUG") != ""

// ErrTooMuchOutput is returned when a process exceeds the output cap.
var ErrTooMuchOutput = errors.New("command produced too much output")

// Spec describes a child process.
type Spec struct {
	Name    string
	Args    []string
	Env     []string // nil means inherit
	Stdin   io.Reader
	Timeout time.Duration // default 10 minutes
}

// Error carries a failed process's sanitized stderr. It unwraps to the
// underlying error (often *exec.ExitError).
type Error struct {
	Name   string
	Args   []string
	Stderr string
	Err    error
}

func (e *Error) Error() string {
	msg := strings.TrimSpace(e.Stderr)
	if len(msg) > 2000 {
		msg = msg[:2000] + "..."
	}
	return fmt.Sprintf("%s %s: %v: %s", e.Name, firstArgs(e.Args), e.Err, sanitize.String(msg))
}

func (e *Error) Unwrap() error { return e.Err }

func firstArgs(a []string) string {
	if len(a) > 4 {
		a = a[:4]
	}
	return sanitize.String(strings.Join(a, " "))
}

type capBuffer struct {
	buf bytes.Buffer
	err error
}

func (c *capBuffer) Write(p []byte) (int, error) {
	if c.buf.Len()+len(p) > maxOutput {
		c.err = ErrTooMuchOutput
		return 0, ErrTooMuchOutput
	}
	return c.buf.Write(p)
}

// Run runs s and returns its stdout and stderr.
func Run(ctx context.Context, s Spec) (stdout, stderr []byte, err error) {
	if s.Timeout == 0 {
		s.Timeout = 10 * time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, s.Timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, s.Name, s.Args...)
	cmd.Env = s.Env
	cmd.Stdin = s.Stdin
	out, errb := &capBuffer{}, &capBuffer{}
	cmd.Stdout, cmd.Stderr = out, errb
	start := time.Now()
	err = cmd.Run()
	if Debug {
		fmt.Fprintf(os.Stderr, "[%5.2fs] %s %s\n", time.Since(start).Seconds(), s.Name, firstArgs(s.Args))
	}
	if out.err != nil || errb.err != nil {
		err = ErrTooMuchOutput
	}
	if err != nil {
		return out.buf.Bytes(), errb.buf.Bytes(), &Error{s.Name, s.Args, errb.buf.String(), err}
	}
	return out.buf.Bytes(), errb.buf.Bytes(), nil
}

// ExitCode returns the exit code inside err, or -1 if it has none.
func ExitCode(err error) int {
	var ec interface{ ExitCode() int }
	if errors.As(err, &ec) {
		return ec.ExitCode()
	}
	return -1
}
