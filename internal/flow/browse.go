package flow

import (
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"

	"strikecamp/internal/host/browser"
	"strikecamp/internal/host/podman"
)

// BrowseTarget is what a throwaway browser for a running project needs.
type BrowseTarget struct {
	ProxyPort int   // project proxy on 127.0.0.1
	Ports     []int // published project ports, dev container first
}

// Target reads the project's published ports from Podman (what is actually
// published, not what the config says). Only 127.0.0.1 bindings count.
func Target(ctx context.Context, name string) (*BrowseTarget, error) {
	s, err := load(name)
	if err != nil {
		return nil, err
	}
	p := s.p
	if running, err := podman.Running(ctx, p.ProxyName()); err != nil || !running {
		return nil, fmt.Errorf("project %s isn't running; run camp open %s first", name, name)
	}
	if err := podman.CheckOwned(ctx, podman.Container, p.ProxyName(), p.Name); err != nil {
		return nil, err
	}
	pp, err := loopbackPorts(ctx, p.ProxyName())
	if err != nil || len(pp) != 1 {
		return nil, fmt.Errorf("proxy port: %v %v", pp, err)
	}
	t := &BrowseTarget{ProxyPort: pp[0]}
	names := []string{p.ShellName()}
	for _, svc := range s.approved().Plan.ServiceNames() {
		names = append(names, p.ServiceName(svc))
	}
	for _, n := range names {
		if err := podman.CheckOwned(ctx, podman.Container, n, p.Name); err != nil {
			continue
		}
		ports, err := loopbackPorts(ctx, n)
		if err != nil {
			return nil, err
		}
		t.Ports = append(t.Ports, ports...)
	}
	return t, nil
}

// loopbackPorts parses `podman port`, refusing any non-loopback binding.
func loopbackPorts(ctx context.Context, container string) ([]int, error) {
	out, err := podman.Run(ctx, "port", container)
	if err != nil {
		return nil, err
	}
	var ports []int
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		if line == "" {
			continue
		}
		_, hostPart, ok := strings.Cut(line, " -> ")
		host, port, err := net.SplitHostPort(strings.TrimSpace(hostPart))
		if !ok || err != nil {
			return nil, fmt.Errorf("unexpected port mapping %q", line)
		}
		if host != "127.0.0.1" {
			return nil, fmt.Errorf("%s publishes %s on %s, not 127.0.0.1", container, port, host)
		}
		n, err := strconv.Atoi(port)
		if err != nil {
			return nil, err
		}
		if !slices.Contains(ports, n) {
			ports = append(ports, n)
		}
	}
	return ports, nil
}

// BrowseOptions: Port to open (0 = the first published port), Browser
// binary ("" = find one), Extra arguments before camp's (tests: headless).
type BrowseOptions struct {
	Port    int
	Browser string
	Extra   []string
}

// Browse opens http://127.0.0.1:<port>/ in a throwaway browser profile that
// can reach only the project's ports and, through its proxy, its allowlist.
func Browse(ctx context.Context, name string, o BrowseOptions) error {
	t, err := Target(ctx, name)
	if err != nil {
		return err
	}
	if len(t.Ports) == 0 {
		return errors.New("the project publishes no ports (add forwardPorts to devcontainer.json, or camp new --port)")
	}
	port := o.Port
	if port == 0 {
		port = t.Ports[0]
	}
	if !slices.Contains(t.Ports, port) {
		return fmt.Errorf("port %d isn't published by %s (published: %v)", port, name, t.Ports)
	}
	bin, err := browser.Find(o.Browser)
	if err != nil {
		return err
	}
	return browser.Run(ctx, bin, browser.Options{ProxyPort: t.ProxyPort, Ports: t.Ports,
		URL: "http://127.0.0.1:" + strconv.Itoa(port) + "/"}, o.Extra...)
}
