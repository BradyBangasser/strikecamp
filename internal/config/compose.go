package config

import (
	"fmt"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// Compose service keys camp refuses: each would reach the host or weaken
// isolation.
var composeRefused = map[string]string{
	"privileged": "gives the container privileges", "cap_add": "adds capabilities",
	"devices": "passes host devices", "security_opt": "changes security options",
	"network_mode": "changes networking", "networks": "", "pid": "shares a PID namespace",
	"ipc": "shares IPC", "userns_mode": "changes the user namespace", "uts": "shares UTS",
	"volumes_from": "shares volumes", "cgroup": "changes cgroups", "cgroup_parent": "changes cgroups",
	"sysctls": "changes kernel settings", "extra_hosts": "adds host entries", "dns": "changes DNS",
	"secrets": "reads host secrets", "configs": "reads host files", "credential_spec": "reads credentials",
	"external_links": "links outside containers", "links": "", "runtime": "changes the runtime",
	"group_add": "adds groups", "oom_kill_disable": "", "isolation": "",
}

var composeSilent = map[string]bool{"container_name": true, "restart": true, "healthcheck": true,
	"labels": true, "expose": true, "tty": true, "stdin_open": true, "init": true, "logging": true,
	"stop_signal": true, "stop_grace_period": true, "hostname": true, "deploy": true, "platform": true,
	"pull_policy": true, "profiles": true, "shm_size": true, "ulimits": true, "mem_limit": true, "cpus": true}

func (ps *parser) loadCompose(src, dir string, raw map[string]any, files any) {
	names := ps.strList(src, "dockerComposeFile", files)
	if len(names) == 0 {
		ps.fail("%s: dockerComposeFile is empty", src)
		return
	}
	devService := ps.str(src, "service", raw["service"])
	if devService == "" {
		ps.fail("%s: dockerComposeFile needs \"service\"", src)
		return
	}
	services := map[string]map[string]any{}
	volumes := map[string]bool{}
	projectDir := ""
	for i, n := range names {
		file, ok := ps.repoPath(src, dir, n)
		if !ok {
			return
		}
		if i == 0 {
			projectDir = path.Dir(file)
			if projectDir == "." {
				projectDir = ""
			}
		}
		data, ok, err := read(ps.r, file)
		if err != nil || !ok {
			ps.fail("%s: compose file %s not found in the repo", src, file)
			return
		}
		ps.parseComposeFile(file, projectDir, data, services, volumes)
	}
	run := ps.strList(src, "runServices", raw["runServices"])
	if _, ok := services[devService]; !ok {
		ps.fail("%s: service %q is not in the compose files", src, devService)
		return
	}
	for _, name := range sortedKeys(services) {
		if name != devService && run != nil && !slices.Contains(run, name) {
			continue
		}
		c := ps.composeService(projectDir, name, services[name], volumes, name == devService)
		if name == devService {
			c.Name = "dev"
			c.Command, c.Entrypoint = nil, nil // the dev container always idles; camp execs into it
			ps.plan.Dev = c
		} else {
			ps.plan.Services = append(ps.plan.Services, c)
		}
	}
	// depends_on on the dev service just means "start these".
	ps.plan.Dev.DependsOn = nil
}

func (ps *parser) parseComposeFile(file, projectDir string, data []byte, services map[string]map[string]any, volumes map[string]bool) {
	var doc map[string]any
	if err := yaml.Unmarshal(data, &doc); err != nil {
		ps.fail("%s: %v", file, err)
		return
	}
	env := ps.dotEnv(projectDir)
	doc = ps.interpolate(file, doc, env).(map[string]any)
	for _, k := range sortedKeys(doc) {
		switch {
		case k == "services" || k == "volumes":
		case k == "secrets" || k == "configs":
			ps.fail("%s: top-level %q reads host files", file, k)
		case k == "name" || k == "version" || k == "networks" || strings.HasPrefix(k, "x-"):
		default:
			ps.note("%s: %q ignored", file, k)
		}
	}
	if v, ok := doc["volumes"].(map[string]any); ok {
		for name, def := range v {
			if d, ok := def.(map[string]any); ok {
				for k := range d {
					if k == "driver" || k == "driver_opts" || k == "external" {
						ps.fail("%s: volume %s sets %q (could mount host paths)", file, name, k)
					}
				}
			}
			volumes[name] = true
		}
	}
	svcs, ok := doc["services"].(map[string]any)
	if !ok {
		ps.fail("%s: no services", file)
		return
	}
	for name, s := range svcs {
		m, ok := s.(map[string]any)
		if !ok {
			ps.fail("%s: service %s is not a mapping", file, name)
			continue
		}
		if services[name] == nil {
			services[name] = map[string]any{}
		}
		for k, v := range m { // later files override per key
			services[name][k] = v
		}
	}
}

func (ps *parser) composeService(projectDir, name string, s map[string]any, volumes map[string]bool, dev bool) Container {
	src := "service " + name
	c := Container{Name: name}
	for _, k := range sortedKeys(s) {
		if why, bad := composeRefused[k]; bad {
			if why == "" {
				ps.note("%s: %q ignored (all services share one network; reach them by service name)", src, k)
				continue
			}
			ps.fail("%s: %q %s", src, k, why)
		} else if composeSilent[k] {
			continue
		} else if !slices.Contains([]string{"image", "build", "environment", "env_file", "command", "entrypoint",
			"ports", "volumes", "depends_on", "working_dir", "user"}, k) {
			ps.note("%s: %q ignored", src, k)
		}
	}
	c.Image = ps.str(src, "image", s["image"])
	switch b := s["build"].(type) {
	case nil:
	case string:
		c.Build = ps.build(src, projectDir, b, path.Join(b, "Dockerfile"), nil, "")
	case map[string]any:
		ctx := ps.str(src, "build.context", b["context"])
		if ctx == "" {
			ctx = "."
		}
		df := ps.str(src, "build.dockerfile", b["dockerfile"])
		if df == "" {
			df = "Dockerfile"
		}
		args, _ := ps.stringMap(src, "build.args", b["args"])
		ctxPath, ok := ps.repoPath(src, projectDir, ctx)
		if ok {
			c.Build = ps.build(src, ctxPath, ".", df, args, ps.str(src, "build.target", b["target"]))
			if c.Build != nil {
				c.Build.Context = ctxPath
			}
		}
	default:
		ps.fail("%s: invalid build", src)
	}
	if c.Build != nil {
		c.Image = ""
	}
	for _, f := range ps.strList(src, "env_file", s["env_file"]) {
		p, ok := ps.repoPath(src, projectDir, f)
		if !ok {
			continue
		}
		data, found, err := read(ps.r, p)
		if err != nil || !found {
			ps.fail("%s: env_file %s is not in the repo", src, p)
			continue
		}
		c.Env = merge(c.Env, parseDotEnv(data))
	}
	if env, ok := ps.stringMap(src, "environment", s["environment"]); ok {
		c.Env = merge(c.Env, env)
	}
	c.Command = ps.cmdList(src, "command", s["command"])
	c.Entrypoint = ps.cmdList(src, "entrypoint", s["entrypoint"])
	c.WorkDir = ps.str(src, "working_dir", s["working_dir"])
	c.User = ps.str(src, "user", s["user"])
	switch d := s["depends_on"].(type) {
	case nil:
	case []any:
		c.DependsOn = ps.strList(src, "depends_on", d)
	case map[string]any:
		c.DependsOn = sortedKeys(d)
	default:
		ps.fail("%s: invalid depends_on", src)
	}
	if ports, ok := s["ports"].([]any); ok {
		for _, p := range ports {
			ps.composePort(src, &c, p)
		}
	} else if s["ports"] != nil {
		ps.fail("%s: ports must be a list", src)
	}
	if vols, ok := s["volumes"].([]any); ok {
		for i, v := range vols {
			ps.composeVolume(src, projectDir, name, i, &c, v, volumes, dev)
		}
	} else if s["volumes"] != nil {
		ps.fail("%s: volumes must be a list", src)
	}
	return c
}

func (ps *parser) cmdList(src, key string, v any) []string {
	if s, ok := v.(string); ok {
		return []string{"/bin/sh", "-c", s}
	}
	return ps.strList(src, key, v)
}

// composePort accepts "C", "H:C", "IP:H:C" (the IP is always replaced by
// 127.0.0.1) and the long form {target, published}.
func (ps *parser) composePort(src string, c *Container, v any) {
	var host, ctr string
	switch t := v.(type) {
	case int:
		host, ctr = strconv.Itoa(t), strconv.Itoa(t)
	case string:
		t = strings.TrimSuffix(t, "/tcp")
		parts := strings.Split(t, ":")
		switch len(parts) {
		case 1:
			host, ctr = parts[0], parts[0]
		case 2:
			host, ctr = parts[0], parts[1]
		case 3:
			host, ctr = parts[1], parts[2]
			if parts[0] != "127.0.0.1" && parts[0] != "localhost" {
				ps.note("%s: port %s is published on 127.0.0.1 only", src, t)
			}
		}
		if host == "" {
			host = ctr
		}
	case map[string]any:
		ctr, host = scalar(t["target"]), scalar(t["published"])
		if host == "" {
			host = ctr
		}
	}
	h, err1 := strconv.Atoi(host)
	p, err2 := strconv.Atoi(ctr)
	if err1 != nil || err2 != nil || strings.Contains(host, "-") {
		ps.fail("%s: unsupported port %v", src, v)
		return
	}
	addPort(c, Port{Host: h, Container: p})
}

func (ps *parser) composeVolume(src, projectDir, svc string, i int, c *Container, v any, volumes map[string]bool, dev bool) {
	var source, target, typ string
	ro := false
	switch t := v.(type) {
	case string:
		parts := strings.Split(t, ":")
		switch len(parts) {
		case 1:
			target = parts[0]
		case 2:
			source, target = parts[0], parts[1]
		case 3:
			source, target = parts[0], parts[1]
			ro = slices.Contains(strings.Split(parts[2], ","), "ro")
		default:
			ps.fail("%s: unsupported volume %q", src, t)
			return
		}
	case map[string]any:
		typ = ps.str(src, "volumes.type", t["type"])
		source = ps.str(src, "volumes.source", t["source"])
		target = ps.str(src, "volumes.target", t["target"])
		ro, _ = t["read_only"].(bool)
		if typ != "" && typ != "volume" && typ != "bind" {
			ps.fail("%s: volume type %q not supported", src, typ)
			return
		}
	default:
		ps.fail("%s: invalid volume", src)
		return
	}
	isBind := typ == "bind" || strings.HasPrefix(source, ".") || strings.HasPrefix(source, "/") || strings.HasPrefix(source, "~")
	switch {
	case source == "":
		c.Mounts = append(c.Mounts, Mount{Volume: fmt.Sprintf("%s-anon%d", svc, i), Target: target, ReadOnly: ro})
	case !isBind:
		if !volumes[source] {
			ps.fail("%s: volume %q isn't declared under top-level volumes", src, source)
			return
		}
		c.Mounts = append(c.Mounts, Mount{Volume: source, Target: target, ReadOnly: ro})
	default:
		if strings.HasPrefix(source, "/") || strings.HasPrefix(source, "~") {
			ps.fail("%s: bind mount of host path %q", src, source)
			return
		}
		rp, ok := ps.repoPath(src, projectDir, source)
		if !ok {
			return
		}
		if rp == "" && dev {
			ps.note("%s: workspace mount %s -> %s: the repo is at %s instead", src, source, target, Workspace)
			return
		}
		c.Mounts = append(c.Mounts, Mount{RepoPath: rp, Target: target, ReadOnly: ro})
	}
}

// dotEnv reads the compose project's .env from the repo (never the host).
func (ps *parser) dotEnv(projectDir string) map[string]string {
	data, ok, err := read(ps.r, path.Join(projectDir, ".env"))
	if err != nil || !ok {
		return nil
	}
	return parseDotEnv(data)
}

func parseDotEnv(data []byte) map[string]string {
	out := map[string]string{}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "export "))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		v = strings.TrimSpace(v)
		if len(v) >= 2 && (v[0] == '"' && v[len(v)-1] == '"' || v[0] == '\'' && v[len(v)-1] == '\'') {
			v = v[1 : len(v)-1]
		}
		out[strings.TrimSpace(k)] = v
	}
	return out
}

