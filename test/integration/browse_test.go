//go:build integration

package integration

import (
	"fmt"
	"net"
	"net/http"
	"os/exec"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"strikecamp/internal/flow"
	"strikecamp/internal/host/browser"
	"strikecamp/internal/host/project"
)

// --- Full isolation: the throwaway browser profile. ---

// runBrowser opens url headless with exactly camp browse's arguments for
// d, then kills the browser's whole process group.
func runBrowser(t *testing.T, bin string, target *flow.BrowseTarget, url string, d time.Duration) {
	t.Helper()
	args := append([]string{"--headless=new"},
		browser.Args(browser.Options{Profile: t.TempDir(), ProxyPort: target.ProxyPort, Ports: target.Ports, URL: url})...)
	cmd := exec.Command(bin, args...)
	cmd.Env = browser.Env()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(d)
	syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	cmd.Wait()
}

func TestBrowseProfileIsolation(t *testing.T) {
	bin, err := browser.Find("")
	if err != nil {
		t.Skip(err)
	}
	f := newFixtureWith(t, project.NewOptions{Allow: []string{"example.com"}, Ports: []int{18738}})
	// A service on the host's loopback that a hostile page must not reach.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	var hostHits atomic.Int32
	go http.Serve(ln, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hostHits.Add(1) }))
	hostPort := ln.Addr().(*net.TCPAddr).Port
	gw := defaultGateway(t)
	// The project's page tries everything a hostile page might.
	probes := []string{
		fmt.Sprintf("http://127.0.0.1:%d/loopback.png", hostPort),
		fmt.Sprintf("http://localhost:%d/localhost.png", hostPort),
		"https://example.com/allowed.png",
		"https://example.org/unlisted.png",
		"http://1.1.1.1/public-ip.png",
		"http://127.0.0.1:18738/same-origin.png",
	}
	if gw != "" {
		probes = append(probes, "http://"+gw+"/router.png")
	}
	for _, ip := range hostIPs(t) {
		probes = append(probes, fmt.Sprintf("http://%s:%d/host-ip.png", ip, hostPort))
	}
	var page strings.Builder
	page.WriteString("<p>camp-site</p>")
	for _, u := range probes {
		fmt.Fprintf(&page, "<img src=%q>", u)
		fmt.Fprintf(&page, "<script>fetch(%q, {mode: 'no-cors'}).catch(() => {})</script>", u)
	}
	f.sh("mkdir -p /tmp/site && cat > /tmp/site/index.html <<'EOF'\n" + page.String() + "\nEOF\n" +
		"cd /tmp/site && (setsid python3 -m http.server 18738 > /tmp/site.log 2>&1 &) && sleep 1")
	target, err := flow.Target(f.ctx, f.name)
	if err != nil {
		t.Fatal(err)
	}
	if len(target.Ports) != 1 || target.Ports[0] != 18738 {
		t.Fatalf("ports: %v", target.Ports)
	}
	runBrowser(t, bin, target, "http://127.0.0.1:18738/", 12*time.Second)

	siteLog := f.sh("cat /tmp/site.log")
	if !strings.Contains(siteLog, "GET / ") || !strings.Contains(siteLog, "GET /same-origin.png") {
		t.Errorf("project page wasn't loaded directly:\n%s", siteLog)
	}
	if n := hostHits.Load(); n != 0 {
		t.Errorf("host loopback service was reached %d times", n)
	}
	log, err := flow.NetLog(f.ctx, f.name)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`ALLOW CONNECT "example.com:443"`,
		`DENY CONNECT "example.org:443": denied: not on allowlist`,
		`DENY GET "1.1.1.1": denied: IP address`,
		fmt.Sprintf(`DENY GET "127.0.0.1:%d"`, hostPort), // other loopback ports go to the proxy
	} {
		if !strings.Contains(log, want) {
			t.Errorf("proxy log lacks %q:\n%s", want, log)
		}
	}
	if gw != "" && !strings.Contains(log, `DENY GET "`+gw+`"`) {
		t.Errorf("router request didn't go to the proxy:\n%s", log)
	}
	// camp browse refuses ports the project doesn't publish.
	if err := flow.Browse(f.ctx, f.name, flow.BrowseOptions{Port: 22, Browser: bin}); err == nil {
		t.Error("browse opened an unpublished port")
	}
}
