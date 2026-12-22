// Package relay forwards published ports to one container on a project's
// internal network. Docker can't publish ports from an internal network
// (Podman can), so on Docker each container with ports gets a relay: on
// the internal network and a publish network, listening on the ports and
// forwarding each connection to the same port on its one target. It never
// dials anything else.
package relay

import (
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Env names. EnvTarget is the container's name on the internal network;
// EnvPorts the container ports to forward, comma-separated.
const (
	EnvTarget = "CAMP_RELAY_TARGET"
	EnvPorts  = "CAMP_RELAY_PORTS"
)

// Parse checks the relay's settings.
func Parse(target, ports string) ([]int, error) {
	if target == "" || strings.ContainsAny(target, ":/ ") {
		return nil, fmt.Errorf("bad relay target %q", target)
	}
	var out []int
	for _, p := range strings.Split(ports, ",") {
		n, err := strconv.Atoi(p)
		if err != nil || n < 1 || n > 65535 {
			return nil, fmt.Errorf("bad relay port %q", p)
		}
		out = append(out, n)
	}
	return out, nil
}

// Serve listens on every port and forwards to target:port.
func Serve() error {
	target := os.Getenv(EnvTarget)
	ports, err := Parse(target, os.Getenv(EnvPorts))
	if err != nil {
		return err
	}
	errs := make(chan error, len(ports))
	for _, p := range ports {
		ln, err := net.Listen("tcp", ":"+strconv.Itoa(p))
		if err != nil {
			return err
		}
		go func() { errs <- Forward(ln, net.JoinHostPort(target, strconv.Itoa(p))) }()
	}
	return <-errs
}

// Forward accepts on ln and copies each connection to and from addr.
func Forward(ln net.Listener, addr string) error { return ForwardTo(ln, "tcp", addr) }

// ForwardTo is Forward to any network ("tcp" or "unix").
func ForwardTo(ln net.Listener, network, addr string) error {
	for {
		c, err := ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return nil
			}
			return err
		}
		go func() {
			defer c.Close()
			d, err := net.DialTimeout(network, addr, 10*time.Second)
			if err != nil {
				return
			}
			defer d.Close()
			var wg sync.WaitGroup
			wg.Add(2)
			pipe := func(dst, src net.Conn) {
				defer wg.Done()
				io.Copy(dst, src)
				if cw, ok := dst.(interface{ CloseWrite() error }); ok {
					cw.CloseWrite()
				}
			}
			go pipe(d, c)
			go pipe(c, d)
			wg.Wait()
		}()
	}
}

// Apptainer containers have no network of their own (network none), so
// camp connects them through Unix sockets in a folder bound at NetDir:
// a server's port P in container C is the socket C-P.sock there.
const (
	NetDir     = "/run/camp-net"
	EnvListen  = "CAMP_LISTEN_NAME" // set: listen on NetDir/<name>-<port>.sock
	EnvNetMap  = "CAMP_NET_MAP"     // the in-container relay's routes
	routeSep   = ","
	routeArrow = "="
)

// SocketName is the socket for a container's port.
func SocketName(container, port string) string { return container + "-" + port + ".sock" }

// Listen is where a camp server listens: TCP :port, or its socket when
// EnvListen is set (Apptainer, on the host's network).
func Listen(port string) (net.Listener, error) {
	name := os.Getenv(EnvListen)
	if name == "" {
		return net.Listen("tcp", ":"+port)
	}
	if strings.ContainsAny(name, "/ ") {
		return nil, fmt.Errorf("bad %s %q", EnvListen, name)
	}
	path := NetDir + "/" + SocketName(name, port)
	os.Remove(path)
	return net.Listen("unix", path)
}

// Route is one in-container relay route: listen on From, dial To. Each is
// "tcp:host:port" or "unix:/path".
type Route struct{ From, To string }

// ParseRoutes reads EnvNetMap: "from=to,from=to".
func ParseRoutes(s string) ([]Route, error) {
	var out []Route
	for _, r := range strings.Split(s, routeSep) {
		if r == "" {
			continue
		}
		from, to, ok := strings.Cut(r, routeArrow)
		if !ok || !validEnd(from) || !validEnd(to) {
			return nil, fmt.Errorf("bad route %q", r)
		}
		out = append(out, Route{from, to})
	}
	return out, nil
}

func validEnd(e string) bool {
	if p, ok := strings.CutPrefix(e, "unix:"); ok {
		return strings.HasPrefix(p, NetDir+"/") && !strings.Contains(p, "..")
	}
	if a, ok := strings.CutPrefix(e, "tcp:"); ok {
		h, port, err := net.SplitHostPort(a)
		ip := net.ParseIP(h)
		n, perr := strconv.Atoi(port)
		return err == nil && ip != nil && ip.IsLoopback() && perr == nil && n > 0 && n < 65536
	}
	return false
}

// FormatRoutes is ParseRoutes' inverse.
func FormatRoutes(rs []Route) string {
	var parts []string
	for _, r := range rs {
		parts = append(parts, r.From+routeArrow+r.To)
	}
	return strings.Join(parts, routeSep)
}

// ServeRoutes runs the in-container relay (camp _net-relay): every route
// listens and forwards. Only loopback addresses and sockets in NetDir.
func ServeRoutes() error {
	rs, err := ParseRoutes(os.Getenv(EnvNetMap))
	if err != nil {
		return err
	}
	if len(rs) == 0 {
		select {} // nothing to relay; stay up as the container's helper
	}
	errs := make(chan error, len(rs))
	for _, r := range rs {
		fn, fa := split(r.From)
		if fn == "unix" {
			os.Remove(fa)
		}
		ln, err := net.Listen(fn, fa)
		if err != nil {
			return err
		}
		tn, ta := split(r.To)
		go func() { errs <- ForwardTo(ln, tn, ta) }()
	}
	return <-errs
}

func split(e string) (string, string) {
	n, a, _ := strings.Cut(e, ":")
	return n, a
}
