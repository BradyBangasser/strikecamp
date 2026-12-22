package podman

// The Apptainer engine (untested: Apptainer wasn't available where this
// was written). Apptainer has no daemon, labels, volumes or networks, so
// camp keeps them itself, as JSON records in its state folder, and runs
// each container as an Apptainer instance:
//
//   - always --containall --cleanenv, no host home, no system bind paths,
//     no current directory; a camp-private folder as $HOME
//   - containers on internal networks only get --network none; the
//     proxy (also on the egress network) uses the host's network but
//     listens only on a Unix socket
//   - containers reach each other through Unix sockets in a camp-private
//     folder (relay.NetDir in the container), via camp's own relay running
//     inside each container (camp _net-relay); names resolve to loopback
//     addresses through a generated /etc/hosts
//   - published ports are relays in the camp process on 127.0.0.1, so they
//     work only while a camp command runs
//   - volumes are folders in camp's state; images are SIF files pulled by
//     digest
//
// Not available: image builds (Apptainer builds always have the host's
// network), copying into containers, root in containers (no sudo), Compose
// services, the VS Code container and volume subpath mounts.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	osexec "os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"text/template"
	"time"

	"strikecamp/internal/host/run"
	"strikecamp/internal/sandbox/relay"
)

// EngineApptainer is the HPC engine.
const EngineApptainer = "apptainer"

// ErrUnsupported marks what Apptainer can't do.
var ErrUnsupported = errors.New("not available on Apptainer")

var appRoot string // camp's Apptainer state: <state>/apptainer

// Supported reports whether the engine can do feature: "build", "vscode",
// "services", "sudo" or "copy". Podman and Docker do all of them.
func Supported(feature string) bool {
	return engine != EngineApptainer
}

// record is a resource camp keeps for Apptainer.
type record struct {
	Kind   Kind              `json:"kind"`
	Name   string            `json:"name"`
	Labels map[string]string `json:"labels"`

	// container
	Image      string     `json:"image,omitempty"`
	Env        []string   `json:"env,omitempty"`
	Mounts     []appMount `json:"mounts,omitempty"`
	Networks   []string   `json:"networks,omitempty"`
	Publish    []string   `json:"publish,omitempty"`
	Hostname   string     `json:"hostname,omitempty"`
	Workdir    string     `json:"workdir,omitempty"`
	Entrypoint []string   `json:"entrypoint,omitempty"`
	Cmd        []string   `json:"cmd,omitempty"`
	ReadOnly   bool       `json:"read_only,omitempty"`
	Pids       []int      `json:"pids,omitempty"`

	// network
	Internal bool           `json:"internal,omitempty"`
	Members  map[string]int `json:"members,omitempty"` // container -> loopback index

	// image
	Refs        []string `json:"refs,omitempty"`
	RepoDigests []string `json:"repo_digests,omitempty"`
	SIF         string   `json:"sif,omitempty"`
}

type appMount struct {
	Type        string
	Name        string
	Source      string
	Destination string
	RO          bool `json:"ro,omitempty"`
}

var appMu sync.Mutex

func recordPath(kind Kind, name string) string {
	file := name
	if kind == Image || !validRecordName(name) {
		h := sha256.Sum256([]byte(name))
		file = hex.EncodeToString(h[:12])
	}
	return filepath.Join(appRoot, string(kind)+"s", file+".json")
}

func validRecordName(n string) bool {
	if n == "" || len(n) > 100 {
		return false
	}
	for _, c := range n {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.') {
			return false
		}
	}
	return n[0] != '.'
}

func loadRecord(kind Kind, name string) (*record, error) {
	data, err := os.ReadFile(recordPath(kind, name))
	if errors.Is(err, fs.ErrNotExist) && kind == Image {
		return findImage(name)
	}
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	var r record
	if err := json.Unmarshal(data, &r); err != nil {
		return nil, err
	}
	return &r, nil
}

// findImage looks an image up by any of its refs or digests.
func findImage(ref string) (*record, error) {
	all, err := allRecords(Image)
	if err != nil {
		return nil, err
	}
	for _, r := range all {
		if slices.Contains(r.Refs, ref) || slices.Contains(r.RepoDigests, ref) {
			return r, nil
		}
	}
	return nil, ErrNotFound
}

