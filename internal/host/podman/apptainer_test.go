package podman

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"strikecamp/internal/sandbox/relay"
)

// fakeApptainer puts an apptainer on PATH that logs its arguments and
// keeps instances in a file. Nothing real runs.
func fakeApptainer(t *testing.T) (logFile string) {
	t.Helper()
	dir := t.TempDir()
	logFile = filepath.Join(dir, "calls")
	inst := filepath.Join(dir, "instances")
	os.WriteFile(inst, nil, 0o600)
	script := `#!/bin/sh
printf '%s\n' "$*" >> ` + logFile + `
case "$1 $2" in
"instance list") printf '{"instances":['; sep=; while read n; do printf '%s{"instance":"%s"}' "$sep" "$n"; sep=,; done < ` + inst + `; echo ']}' ;;
"instance start") for a; do last=$a; done; echo "$last" >> ` + inst + ` ;;
"instance stop") grep -vx "$3" ` + inst + ` > ` + inst + `.n; mv ` + inst + `.n ` + inst + ` ;;
"pull --force") : > "$3" ;;
"version "*) echo 1.4.5 ;;
*) case "$1" in version) echo 1.4.5 ;; exec) echo exec-ok ;; esac ;;
esac
`
	os.WriteFile(filepath.Join(dir, "apptainer"), []byte(script), 0o755)
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	t.Setenv("APPTAINER_BIND", "/home")
	oldE, oldR, oldB := engine, appRoot, AppBinary
	engine, appRoot = EngineApptainer, filepath.Join(t.TempDir(), "apptainer")
	bin := filepath.Join(dir, "campbin")
	os.WriteFile(bin, []byte("binary"), 0o755)
	AppBinary = func() (string, error) { return bin, nil }
	t.Cleanup(func() { engine, appRoot, AppBinary = oldE, oldR, oldB })
	return logFile
}

func calls(t *testing.T, f string) string {
	b, _ := os.ReadFile(f)
	return string(b)
}

const testImg = "docker.io/library/x@sha256:" + "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func TestApptainerProject(t *testing.T) {
	log := fakeApptainer(t)
	ctx := context.Background()
	must := func(args ...string) string {
		t.Helper()
		out, err := Run(ctx, args...)
		if err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		return out
	}
	must("pull", "--quiet", testImg)
	if err := EnsureVolume(ctx, "camp-p-work", "p", RoleWork); err != nil {
		t.Fatal(err)
	}
	if err := EnsureInternalNetwork(ctx, "camp-p-net", "p"); err != nil {
		t.Fatal(err)
	}
	if err := EnsureEgressNetwork(ctx, "camp-p-egress", "p"); err != nil {
		t.Fatal(err)
	}
	if err := CheckOwned(ctx, Volume, "camp-p-work", "p"); err != nil {
		t.Fatal(err)
	}
	if CheckOwned(ctx, Volume, "camp-p-work", "other") == nil {
		t.Error("other project owns the volume")
	}
	if ok, _ := Exists(ctx, Container, "nope"); ok {
		t.Error("missing container exists")
	}
	lab := LabelArgs("p", RoleStaging)
	must(append(append([]string{"create", "--name", "camp-p-staging"}, lab...), append(Hardening,
		"--network", "camp-p-net", "--publish", "127.0.0.1::8080", "--read-only", "--cap-drop", "all",
		"--volume", "camp-p-work:/srv", "--env", "A=1", "--entrypoint", AppBinPath, testImg, "_staging-serve")...)...)
	must(append(append([]string{"create", "--name", "camp-p-proxy"}, LabelArgs("p", RoleProxy)...),
		"--network", "camp-p-egress", "--network", "camp-p-net", "--publish", "127.0.0.1::3128", "--read-only",
		"--entrypoint", AppBinPath, testImg, "_proxy-serve")...)
	must(append(append([]string{"create", "--name", "camp-p-shell"}, LabelArgs("p", RoleShell)...),
		"--network", "camp-p-net", "--hostname", "camp-p-shell", "--volume", "camp-p-work:/work",
		"--workdir", "/work", "--publish", "127.0.0.1:3000:3000", "--entrypoint", "sleep", testImg, "infinity")...)
	for _, c := range []string{"camp-p-staging", "camp-p-proxy", "camp-p-shell"} {
		must("start", c)
	}
	got := calls(t, log)
	starts := map[string]string{}
	for _, l := range strings.Split(got, "\n") {
		if strings.HasPrefix(l, "instance start") {
			f := strings.Fields(l)
			starts[f[len(f)-1]] = l
		}
	}
	for name, l := range starts {
		for _, want := range []string{"--containall", "--cleanenv", "--no-mount hostfs,bind-paths,cwd", relay.NetDir, "/etc/hosts:ro", AppBinPath + ":ro"} {
			if !strings.Contains(l, want) {
				t.Errorf("%s start lacks %q:\n%s", name, want, l)
			}
		}
		if strings.Contains(l, homePath()+":"+homePath()) || strings.Contains(l, " /home:") {
			t.Errorf("%s gets a host home: %s", name, l)
		}
	}
	if !strings.Contains(starts["camp-p-staging"], "--network none") || !strings.Contains(starts["camp-p-shell"], "--network none") {
		t.Error("internal containers have a network")
	}
	if strings.Contains(starts["camp-p-proxy"], "--network none") || !strings.Contains(starts["camp-p-proxy"], relay.EnvListen+"=camp-p-proxy") {
		t.Errorf("proxy: %s", starts["camp-p-proxy"])
	}
	if strings.Contains(starts["camp-p-staging"], "--writable-tmpfs") || !strings.Contains(starts["camp-p-shell"], "--writable-tmpfs") {
		t.Error("read-only flags wrong")
	}
	if !strings.Contains(got, "exec --cleanenv") || !strings.Contains(got, AppBinPath+" _staging-serve") {
		t.Errorf("servers not launched:\n%s", got)
	}
	// The shell reaches staging and the proxy at their loopback addresses.
	hosts, _ := os.ReadFile(filepath.Join(containerDir("camp-p-shell"), "hosts"))
	if !strings.Contains(string(hosts), "camp-p-staging") || !strings.Contains(string(hosts), "camp-p-proxy") {
		t.Errorf("hosts:\n%s", hosts)
	}
	if !strings.Contains(got, relay.EnvNetMap+"=") || !strings.Contains(got, "camp-p-proxy-3128.sock") {
		t.Errorf("shell relay routes missing:\n%s", got)
	}
	if ip := strings.TrimSpace(must("container", "inspect", "--format", `{{(index .NetworkSettings.Networks "camp-p-net").IPAddress}}`, "camp-p-proxy")); !strings.HasPrefix(ip, "127.0.0.") {
		t.Errorf("proxy ip %q", ip)
	}
	if v := strings.TrimSpace(must("container", "inspect", "--format", "{{json .Mounts}}\n{{json .Config.Env}}", "camp-p-staging")); !strings.Contains(v, `"Destination":"/srv"`) || !strings.Contains(v, `"A=1"`) {
		t.Errorf("inspect: %s", v)
	}
	if err := Verify(ctx, "camp-p-staging", testImg, map[string]string{"/srv": "camp-p-work"}, []string{"A=1"}); err != nil {
		t.Error(err)
	}
	// A published port is a relay on 127.0.0.1 in this process.
	addr := strings.TrimSpace(must("port", "camp-p-staging", "8080/tcp"))
	if !strings.HasPrefix(addr, "127.0.0.1:") {
		t.Errorf("port %q", addr)
	}
	if owned, _ := ListOwned(ctx, Container, "p"); len(owned) != 3 {
		t.Errorf("owned %v", owned)
	}
	// Teardown: only labeled, and the network goes once it's empty.
	for _, k := range Kinds {
		names, _ := ListOwned(ctx, k, "p")
		for _, n := range names {
			if err := Remove(ctx, k, n, "p"); err != nil {
				t.Errorf("remove %s %s: %v", k, n, err)
			}
		}
	}
	if left, _ := ListManaged(ctx, Network); len(left) != 0 {
		t.Errorf("left %v", left)
	}
	if !strings.Contains(calls(t, log), "instance stop camp-p-shell") {
		t.Error("instance not stopped")
	}
}

