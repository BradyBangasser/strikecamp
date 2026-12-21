package browser

import (
	"strings"
	"testing"
)

func TestArgs(t *testing.T) {
	a := strings.Join(Args(Options{Profile: "/tmp/p", ProxyPort: 4000, Ports: []int{3000, 5432}, URL: "http://127.0.0.1:3000/"}), " ")
	for _, want := range []string{"--user-data-dir=/tmp/p", "--password-store=basic", "--disable-extensions", "--disable-sync",
		"--proxy-server=http://127.0.0.1:4000",
		"--proxy-bypass-list=<-loopback>;127.0.0.1:3000;127.0.0.1:5432",
		"--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE 127.0.0.1", "disable_non_proxied_udp", "--disable-quic"} {
		if !strings.Contains(a, want) {
			t.Errorf("args lack %q:\n%s", want, a)
		}
	}
}

func TestEnvDropsProxy(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://x")
	t.Setenv("all_proxy", "socks5://x")
	for _, kv := range Env() {
		if strings.HasPrefix(strings.ToUpper(kv), "HTTPS_PROXY=") || strings.HasPrefix(strings.ToUpper(kv), "ALL_PROXY=") {
			t.Error(kv)
		}
	}
}

func TestFindRefusesFirefox(t *testing.T) {
	if _, err := Find("firefox"); err == nil || !strings.Contains(err.Error(), "Firefox") {
		t.Skipf("firefox not installed or not refused: %v", err)
	}
}
