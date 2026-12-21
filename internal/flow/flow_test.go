package flow

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"strikecamp/internal/config"
	"strikecamp/internal/host/project"
)

func TestContainerArgsHardened(t *testing.T) {
	p := &project.Project{Name: "x", Branch: "main", Image: project.DefaultImage,
		Allowlist: []string{"example.com"}, Ports: []int{3000, 8080}}
	svc := &config.Container{Name: "db", Ports: []config.Port{{Host: 5433, Container: 5432}},
		Mounts: []config.Mount{{Volume: "pgdata", Target: "/var/lib/pg"}, {RepoPath: "db/init", Target: "/init", ReadOnly: true}}}
	all := map[string][]string{
		"staging":       stagingArgs(p, strings.Repeat("a", 64)),
		"shell":         shellArgs(p, p.Image, &config.Container{Name: "dev", Env: map[string]string{"A": "1"}, Ports: []config.Port{{Host: 9000, Container: 9000}}}, []string{"db"}, nil),
		"shell-as-user": shellArgs(p, p.Image, &config.Container{Name: "dev"}, nil, &project.HostUser{Name: "me", UID: 1000, GID: 1000}),
		"service":       serviceArgs(p, p.Image, svc, []string{"db"}),
		"proxy":         proxyArgs(p, p.Allowlist),
		"anchor":        anchorArgs(p),
		"check":         checkArgs(p, map[string]string{p.WorkVolume(): "/work"}, "true"),
		"code":          codeArgs(p.Sidecar("code"), p.Image, &project.HostUser{Name: "me", UID: 1000, GID: 1000}, "CAMP_CODE_TOKEN=t", nil),
		"code-proxy":    proxyArgs(p.Sidecar("code"), p.Allowlist),
	}
	for name, a := range all {
		joined := strings.Join(a, " ")
		for _, want := range []string{"--env-host=false", "--http-proxy=false", "no-new-privileges", "--label strikecamp.managed=1"} {
			if name == "shell-as-user" && want == "no-new-privileges" {
				// Only the user's own dev shell may sudo.
				if strings.Contains(joined, want) || !strings.Contains(joined, "--userns keep-id --passwd-entry me:*:1000:1000::/home/me:/bin/bash") {
					t.Errorf("%s: %s", name, joined)
				}
				continue
			}
			if !strings.Contains(joined, want) {
				t.Errorf("%s: missing %q", name, want)
			}
		}
		for i, arg := range a {
			if arg == "--volume" || arg == "-v" {
				src := strings.SplitN(a[i+1], ":", 2)[0]
				if strings.HasPrefix(src, "/") || strings.HasPrefix(src, ".") {
					t.Errorf("%s: bind mount of host path %q", name, a[i+1])
				}
			}
			for _, bad := range []string{"--privileged", "--env-host", "--env-host=true", "--network=host", "-e", "--env-file"} {
				if arg == bad {
					t.Errorf("%s: forbidden flag %q", name, arg)
				}
			}
		}
		for i, arg := range a {
			if (arg == "--publish" || arg == "-p") && !strings.HasPrefix(a[i+1], "127.0.0.1:") {
				t.Errorf("%s: port not on 127.0.0.1: %s", name, a[i+1])
			}
		}
		// Only the proxies may join an egress network.
		if !strings.HasSuffix(name, "proxy") && (slices.Contains(a, p.EgressNetwork()) || slices.Contains(a, p.Sidecar("code").EgressNetwork())) {
			t.Errorf("%s: joins the egress network", name)
		}
	}
	if n := strings.Count(strings.Join(all["shell"], " "), "--publish 127.0.0.1:"); n != 3 {
		t.Errorf("shell publishes %d ports, want 3", n)
	}
	svcArgs := strings.Join(all["service"], " ")
	for _, want := range []string{"--network-alias db", "--publish 127.0.0.1:5433:5432",
		"--mount type=volume,source=camp-x-vol-pgdata,destination=/var/lib/pg",
		"--mount type=volume,source=camp-x-work,destination=/init,subpath=repo/db/init,ro=true",
		"--env HTTPS_PROXY=http://camp-x-proxy:3128", "--env NO_PROXY=camp-x-staging,localhost,127.0.0.1,db"} {
		if !strings.Contains(svcArgs, want) {
			t.Errorf("service args lack %q: %s", want, svcArgs)
		}
	}
	for _, name := range []string{"shell", "anchor", "staging", "service"} {
		if i := slices.Index(all[name], "--network"); i < 0 || all[name][i+1] != p.NetworkName() {
			t.Errorf("%s: not on the internal network", name)
		}
	}
	if !slices.Contains(all["proxy"], p.EgressNetwork()) || !slices.Contains(all["proxy"], p.NetworkName()) {
		t.Error("proxy must join both networks")
	}
	// The token itself never goes to the staging container, only its hash.
	if strings.Contains(strings.Join(all["staging"], " "), strings.Repeat("a", 64)) {
		t.Error("staging container receives the raw token")
	}
	check := strings.Join(all["check"], " ")
	for _, want := range []string{"--network none", "--read-only", "/work:ro", "--rm"} {
		if !strings.Contains(check, want) {
			t.Errorf("check container missing %q", want)
		}
	}
}

