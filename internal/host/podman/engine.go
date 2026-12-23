package podman

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	osexec "os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strikecamp/internal/sandbox/relay"
	"strings"
	"sync"
	"time"

	"strikecamp/internal/host/run"
)

// Engines camp can drive. camp's calls are written for Podman; for Docker
// they're translated (translate) and run against a rootless daemon only.
const (
	EnginePodman = "podman"
	EngineDocker = "docker"
)

var (
	engine       = EnginePodman
	dockerConfig string // a camp-private client config folder
	rootlessOnce sync.Once
	rootlessErr  error
)

// SetEngine picks the engine (STRIKECAMP_ENGINE wins over the profile's).
// stateDir is camp's state folder: Docker gets an empty client config of
// camp's own there (so ~/.docker/config.json, with proxies it would inject
// into containers and credential helpers, never applies); Apptainer keeps
// camp's records of containers, volumes and networks there.
func SetEngine(name, stateDir string) error {
	if e := os.Getenv("STRIKECAMP_ENGINE"); e != "" {
		name = e
	}
	switch name {
	case "", EnginePodman:
		engine = EnginePodman
	case EngineDocker, EngineApptainer:
		if remote {
			return fmt.Errorf("on macOS camp runs on Podman (its own podman machine); %s isn't supported there", name)
		}
	}
	switch name {
	case "", EnginePodman:
	case EngineDocker:
		engine, dockerConfig = EngineDocker, filepath.Join(stateDir, "docker-config")
	case EngineApptainer:
		engine, appRoot = EngineApptainer, filepath.Join(stateDir, "apptainer")
	default:
		return fmt.Errorf("unknown engine %q (podman, docker or apptainer)", name)
	}
	return nil
}

// Engine is the engine in use.
func Engine() string { return engine }

// spec is how to run the engine with args.
func spec(args []string, stdin io.Reader) run.Spec {
	if engine == EnginePodman {
		if remote {
			return run.Spec{Name: "podman", Args: append(GlobalArgs(), remoteArgs(args)...), Env: dropRemoteEnv(), Stdin: stdin}
		}
		return run.Spec{Name: "podman", Args: append(GlobalArgs(), args...), Stdin: stdin}
	}
	return run.Spec{Name: "docker", Args: args, Env: dockerEnv(len(args) > 0 && args[0] == "build"), Stdin: stdin}
}

// dockerEnv is the host's environment for the docker CLI, pointed at the
// rootless daemon and camp's own client config.
func dockerEnv(build bool) []string {
	var env []string
	host := ""
	for _, kv := range os.Environ() {
		k, v, _ := strings.Cut(kv, "=")
		switch k {
		case "DOCKER_CONFIG", "DOCKER_CONTEXT", "DOCKER_BUILDKIT":
			continue
		case "DOCKER_HOST":
			host = v
			continue
		}
		env = append(env, kv)
	}
	if host == "" {
		host = "unix://" + os.Getenv("XDG_RUNTIME_DIR") + "/docker.sock"
	}
	env = append(env, "DOCKER_HOST="+host)
	if dockerConfig != "" {
		os.MkdirAll(dockerConfig, 0o700)
		env = append(env, "DOCKER_CONFIG="+dockerConfig)
	}
	if build {
		// BuildKit can't put a build on a custom network; the classic
		// builder can, so builds still reach only the proxy.
		env = append(env, "DOCKER_BUILDKIT=0")
	}
	return env
}

// ErrRootful: camp won't drive a Docker daemon that runs as root.
var ErrRootful = errors.New("camp needs rootless Docker: this daemon runs as root (root in a container would be root on your machine). " +
	"Set up rootless Docker with dockerd-rootless-setuptool.sh install, or use Podman")

// checkRootless asks the daemon once per process whether it's rootless.
func checkRootless(ctx context.Context) error {
	rootlessOnce.Do(func() {
		out, _, err := run.Run(ctx, spec([]string{"info", "--format", "{{json .SecurityOptions}}"}, nil))
		if err != nil {
			rootlessErr = err
			return
		}
		var opts []string
		if err := json.Unmarshal(bytes.TrimSpace(out), &opts); err != nil {
			rootlessErr = fmt.Errorf("docker info: %w", err)
			return
		}
		rootless := false
		for _, o := range opts {
			rootless = rootless || o == "name=rootless"
		}
		if !rootless {
			rootlessErr = ErrRootful
			return
		}
		rootlessErr = checkPortDriver(ctx)
	})
	return rootlessErr
}

