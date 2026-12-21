//go:build integration

package integration

import (
	"net"
	"strings"
	"testing"
	"time"

	"strikecamp/internal/flow"
	"strikecamp/internal/host/podman"
)

// camp's servers stop at once (they used to ignore SIGTERM and wait out
// podman's 10 s timeout), and a project whose host port was taken while
// it was stopped still opens: camp recreates the container on a free port.
func TestStopsFastAndSurvivesTakenPort(t *testing.T) {
	f := newFixture(t)
	for _, c := range []string{f.p.StagingName(), f.p.ProxyName(), f.p.ShellName()} {
		start := time.Now()
		if _, err := podman.Run(f.ctx, "stop", "--time", "10", c); err != nil {
			t.Fatal(err)
		}
		if d := time.Since(start); d > 3*time.Second {
			t.Errorf("stopping %s took %s", c, d)
		}
	}
	out, err := podman.Run(f.ctx, "container", "inspect", "--format",
		`{{range $p, $b := .HostConfig.PortBindings}}{{range $b}}{{.HostPort}}{{end}}{{end}}`, f.p.StagingName())
	port := strings.TrimSpace(out)
	if err != nil || port == "" {
		t.Fatalf("staging port: %q %v", out, err)
	}
	l, err := net.Listen("tcp", "127.0.0.1:"+port)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if err := flow.Open(f.ctx, f.name, flow.OpenOptions{}); err != nil {
		t.Fatalf("open with the staging port taken: %v", err)
	}
	if got, _ := podman.Run(f.ctx, "port", f.p.StagingName()); strings.Contains(got, ":"+port+"\n") || strings.HasSuffix(strings.TrimSpace(got), ":"+port) {
		t.Errorf("still on the taken port: %s", got)
	}
	if o := f.sh("git status --porcelain && echo ok"); !strings.Contains(o, "ok") {
		t.Errorf("shell after reopen: %s", o)
	}
}