func TestBuildArgs(t *testing.T) {
	p := &project.Project{Name: "x"}
	b := &config.Build{Args: map[string]string{"V": "1"}, Target: "dev"}
	a := strings.Join(buildArgs(p, "/proc/1/ns/net", "10.0.0.2", "localhost/camp-x:abc", "/tmp/d/Dockerfile", "/tmp/d/context", b), " ")
	for _, want := range []string{"--network ns:/proc/1/ns/net", "--http-proxy=false", "--pull=never", "--no-cache",
		"--layers=false", "--build-arg HTTPS_PROXY=http://10.0.0.2:3128", "--label strikecamp.project=x",
		"--build-arg V=1", "--target dev", "--file /tmp/d/Dockerfile"} {
		if !strings.Contains(a, want) {
			t.Errorf("build args missing %q: %s", want, a)
		}
	}
}

func TestExtractSkipsSymlinks(t *testing.T) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	tw.WriteHeader(&tar.Header{Name: "link", Typeflag: tar.TypeSymlink, Linkname: "/etc"})
	tw.WriteHeader(&tar.Header{Name: "link/passwd", Typeflag: tar.TypeReg, Size: 1, Mode: 0o644})
	tw.Write([]byte("x"))
	tw.WriteHeader(&tar.Header{Name: "ok/file", Typeflag: tar.TypeReg, Size: 2, Mode: 0o755})
	tw.Write([]byte("hi"))
	tw.Close()
	dir := t.TempDir()
	if err := extract(buf.Bytes(), dir); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Lstat(filepath.Join(dir, "link")); err != nil || !fi.IsDir() {
		t.Fatalf("symlink was created or followed: %v %v", fi, err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "ok/file")); string(b) != "hi" {
		t.Fatal("regular file missing")
	}
	var bad bytes.Buffer
	tw = tar.NewWriter(&bad)
	tw.WriteHeader(&tar.Header{Name: "../escape", Typeflag: tar.TypeReg, Size: 0})
	tw.Close()
	if extract(bad.Bytes(), t.TempDir()) == nil {
		t.Error("extracted ../escape")
	}
}

// The VS Code sidecar has its own container, proxy and networks, named so
// no project can collide with them, labeled as the project's own; it
// shares only the project's work volume, and uses its own proxy.
func TestCodeSidecar(t *testing.T) {
	p := &project.Project{Name: "x", Branch: "main", Image: project.DefaultImage}
	c := p.Sidecar("code")
	names := []string{c.SidecarName(), c.ProxyName(), c.NetworkName(), c.EgressNetwork()}
	if strings.Join(names, " ") != "camp-x_code camp-x_code-proxy camp-x_code-net camp-x_code-egress" {
		t.Errorf("names %v", names)
	}
	for _, n := range names {
		if n == p.ShellName() || n == p.ProxyName() || n == p.NetworkName() || n == p.EgressNetwork() {
			t.Errorf("%s shared with the project", n)
		}
	}
	if c.WorkVolume() != p.WorkVolume() || c.Name != p.Name {
		t.Error("sidecar lost the project's volume or label")
	}
	a := strings.Join(codeArgs(c, p.Image, nil, "CAMP_CODE_TOKEN=t", []string{"rust-lang.rust-analyzer", "x.y;touch /tmp/p", "golang.go"}), " ")
	if !strings.Contains(a, "CAMP_CODE_EXTENSIONS=rust-lang.rust-analyzer golang.go") || strings.Contains(a, "touch") {
		t.Errorf("extensions not passed, or a bad ID got through:\n%s", a)
	}
	for _, want := range []string{"--network camp-x_code-net", "--publish 127.0.0.1::8000", "--volume camp-x-work:/work",
		"--label strikecamp.project=x", "--label strikecamp.role=code", "HTTPS_PROXY=http://camp-x_code-proxy:3128",
		"--connection-token-file", "--disable-workspace-trust"} {
		if !strings.Contains(a, want) {
			t.Errorf("code args lack %q:\n%s", want, a)
		}
	}
	if strings.Contains(a, "camp-x-proxy") || strings.Contains(a, "--network camp-x-net") {
		t.Error("sidecar uses the dev container's proxy or network")
	}
	for _, h := range vscodeHosts {
		if _, err := project.ExpandAllow([]string{h}); err != nil {
			t.Errorf("VS Code host %q isn't a valid allowlist entry: %v", h, err)
		}
	}
	// Each download in the VS Code stage is from a host its build allows.
	for _, u := range []string{vscodeServer["amd64"].URL} {
		host := strings.SplitN(strings.TrimPrefix(u, "https://"), "/", 2)[0]
		if !slices.Contains(vscodeBuildHosts, host) {
			t.Errorf("%s isn't on the VS Code build's allowlist", host)
		}
	}
}

func TestMachineSettings(t *testing.T) {
	theme := func(b []byte) any {
		var m map[string]any
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatalf("not JSON: %s", b)
		}
		return m["workbench.colorTheme"]
	}
	if got := theme(machineSettings(nil)); got != vscodeDefaultTheme {
		t.Errorf("no settings: theme %v", got)
	}
	if got := theme(machineSettings([]byte("// mine\n{ \"editor.fontSize\": 17, }"))); got != vscodeDefaultTheme {
		t.Errorf("JSONC settings: theme %v", got)
	}
	if got := theme(machineSettings([]byte(`{"workbench.colorTheme": "Solarized Light"}`))); got != "Solarized Light" {
		t.Errorf("own theme replaced: %v", got)
	}
	if got := theme(machineSettings([]byte(`{"window.autoDetectColorScheme": true}`))); got != nil {
		t.Errorf("follows the OS, but theme set: %v", got)
	}
	if got := string(machineSettings([]byte("{oops"))); got != "{oops" {
		t.Errorf("unparsable settings changed: %q", got)
	}
}