func TestApptainerRefusesWhatItCantIsolate(t *testing.T) {
	fakeApptainer(t)
	ctx := context.Background()
	for _, args := range [][]string{
		{"build", "--network", "none", "."},
		{"run", "--detach", "--rm", "--name", "a", "--network", "camp-p-net", testImg},
		{"create", "--name", "s", "--network-alias", "db", testImg},
		{"create", "--name", "m", "--mount", "type=volume,source=v,destination=/x,subpath=repo/a", testImg},
		{"create", "--name", "h", "--volume", "/home/me:/x", testImg},
		{"cp", "f", "x:/y"},
	} {
		if _, err := Run(ctx, args...); err == nil {
			t.Errorf("%v accepted", args)
		}
	}
	if Supported("build") {
		t.Error("builds supported")
	}
}

func TestApptainerCheckContainerIsOffline(t *testing.T) {
	log := fakeApptainer(t)
	ctx := context.Background()
	Run(ctx, "pull", testImg)
	EnsureVolume(ctx, "camp-p-work", "p", RoleWork)
	if _, err := Run(ctx, "run", "--rm", "--network", "none", "--read-only", "--volume", "camp-p-work:/v:ro",
		"--entrypoint", "sh", testImg, "-c", "echo hi"); err != nil {
		t.Fatal(err)
	}
	got := calls(t, log)
	if !strings.Contains(got, "--network none") || !strings.Contains(got, "camp-p-work:/v:ro") || !strings.Contains(got, "--no-home") {
		t.Errorf("check run:\n%s", got)
	}
}

func TestApptainerEnvDropsHostSettings(t *testing.T) {
	t.Setenv("APPTAINERENV_SECRET", "x")
	t.Setenv("SINGULARITY_BIND", "/home")
	for _, kv := range appEnv() {
		if strings.HasPrefix(kv, "APPTAINER") || strings.HasPrefix(kv, "SINGULARITY") {
			t.Errorf("kept %s", kv)
		}
	}
}

func TestSplitRef(t *testing.T) {
	for in, want := range map[string]string{
		"fedora:45": "registry-1.docker.io library/fedora 45",
		"mcr.microsoft.com/devcontainers/base:ubuntu": "mcr.microsoft.com devcontainers/base ubuntu",
		"quay.io/toolbx/arch-toolbox":                 "quay.io toolbx/arch-toolbox latest",
		"localhost:5000/a/b:c":                        "localhost:5000 a/b c",
	} {
		h, r, tag, err := splitRef(in)
		if err != nil || h+" "+r+" "+tag != want {
			t.Errorf("%s: %s %s %s %v", in, h, r, tag, err)
		}
	}
	c := parseChallenge(`Bearer realm="https://auth.docker.io/token",service="registry.docker.io",scope="repository:library/fedora:pull"`)
	if c["realm"] != "https://auth.docker.io/token" || c["scope"] != "repository:library/fedora:pull" {
		t.Errorf("%v", c)
	}
}
