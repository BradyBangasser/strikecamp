package podman

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// fakeMachinePodman answers podman machine inspect from a file the test
// writes, and logs every call.
func fakeMachinePodman(t *testing.T, inspect string) (logFile, stateFile string) {
	t.Helper()
	dir := t.TempDir()
	logFile, stateFile = filepath.Join(dir, "calls"), filepath.Join(dir, "machine.json")
	if inspect != "" {
		os.WriteFile(stateFile, []byte(inspect), 0o600)
	}
	script := `#!/bin/sh
printf '%s|' "$@" >> ` + logFile + `; echo >> ` + logFile + `
case "$1 $2" in
"machine inspect") [ -f ` + stateFile + ` ] && cat ` + stateFile + ` && exit 0; echo "VM does not exist" >&2; exit 125 ;;
"machine init") echo '[{"Name":"strikecamp","State":"stopped","Rootful":false,"Mounts":[]}]' > ` + stateFile + ` ;;
esac
`
	os.WriteFile(filepath.Join(dir, "podman"), []byte(script), 0o755)
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	oldR, oldE := remote, engine
	remote, engine = true, EnginePodman
	machineOnce, machineErr = sync.Once{}, nil
	t.Cleanup(func() { remote, engine = oldR, oldE; machineOnce, machineErr = sync.Once{}, nil })
	return logFile, stateFile
}

func readCalls(f string) string { b, _ := os.ReadFile(f); return string(b) }

func TestMachineCreatedWithNothingMounted(t *testing.T) {
	log, _ := fakeMachinePodman(t, "")
	if err := ensureMachine(context.Background()); err != nil {
		t.Fatal(err)
	}
	calls := readCalls(log)
	if !strings.Contains(calls, "machine|init|strikecamp|--rootful=false|--volume||") {
		t.Errorf("init: %s", calls)
	}
	if !strings.Contains(calls, "machine|start|--quiet|strikecamp|") {
		t.Errorf("not started: %s", calls)
	}
}

func TestMachineWithMountsOrRootfulRefused(t *testing.T) {
	for _, m := range []string{
		`[{"Name":"strikecamp","State":"running","Rootful":false,"Mounts":[{"Source":"/Users/me","Target":"/Users/me"}]}]`,
		`[{"Name":"strikecamp","State":"running","Rootful":true,"Mounts":[]}]`,
	} {
		log, _ := fakeMachinePodman(t, m)
		if err := ensureMachine(context.Background()); err == nil {
			t.Errorf("accepted %s", m)
		}
		if c := readCalls(log); strings.Contains(c, "rm") || strings.Contains(c, "start") {
			t.Errorf("touched a VM camp didn't just make: %s", c)
		}
	}
}

func TestRemoteCommands(t *testing.T) {
	log, _ := fakeMachinePodman(t, `[{"Name":"strikecamp","State":"running","Rootful":false,"Mounts":[]}]`)
	t.Setenv("CONTAINER_HOST", "ssh://elsewhere")
	if _, err := Run(context.Background(), append([]string{"create"}, Hardening...)...); err != nil {
		t.Fatal(err)
	}
	calls := readCalls(log)
	if !strings.Contains(calls, "--connection|strikecamp|create|") || strings.Contains(calls, "--env-host") || strings.Contains(calls, "--default-mounts-file") {
		t.Errorf("remote args: %s", calls)
	}
	sp := spec([]string{"ps"}, nil)
	for _, kv := range sp.Env {
		if strings.HasPrefix(kv, "CONTAINER_HOST=") {
			t.Error("CONTAINER_HOST kept")
		}
	}
	if !strings.Contains(strings.Join(sp.Args, " "), "--connection strikecamp") {
		t.Errorf("%v", sp.Args)
	}
}

func TestReachableBeyondLoopback(t *testing.T) {
	addrs, _ := net.InterfaceAddrs()
	var lan string
	for _, a := range addrs {
		if ipn, ok := a.(*net.IPNet); ok && !ipn.IP.IsLoopback() && ipn.IP.To4() != nil {
			lan = ipn.IP.String()
		}
	}
	if lan == "" {
		t.Skip("no non-loopback address")
	}
	lo, _ := net.Listen("tcp", "127.0.0.1:0")
	defer lo.Close()
	all, _ := net.Listen("tcp", "0.0.0.0:0")
	defer all.Close()
	_, loPort, _ := net.SplitHostPort(lo.Addr().String())
	_, allPort, _ := net.SplitHostPort(all.Addr().String())
	if bad := reachableBeyondLoopback([]string{loPort}); len(bad) != 0 {
		t.Errorf("loopback port reported: %v", bad)
	}
	if bad := reachableBeyondLoopback([]string{allPort}); len(bad) == 0 {
		t.Error("port on every address not found")
	}
}
