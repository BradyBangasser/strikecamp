package flow

import (
	"context"
	"debug/elf"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"slices"
	"strings"

	"strikecamp/internal/config"
	"strikecamp/internal/host/podman"
	"strikecamp/internal/host/project"
	"strikecamp/internal/sandbox/proxy"
	"strikecamp/internal/sandbox/staging"
)

// The kinds of container camp creates. All get podman.Hardening and
// only named volumes; none gets a host path, host env or credentials.

// stagingArgs: the git server. Read-only rootfs, no capabilities, only its
// own volume, and only the token's hash. Port published on 127.0.0.1.
func stagingArgs(p *project.Project, tok string) []string {
	args := []string{"create", "--name", p.StagingName()}
	args = append(args, podman.LabelArgs(p.Name, podman.RoleStaging)...)
	args = append(args, podman.Hardening...)
	args = append(args, podman.Networked...)
	return append(args,
		"--network", p.NetworkName(),
		"--publish", "127.0.0.1::"+staging.Port,
		"--read-only", "--tmpfs", "/tmp",
		"--cap-drop", "all",
		"--init", // forward SIGTERM so stop is immediate
		"--volume", p.StagingVolume()+":"+staging.Root,
		"--env", staging.EnvToken+"="+staging.TokenHash(tok),
		"--env", staging.EnvBranch+"="+p.Branch,
		"--entrypoint", serverEntry(staging.BinPath),
		serverImage(), "_staging-serve")
}

func stagingEnv(p *project.Project, tok string) []string {
	return []string{staging.EnvToken + "=" + staging.TokenHash(tok), staging.EnvBranch + "=" + p.Branch}
}

// shellArgs: the dev container, on the internal project network only. Its
// one way out is the proxy; ports are published on 127.0.0.1 only.
//
// With u (the image names no user of its own), the shell runs as the
// host user's name and IDs (keep-id: the work volume's files are theirs)
// and sudo works: this container alone drops no-new-privileges. Root in
// it is an unprivileged subordinate ID on the host, no more than the user.
func shellArgs(p *project.Project, image string, c *config.Container, services []string, u *project.HostUser) []string {
	args := []string{"create", "--name", p.ShellName()}
	args = append(args, podman.LabelArgs(p.Name, podman.RoleShell)...)
	if u == nil {
		args = append(args, podman.Hardening...)
	} else {
		args = append(args, podman.HardeningSudo()...)
		args = append(args, "--userns", "keep-id", "--passwd-entry", u.PasswdEntry())
	}
	args = append(args, podman.Networked...)
	args = append(args,
		"--network", p.NetworkName(),
		"--hostname", p.ShellName(),
		"--volume", p.WorkVolume()+":/work",
		"--workdir", "/work",
		"--init")
	ports := slices.Clone(c.Ports)
	for _, port := range p.Ports {
		if !slices.ContainsFunc(ports, func(x config.Port) bool { return x.Host == port }) {
			ports = append(ports, config.Port{Host: port, Container: port})
		}
	}
	args = append(args, containerOpts(p, c, ports, services)...)
	return append(args, "--entrypoint", "sleep", image, "infinity")
}

// serviceArgs: a compose service, on the internal network under its
// service name.
func serviceArgs(p *project.Project, image string, c *config.Container, services []string) []string {
	args := []string{"create", "--name", p.ServiceName(c.Name)}
	args = append(args, podman.LabelArgs(p.Name, podman.RoleService)...)
	args = append(args, podman.Hardening...)
	args = append(args, podman.Networked...)
	args = append(args, "--network", p.NetworkName(), "--network-alias", c.Name, "--hostname", c.Name)
	args = append(args, containerOpts(p, c, c.Ports, services)...)
	if c.WorkDir != "" {
		args = append(args, "--workdir", c.WorkDir)
	}
	if len(c.Entrypoint) > 0 {
		b, _ := json.Marshal(c.Entrypoint)
		args = append(args, "--entrypoint", string(b))
	}
	return append(append(args, image), c.Command...)
}

