//go:build integration

package integration

import (
	"bufio"
	"fmt"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"strikecamp/internal/flow"
	"strikecamp/internal/host/podman"
	"strikecamp/internal/host/project"
)

// --- Rule 5: outbound only through the allowlist proxy; no IP or DNS route. ---
// These tests reach example.com over the internet (the allowed case only).

// curlCode returns curl's HTTP status (000 when refused) for url, through
// the container's configured proxy.
func (f *fixture) curlCode(url string, extra ...string) string {
	f.t.Helper()
	out, _ := f.shErr("curl -g -s -o /dev/null -m 10 -w '%{http_code}' " + strings.Join(extra, " ") + " " + url + " || true")
	return strings.TrimSpace(out)
}

func TestProxyAllowlist(t *testing.T) {
	f := newFixtureWith(t, project.NewOptions{Allow: []string{"example.com", "localhost"}})
	if got := f.curlCode("https://example.com"); got != "200" {
		t.Fatalf("allowed domain: status %s, want 200", got)
	}
	if got := f.curlCode("http://example.com"); got != "200" {
		t.Errorf("allowed domain over http: status %s", got)
	}
	for _, url := range []string{
		"https://www.example.com",   // subdomain of an allowed name
		"https://example.org",       // unlisted
		"https://1.1.1.1",           // IP through the proxy
		"http://1.1.1.1",            // IP through the proxy, plain http
		"https://[2606:4700::1111]", // IPv6 literal
		"http://localhost/",         // allowlisted name, loopback address
		"http://example.com:8080/",  // allowed name, other port
	} {
		// --noproxy '' sends even localhost through the proxy.
		if got := f.curlCode(url, "--noproxy ''"); got == "200" {
			t.Errorf("%s: reachable through the proxy", url)
		}
	}
	log, err := flow.NetLog(f.ctx, f.name)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`ALLOW CONNECT "example.com:443"`, `DENY CONNECT "example.org:443": denied: not on allowlist`,
		`DENY CONNECT "1.1.1.1:443": denied: IP address`, `DENY GET "localhost": denied: resolves to non-public address`, "port 8080 not allowed"} {
		if !strings.Contains(log, want) {
			t.Errorf("netlog lacks %q:\n%s", want, log)
		}
	}
	// Changing the allowlist applies to the running project at once.
	if err := flow.SetAllowlist(f.ctx, f.name, []string{"example.org"}); err != nil {
		t.Fatal(err)
	}
	if got := f.curlCode("https://example.com"); got == "200" {
		t.Error("removed domain still reachable")
	}
	if got := f.curlCode("https://example.org"); got != "200" {
		t.Errorf("newly allowed domain: status %s", got)
	}
	// IP addresses can't be allowlisted at all.
	if err := flow.SetAllowlist(f.ctx, f.name, []string{"1.1.1.1"}); err == nil {
		t.Error("allowlisted an IP address")
	}
}

func TestNoDirectRoutes(t *testing.T) {
	f := newFixtureWith(t, project.NewOptions{Allow: []string{"example.com"}})
	// A listener on the host, on every interface, stands in for host services.
	ln, err := net.Listen("tcp", ":0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	hit := make(chan struct{}, 16)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			hit <- struct{}{}
			c.Close()
		}
	}()
	port := ln.Addr().(*net.TCPAddr).Port
	targets := []string{"1.1.1.1:443", "8.8.8.8:53", "93.184.215.14:443",
		fmt.Sprintf("host.containers.internal:%d", port), fmt.Sprintf("169.254.1.2:%d", port),
		fmt.Sprintf("10.0.2.2:%d", port)}
	for _, ip := range hostIPs(t) {
		targets = append(targets, net.JoinHostPort(ip, fmt.Sprint(port)))
	}
	if gw := defaultGateway(t); gw != "" {
		targets = append(targets, gw+":80", gw+":53") // the router: the LAN
	}
	for _, target := range targets {
		host, p, _ := net.SplitHostPort(target)
		script := fmt.Sprintf("timeout 4 bash -c 'echo > /dev/tcp/%s/%s'", host, p)
		if out, err := f.shErr(script); err == nil {
			t.Errorf("container reached %s directly: %s", target, out)
		}
		// Through the proxy too: IPs are refused, so this must fail.
		if got := f.curlCode("http://" + target + "/"); got == "200" {
			t.Errorf("proxy reached %s", target)
		}
	}
	select {
	case <-hit:
		t.Error("host listener received a connection from the container")
	default:
	}
	// DNS: no resolver answers for outside names, and none is reachable.
	if out, err := f.shErr("getent hosts example.com"); err == nil {
		t.Errorf("resolved an external name: %s", out)
	}
	dnsProbe := `python3 - <<'EOF'
import socket,sys
q=b'\x12\x34\x01\x00\x00\x01\x00\x00\x00\x00\x00\x00\x07example\x03com\x00\x00\x01\x00\x01'
for srv in ['8.8.8.8','1.1.1.1','75.75.75.75']:
    s=socket.socket(socket.AF_INET,socket.SOCK_DGRAM); s.settimeout(3)
    try:
        s.sendto(q,(srv,53)); s.recvfrom(512); print('answered',srv); sys.exit(0)
    except OSError: pass
sys.exit(1)
EOF`
	if out, err := f.shErr(dnsProbe); err == nil {
		t.Errorf("container reached an external DNS server: %s", out)
	}
	// The dev container isn't on the egress network.
	out, err := podman.Run(f.ctx, "container", "inspect", "--format", "{{json .NetworkSettings.Networks}}", f.p.ShellName())
	if err != nil || strings.Contains(out, f.p.EgressNetwork()) {
		t.Errorf("dev container networks: %s %v", out, err)
	}
}

