package proxy

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
)

func TestPublicAddr(t *testing.T) {
	for _, s := range []string{"127.0.0.1", "10.1.2.3", "172.16.0.1", "192.168.1.1", "169.254.1.2", "100.77.141.87",
		"0.0.0.0", "224.0.0.1", "255.255.255.255", "::1", "fe80::1", "fd00::1", "::ffff:10.0.0.1",
		"64:ff9b::a00:1", "2002:a00:1::", "::", "198.18.0.1", "240.0.0.1"} {
		if PublicAddr(netip.MustParseAddr(s)) {
			t.Errorf("%s treated as public", s)
		}
	}
	for _, s := range []string{"93.184.215.14", "1.1.1.1", "2606:4700::1111", "::ffff:1.1.1.1"} {
		if !PublicAddr(netip.MustParseAddr(s)) {
			t.Errorf("%s treated as non-public", s)
		}
	}
}

func TestAllowed(t *testing.T) {
	allow := []string{"example.com", "*.npmjs.org"}
	for host, want := range map[string]bool{"example.com": true, "www.example.com": false, "registry.npmjs.org": true,
		"npmjs.org": false, "evilnpmjs.org": false, "example.com.evil.io": false} {
		if Allowed(host, allow) != want {
			t.Errorf("%s: want %v", host, want)
		}
	}
}

// newTestProxy uses fake DNS. 127.0.0.1 counts as public here so that
// good.test is the one allowed, resolvable, public name.
func newTestProxy(t *testing.T) (*httptest.Server, *strings.Builder) {
	dns := map[string][]netip.Addr{
		"good.test":    {netip.MustParseAddr("127.0.0.1")},
		"private.test": {netip.MustParseAddr("10.0.0.5")},
		"mixed.test":   {netip.MustParseAddr("1.1.1.1"), netip.MustParseAddr("192.168.0.1")},
		"loop.test":    {netip.MustParseAddr("127.0.0.2")},
	}
	var logs strings.Builder
	s := &Server{
		Allow: []string{"good.test", "private.test", "mixed.test", "loop.test"},
		Resolve: func(_ context.Context, h string) ([]netip.Addr, error) {
			if a, ok := dns[h]; ok {
				return a, nil
			}
			return nil, fmt.Errorf("nxdomain")
		},
		Public: func(a netip.Addr) bool { return a == netip.MustParseAddr("127.0.0.1") || PublicAddr(a) },
		Log:    log.New(&logs, "", 0),
	}
	return httptest.NewServer(s), &logs
}

func connect(t *testing.T, proxyAddr, target string) (int, net.Conn) {
	c, err := net.Dial("tcp", proxyAddr)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprintf(c, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", target, target)
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, c
}

func TestConnectRules(t *testing.T) {
	ps, logs := newTestProxy(t)
	defer ps.Close()
	addr := strings.TrimPrefix(ps.URL, "http://")
	for target, why := range map[string]string{
		"1.1.1.1:443":         "IP address",
		"[::1]:443":           "IP address",
		"unlisted.test:443":   "not on allowlist",
		"private.test:443":    "non-public",
		"mixed.test:443":      "non-public",
		"loop.test:443":       "non-public",
		"good.test:22":        "port 22",
		"GOOD.test.:22":       "port 22",
		"good.test":           "bad target",
		"good.test:443:extra": "malformed",
	} {
		code, c := connect(t, addr, target)
		c.Close()
		if why == "malformed" { // rejected by net/http before the handler
			if code == http.StatusOK {
				t.Errorf("%s: tunnel opened", target)
			}
			continue
		}
		if code != http.StatusForbidden {
			t.Errorf("%s: status %d, want 403", target, code)
		}
		if !strings.Contains(logs.String(), why) {
			t.Errorf("%s: log lacks %q:\n%s", target, why, logs.String())
		}
	}
}

func TestConnectTunnelsWhenAllowed(t *testing.T) {
	// Binding port 443 needs root, so check the rules for good.test:443 and
	// then dial an echo server on an ephemeral port through dialChecked.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		c, err := ln.Accept()
		if err == nil {
			io.Copy(c, c)
			c.Close()
		}
	}()
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	s := &Server{
		Allow: []string{"good.test"},
		Resolve: func(context.Context, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
		},
		Public: func(netip.Addr) bool { return true },
	}
	addrs, err := s.check(context.Background(), "good.test:443", "443")
	if err != nil || len(addrs) != 1 {
		t.Fatalf("check: %v %v", addrs, err)
	}
	// Dial the echo server through the same checked-dial path.
	p, _ := netip.ParseAddrPort("127.0.0.1:" + port)
	c, err := dialChecked(context.Background(), []netip.AddrPort{p})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.Write([]byte("ping"))
	buf := make([]byte, 4)
	io.ReadFull(c, buf)
	if string(buf) != "ping" {
		t.Fatalf("got %q", buf)
	}
}

func TestPlainHTTPRules(t *testing.T) {
	ps, logs := newTestProxy(t)
	defer ps.Close()
	for _, u := range []string{"http://1.1.1.1/", "http://unlisted.test/", "http://private.test/", "http://good.test:8080/"} {
		c, err := net.Dial("tcp", strings.TrimPrefix(ps.URL, "http://"))
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(c, "GET %s HTTP/1.1\r\nHost: x\r\n\r\n", u)
		resp, err := http.ReadResponse(bufio.NewReader(c), nil)
		c.Close()
		if err != nil || resp.StatusCode != http.StatusForbidden {
			t.Errorf("%s: %v %v", u, resp, err)
		}
	}
	// Relative (origin-form) requests aren't proxy requests.
	c, _ := net.Dial("tcp", strings.TrimPrefix(ps.URL, "http://"))
	fmt.Fprintf(c, "GET /x HTTP/1.1\r\nHost: good.test\r\n\r\n")
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	c.Close()
	if err != nil || resp.StatusCode != http.StatusForbidden {
		t.Errorf("origin-form request: %v %v", resp, err)
	}
	if strings.Count(logs.String(), "DENY") != 5 {
		t.Errorf("expected 5 denials:\n%s", logs.String())
	}
}
