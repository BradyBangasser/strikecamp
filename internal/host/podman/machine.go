package podman

// macOS: containers run in a Linux VM (podman machine). camp uses a VM of
// its own, "strikecamp", never your default one, because a default machine
// mounts your home folder (and ~/.config/containers) into the VM: a
// container that broke out into the VM would find them there. camp's VM
// mounts nothing and runs containers rootless; camp checks both on every
// run and refuses the VM if either changed. camp talks to it with
// --connection strikecamp, so your CONTAINER_HOST or default connection
// never applies.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"strikecamp/internal/host/project"
	"strikecamp/internal/host/run"
)

// MachineName is camp's VM.
const MachineName = "strikecamp"

// remote: camp's containers live in camp's VM (macOS).
var remote = runtime.GOOS == "darwin"

// Remote reports whether containers run in camp's VM.
func Remote() bool { return remote }

var (
	machineOnce sync.Once
	machineErr  error
)

type machineInfo struct {
	Name    string
	State   string
	Rootful bool
	Mounts  []struct{ Source, Target string }
}

// machine runs podman machine (never with --connection).
func machine(ctx context.Context, args ...string) (string, error) {
	out, _, err := run.Run(ctx, run.Spec{Name: "podman", Args: append([]string{"machine"}, args...), Timeout: 15 * time.Minute})
	return string(out), err
}

func inspectMachine(ctx context.Context) (*machineInfo, error) {
	out, err := machine(ctx, "inspect", MachineName)
	if err != nil {
		if strings.Contains(err.Error(), "does not exist") || strings.Contains(err.Error(), "no such") {
			return nil, ErrNotFound
		}
		return nil, err
	}
	var ms []machineInfo
	if err := json.Unmarshal([]byte(out), &ms); err != nil || len(ms) != 1 {
		return nil, fmt.Errorf("podman machine inspect %s: unexpected output", MachineName)
	}
	return &ms[0], nil
}

// checkMachine: nothing from your Mac in the VM, and rootless.
func checkMachine(m *machineInfo) error {
	if len(m.Mounts) > 0 {
		var ms []string
		for _, x := range m.Mounts {
			ms = append(ms, x.Source)
		}
		return fmt.Errorf("camp's VM %q mounts folders from your Mac (%s); camp needs a VM that mounts nothing. "+
			"Remove it with podman machine rm %s and camp makes a new one", MachineName, strings.Join(ms, ", "), MachineName)
	}
	if m.Rootful {
		return fmt.Errorf("camp's VM %q runs containers as root; set it back with podman machine set --rootful=false %s", MachineName, MachineName)
	}
	return nil
}

// Notice says what camp is doing with its VM (set by the CLI: stderr).
var Notice = func(string) {}

// ensureMachine creates camp's VM if needed, checks it and starts it.
func ensureMachine(ctx context.Context) error {
	machineOnce.Do(func() { machineErr = ensureMachineNow(ctx) })
	return machineErr
}

func ensureMachineNow(ctx context.Context) error {
	m, err := inspectMachine(ctx)
	if errors.Is(err, ErrNotFound) {
		Notice("Creating camp's Linux VM (" + MachineName + "), once: this downloads about 1 GB")
		// --volume "" replaces the default mounts ($HOME and more) with none.
		if _, err := machine(ctx, "init", MachineName, "--rootful=false", "--volume", ""); err != nil {
			return fmt.Errorf("create camp's VM: %w", err)
		}
		if m, err = inspectMachine(ctx); err != nil {
			return err
		}
		if err := checkMachine(m); err != nil {
			machine(ctx, "rm", "--force", MachineName) // ours, just made, and wrong
			return fmt.Errorf("podman made camp's VM with mounts despite --volume \"\"; removed it: %w", err)
		}
	} else if err != nil {
		return err
	}
	if err := checkMachine(m); err != nil {
		return err
	}
	if m.State != "running" {
		Notice("Starting camp's Linux VM (" + MachineName + ")")
		if _, err := machine(ctx, "start", "--quiet", MachineName); err != nil {
			return fmt.Errorf("start camp's VM: %w", err)
		}
	}
	return nil
}