// hostIPs lists the host's own non-loopback IPv4 addresses.
func hostIPs(t *testing.T) []string {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil && !n.IP.IsLoopback() {
			out = append(out, n.IP.String())
		}
	}
	return out
}

// defaultGateway reads the host's default IPv4 gateway from /proc/net/route.
func defaultGateway(t *testing.T) string {
	fh, err := os.Open("/proc/net/route")
	if err != nil {
		return ""
	}
	defer fh.Close()
	sc := bufio.NewScanner(fh)
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) > 2 && f[1] == "00000000" && f[2] != "00000000" {
			var b [4]byte
			fmt.Sscanf(f[2], "%02x%02x%02x%02x", &b[3], &b[2], &b[1], &b[0])
			return net.IP(b[:]).String()
		}
	}
	return ""
}

// --- Rule 6: ports on 127.0.0.1 only. ---

func TestPortsOnLoopbackOnly(t *testing.T) {
	f := newFixtureWith(t, project.NewOptions{Ports: []int{18734}})
	f.sh("mkdir -p /tmp/site && echo camp-site > /tmp/site/index.html && cd /tmp/site && (setsid python3 -m http.server 18734 >/dev/null 2>&1 &) && sleep 1")
	var body string
	for i := 0; i < 20; i++ {
		c, err := net.DialTimeout("tcp", "127.0.0.1:18734", time.Second)
		if err == nil {
			fmt.Fprintf(c, "GET /index.html HTTP/1.0\r\n\r\n")
			b := make([]byte, 4096)
			n, _ := c.Read(b)
			c.Close()
			body = string(b[:n])
			if strings.Contains(body, "camp-site") {
				break
			}
		}
		time.Sleep(250 * time.Millisecond)
	}
	if !strings.Contains(body, "camp-site") {
		t.Fatalf("site not served on 127.0.0.1: %q", body)
	}
	for _, ip := range hostIPs(t) {
		if c, err := net.DialTimeout("tcp", net.JoinHostPort(ip, "18734"), time.Second); err == nil {
			c.Close()
			t.Errorf("port reachable on %s", ip)
		}
	}
	out, _ := podman.Run(f.ctx, "port", f.p.ShellName())
	if strings.TrimSpace(out) != "18734/tcp -> 127.0.0.1:18734" {
		t.Errorf("published ports: %q", out)
	}
}

// --- Rule 5 for builds; rule 2 for builds (no host env, no host files). ---

// localImage is the default image by tag, already present locally, so
// pinning resolves it without a pull.
const localImage = "docker.io/library/buildpack-deps:bookworm-scm"

func TestBuildThroughProxy(t *testing.T) {
	t.Setenv("CAMP_FAKE_HOST_SECRET", "FAKESECRET-build-env")
	dc := `{"build": {"dockerfile": "Dockerfile"}, "remoteUser": "dev",
		"customizations": {"strikecamp": {"allowlist": ["example.com"]}}}`
	ui := &scriptUI{confirm: yes}
	f := newConfigFixture(t, project.NewOptions{}, map[string]string{
		".devcontainer/devcontainer.json": dc,
		".devcontainer/Dockerfile": "FROM " + localImage + `
RUN curl -sSf -m 15 https://example.com -o /from-build.html
RUN ! curl -s -m 5 --noproxy '*' http://1.1.1.1 >/dev/null
RUN ! getent hosts example.com
RUN ! env | grep -q FAKESECRET
RUN ! grep -E ' /run/secrets | /root' /proc/mounts
COPY . /ctx
RUN test -f /ctx/devcontainer.json && test ! -e /ctx/.git && test ! -e /ctx/project.json
RUN useradd -m dev
`}, ui)
	f.sh("test -s /from-build.html")
	if out := f.sh("stat -c %U /work/repo"); strings.TrimSpace(out) != "dev" {
		t.Errorf("repo owned by %q, want the remoteUser", out)
	}
	imgs, _ := podman.ListOwned(f.ctx, podman.Image, f.name)
	if len(imgs) != 1 {
		t.Fatalf("built images: %v", imgs)
	}
	a, _ := f.p.LoadApproved()
	if pin := a.Pins[localImage]; !strings.HasPrefix(pin, "docker.io/library/buildpack-deps@sha256:") {
		t.Errorf("FROM not pinned: %v", a.Pins)
	}
	for name, body := range map[string]string{
		"unlisted domain":   "RUN curl -sSf -m 10 https://example.org\n",
		"file outside repo": "COPY ../../project.json /x\n",
		"other local image": "FROM " + imgs[0] + "\n",
	} {
		f.commitRemote(map[string]string{".devcontainer/Dockerfile": "FROM " + localImage + "\n" + body})
		if err := flow.Open(f.ctx, f.name, flow.OpenOptions{UI: ui}); err == nil {
			t.Errorf("%s: build succeeded", name)
		}
	}
	// Closing as the non-root user saves work (checks read a repo owned
	// by another uid) and removes the built image along with everything else.
	f.commitRemote(map[string]string{".devcontainer/Dockerfile": "FROM " + localImage + "\nRUN useradd -m dev\n"})
	if err := flow.Open(f.ctx, f.name, flow.OpenOptions{UI: ui}); err != nil {
		t.Fatal(err)
	}
	f.sh("echo wip > notes.txt")
	f.close(&scriptUI{confirm: yes})
	f.expectZeroDisk()
	if got := f.hostGit("--git-dir="+f.remote, "show", "wip/"+f.name+":notes.txt"); got != "wip" {
		t.Errorf("WIP not saved: %q", got)
	}
}
