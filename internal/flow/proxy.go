package flow

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"strikecamp/internal/host/podman"
	"strikecamp/internal/host/project"
	"strikecamp/internal/sandbox/proxy"
	"strikecamp/internal/sanitize"
)

// allowlist is the host's list (camp allow) plus the approved config's.
func (s *session) allowlist() []string {
	allow := slices.Clone(s.p.Allowlist)
	for _, a := range s.approved().Plan.Allow {
		if !slices.Contains(allow, a) {
			allow = append(allow, a)
		}
	}
	return allow
}

// ensureProxy creates and starts the egress proxy; a proxy with an outdated
// allowlist is replaced.
func (s *session) ensureProxy(ctx context.Context) error {
	return s.ensureProxyAllow(ctx, s.allowlist())
}

// ensureProxyAllow is ensureProxy with an explicit allowlist.
func (s *session) ensureProxyAllow(ctx context.Context, allow []string) error {
	p := s.p
	if err := ensureServerImage(ctx); err != nil {
		return err
	}
	if err := podman.EnsureInternalNetwork(ctx, p.NetworkName(), p.Name); err != nil {
		return err
	}
	if err := podman.EnsureEgressNetwork(ctx, p.EgressNetwork(), p.Name); err != nil {
		return err
	}
	if err := s.ensureContainer(ctx, proxyArgs(p, allow), proxyImage(), nil, []string{proxyAllowEnv(allow)}); err != nil {
		return err
	}
	running, err := podman.Running(ctx, p.ProxyName())
	if err != nil || running {
		return err
	}
	if err := installServer(ctx, p.ProxyName(), proxy.BinPath); err != nil {
		return err
	}
	return startPorts(ctx, p, p.ProxyName(), func() error {
		if err := s.ensureContainer(ctx, proxyArgs(p, allow), proxyImage(), nil, []string{proxyAllowEnv(allow)}); err != nil {
			return err
		}
		return installServer(ctx, p.ProxyName(), proxy.BinPath)
	})
}

// proxyIP is the proxy's address on the internal network.
func (s *session) proxyIP(ctx context.Context) (string, error) {
	out, err := podman.Run(ctx, "container", "inspect", "--format",
		`{{(index .NetworkSettings.Networks "`+s.p.NetworkName()+`").IPAddress}}`, s.p.ProxyName())
	ip := strings.TrimSpace(out)
	if err == nil && ip == "" {
		err = errors.New("proxy has no address on the project network")
	}
	return ip, err
}

// SetAllowlist replaces a project's allowlist in the host config. A running
// proxy is replaced at once.
func SetAllowlist(ctx context.Context, name string, allow []string) error {
	s, err := loadAny(name)
	if err != nil {
		return err
	}
	if err := s.p.SetAllowlist(allow); err != nil {
		return err
	}
	if running, err := podman.Running(ctx, s.p.ProxyName()); err == nil && running {
		return s.ensureProxy(ctx)
	}
	return nil
}

// SetRunAllow replaces what camp run's app may reach. A running proxy is
// replaced at once.
func SetRunAllow(ctx context.Context, name string, allow []string) error {
	s, err := load(name)
	if err != nil {
		return err
	}
	if err := s.p.SetRunAllow(allow); err != nil {
		return err
	}
	rs := &session{p: s.p.Sidecar(project.SidecarRun), g: s.g}
	if running, err := podman.Running(ctx, rs.p.ProxyName()); err == nil && running {
		return rs.ensureProxyAllow(ctx, allow)
	}
	return nil
}

// RunNetLog is NetLog for camp run: its builds and its app.
func RunNetLog(ctx context.Context, name string) (string, error) {
	s, err := load(name)
	if err != nil {
		return "", err
	}
	all := ""
	for _, k := range []struct{ kind, title string }{{project.SidecarBuild, "builds"}, {project.SidecarRun, "the app"}} {
		p := s.p.Sidecar(k.kind)
		if err := podman.CheckOwned(ctx, podman.Container, p.ProxyName(), p.Name); errors.Is(err, podman.ErrNotFound) {
			continue
		} else if err != nil {
			return "", err
		}
		out, err := podman.Run(ctx, "logs", p.ProxyName())
		if err != nil {
			return "", err
		}
		all += "# " + k.title + "\n" + sanitize.String(out)
	}
	if all == "" {
		return "", fmt.Errorf("`camp run` hasn't been used since %s was opened", name)
	}
	return all, nil
}

// NetLog returns the proxy's log of allowed and denied requests, sanitized.
func NetLog(ctx context.Context, name string) (string, error) {
	s, err := loadAny(name)
	if err != nil {
		return "", err
	}
	if err := podman.CheckOwned(ctx, podman.Container, s.p.ProxyName(), s.p.Name); err != nil {
		if errors.Is(err, podman.ErrNotFound) {
			return "", fmt.Errorf("project %s has no proxy running (open it first)", name)
		}
		return "", err
	}
	out, err := podman.Run(ctx, "logs", s.p.ProxyName())
	return sanitize.String(out), err
}