// RemoveMachine deletes camp's VM (uninstall). It's camp's own: made by
// camp under its own name, holding only camp's containers and images.
func RemoveMachine(ctx context.Context) error {
	if _, err := inspectMachine(ctx); errors.Is(err, ErrNotFound) {
		return nil
	} else if err != nil {
		return err
	}
	machine(ctx, "stop", MachineName)
	_, err := machine(ctx, "rm", "--force", MachineName)
	return err
}

// machineIDs: the VM user's IDs, which keep-id gives you in containers.
func machineIDs() (int, int, bool) {
	out, _, err := run.Run(context.Background(), spec([]string{"info", "--format",
		"{{(index .Host.IDMappings.UIDMap 0).HostID}} {{(index .Host.IDMappings.GIDMap 0).HostID}}"}, nil))
	f := strings.Fields(string(out))
	if err != nil || len(f) != 2 {
		return 0, 0, false
	}
	u, e1 := strconv.Atoi(f[0])
	g, e2 := strconv.Atoi(f[1])
	return u, g, e1 == nil && e2 == nil && u > 0
}

func init() {
	if remote {
		project.EngineIDs = func() (int, int, bool) {
			if ensureMachine(context.Background()) != nil {
				return 0, 0, false
			}
			return machineIDs()
		}
	}
}

// remoteArgs drops what a remote podman refuses (--env-host can't be
// turned on remotely, so leaving it out changes nothing).
func remoteArgs(args []string) []string {
	var out []string
	for _, a := range args {
		if a == "--env-host=false" {
			continue
		}
		out = append(out, a)
	}
	return out
}

// checkPortsReachable (macOS): the VM's port forwarding must keep a
// 127.0.0.1 port on 127.0.0.1. camp tries each published port on every
// non-loopback address of this Mac; one that connects stops the container.
func checkPortsReachable(ctx context.Context, name string) error {
	out, _, err := run.Run(ctx, spec([]string{"port", name}, nil))
	if err != nil || strings.TrimSpace(string(out)) == "" {
		return nil
	}
	var ports []string
	for _, l := range strings.Split(string(out), "\n") {
		if _, addr, ok := strings.Cut(l, " -> "); ok {
			if _, p, err := net.SplitHostPort(strings.TrimSpace(addr)); err == nil {
				ports = append(ports, p)
			}
		}
	}
	if bad := reachableBeyondLoopback(ports); len(bad) > 0 {
		run.Run(context.WithoutCancel(ctx), spec([]string{"stop", name}, nil))
		return fmt.Errorf("%s's ports are reachable beyond 127.0.0.1 (%s), so it was stopped: the VM's port forwarding doesn't keep them on 127.0.0.1",
			name, strings.Join(bad, ", "))
	}
	return nil
}

// reachableBeyondLoopback dials each port on each non-loopback address.
func reachableBeyondLoopback(ports []string) []string {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return []string{"(can't list addresses: " + err.Error() + ")"}
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	var bad []string
	for _, a := range addrs {
		ipn, ok := a.(*net.IPNet)
		if !ok || ipn.IP.IsLoopback() || ipn.IP.IsLinkLocalUnicast() && ipn.IP.To4() == nil {
			continue
		}
		for _, p := range ports {
			wg.Add(1)
			go func(target string) {
				defer wg.Done()
				if c, err := net.DialTimeout("tcp", target, 500*time.Millisecond); err == nil {
					c.Close()
					mu.Lock()
					bad = append(bad, target)
					mu.Unlock()
				}
			}(net.JoinHostPort(ipn.IP.String(), p))
		}
	}
	wg.Wait()
	return bad
}

// dropRemoteEnv: CONTAINER_HOST and friends would point podman elsewhere;
// --connection already wins, this keeps it simple to reason about.
func dropRemoteEnv() []string {
	var env []string
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		switch k {
		case "CONTAINER_HOST", "CONTAINER_CONNECTION", "CONTAINER_SSHKEY", "CONTAINER_PASSPHRASE":
			continue
		}
		env = append(env, kv)
	}
	return env
}
