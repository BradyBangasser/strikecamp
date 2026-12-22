// Package proxy is the per-project egress proxy. Serve runs inside the proxy
// container (as `camp _proxy-serve`), the only container attached to both
// the project's internal network and an egress network.
//
// It allows CONNECT (port 443) and plain HTTP (port 80) to allowlisted host
// names only. It resolves names itself, refuses IP literals, refuses a name
// if any of its addresses isn't public (so an allowlisted name can't point at
// the host, the LAN or the container networks, including by DNS rebinding),
// and connects only to an address it checked. It never decrypts TLS.
package proxy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"os"
	"strconv"
	"strikecamp/internal/sandbox/relay"
	"strings"
	"time"

	"strikecamp/internal/validate"
)

// Container layout and environment.
const (
	Port     = "3128"
	BinPath  = "/camp-proxy"
	EnvAllow = "CAMP_ALLOW" // comma-separated allowlist
)

// Server is the proxy. Resolve and Public are replaceable for tests.
type Server struct {
	Allow   []string
	Resolve func(ctx context.Context, host string) ([]netip.Addr, error)
	Public  func(netip.Addr) bool
	Log     *log.Logger
}

// Serve runs the proxy with the allowlist from the environment.
func Serve() error {
	var allow []string
	for _, a := range strings.Split(os.Getenv(EnvAllow), ",") {
		if a == "" {
			continue
		}
		if err := validate.AllowPattern(a); err != nil {
			return err
		}
		allow = append(allow, a)
	}
	s := &Server{Allow: allow, Log: log.New(os.Stdout, "", log.LstdFlags)}
	s.Log.Printf("START proxy on :%s, %d allowlist entries", Port, len(allow))
	ln, err := relay.Listen(Port)
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: s, ReadHeaderTimeout: 10 * time.Second}
	return srv.Serve(ln)
}

// Allowed reports whether host matches an allowlist entry.
func Allowed(host string, allow []string) bool {
	for _, a := range allow {
		if rest, ok := strings.CutPrefix(a, "*."); ok {
			if strings.HasSuffix(host, "."+rest) {
				return true
			}
		} else if host == a {
			return true
		}
	}
	return false
}

var nonPublic = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"), // CGNAT, Tailscale
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("64:ff9b::/96"),   // NAT64 can embed private IPv4
	netip.MustParsePrefix("64:ff9b:1::/48"), // local-use NAT64
	netip.MustParsePrefix("2001::/32"),      // Teredo
	netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("2002::/16"), // 6to4 can embed private IPv4
	netip.MustParsePrefix("100::/64"),
}

// PublicAddr reports whether a is a public unicast address.
func PublicAddr(a netip.Addr) bool {
	a = a.Unmap()
	if !a.IsValid() || a.IsLoopback() || a.IsPrivate() || a.IsUnspecified() || a.IsMulticast() ||
		a.IsLinkLocalUnicast() || a.IsLinkLocalMulticast() || a.IsInterfaceLocalMulticast() || !a.IsGlobalUnicast() {
		return false
	}
	for _, p := range nonPublic {
		if p.Contains(a) {
			return false
		}
	}
	return true
}

func (s *Server) resolve(ctx context.Context, host string) ([]netip.Addr, error) {
	if s.Resolve != nil {
		return s.Resolve(ctx, host)
	}
	return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
}

func (s *Server) public(a netip.Addr) bool {
	if s.Public != nil {
		return s.Public(a)
	}
	return PublicAddr(a)
}

var errDenied = errors.New("denied")