// ErrPortDriver: this rootless Docker publishes ports on every address.
var ErrPortDriver = errors.New("camp needs rootless Docker's builtin port driver: with the current one (pasta's), a port published " +
	"on 127.0.0.1 is reachable from your network too (rule 6). Install slirp4netns and run systemctl --user restart docker: " +
	"rootless Docker then uses slirp4netns with the builtin driver, which keeps ports on 127.0.0.1")

// checkPortDriver asks RootlessKit's API which port driver it runs. Only
// "builtin" honors the 127.0.0.1 in a published port; pasta's "implicit"
// driver listens on every address. Unknown means refuse.
func checkPortDriver(ctx context.Context) error {
	sock := filepath.Join(os.Getenv("XDG_RUNTIME_DIR"), "dockerd-rootless", "api.sock")
	c := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", sock)
		}}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://rootlesskit/v1/info", nil)
	if err != nil {
		return err
	}
	resp, err := c.Do(req)
	if err != nil {
		return fmt.Errorf("can't check rootless Docker's port driver (%s): %w", sock, err)
	}
	defer resp.Body.Close()
	var info struct {
		PortDriver *struct{ Driver string } `json:"portDriver"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&info); err != nil {
		return fmt.Errorf("rootlesskit info: %w", err)
	}
	if info.PortDriver == nil || info.PortDriver.Driver != "builtin" {
		return ErrPortDriver
	}
	return nil
}

// checkLoopbackOnly: after starting a container with published ports, no
// listening socket on the host for those ports may be on anything but
// loopback. A failure stops the container.
func checkLoopbackOnly(ctx context.Context, name string) error {
	out, _, err := run.Run(ctx, spec([]string{"port", name}, nil))
	if err != nil || strings.TrimSpace(string(out)) == "" {
		return nil // nothing published
	}
	ports := map[int]bool{}
	for _, l := range strings.Split(string(out), "\n") {
		_, addr, ok := strings.Cut(l, " -> ")
		if !ok {
			continue
		}
		if _, p, err := net.SplitHostPort(strings.TrimSpace(addr)); err == nil {
			if n, err := strconv.Atoi(p); err == nil {
				ports[n] = true
			}
		}
	}
	bad, err := openBeyondLoopback(ports)
	if err == nil && len(bad) == 0 {
		return nil
	}
	run.Run(context.WithoutCancel(ctx), spec([]string{"stop", name}, nil))
	if err != nil {
		return fmt.Errorf("can't check where %s's ports listen, so it was stopped: %w", name, err)
	}
	return fmt.Errorf("%s's ports listen beyond 127.0.0.1 (%s), so it was stopped: %w", name, strings.Join(bad, ", "), ErrPortDriver)
}

// openBeyondLoopback lists listening sockets on ports whose address isn't
// loopback, from /proc/net/tcp and tcp6.
func openBeyondLoopback(ports map[int]bool) ([]string, error) {
	var bad []string
	for _, f := range []string{"/proc/net/tcp", "/proc/net/tcp6"} {
		data, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		bad = append(bad, parseListeners(string(data), ports)...)
	}
	return bad, nil
}

// parseListeners reads /proc/net/tcp lines: "sl local rem st ...", local
// as hex IP:port, state 0A is LISTEN.
func parseListeners(table string, ports map[int]bool) []string {
	var bad []string
	for _, l := range strings.Split(table, "\n")[1:] {
		f := strings.Fields(l)
		if len(f) < 4 || f[3] != "0A" {
			continue
		}
		ipHex, portHex, ok := strings.Cut(f[1], ":")
		if !ok {
			continue
		}
		port, err := strconv.ParseInt(portHex, 16, 32)
		if err != nil || !ports[int(port)] {
			continue
		}
		ip := hexIP(ipHex)
		if ip == nil || !ip.IsLoopback() {
			bad = append(bad, fmt.Sprintf("%v:%d", ip, port))
		}
	}
	return bad
}

// hexIP decodes /proc/net/tcp's address: 32-bit words in host (little
// endian) order.
func hexIP(h string) net.IP {
	b, err := hex.DecodeString(h)
	if err != nil || len(b) != 4 && len(b) != 16 {
		return nil
	}
	ip := make(net.IP, len(b))
	for i := 0; i < len(b); i += 4 {
		ip[i], ip[i+1], ip[i+2], ip[i+3] = b[i+3], b[i+2], b[i+1], b[i]
	}
	return ip
}

// exec runs the engine: Podman as is; Docker translated, after the
// rootless check, with your passwd entry added to containers that would
// have had Podman's keep-id.
func exec(ctx context.Context, stdin io.Reader, args []string) (string, error) {
	if engine == EnginePodman {
		if remote {
			if err := ensureMachine(ctx); err != nil {
				return "", err
			}
		}
		out, _, err := run.Run(ctx, spec(args, stdin))
		if err == nil && remote && len(args) > 1 && args[0] == "start" {
			err = checkPortsReachable(ctx, args[len(args)-1])
		}
		return string(out), err
	}
	if engine == EngineApptainer {
		return execApptainer(ctx, stdin, args)
	}
	if err := checkRootless(ctx); err != nil {
		return "", err
	}
	var err error
	targs, passwd := translate(args)
	var relayed []string
	if targs[0] == "create" {
		if targs, relayed, err = stripPublish(ctx, targs); err != nil {
			return "", err
		}
	}
	if targs[0] == "port" && len(targs) > 1 && hasRelay(ctx, targs[1]) {
		targs = slices.Clone(targs)
		targs[1] += relaySuffix // the relay publishes the ports
	}
	out, _, err := run.Run(ctx, spec(targs, stdin))
	if err == nil && len(targs) > 3 && targs[0] == "image" && targs[1] == "inspect" && strings.Contains(strings.Join(targs, " "), ".RepoDigests") {
		out = []byte(fullDigestNames(string(out)))
	}
	if err == nil && len(relayed) > 0 {
		err = createRelay(ctx, targs, relayed)
	}
	if err == nil && (targs[0] == "start" || targs[0] == "stop" || targs[0] == "rm") {
		err = followRelay(ctx, targs)
	}
	if err == nil && targs[0] == "start" {
		name := targs[len(targs)-1]
		if hasRelay(ctx, name) {
			name += relaySuffix
		}
		err = checkLoopbackOnly(ctx, name)
	}
	if err == nil && passwd != "" {
		if name := createdName(targs); name != "" {
			if perr := addPasswd(ctx, name, passwd); perr != nil {
				return string(out), fmt.Errorf("add your user to %s: %w", name, perr)
			}
		}
	}
	return string(out), err
}

// translate turns a Podman command line into Docker's. It returns the
// passwd entry of a --passwd-entry it replaced with --user.
func translate(args []string) ([]string, string) {
	if len(args) == 0 {
		return args, ""
	}
	sub := args[0]
	if (sub == "container" || sub == "image" || sub == "volume" || sub == "network") && len(args) > 1 {
		sub += " " + args[1]
	}
	var out []string
	passwd := ""
	for i := 0; i < len(args); i++ {
		a := args[i]
		next := func() string {
			if i+1 < len(args) {
				i++
				return args[i]
			}
			return ""
		}
		switch {
		case a == "--env-host=false", a == "--http-proxy=false", a == "--layers=false", a == "--layers=true", a == "--pull=never" && sub == "build":
			continue
		case a == "--userns":
			if v := next(); v != "keep-id" {
				out = append(out, a, v)
			}
			continue
		case a == "--passwd-entry":
			passwd = next()
			if f := strings.Split(passwd, ":"); len(f) >= 4 {
				out = append(out, "--user", f[2]+":"+f[3])
			}
			continue
		case a == "--time" && sub == "rm":
			next()
			continue
		case a == "--mount" && i+1 < len(args):
			out = append(out, a, strings.Replace(next(), ",subpath=", ",volume-subpath=", 1))
			continue
		case a == "exists" && i == 1:
			out = append(out, "inspect") // exit status 1 when missing, as exists
			continue
		case a == "--format" && i+1 < len(args):
			out = append(out, a, dockerFormat(sub, next()))
			continue
		}
		out = append(out, a)
	}
	return out, passwd
}

// dockerFormat rewrites the inspect templates whose fields differ.
func dockerFormat(sub, f string) string {
	switch sub {
	case "container inspect":
		return strings.ReplaceAll(f, "{{.ImageName}}", "{{.Config.Image}}")
	case "image inspect":
		if !strings.Contains(f, ".Config.Labels") {
			f = strings.ReplaceAll(f, ".Labels", ".Config.Labels")
		}
		return f
	case "network inspect":
		return strings.ReplaceAll(f, "{{range .Subnets}}", "{{range .IPAM.Config}}")
	}
	return f
}

// createdName is the --name of a create or run command.
func createdName(args []string) string {
	if len(args) == 0 || args[0] != "create" && args[0] != "run" {
		return ""
	}
	for i, a := range args {
		if a == "--name" && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}

// addPasswd adds entry (name:x:uid:gid:gecos:home:shell) and its group to
// a created container's /etc/passwd and /etc/group, as Podman's keep-id
// does. Docker copies files out of and into a container that hasn't
// started.
func addPasswd(ctx context.Context, name, entry string) error {
	f := strings.Split(entry, ":")
	if len(f) != 7 {
		return fmt.Errorf("bad passwd entry %q", entry)
	}
	user, uid, gid := f[0], f[2], f[3]
	for _, n := range []string{uid, gid} {
		if _, err := strconv.Atoi(n); err != nil {
			return fmt.Errorf("bad id %q", n)
		}
	}
	var tb bytes.Buffer
	tw := tar.NewWriter(&tb)
	for _, file := range []struct{ path, line, key string }{
		{"passwd", user + ":x:" + uid + ":" + gid + ":" + f[4] + ":" + f[5] + ":" + f[6], uid},
		{"group", user + ":x:" + gid + ":", gid},
		// sudo's PAM account check needs one (a locked password: sudo is
		// passwordless, nothing logs in with it).
		{"shadow", user + ":!::0:99999:7:::", user},
	} {
		cur, mode, err := readFileFrom(ctx, name, "/etc/"+file.path)
		if file.path == "shadow" && err != nil {
			continue // an image without shadow passwords
		}
		if err != nil {
			return err
		}
		if !hasEntry(cur, user, file.key) {
			if len(cur) > 0 && cur[len(cur)-1] != '\n' {
				cur = append(cur, '\n')
			}
			cur = append(cur, file.line+"\n"...)
		}
		tw.WriteHeader(&tar.Header{Name: file.path, Mode: mode, Size: int64(len(cur)), Typeflag: tar.TypeReg})
		tw.Write(cur)
	}
	tw.Close()
	_, _, err := run.Run(ctx, spec([]string{"cp", "-", name + ":/etc"}, &tb))
	return err
}

// hasEntry: a line already has this name or id (shadow: name only).
func hasEntry(file []byte, name, id string) bool {
	for _, l := range strings.Split(string(file), "\n") {
		f := strings.Split(l, ":")
		if len(f) >= 2 && f[0] == name || len(f) >= 3 && f[2] == id && id != name {
			return true
		}
	}
	return false
}

// readFileFrom copies one file out of a container (a tar stream).
func readFileFrom(ctx context.Context, name, path string) ([]byte, int64, error) {
	out, _, err := run.Run(ctx, spec([]string{"cp", name + ":" + path, "-"}, nil))
	if err != nil {
		return nil, 0, err
	}
	tr := tar.NewReader(bytes.NewReader(out))
	h, err := tr.Next()
	if err != nil {
		return nil, 0, err
	}
	data, err := io.ReadAll(io.LimitReader(tr, 4<<20))
	return data, h.Mode, err
}

// BuildNetwork is a build's --network value: the anchor's namespace for
// Podman, the project's network by name for Docker's classic builder.
func BuildNetwork(netns, network string) string {
	if engine == EngineDocker {
		return network
	}
	return "ns:" + netns
}

// parseSize reads Docker's human sizes ("1.2GB", "512kB", "0B").
func parseSize(s string) int64 {
	s = strings.TrimSpace(s)
	if i := strings.Index(s, " "); i > 0 {
		s = s[:i]
	}
	units := []struct {
		suffix string
		mult   float64
	}{{"TB", 1e12}, {"GB", 1e9}, {"MB", 1e6}, {"kB", 1e3}, {"KB", 1e3}, {"B", 1}}
	for _, u := range units {
		if n, ok := strings.CutSuffix(s, u.suffix); ok {
			v, err := strconv.ParseFloat(n, 64)
			if err != nil {
				return 0
			}
			return int64(v * u.mult)
		}
	}
	return 0
}

// Command is an engine process to run by hand (an interactive shell, a
// streamed command): Podman-style args, translated for Docker after the
// rootless check.
func Command(ctx context.Context, args ...string) (*osexec.Cmd, error) {
	if engine == EngineApptainer {
		if len(args) == 0 || args[0] != "exec" {
			return nil, fmt.Errorf("%v is %w", args, ErrUnsupported)
		}
		appMu.Lock()
		defer appMu.Unlock()
		return appExecCmd(ctx, args[1:])
	}
	if engine == EngineDocker {
		if err := checkRootless(ctx); err != nil {
			return nil, err
		}
		args, _ = translate(args)
	}
	if remote {
		if err := ensureMachine(ctx); err != nil {
			return nil, err
		}
	}
	sp := spec(args, nil)
	cmd := osexec.CommandContext(ctx, sp.Name, sp.Args...)
	if sp.Env != nil {
		cmd.Env = sp.Env
	}
	return cmd, nil
}

// Describe checks the engine works for camp and says what it is, e.g.
// "rootless Podman 6.2.1". An error means camp can't use it.
func Describe(ctx context.Context) (string, error) {
	if engine == EngineApptainer {
		return describeApptainer(ctx)
	}
	if engine == EngineDocker {
		if err := checkRootless(ctx); err != nil {
			return "", err
		}
		out, _, err := run.Run(ctx, spec([]string{"version", "--format", "{{.Server.Version}}"}, nil))
		return "rootless Docker " + strings.TrimSpace(string(out)), err
	}
	if remote {
		if err := ensureMachine(ctx); err != nil {
			return "", err
		}
	}
	out, _, err := run.Run(ctx, spec([]string{"info", "--format", "{{.Host.Security.Rootless}} {{.Version.Version}}"}, nil))
	if err != nil {
		if remote {
			return "", fmt.Errorf("podman in camp's VM isn't answering: %w", err)
		}
		return "", errors.New("podman isn't working: install podman")
	}
	f := strings.Fields(string(out))
	if len(f) != 2 || f[0] != "true" {
		return "", errors.New("podman isn't rootless: run camp as your own user")
	}
	if remote {
		return "rootless Podman " + f[1] + " in camp's VM (" + MachineName + ", nothing from your Mac mounted)", nil
	}
	return "rootless Podman " + f[1], nil
}

// ServerImage is the image with camp's own binary at the servers' paths,
// for Docker, which can't copy files into a read-only container (flow
// builds it; see flow.ensureServerImage).
var ServerImage string

// ServerBin is camp's binary in ServerImage.
const ServerBin = "/camp-server"

// Port relays (Docker). Docker can't publish ports from an internal
// network, so a container on internal networks only gets its --publish
// flags moved to a relay container, <name>-pub: camp's own code, on those
// networks plus a publish network, forwarding each port to the same port
// on its one target. The target itself stays on the internal network.
const relaySuffix = "-pub"

// stripPublish removes --publish from a create whose networks are all
// internal and returns the specs it removed.
func stripPublish(ctx context.Context, args []string) ([]string, []string, error) {
	var nets, pubs []string
	for i := 0; i < len(args)-1; i++ {
		switch args[i] {
		case "--network":
			nets = append(nets, args[i+1])
		case "--publish":
			pubs = append(pubs, args[i+1])
		}
	}
	if len(pubs) == 0 || len(nets) == 0 {
		return args, nil, nil
	}
	for _, n := range nets {
		out, _, err := run.Run(ctx, spec([]string{"network", "inspect", "--format", "{{.Internal}}", n}, nil))
		if err != nil {
			return nil, nil, err
		}
		if strings.TrimSpace(string(out)) != "true" {
			return args, nil, nil // a normal network publishes by itself
		}
	}
	var out []string
	for i := 0; i < len(args); i++ {
		if args[i] == "--publish" && i+1 < len(args) {
			i++
			continue
		}
		out = append(out, args[i])
	}
	return out, pubs, nil
}

// createRelay makes <name>-pub for a container created from args.
func createRelay(ctx context.Context, args, pubs []string) error {
	if ServerImage == "" {
		return errors.New("no server image for the port relay")
	}
	name := createdName(args)
	var nets []string
	labels := map[string]string{}
	for i := 0; i < len(args)-1; i++ {
		switch args[i] {
		case "--network":
			nets = append(nets, args[i+1])
		case "--label":
			k, v, _ := strings.Cut(args[i+1], "=")
			labels[k] = v
		}
	}
	labels[LabelRole] = RoleRelay
	var largs []string
	for _, k := range slices.Sorted(maps.Keys(labels)) {
		largs = append(largs, "--label", k+"="+labels[k])
	}
	pubNet := nets[0] + relaySuffix
	if _, _, err := run.Run(ctx, spec([]string{"network", "inspect", pubNet}, nil)); err != nil {
		if _, _, err := run.Run(ctx, spec(append(append([]string{"network", "create"}, largs...), pubNet), nil)); err != nil {
			return fmt.Errorf("relay network: %w", err)
		}
	}
	var ports []string
	r := []string{"create", "--name", name + relaySuffix}
	r = append(r, largs...)
	r = append(r, "--security-opt", "no-new-privileges", "--pull", "never",
		"--read-only", "--cap-drop", "all", "--init", "--network", pubNet)
	for _, n := range nets {
		r = append(r, "--network", n)
	}
	for _, p := range pubs {
		r = append(r, "--publish", p)
		c := p[strings.LastIndex(p, ":")+1:]
		ports = append(ports, strings.TrimSuffix(c, "/tcp"))
	}
	r = append(r, "--env", relay.EnvTarget+"="+name, "--env", relay.EnvPorts+"="+strings.Join(ports, ","),
		"--entrypoint", ServerBin, ServerImage, "_relay-serve")
	if _, _, err := run.Run(ctx, spec(r, nil)); err != nil {
		run.Run(ctx, spec([]string{"rm", "--force", name}, nil))
		return fmt.Errorf("port relay for %s: %w", name, err)
	}
	return nil
}

// hasRelay: name has a port relay.
func hasRelay(ctx context.Context, name string) bool {
	if strings.HasSuffix(name, relaySuffix) {
		return false
	}
	_, _, err := run.Run(ctx, spec([]string{"container", "inspect", name + relaySuffix}, nil))
	return err == nil
}

// followRelay starts, stops or removes a container's relay with it.
func followRelay(ctx context.Context, args []string) error {
	name := args[len(args)-1]
	if !hasRelay(ctx, name) {
		return nil
	}
	a := slices.Clone(args)
	a[len(a)-1] = name + relaySuffix
	_, _, err := run.Run(ctx, spec(a, nil))
	return err
}

// fullDigestNames: Docker shortens Docker Hub names in RepoDigests
// ("buildpack-deps@sha256:…"); Podman, and camp, use the full name
// ("docker.io/library/buildpack-deps@sha256:…").
func fullDigestNames(jsonOut string) string {
	var ds []string
	if json.Unmarshal([]byte(strings.TrimSpace(jsonOut)), &ds) != nil {
		return jsonOut
	}
	for i, d := range ds {
		name, digest, ok := strings.Cut(d, "@")
		if !ok {
			continue
		}
		first, _, hasSlash := strings.Cut(name, "/")
		switch {
		case !hasSlash:
			name = "docker.io/library/" + name
		case !strings.ContainsAny(first, ".:") && first != "localhost":
			name = "docker.io/" + name
		}
		ds[i] = name + "@" + digest
	}
	b, _ := json.Marshal(ds)
	return string(b) + "\n"
}