// containerOpts: env, user, ports and mounts shared by dev and services.
func containerOpts(p *project.Project, c *config.Container, ports []config.Port, services []string) []string {
	var args []string
	for _, kv := range containerEnv(p, c, services) {
		args = append(args, "--env", kv)
	}
	if c.User != "" {
		args = append(args, "--user", c.User)
	}
	slices.SortFunc(ports, func(a, b config.Port) int { return a.Host - b.Host })
	for _, pt := range ports {
		args = append(args, "--publish", fmt.Sprintf("127.0.0.1:%d:%d", pt.Host, pt.Container))
	}
	for _, m := range c.Mounts {
		args = append(args, "--mount", mountArg(p, m))
	}
	return args
}

// mountArg: a named data volume, or a repo directory as a subpath of the
// work volume (Podman resolves the subpath inside the volume, so a planted
// symlink can't reach host files).
func mountArg(p *project.Project, m config.Mount) string {
	src, extra := p.DataVolume(m.Volume), ""
	if m.Volume == "" {
		src, extra = p.WorkVolume(), ",subpath="+path.Join("repo", m.RepoPath)
	}
	if m.ReadOnly {
		extra += ",ro=true"
	}
	return "type=volume,source=" + src + ",destination=" + m.Target + extra
}

// containerVolumes is what Verify expects: destination -> volume.
func containerVolumes(p *project.Project, c *config.Container, shell bool) map[string]string {
	v := map[string]string{}
	if shell {
		v["/work"] = p.WorkVolume()
	}
	for _, m := range c.Mounts {
		if m.Volume == "" {
			v[m.Target] = p.WorkVolume()
		} else {
			v[m.Target] = p.DataVolume(m.Volume)
		}
	}
	return v
}

// containerEnv: proxy settings (services reached directly), then the
// config's env, sorted.
func containerEnv(p *project.Project, c *config.Container, services []string) []string {
	env := proxyEnv(p, p.ProxyName(), services...)
	keys := make([]string, 0, len(c.Env))
	for k := range c.Env {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		env = append(env, k+"="+c.Env[k])
	}
	return env
}

// proxyEnv points the usual proxy variables at proxyHost. Staging is reached
// directly on the internal network.
func proxyEnv(p *project.Project, proxyHost string, direct ...string) []string {
	u := "http://" + proxyHost + ":" + proxy.Port
	no := strings.Join(append([]string{p.StagingName(), "localhost", "127.0.0.1"}, direct...), ",")
	return []string{"HTTP_PROXY=" + u, "HTTPS_PROXY=" + u, "http_proxy=" + u, "https_proxy=" + u,
		"NO_PROXY=" + no, "no_proxy=" + no}
}

// ShellEnv is the environment camp itself gives containers: proxy settings
// only. The config's env comes on top.
func ShellEnv(p *project.Project) []string { return proxyEnv(p, p.ProxyName()) }

// proxyArgs: the egress proxy, the only container on both the internal and
// the egress network. Read-only, no capabilities, no volumes; it gets the
// allowlist and nothing else.
func proxyArgs(p *project.Project, allow []string) []string {
	args := []string{"create", "--name", p.ProxyName()}
	args = append(args, podman.LabelArgs(p.Name, podman.RoleProxy)...)
	args = append(args, podman.Hardening...)
	args = append(args, podman.Networked...)
	return append(args,
		"--network", p.EgressNetwork(),
		"--network", p.NetworkName(),
		// For camp browse: the throwaway browser profile uses this proxy.
		"--publish", "127.0.0.1::"+proxy.Port,
		"--read-only", "--tmpfs", "/tmp",
		"--cap-drop", "all",
		"--init",
		"--env", proxyAllowEnv(allow),
		"--entrypoint", serverEntry(proxy.BinPath),
		serverImage(), "_proxy-serve")
}

func proxyAllowEnv(allow []string) string {
	return proxy.EnvAllow + "=" + strings.Join(allow, ",")
}