// check validates host:port against every rule and returns addresses to dial.
func (s *Server) check(ctx context.Context, hostport string, wantPort string) ([]netip.AddrPort, error) {
	host, port, err := net.SplitHostPort(hostport)
	if err != nil {
		return nil, fmt.Errorf("%w: bad target", errDenied)
	}
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	if port != wantPort {
		return nil, fmt.Errorf("%w: port %s not allowed (only %s)", errDenied, port, wantPort)
	}
	if _, err := netip.ParseAddr(strings.Trim(host, "[]")); err == nil {
		return nil, fmt.Errorf("%w: IP address", errDenied)
	}
	if validate.AllowPattern(host) != nil || !Allowed(host, s.Allow) {
		return nil, fmt.Errorf("%w: not on allowlist", errDenied)
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	addrs, err := s.resolve(ctx, host)
	if err != nil || len(addrs) == 0 {
		return nil, fmt.Errorf("%w: does not resolve", errDenied)
	}
	p, _ := strconv.Atoi(port)
	var out []netip.AddrPort
	for _, a := range addrs {
		if !s.public(a) {
			return nil, fmt.Errorf("%w: resolves to non-public address %s", errDenied, a)
		}
		out = append(out, netip.AddrPortFrom(a.Unmap(), uint16(p)))
	}
	return out, nil
}

func dialChecked(ctx context.Context, addrs []netip.AddrPort) (net.Conn, error) {
	d := net.Dialer{Timeout: 15 * time.Second}
	var err error
	for _, a := range addrs {
		var c net.Conn
		if c, err = d.DialContext(ctx, "tcp", a.String()); err == nil {
			return c, nil
		}
	}
	return nil, err
}

func (s *Server) logf(format string, args ...any) {
	if s.Log != nil {
		s.Log.Printf(format, args...)
	}
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodConnect {
		s.serveConnect(w, r)
		return
	}
	s.serveHTTP(w, r)
}

func (s *Server) deny(w http.ResponseWriter, method, target string, err error) {
	s.logf("DENY %s %q: %v", method, target, err)
	http.Error(w, "strikecamp proxy: "+err.Error(), http.StatusForbidden)
}

func (s *Server) serveConnect(w http.ResponseWriter, r *http.Request) {
	addrs, err := s.check(r.Context(), r.Host, "443")
	if err != nil {
		s.deny(w, "CONNECT", r.Host, err)
		return
	}
	up, err := dialChecked(r.Context(), addrs)
	if err != nil {
		s.logf("FAIL CONNECT %q: %v", r.Host, err)
		http.Error(w, "strikecamp proxy: upstream unreachable", http.StatusBadGateway)
		return
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		up.Close()
		http.Error(w, "hijack unsupported", http.StatusInternalServerError)
		return
	}
	client, buf, err := hj.Hijack()
	if err != nil {
		up.Close()
		return
	}
	s.logf("ALLOW CONNECT %q", r.Host)
	client.Write([]byte("HTTP/1.1 200 Connection established\r\n\r\n"))
	go func() {
		io.Copy(up, buf) // includes anything the client sent early
		closeWrite(up)
	}()
	io.Copy(client, up)
	client.Close()
	up.Close()
}

func closeWrite(c net.Conn) {
	if tc, ok := c.(*net.TCPConn); ok {
		tc.CloseWrite()
	}
}

func (s *Server) serveHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Scheme != "http" || r.URL.Host == "" {
		s.deny(w, r.Method, r.URL.String(), fmt.Errorf("%w: only absolute http:// URLs (use CONNECT for https)", errDenied))
		return
	}
	hostport := r.URL.Host
	if r.URL.Port() == "" {
		hostport = net.JoinHostPort(r.URL.Hostname(), "80")
	}
	addrs, err := s.check(r.Context(), hostport, "80")
	if err != nil {
		s.deny(w, r.Method, r.URL.Host, err)
		return
	}
	s.logf("ALLOW %s %q", r.Method, r.URL.Host)
	rp := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL = pr.In.URL
			pr.Out.Host = pr.In.URL.Host
			pr.Out.Header.Del("Proxy-Authorization")
			pr.Out.Header.Del("Proxy-Connection")
		},
		Transport: &http.Transport{
			Proxy: nil,
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return dialChecked(ctx, addrs)
			},
			ResponseHeaderTimeout: 60 * time.Second,
		},
	}
	rp.ServeHTTP(w, r)
}
