package flow

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strikecamp/internal/host/review"
	"strings"

	"strikecamp/internal/config"
	"strikecamp/internal/host/podman"
	"strikecamp/internal/sanitize"
)

// ensureDataVolumes creates the labeled volumes for the config's named
// volumes. They are this project's only; done and close check them.
func (s *session) ensureDataVolumes(ctx context.Context) error {
	for _, v := range s.approved().Plan.Volumes() {
		if err := podman.EnsureVolume(ctx, s.p.DataVolume(v), s.p.Name, podman.RoleData); err != nil {
			return err
		}
	}
	return nil
}

// startServices creates and starts the compose services, dependencies first.
func (s *session) startServices(ctx context.Context) error {
	plan := &s.approved().Plan
	started := map[string]bool{}
	var start func(name string, depth int) error
	start = func(name string, depth int) error {
		if started[name] {
			return nil
		}
		if depth > len(plan.Services) {
			return fmt.Errorf("services depend on each other in a cycle (%s)", name)
		}
		var c *config.Container
		for i := range plan.Services {
			if plan.Services[i].Name == name {
				c = &plan.Services[i]
			}
		}
		if c == nil {
			return fmt.Errorf("unknown service %s", name)
		}
		for _, d := range c.DependsOn {
			if err := start(d, depth+1); err != nil {
				return err
			}
		}
		img, err := s.imageFor(ctx, c)
		if err != nil {
			return err
		}
		svcs := plan.ServiceNames()
		create := func() error {
			return s.ensureContainer(ctx, serviceArgs(s.p, img, c, svcs), img, containerVolumes(s.p, c, false), containerEnv(s.p, c, svcs))
		}
		if err := create(); err != nil {
			return err
		}
		if err := startPorts(ctx, s.p, s.p.ServiceName(name), create); err != nil {
			return err
		}
		started[name] = true
		return nil
	}
	for _, c := range plan.Services {
		if err := start(c.Name, 0); err != nil {
			return err
		}
	}
	return nil
}

// execUser is the --user for commands camp runs in the dev container.
func (s *session) execUser() []string {
	if u := s.approved().Plan.User; u != "" {
		return []string{"--user", u}
	}
	return nil
}

// runLifecycle runs config commands (onCreate etc.) in the dev container
// as the shell user. A failure is reported, not fatal, as with Dev
// Containers. Output streams into the step's detail line; the last lines
// are shown if the command fails.
func (s *session) runLifecycle(ctx context.Context, ui UI, what string, cmds []config.Command) {
	for _, c := range cmds {
		args := append(podman.GlobalArgs(), "exec", "--workdir", config.Workspace)
		args = append(args, s.execUser()...)
		args = append(args, s.p.ShellName())
		label := c.Shell
		if c.Shell != "" {
			args = append(args, "sh", "-c", c.Shell)
		} else {
			args = append(args, c.Args...)
			label = strings.Join(c.Args, " ")
		}
		pr := step(ui, fmt.Sprintf("Running %s: %s", what, label))
		tail := &tailWriter{max: 30, line: pr.Detail}
		cmd := exec.CommandContext(ctx, "podman", args...)
		cmd.Stdout, cmd.Stderr = tail, tail
		err := cmd.Run()
		tail.flush()
		pr.Done(err)
		if err != nil && ui != nil {
			review.WarnOn(ui, fmt.Sprintf("%s command failed (%v); last output:", what, err))
			info(ui, strings.Join(tail.lines, "\n    "))
		}
	}
}

// tailWriter keeps the last max lines (sanitized) and reports each new one.
type tailWriter struct {
	max   int
	line  func(string)
	lines []string
	part  []byte
}

func (t *tailWriter) Write(p []byte) (int, error) {
	t.part = append(t.part, p...)
	for {
		i := bytes.IndexAny(t.part, "\r\n")
		if i < 0 {
			break
		}
		t.add(string(t.part[:i]))
		t.part = t.part[i+1:]
	}
	if len(t.part) > 4096 {
		t.add(string(t.part))
		t.part = nil
	}
	return len(p), nil
}

func (t *tailWriter) add(l string) {
	l = strings.TrimSpace(sanitize.String(l))
	if l == "" {
		return
	}
	if len(l) > 300 {
		l = l[:300] + "…"
	}
	t.lines = append(t.lines, l)
	if len(t.lines) > t.max {
		t.lines = t.lines[len(t.lines)-t.max:]
	}
	if t.line != nil {
		t.line(l)
	}
}

func (t *tailWriter) flush() {
	if len(t.part) > 0 {
		t.add(string(t.part))
		t.part = nil
	}
}