// anchorArgs: an idle container on the internal network only. Rootless
// podman build can't join a named network, so builds join this container's
// network namespace and get exactly its reach: the proxy and nothing else.
func anchorArgs(p *project.Project) []string {
	args := []string{"run", "--detach", "--rm", "--name", p.BuildAnchor()}
	args = append(args, podman.LabelArgs(p.Name, podman.RoleBuild)...)
	args = append(args, podman.Hardening...)
	return append(args,
		"--network", p.NetworkName(),
		"--read-only", "--cap-drop", "all", "--init",
		"--entrypoint", "sleep",
		project.DefaultImage, "infinity")
}

// buildArgs: build a Dockerfile from the repo with the context extracted
// from the approved commit, inside the anchor's network namespace, with
// proxy settings by IP (the build's resolv.conf is the host's, which is
// unreachable from there). No layer cache is kept or used, so nothing is
// shared between projects.
func buildArgs(p *project.Project, netns, proxyIP, tag, dockerfile, contextDir string, b *config.Build) []string {
	args := []string{"build", "--network", podman.BuildNetwork(netns, p.NetworkName()), "--http-proxy=false", "--pull=never",
		"--layers=false", "--no-cache", "--file", dockerfile, "--tag", tag}
	args = append(args, podman.LabelArgs(p.Name, podman.RoleImage)...)
	for _, kv := range proxyEnv(p, proxyIP) {
		args = append(args, "--build-arg", kv)
	}
	if b != nil {
		keys := make([]string, 0, len(b.Args))
		for k := range b.Args {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			args = append(args, "--build-arg", k+"="+b.Args[k])
		}
		if b.Target != "" {
			args = append(args, "--target", b.Target)
		}
	}
	return append(args, contextDir)
}

// checkArgs: done's inspection container. Fresh, from the project's pinned
// tool image (never a repo-built image), no network, read-only mounts.
func checkArgs(p *project.Project, mounts map[string]string, script string) []string {
	args := []string{"run", "--rm"}
	args = append(args, podman.LabelArgs(p.Name, podman.RoleCheck)...)
	args = append(args, podman.Hardening...)
	args = append(args,
		"--network", "none",
		"--read-only", "--tmpfs", "/tmp",
		"--cap-drop", "all", "--cap-add", "DAC_READ_SEARCH",
	)
	keys := make([]string, 0, len(mounts))
	for k := range mounts {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, vol := range keys {
		args = append(args, "--volume", vol+":"+mounts[vol]+":ro")
	}
	return append(args, "--entrypoint", "sh", p.Image, "-c", script)
}

// staticBinary is camp as a static Linux program, for camp's servers in
// containers: camp itself on Linux; on macOS, the Linux build embedded in
// camp (serverbin_darwin.go).
func staticBinary() (string, error) {
	if embeddedServer != nil {
		return writeEmbeddedServer()
	}
	path := os.Getenv("STRIKECAMP_SERVER_BIN")
	if path == "" {
		var err error
		if path, err = os.Executable(); err != nil {
			return "", err
		}
	}
	f, err := elf.Open(path)
	if err != nil {
		return "", fmt.Errorf("%s: %w", path, err)
	}
	defer f.Close()
	for _, prog := range f.Progs {
		if prog.Type == elf.PT_INTERP {
			return "", fmt.Errorf("%s is dynamically linked; build camp with CGO_ENABLED=0", path)
		}
	}
	return path, nil
}

// portTaken: the engine couldn't bind a host port (Podman and Docker word
// it differently).
func portTaken(err error) bool {
	m := err.Error()
	return strings.Contains(m, "address already in use") || strings.Contains(m, "port is already allocated")
}

// startPorts starts container name. If a host port it was given at
// creation has since been taken (by another program, or another camp
// process), it removes the container, creates it again with create (so
// podman picks a free port) and starts that. Data lives in volumes, which
// stay.
func startPorts(ctx context.Context, p *project.Project, name string, create func() error) error {
	_, err := podman.Run(ctx, "start", name)
	if err == nil || !portTaken(err) {
		return err
	}
	if err := podman.Remove(ctx, podman.Container, name, p.Name); err != nil {
		return err
	}
	if err := create(); err != nil {
		return err
	}
	_, err = podman.Run(ctx, "start", name)
	return err
}