func saveRecord(r *record) error {
	p := recordPath(r.Kind, r.Name)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(r, "", " ")
	if err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

func allRecords(kind Kind) ([]*record, error) {
	entries, err := os.ReadDir(filepath.Join(appRoot, string(kind)+"s"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []*record
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(appRoot, string(kind)+"s", e.Name()))
		if err != nil {
			return nil, err
		}
		var r record
		if json.Unmarshal(data, &r) == nil {
			out = append(out, &r)
		}
	}
	slices.SortFunc(out, func(a, b *record) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

func volumeData(name string) string { return filepath.Join(appRoot, "volume-data", name) }
func containerDir(name string) string {
	return filepath.Join(appRoot, "container-data", name)
}

// sockDir is a network's socket folder, short enough for socket paths.
func sockDir(network string) string {
	h := sha256.Sum256([]byte(appRoot + "\x00" + network))
	base := os.Getenv("XDG_RUNTIME_DIR")
	if base == "" {
		base = os.TempDir()
	}
	return filepath.Join(base, "camp-net", hex.EncodeToString(h[:6]))
}

// apptainer runs the apptainer CLI with a clean environment.
func apptainer(ctx context.Context, stdin io.Reader, args ...string) (string, error) {
	out, _, err := run.Run(ctx, run.Spec{Name: "apptainer", Args: args, Env: appEnv(), Stdin: stdin})
	return string(out), err
}

// appEnv: no APPTAINERENV_* or SINGULARITYENV_* (they'd set container
// variables), no APPTAINER_BIND (host folders).
func appEnv() []string {
	var env []string
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(k, "APPTAINER") || strings.HasPrefix(k, "SINGULARITY") {
			continue
		}
		env = append(env, kv)
	}
	return env
}

// execApptainer handles one Podman-style command.
func execApptainer(ctx context.Context, stdin io.Reader, args []string) (string, error) {
	if len(args) == 0 {
		return "", errors.New("no command")
	}
	appMu.Lock()
	defer appMu.Unlock()
	sub := args[0]
	rest := args[1:]
	if (sub == "container" || sub == "image" || sub == "volume" || sub == "network") && len(rest) > 0 {
		switch rest[0] {
		case "inspect":
			return appInspect(Kind(sub), rest[1:])
		case "exists":
			if len(rest) < 2 {
				return "", errors.New("exists: no name")
			}
			if _, err := loadRecord(Kind(sub), rest[1]); err != nil {
				return "", &exitErr{1, err}
			}
			return "", nil
		case "rm":
			return "", appRemove(ctx, Kind(sub), rest[1:])
		case "ls":
			return appList(Kind(sub), rest[1:])
		case "create":
			return "", appCreateResource(Kind(sub), rest[1:])
		}
	}
	switch sub {
	case "ps":
		return appList(Container, rest)
	case "pull":
		return appPull(ctx, rest)
	case "create":
		return appCreate(rest)
	case "run":
		return appRun(ctx, stdin, rest)
	case "start":
		return "", appStart(ctx, lastArg(rest))
	case "stop", "rm":
		name := lastArg(rest)
		err := appStop(ctx, name)
		if sub == "rm" {
			err = errors.Join(err, appRemove(ctx, Container, []string{name}))
		}
		return "", err
	case "exec":
		cmd, err := appExecCmd(ctx, rest)
		if err != nil {
			return "", err
		}
		var out, errb bytes.Buffer
		cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, &out, &errb
		if err := cmd.Run(); err != nil {
			return out.String(), fmt.Errorf("%w: %s", err, strings.TrimSpace(errb.String()))
		}
		return out.String(), nil
	case "logs":
		return appLogs(rest)
	case "port":
		return appPort(rest)
	case "system":
		return appDiskUsage()
	case "build":
		return "", fmt.Errorf("image builds are %w (Apptainer builds always use the host's network)", ErrUnsupported)
	case "cp":
		return "", fmt.Errorf("copying into a container is %w", ErrUnsupported)
	}
	return "", fmt.Errorf("%s is %w", sub, ErrUnsupported)
}

// exitErr carries an exit status, like a failed process (Exists relies on
// status 1).
type exitErr struct {
	code int
	err  error
}

func (e *exitErr) Error() string { return e.err.Error() }
func (e *exitErr) ExitCode() int { return e.code }

func lastArg(a []string) string {
	if len(a) == 0 {
		return ""
	}
	return a[len(a)-1]
}

// valueFlags take a value in create, run and exec.
var valueFlags = map[string]bool{
	"--name": true, "--label": true, "--env": true, "-e": true, "--volume": true, "-v": true,
	"--mount": true, "--network": true, "--network-alias": true, "--publish": true, "-p": true,
	"--hostname": true, "--workdir": true, "-w": true, "--entrypoint": true, "--user": true, "-u": true,
	"--userns": true, "--passwd-entry": true, "--security-opt": true, "--pull": true, "--tmpfs": true,
	"--cap-drop": true, "--cap-add": true, "--dns-search": true, "--time": true, "--format": true,
	"--filter": true, "--tail": true,
}

type flagSet struct {
	vals map[string][]string
	pos  []string
}

func (f flagSet) last(k string) string {
	if v := f.vals[k]; len(v) > 0 {
		return v[len(v)-1]
	}
	return ""
}

// parseFlags reads flags up to the first positional argument (the image or
// container), after which everything is positional.
func parseFlags(args []string) flagSet {
	f := flagSet{vals: map[string][]string{}}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if len(f.pos) > 0 || !strings.HasPrefix(a, "-") {
			f.pos = append(f.pos, a)
			continue
		}
		if k, v, ok := strings.Cut(a, "="); ok && strings.HasPrefix(a, "--") {
			f.vals[k] = append(f.vals[k], v)
			continue
		}
		if valueFlags[a] && i+1 < len(args) {
			f.vals[a] = append(f.vals[a], args[i+1])
			i++
			continue
		}
		f.vals[a] = append(f.vals[a], "")
	}
	return f
}

func labelsOf(f flagSet) map[string]string {
	l := map[string]string{}
	for _, kv := range f.vals["--label"] {
		k, v, _ := strings.Cut(kv, "=")
		l[k] = v
	}
	return l
}

func appCreateResource(kind Kind, args []string) error {
	f := parseFlags(args)
	if len(f.pos) != 1 {
		return fmt.Errorf("%s create: want one name", kind)
	}
	name := f.pos[0]
	if !validRecordName(name) {
		return fmt.Errorf("bad name %q", name)
	}
	if _, err := loadRecord(kind, name); err == nil {
		return fmt.Errorf("%s %s already exists", kind, name)
	}
	r := &record{Kind: kind, Name: name, Labels: labelsOf(f)}
	switch kind {
	case Volume:
		if err := os.MkdirAll(volumeData(name), 0o700); err != nil {
			return err
		}
	case Network:
		_, r.Internal = f.vals["--internal"]
		r.Members = map[string]int{}
	default:
		return fmt.Errorf("%s create is %w", kind, ErrUnsupported)
	}
	return saveRecord(r)
}

// appCreate records a container.
func appCreate(args []string) (string, error) {
	r, err := containerRecord(args)
	if err != nil {
		return "", err
	}
	if _, err := loadRecord(Container, r.Name); err == nil {
		return "", fmt.Errorf("container %s already exists", r.Name)
	}
	if err := os.MkdirAll(filepath.Join(containerDir(r.Name), "home"), 0o700); err != nil {
		return "", err
	}
	for _, n := range r.Networks {
		nr, err := loadRecord(Network, n)
		if err != nil {
			return "", fmt.Errorf("network %s: %w", n, err)
		}
		if nr.Members == nil {
			nr.Members = map[string]int{}
		}
		if _, ok := nr.Members[r.Name]; !ok {
			used := map[int]bool{}
			for _, i := range nr.Members {
				used[i] = true
			}
			i := 2
			for used[i] {
				i++
			}
			if i > 250 {
				return "", errors.New("too many containers on " + n)
			}
			nr.Members[r.Name] = i
			if err := saveRecord(nr); err != nil {
				return "", err
			}
		}
	}
	return r.Name + "\n", saveRecord(r)
}

// containerRecord parses create/run arguments.
func containerRecord(args []string) (*record, error) {
	f := parseFlags(args)
	if len(f.pos) == 0 {
		return nil, errors.New("create: no image")
	}
	name := f.last("--name")
	if name == "" {
		name = fmt.Sprintf("camp-run-%d", time.Now().UnixNano())
	}
	if !validRecordName(name) {
		return nil, fmt.Errorf("bad container name %q", name)
	}
	if len(f.vals["--network-alias"]) > 0 {
		return nil, fmt.Errorf("Compose services are %w", ErrUnsupported)
	}
	r := &record{Kind: Container, Name: name, Labels: labelsOf(f), Image: f.pos[0], Cmd: f.pos[1:],
		Hostname: f.last("--hostname"), Workdir: f.last("--workdir")}
	if r.Workdir == "" {
		r.Workdir = f.last("-w")
	}
	_, r.ReadOnly = f.vals["--read-only"]
	r.Env = append(r.Env, f.vals["--env"]...)
	r.Env = append(r.Env, f.vals["-e"]...)
	r.Networks = f.vals["--network"]
	r.Publish = append(f.vals["--publish"], f.vals["-p"]...)
	if ep := f.last("--entrypoint"); ep != "" {
		if strings.HasPrefix(ep, "[") {
			if err := json.Unmarshal([]byte(ep), &r.Entrypoint); err != nil {
				return nil, fmt.Errorf("bad entrypoint %q", ep)
			}
		} else {
			r.Entrypoint = []string{ep}
		}
	}
	for _, v := range append(f.vals["--volume"], f.vals["-v"]...) {
		parts := strings.Split(v, ":")
		if len(parts) < 2 || strings.HasPrefix(parts[0], "/") {
			return nil, fmt.Errorf("volume %q: only named volumes", v)
		}
		r.Mounts = append(r.Mounts, appMount{Type: "volume", Name: parts[0], Destination: parts[1],
			RO: len(parts) > 2 && parts[2] == "ro"})
	}
	for _, m := range f.vals["--mount"] {
		am := appMount{Type: "volume"}
		for _, kv := range strings.Split(m, ",") {
			k, v, _ := strings.Cut(kv, "=")
			switch k {
			case "type":
				if v != "volume" {
					return nil, fmt.Errorf("mount %q: only volumes", m)
				}
			case "source":
				am.Name = v
			case "destination":
				am.Destination = v
			case "ro":
				am.RO = v == "true"
			case "subpath":
				return nil, fmt.Errorf("mounting part of a volume is %w", ErrUnsupported)
			}
		}
		r.Mounts = append(r.Mounts, am)
	}
	for i := range r.Mounts {
		if !validRecordName(r.Mounts[i].Name) || !strings.HasPrefix(r.Mounts[i].Destination, "/") {
			return nil, fmt.Errorf("bad mount %+v", r.Mounts[i])
		}
		r.Mounts[i].Source = volumeData(r.Mounts[i].Name)
	}
	return r, nil
}

// internalOnly: every network is internal (or none): no network at all.
func internalOnly(r *record) bool {
	for _, n := range r.Networks {
		if n == "none" {
			continue
		}
		nr, err := loadRecord(Network, n)
		if err != nil || !nr.Internal {
			return false
		}
	}
	return true
}

// projectNet is the internal network whose sockets the container shares.
func projectNet(r *record) string {
	for _, n := range r.Networks {
		if nr, err := loadRecord(Network, n); err == nil && nr.Internal {
			return n
		}
	}
	return ""
}

func containerPort(spec string) string {
	return strings.TrimSuffix(spec[strings.LastIndex(spec, ":")+1:], "/tcp")
}

// appSIF finds a pulled image's SIF file.
func appSIF(ref string) (string, error) {
	r, err := loadRecord(Image, ref)
	if err != nil {
		return "", fmt.Errorf("image %s isn't pulled: %w", ref, err)
	}
	return r.SIF, nil
}

// baseRunArgs are the isolation flags for every container.
func baseRunArgs(r *record, home string) []string {
	a := []string{"--containall", "--cleanenv", "--no-mount", "hostfs,bind-paths,cwd"}
	if home != "" {
		a = append(a, "--home", home+":"+homePath()) // a camp folder, never your home
	} else {
		a = append(a, "--no-home")
	}
	if internalOnly(r) {
		a = append(a, "--net", "--network", "none")
	}
	if !r.ReadOnly {
		a = append(a, "--writable-tmpfs")
	}
	if r.Hostname != "" {
		a = append(a, "--hostname", r.Hostname)
	}
	for _, m := range r.Mounts {
		b := m.Source + ":" + m.Destination
		if m.RO {
			b += ":ro"
		}
		a = append(a, "--bind", b)
	}
	return a
}

func homePath() string {
	if h, err := os.UserHomeDir(); err == nil {
		return h
	}
	return "/home/" + strconv.Itoa(os.Getuid())
}

// appStart starts a container's instance, its relay and its command.
func appStart(ctx context.Context, name string) error {
	r, err := loadRecord(Container, name)
	if err != nil {
		return err
	}
	if appRunning(ctx, r) {
		return nil
	}
	appStopLocked(ctx, r)
	sif, err := appSIF(r.Image)
	if err != nil {
		return err
	}
	dir := containerDir(name)
	a := append([]string{"instance", "start"}, baseRunArgs(r, filepath.Join(dir, "home"))...)
	pnet := projectNet(r)
	routes := []relay.Route{}
	env := slices.Clone(r.Env)
	if pnet != "" {
		sd := sockDir(pnet)
		if err := os.MkdirAll(sd, 0o700); err != nil {
			return err
		}
		hosts, rs, err := netConfig(r, pnet)
		if err != nil {
			return err
		}
		routes = rs
		hf := filepath.Join(dir, "hosts")
		if err := os.WriteFile(hf, []byte(hosts), 0o644); err != nil {
			return err
		}
		a = append(a, "--bind", sd+":"+relay.NetDir, "--bind", hf+":/etc/hosts:ro")
		if !internalOnly(r) {
			env = append(env, relay.EnvListen+"="+r.Name) // the proxy: sockets only
		}
	}
	bin, err := appBinary()
	if err != nil {
		return err
	}
	a = append(a, "--bind", bin+":"+AppBinPath+":ro")
	for _, kv := range env {
		a = append(a, "--env", kv)
	}
	if r.Workdir != "" {
		a = append(a, "--pwd", r.Workdir)
	}
	a = append(a, sif, name)
	if _, err := apptainer(ctx, nil, a...); err != nil {
		return err
	}
	var pids []int
	logf, err := os.OpenFile(filepath.Join(dir, "log"), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	defer logf.Close()
	launch := func(extraEnv []string, cmd ...string) error {
		x := []string{"exec", "--cleanenv"}
		for _, kv := range append(slices.Clone(env), extraEnv...) {
			x = append(x, "--env", kv)
		}
		if r.Workdir != "" {
			x = append(x, "--pwd", r.Workdir)
		}
		x = append(append(x, "instance://"+name), cmd...)
		c := osexec.Command("apptainer", x...)
		c.Env = appEnv()
		c.Stdout, c.Stderr = logf, logf
		c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if err := c.Start(); err != nil {
			return err
		}
		pids = append(pids, c.Process.Pid)
		go c.Wait()
		return nil
	}
	if pnet != "" && internalOnly(r) {
		if err := launch([]string{relay.EnvNetMap + "=" + relay.FormatRoutes(routes)}, AppBinPath, "_net-relay"); err != nil {
			return err
		}
	}
	main := append(slices.Clone(r.Entrypoint), r.Cmd...)
	if len(main) > 0 && !(main[0] == "sleep" && len(main) == 2 && main[1] == "infinity") {
		if main[0] == relayServerBin {
			main[0] = AppBinPath
		}
		if err := launch(nil, main...); err != nil {
			return err
		}
	}
	r.Pids = pids
	return saveRecord(r)
}

// AppBinPath is camp's binary in every container (a read-only copy).
const AppBinPath = "/run/camp-bin/camp"

// relayServerBin is the entrypoint flow gives camp's servers on Apptainer.
const relayServerBin = AppBinPath

// appBinary is a copy of camp's static binary in camp's state, bound
// read-only into containers (never the installed binary itself).
var AppBinary func() (string, error)

func appBinary() (string, error) {
	if AppBinary == nil {
		return "", errors.New("no camp binary for Apptainer containers")
	}
	src, err := AppBinary()
	if err != nil {
		return "", err
	}
	data, err := os.ReadFile(src)
	if err != nil {
		return "", err
	}
	h := sha256.Sum256(data)
	dst := filepath.Join(appRoot, "bin", hex.EncodeToString(h[:8]), "camp")
	if _, err := os.Stat(dst); err == nil {
		return dst, nil
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return "", err
	}
	if err := os.WriteFile(dst+".tmp", data, 0o555); err != nil {
		return "", err
	}
	return dst, os.Rename(dst+".tmp", dst)
}

// netConfig is a container's /etc/hosts and relay routes: every other
// member of its network at its own loopback address, its published ports
// out as sockets, and other members' published ports in.
func netConfig(r *record, network string) (string, []relay.Route, error) {
	nr, err := loadRecord(Network, network)
	if err != nil {
		return "", nil, err
	}
	var hosts strings.Builder
	hosts.WriteString("127.0.0.1\tlocalhost " + r.Hostname + "\n::1\tlocalhost\n")
	var routes []relay.Route
	for _, m := range slices.Sorted(mapKeys(nr.Members)) {
		if m == r.Name {
			continue
		}
		mr, err := loadRecord(Container, m)
		if err != nil {
			continue
		}
		ip := "127.0.0." + strconv.Itoa(nr.Members[m])
		names := m
		if mr.Hostname != "" && mr.Hostname != m {
			names += " " + mr.Hostname
		}
		hosts.WriteString(ip + "\t" + names + "\n")
		for _, p := range mr.Publish {
			cp := containerPort(p)
			routes = append(routes, relay.Route{From: "tcp:" + ip + ":" + cp, To: "unix:" + relay.NetDir + "/" + relay.SocketName(m, cp)})
		}
	}
	if internalOnly(r) {
		for _, p := range r.Publish {
			cp := containerPort(p)
			routes = append(routes, relay.Route{From: "unix:" + relay.NetDir + "/" + relay.SocketName(r.Name, cp), To: "tcp:127.0.0.1:" + cp})
		}
	}
	return hosts.String(), routes, nil
}

func mapKeys(m map[string]int) func(func(string) bool) {
	return func(yield func(string) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}

// appInstances lists running instance names.
func appInstances(ctx context.Context) (map[string]bool, error) {
	out, err := apptainer(ctx, nil, "instance", "list", "--json")
	if err != nil {
		return nil, err
	}
	var l struct {
		Instances []struct{ Instance string } `json:"instances"`
	}
	if err := json.Unmarshal([]byte(out), &l); err != nil {
		return nil, err
	}
	m := map[string]bool{}
	for _, i := range l.Instances {
		m[i.Instance] = true
	}
	return m, nil
}

// appRunning: the instance is up and the processes camp started in it are.
func appRunning(ctx context.Context, r *record) bool {
	inst, err := appInstances(ctx)
	if err != nil || !inst[r.Name] {
		return false
	}
	for _, pid := range r.Pids {
		if syscall.Kill(pid, 0) != nil {
			return false
		}
	}
	return true
}

func appStop(ctx context.Context, name string) error {
	r, err := loadRecord(Container, name)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	return appStopLocked(ctx, r)
}

func appStopLocked(ctx context.Context, r *record) error {
	for _, pid := range r.Pids {
		syscall.Kill(-pid, syscall.SIGTERM)
	}
	r.Pids = nil
	saveRecord(r)
	if inst, err := appInstances(ctx); err == nil && inst[r.Name] {
		_, err := apptainer(ctx, nil, "instance", "stop", r.Name)
		return err
	}
	return nil
}

// appRemove deletes resources (callers check labels first).
func appRemove(ctx context.Context, kind Kind, args []string) error {
	name := lastArg(args)
	r, err := loadRecord(kind, name)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	switch kind {
	case Container:
		if err := appStopLocked(ctx, r); err != nil {
			return err
		}
		for _, n := range r.Networks {
			if nr, err := loadRecord(Network, n); err == nil {
				delete(nr.Members, name)
				saveRecord(nr)
			}
		}
		if err := removeAll(containerDir(name)); err != nil {
			return err
		}
	case Volume:
		if err := removeAll(volumeData(name)); err != nil {
			return err
		}
	case Network:
		if len(r.Members) > 0 {
			return fmt.Errorf("network %s is in use", name)
		}
		os.RemoveAll(sockDir(name))
	case Image:
		if r.SIF != "" {
			os.Remove(r.SIF)
		}
		return os.Remove(recordPath(Image, r.Name))
	}
	return os.Remove(recordPath(kind, name))
}

// removeAll deletes a folder of container-written files, making read-only
// folders writable first (as their owner).
func removeAll(dir string) error {
	filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() && d.Type()&fs.ModeSymlink == 0 {
			os.Chmod(p, 0o700)
		}
		return nil
	})
	return os.RemoveAll(dir)
}

// appRun: done's check container (run --rm, no network) runs at once;
// detached runs (build anchors) aren't available.
func appRun(ctx context.Context, stdin io.Reader, args []string) (string, error) {
	f := parseFlags(args)
	if _, ok := f.vals["--detach"]; ok {
		return "", fmt.Errorf("image builds are %w", ErrUnsupported)
	}
	if f.last("--network") != "none" {
		return "", fmt.Errorf("run with a network is %w", ErrUnsupported)
	}
	r, err := containerRecord(args)
	if err != nil {
		return "", err
	}
	sif, err := appSIF(r.Image)
	if err != nil {
		return "", err
	}
	a := append([]string{"exec"}, baseRunArgs(r, "")...)
	for _, kv := range r.Env {
		a = append(a, "--env", kv)
	}
	if r.Workdir != "" {
		a = append(a, "--pwd", r.Workdir)
	}
	a = append(append(a, sif), append(slices.Clone(r.Entrypoint), r.Cmd...)...)
	return apptainer(ctx, stdin, a...)
}

// appExecCmd builds apptainer exec into a running container.
func appExecCmd(ctx context.Context, args []string) (*osexec.Cmd, error) {
	f := parseFlags(args)
	if len(f.pos) < 2 {
		return nil, errors.New("exec: want a container and a command")
	}
	name := f.pos[0]
	r, err := loadRecord(Container, name)
	if err != nil {
		return nil, err
	}
	if !appRunning(ctx, r) {
		if err := appStart(ctx, name); err != nil {
			return nil, err
		}
	}
	x := []string{"exec", "--cleanenv"}
	env := append(slices.Clone(r.Env), f.vals["--env"]...)
	env = append(env, f.vals["-e"]...)
	for _, kv := range env {
		x = append(x, "--env", kv)
	}
	wd := f.last("--workdir")
	if wd == "" {
		wd = f.last("-w")
	}
	if wd == "" {
		wd = r.Workdir
	}
	if wd != "" {
		x = append(x, "--pwd", wd)
	}
	x = append(append(x, "instance://"+name), f.pos[1:]...)
	_, tty := f.vals["-t"]
	if _, it := f.vals["-it"]; it {
		tty = true
	}
	var c *osexec.Cmd
	if tty {
		self, err := os.Executable()
		if err != nil {
			return nil, err
		}
		c = osexec.CommandContext(ctx, self, append([]string{"_pty", "--", "apptainer"}, x...)...)
	} else {
		c = osexec.CommandContext(ctx, "apptainer", x...)
	}
	c.Env = appEnv()
	return c, nil
}

func appLogs(args []string) (string, error) {
	f := parseFlags(args)
	if len(f.pos) != 1 {
		return "", errors.New("logs: want one container")
	}
	data, err := os.ReadFile(filepath.Join(containerDir(f.pos[0]), "log"))
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	lines := strings.SplitAfter(string(data), "\n")
	if n, err := strconv.Atoi(f.last("--tail")); err == nil && n < len(lines) {
		lines = lines[len(lines)-n-1:]
	}
	return strings.Join(lines, ""), nil
}

// Published ports: a relay in this camp process on 127.0.0.1, to the
// container port's socket.
var (
	portMu    sync.Mutex
	portRelay = map[string]string{} // container/port -> 127.0.0.1:host
)

func appPort(args []string) (string, error) {
	f := parseFlags(args)
	if len(f.pos) == 0 {
		return "", errors.New("port: no container")
	}
	r, err := loadRecord(Container, f.pos[0])
	if err != nil {
		return "", err
	}
	pnet := projectNet(r)
	if pnet == "" {
		return "", errors.New("no ports: container has no project network")
	}
	want := ""
	if len(f.pos) > 1 {
		want = strings.TrimSuffix(f.pos[1], "/tcp")
	}
	var out strings.Builder
	for _, p := range r.Publish {
		cp := containerPort(p)
		if want != "" && cp != want {
			continue
		}
		addr, err := hostRelay(r.Name, p, filepath.Join(sockDir(pnet), relay.SocketName(r.Name, cp)))
		if err != nil {
			return "", err
		}
		if want != "" {
			return addr + "\n", nil
		}
		out.WriteString(cp + "/tcp -> " + addr + "\n")
	}
	if want != "" {
		return "", fmt.Errorf("no public port '%s/tcp' published for %s", want, r.Name)
	}
	return out.String(), nil
}

func hostRelay(name, spec, sock string) (string, error) {
	portMu.Lock()
	defer portMu.Unlock()
	key := name + "/" + spec
	if a, ok := portRelay[key]; ok {
		return a, nil
	}
	parts := strings.Split(spec, ":")
	host := "0"
	if len(parts) == 3 && parts[1] != "" {
		host = parts[1]
	}
	ln, err := net.Listen("tcp", "127.0.0.1:"+host)
	if err != nil {
		return "", err
	}
	go relay.ForwardTo(ln, "unix", sock)
	portRelay[key] = ln.Addr().String()
	return portRelay[key], nil
}

// appList prints names, filtered by label (filters: label=k=v).
func appList(kind Kind, args []string) (string, error) {
	f := parseFlags(args)
	all, err := allRecords(kind)
	if err != nil {
		return "", err
	}
	var out strings.Builder
next:
	for _, r := range all {
		for _, flt := range f.vals["--filter"] {
			kv, ok := strings.CutPrefix(flt, "label=")
			if !ok {
				continue
			}
			k, v, hasV := strings.Cut(kv, "=")
			if got, ok := r.Labels[k]; !ok || hasV && got != v {
				continue next
			}
		}
		out.WriteString(r.Name + "\n")
	}
	return out.String(), nil
}

// appInspect runs a Go template over a Podman-shaped view of a record.
func appInspect(kind Kind, args []string) (string, error) {
	f := parseFlags(args)
	if len(f.pos) != 1 {
		return "", fmt.Errorf("%s inspect: want one name", kind)
	}
	r, err := loadRecord(kind, f.pos[0])
	if err != nil {
		return "", &exitErr{125, fmt.Errorf("no such %s %s", kind, f.pos[0])}
	}
	view := inspectView(kind, r)
	format := f.last("--format")
	if format == "" {
		b, err := json.Marshal(view)
		return string(b) + "\n", err
	}
	t, err := template.New("f").Option("missingkey=zero").Funcs(template.FuncMap{
		"json": func(v any) (string, error) { b, err := json.Marshal(v); return string(b), err },
	}).Parse(format)
	if err != nil {
		return "", err
	}
	var b bytes.Buffer
	if err := t.Execute(&b, view); err != nil {
		return "", err
	}
	return b.String() + "\n", nil
}

func inspectView(kind Kind, r *record) map[string]any {
	labels := r.Labels
	if labels == nil {
		labels = map[string]string{}
	}
	switch kind {
	case Container:
		nets := map[string]any{}
		for _, n := range r.Networks {
			ip := ""
			if nr, err := loadRecord(Network, n); err == nil {
				if i, ok := nr.Members[r.Name]; ok {
					ip = "127.0.0." + strconv.Itoa(i)
				}
			}
			nets[n] = map[string]any{"IPAddress": ip}
		}
		mounts := []map[string]any{}
		for _, m := range r.Mounts {
			mounts = append(mounts, map[string]any{"Type": "volume", "Name": m.Name, "Source": m.Source, "Destination": m.Destination})
		}
		env := r.Env
		if env == nil {
			env = []string{}
		}
		running := appRunning(context.Background(), r)
		return map[string]any{
			"Name": r.Name, "ImageName": r.Image, "Mounts": mounts,
			"Config":          map[string]any{"Labels": labels, "Env": env, "User": "", "Image": r.Image},
			"State":           map[string]any{"Running": running, "Pid": 0},
			"NetworkSettings": map[string]any{"Networks": nets},
		}
	case Image:
		digests := r.RepoDigests
		if digests == nil {
			digests = []string{}
		}
		return map[string]any{"RepoDigests": digests, "Labels": labels,
			"Config": map[string]any{"User": "", "Env": []string{}, "Labels": labels}}
	case Network:
		return map[string]any{"Name": r.Name, "Labels": labels, "Internal": r.Internal, "Subnets": []any{}}
	}
	return map[string]any{"Name": r.Name, "Labels": labels}
}

// appPull pulls an image by digest into a SIF file.
func appPull(ctx context.Context, args []string) (string, error) {
	f := parseFlags(args)
	if len(f.pos) != 1 {
		return "", errors.New("pull: want one image")
	}
	ref := f.pos[0]
	if r, err := loadRecord(Image, ref); err == nil {
		if _, err := os.Stat(r.SIF); err == nil {
			return "", nil
		}
	}
	pinned := ref
	if !strings.Contains(ref, "@sha256:") {
		d, err := resolveDigest(ctx, ref)
		if err != nil {
			return "", err
		}
		pinned = repoOf(ref) + "@" + d
	}
	h := sha256.Sum256([]byte(pinned))
	sif := filepath.Join(appRoot, "images", hex.EncodeToString(h[:12])+".sif")
	if err := os.MkdirAll(filepath.Dir(sif), 0o700); err != nil {
		return "", err
	}
	if _, err := os.Stat(sif); err != nil {
		if _, err := apptainer(ctx, nil, "pull", "--force", sif+".tmp", "docker://"+pinned); err != nil {
			os.Remove(sif + ".tmp")
			return "", err
		}
		if err := os.Rename(sif+".tmp", sif); err != nil {
			return "", err
		}
	}
	r, err := findImage(pinned)
	if err != nil {
		r = &record{Kind: Image, Name: pinned, Labels: map[string]string{}, RepoDigests: []string{pinned}}
	}
	r.SIF = sif
	if !slices.Contains(r.Refs, ref) {
		r.Refs = append(r.Refs, ref)
	}
	return "", saveRecord(r)
}

// repoOf drops a tag or digest: registry/repo.
func repoOf(ref string) string {
	if i := strings.Index(ref, "@"); i >= 0 {
		ref = ref[:i]
	}
	if i := strings.LastIndex(ref, ":"); i > strings.LastIndex(ref, "/") {
		ref = ref[:i]
	}
	return ref
}

func appDiskUsage() (string, error) {
	var total int64
	filepath.WalkDir(appRoot, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if i, err := d.Info(); err == nil {
				total += i.Size()
			}
		}
		return nil
	})
	return strconv.FormatInt(total, 10) + "B\n", nil
}

// describeApptainer checks Apptainer works unprivileged.
func describeApptainer(ctx context.Context) (string, error) {
	if os.Geteuid() == 0 {
		return "", errors.New("run camp as your own user, not root")
	}
	out, err := apptainer(ctx, nil, "version")
	if err != nil {
		return "", errors.New("apptainer isn't working: install apptainer")
	}
	return "Apptainer " + strings.TrimSpace(out) + " (experimental)", nil
}