var composeVarRE = regexp.MustCompile(`\$\$|\$\{([A-Za-z_][A-Za-z0-9_]*)(?:(:?[-?])([^}]*))?\}|\$([A-Za-z_][A-Za-z0-9_]*)`)

// interpolate expands ${VAR} from the repo's .env only. camp never reads
// the host environment, so other variables take their default, or "".
func (ps *parser) interpolate(file string, v any, env map[string]string) any {
	switch t := v.(type) {
	case string:
		return composeVarRE.ReplaceAllStringFunc(t, func(m string) string {
			if m == "$$" {
				return "$"
			}
			sub := composeVarRE.FindStringSubmatch(m)
			name, op, arg := sub[1], sub[2], sub[3]
			if name == "" {
				name = sub[4]
			}
			val, set := env[name]
			switch op {
			case ":-":
				if val == "" {
					return arg
				}
			case "-":
				if !set {
					return arg
				}
			case ":?", "?":
				if !set || op == ":?" && val == "" {
					ps.fail("%s: %s is required but not set in the repo's .env (camp doesn't pass your environment)", file, name)
				}
			}
			if !set {
				ps.note("%s: %s isn't set in the repo's .env; using \"\" (camp doesn't pass your environment)", file, name)
			}
			return val
		})
	case []any:
		for i := range t {
			t[i] = ps.interpolate(file, t[i], env)
		}
	case map[string]any:
		for k := range t {
			t[k] = ps.interpolate(file, t[k], env)
		}
	}
	return v
}
