// Package config turns a repo's Dev Containers config (devcontainer.json,
// and the Compose files it names) into a Plan: what camp will run. It reads
// only repo files, which are untrusted, through a Repo interface, and has no
// access to the host. Settings that would reach the host (bind mounts,
// privileges, host networking, host commands, the host environment) are
// refused or ignored, and every ignored setting is listed in Plan.Notes so
// the approval screen shows it.
package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"strikecamp/internal/validate"
)

// Repo reads files from the commit the config comes from. ok is false if the
// file doesn't exist.
type Repo interface {
	ReadFile(p string) (data []byte, ok bool, err error)
}

// Workspace is where the repo is checked out in the dev container.
const Workspace = "/work/repo"

// MaxFile is the largest config file read.
const MaxFile = 1 << 20

// Plan is everything camp runs for a project, from the repo's config.
type Plan struct {
	Source   string      `json:"source,omitempty"` // repo path of devcontainer.json; "" = none
	Dev      Container   `json:"dev"`
	Services []Container `json:"services,omitempty"`
	Allow    []string    `json:"allow,omitempty"` // customizations.strikecamp.allowlist
	// Extensions are customizations.vscode.extensions: what VS Code
	// installs in the project's sidecar.
	Extensions []string  `json:"extensions,omitempty"`
	User       string    `json:"user,omitempty"` // remoteUser: who the shell and commands run as
	Create     []Command `json:"create,omitempty"`
	Start      []Command `json:"start,omitempty"`
	Notes      []string  `json:"notes,omitempty"`
}

// Container is the dev container or a service.
type Container struct {
	Name       string            `json:"name"`
	Image      string            `json:"image,omitempty"`
	Build      *Build            `json:"build,omitempty"`
	Env        map[string]string `json:"env,omitempty"`
	Command    []string          `json:"command,omitempty"`
	Entrypoint []string          `json:"entrypoint,omitempty"`
	User       string            `json:"user,omitempty"`
	WorkDir    string            `json:"workdir,omitempty"`
	Ports      []Port            `json:"ports,omitempty"`
	Mounts     []Mount           `json:"mounts,omitempty"`
	DependsOn  []string          `json:"depends_on,omitempty"`
}

// Build is an image built from the repo.
type Build struct {
	Context    string            `json:"context"` // repo-relative dir; "" = repo root
	Dockerfile string            `json:"dockerfile"`
	Text       string            `json:"text"` // Dockerfile contents, shown on approval
	Args       map[string]string `json:"args,omitempty"`
	Target     string            `json:"target,omitempty"`
}

// Port is published as 127.0.0.1:Host -> Container.
type Port struct {
	Host      int `json:"host"`
	Container int `json:"container"`
}

// Mount is a named data volume, or a repo directory from the work volume.
type Mount struct {
	Volume   string `json:"volume,omitempty"` // named volume; "" = repo path
	RepoPath string `json:"repo_path,omitempty"`
	Target   string `json:"target"`
	ReadOnly bool   `json:"read_only,omitempty"`
}

// Command is a lifecycle command: a shell string or an argument list.
type Command struct {
	Name  string   `json:"name,omitempty"`
	Shell string   `json:"shell,omitempty"`
	Args  []string `json:"args,omitempty"`
}

// Default is the plan for a repo without devcontainer.json.
func Default(image string) *Plan {
	return &Plan{Dev: Container{Name: "dev", Image: image}}
}

var (
	nameRE   = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,39}$`)
	envKeyRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	pathRE   = regexp.MustCompile(`^[A-Za-z0-9._@+/-]*$`) // no ',' '=' ':' (mount syntax)
	userRE   = regexp.MustCompile(`^([a-z_][a-z0-9_-]{0,31}|[0-9]{1,10})(:([a-z_][a-z0-9_-]{0,31}|[0-9]{1,10}))?$`)
	imageRE  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/:@-]*$`)
)

// reserved env vars are set by camp.
var reserved = []string{"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "no_proxy"}

// Load finds devcontainer.json (.devcontainer/devcontainer.json, then
// .devcontainer.json) and builds the plan. Without one it returns
// Default(defaultImage).
func Load(r Repo, project, defaultImage string) (*Plan, error) {
	for _, p := range []string{".devcontainer/devcontainer.json", ".devcontainer.json"} {
		data, ok, err := read(r, p)
		if err != nil {
			return nil, err
		}
		if ok {
			return parse(r, p, data, project)
		}
	}
	return Default(defaultImage), nil
}

func read(r Repo, p string) ([]byte, bool, error) {
	data, ok, err := r.ReadFile(p)
	if err == nil && len(data) > MaxFile {
		err = fmt.Errorf("%s is larger than %d bytes", p, MaxFile)
	}
	return data, ok, err
}

type parser struct {
	r       Repo
	project string
	plan    *Plan
	errs    []string
}

func (ps *parser) fail(format string, a ...any) { ps.errs = append(ps.errs, fmt.Sprintf(format, a...)) }
func (ps *parser) note(format string, a ...any) {
	ps.plan.Notes = append(ps.plan.Notes, fmt.Sprintf(format, a...))
}

// Refused holds every reason a config can't be used.
type Refused struct{ Reasons []string }

func (e *Refused) Error() string {
	return "the repo's dev container config can't be used:\n  - " + strings.Join(e.Reasons, "\n  - ")
}

// devcontainer.json keys camp understands. Others are ignored and noted.
var (
	devRefused = map[string]string{
		"runArgs":        "passes raw podman flags",
		"mounts":         "mounts host paths",
		"workspaceMount": "mounts a host path",
		"privileged":     "gives the container privileges",
		"capAdd":         "adds capabilities",
		"securityOpt":    "changes security options",
		"features":       "downloads and runs code at build time (not supported yet)",
	}
	devSilent = map[string]bool{"name": true, "$schema": true, "init": true, "overrideCommand": true,
		"shutdownAction": true, "portsAttributes": true, "otherPortsAttributes": true, "hostRequirements": true,
		"updateRemoteUserUID": true, "userEnvProbe": true, "waitFor": true, "workspaceFolder": true}
)

func parse(r Repo, src string, data []byte, project string) (*Plan, error) {
	ps := &parser{r: r, project: project, plan: &Plan{Source: src}}
	var raw map[string]any
	if err := json.Unmarshal(StripJSONC(data), &raw); err != nil {
		return nil, fmt.Errorf("%s: %w", src, err)
	}
	if raw == nil {
		return nil, fmt.Errorf("%s: not a JSON object", src)
	}
	raw = ps.substituteDev(raw).(map[string]any)
	dir := path.Dir(src)
	if dir == "." {
		dir = ""
	}
	known := map[string]bool{"image": true, "build": true, "dockerFile": true, "dockerfile": true, "context": true,
		"dockerComposeFile": true, "service": true, "runServices": true, "forwardPorts": true, "appPort": true,
		"containerEnv": true, "remoteEnv": true, "remoteUser": true, "containerUser": true,
		"onCreateCommand": true, "updateContentCommand": true, "postCreateCommand": true, "postStartCommand": true,
		"postAttachCommand": true, "initializeCommand": true, "customizations": true}
	for _, k := range sortedKeys(raw) {
		switch {
		case devRefused[k] != "":
			ps.fail("%s: %q %s", src, k, devRefused[k])
		case k == "initializeCommand":
			ps.note("initializeCommand ignored: it would run on your computer, and camp never does that")
		case k == "postAttachCommand":
			ps.note("postAttachCommand ignored")
		case !known[k] && !devSilent[k]:
			ps.note("devcontainer.json %q ignored", k)
		}
	}
	dev := &ps.plan.Dev
	dev.Name = "dev"
	if compose := raw["dockerComposeFile"]; compose != nil {
		ps.loadCompose(src, dir, raw, compose)
	} else {
		ps.devImageOrBuild(src, dir, raw)
	}
	if env, ok := ps.stringMap(src, "containerEnv", raw["containerEnv"]); ok {
		dev.Env = merge(dev.Env, env)
	}
	if env, ok := ps.stringMap(src, "remoteEnv", raw["remoteEnv"]); ok {
		dev.Env = merge(dev.Env, env)
	}
	if u := ps.str(src, "containerUser", raw["containerUser"]); u != "" {
		dev.User = u
	}
	ps.plan.User = ps.str(src, "remoteUser", raw["remoteUser"])
	if ps.plan.User == "" {
		ps.plan.User = dev.User
	}
	for _, k := range []string{"forwardPorts", "appPort"} {
		ps.forwardPorts(src, k, raw[k])
	}
	for _, k := range []string{"onCreateCommand", "updateContentCommand", "postCreateCommand"} {
		ps.plan.Create = append(ps.plan.Create, ps.commands(src, k, raw[k])...)
	}
	ps.plan.Start = ps.commands(src, "postStartCommand", raw["postStartCommand"])
	if c, ok := raw["customizations"].(map[string]any); ok {
		if vc, ok := c["vscode"].(map[string]any); ok {
			for _, e := range ps.strList(src, "customizations.vscode.extensions", vc["extensions"]) {
				e = strings.ToLower(e)
				if err := validate.ExtensionID(e); err != nil {
					ps.fail("%s: %v", src, err)
				} else if !slices.Contains(ps.plan.Extensions, e) {
					ps.plan.Extensions = append(ps.plan.Extensions, e)
				}
			}
		}
		if sc, ok := c["strikecamp"].(map[string]any); ok {
			for _, a := range ps.strList(src, "customizations.strikecamp.allowlist", sc["allowlist"]) {
				a = strings.ToLower(a)
				if err := validate.AllowPattern(a); err != nil {
					ps.fail("%s: %v", src, err)
				} else if !slices.Contains(ps.plan.Allow, a) {
					ps.plan.Allow = append(ps.plan.Allow, a)
				}
			}
		}
	}
	ps.validatePlan()
	if len(ps.errs) > 0 {
		return nil, &Refused{Reasons: ps.errs}
	}
	return ps.plan, nil
}

func (ps *parser) devImageOrBuild(src, dir string, raw map[string]any) {
	dev := &ps.plan.Dev
	if img := ps.str(src, "image", raw["image"]); img != "" {
		dev.Image = img
	}
	b, _ := raw["build"].(map[string]any)
	if raw["build"] != nil && b == nil {
		ps.fail("%s: build must be an object", src)
	}
	dockerfile := ps.str(src, "build.dockerfile", b["dockerfile"])
	if dockerfile == "" {
		dockerfile = ps.str(src, "dockerFile", firstNonNil(raw["dockerFile"], raw["dockerfile"]))
	}
	if dockerfile == "" {
		if dev.Image == "" {
			ps.fail("%s: needs an image, a build.dockerfile or a dockerComposeFile", src)
		}
		return
	}
	ctx := ps.str(src, "build.context", b["context"])
	if ctx == "" {
		ctx = ps.str(src, "context", raw["context"])
	}
	if ctx == "" {
		ctx = "."
	}
	args, _ := ps.stringMap(src, "build.args", b["args"])
	dev.Image = ""
	dev.Build = ps.build(src, dir, ctx, dockerfile, args, ps.str(src, "build.target", b["target"]))
}

func (ps *parser) build(src, dir, ctx, dockerfile string, args map[string]string, target string) *Build {
	ctxPath, ok1 := ps.repoPath(src, dir, ctx)
	dfPath, ok2 := ps.repoPath(src, dir, dockerfile)
	if !ok1 || !ok2 {
		return nil
	}
	data, ok, err := read(ps.r, dfPath)
	if err != nil || !ok {
		ps.fail("%s: Dockerfile %s not found in the repo", src, dfPath)
		return nil
	}
	for k := range args {
		if !envKeyRE.MatchString(k) {
			ps.fail("%s: invalid build arg %q", src, k)
		}
	}
	return &Build{Context: ctxPath, Dockerfile: dfPath, Text: string(data), Args: args, Target: target}
}

// repoPath resolves rel against dir and keeps it inside the repo.
func (ps *parser) repoPath(src, dir, rel string) (string, bool) {
	if strings.HasPrefix(rel, "/") {
		ps.fail("%s: %q is an absolute host path", src, rel)
		return "", false
	}
	p := path.Clean(path.Join(dir, rel))
	if p == "." {
		p = ""
	}
	if p == ".." || strings.HasPrefix(p, "../") || !pathRE.MatchString(p) {
		ps.fail("%s: path %q is outside the repo or has unsupported characters", src, rel)
		return "", false
	}
	return p, true
}

func (ps *parser) forwardPorts(src, key string, v any) {
	var list []any
	switch t := v.(type) {
	case nil:
		return
	case []any:
		list = t
	default:
		list = []any{t}
	}
	for _, e := range list {
		target, portStr := "", ""
		switch t := e.(type) {
		case float64:
			portStr = strconv.FormatFloat(t, 'f', -1, 64)
		case string:
			target, portStr, _ = strings.Cut(t, ":")
			if portStr == "" {
				target, portStr = "", t
			}
		}
		port, err := strconv.Atoi(portStr)
		if err != nil || validate.Port(port) != nil {
			ps.fail("%s: %s entry %v is not a port", src, key, e)
			continue
		}
		c := &ps.plan.Dev
		if target != "" && target != "localhost" && target != c.Name {
			c = ps.service(target)
			if c == nil {
				ps.fail("%s: %s names unknown service %q", src, key, target)
				continue
			}
		}
		addPort(c, Port{Host: port, Container: port})
	}
}

func addPort(c *Container, p Port) {
	if !slices.Contains(c.Ports, p) {
		c.Ports = append(c.Ports, p)
	}
}

func (ps *parser) service(name string) *Container {
	for i := range ps.plan.Services {
		if ps.plan.Services[i].Name == name {
			return &ps.plan.Services[i]
		}
	}
	return nil
}

func (ps *parser) commands(src, key string, v any) []Command {
	switch t := v.(type) {
	case nil:
		return nil
	case string:
		if t == "" {
			return nil
		}
		return []Command{{Shell: t}}
	case []any:
		args := ps.strList(src, key, t)
		if len(args) == 0 {
			return nil
		}
		return []Command{{Args: args}}
	case map[string]any:
		var out []Command
		for _, name := range sortedKeys(t) {
			for _, c := range ps.commands(src, key+"."+name, t[name]) {
				c.Name = name
				out = append(out, c)
			}
		}
		return out
	}
	ps.fail("%s: %s must be a string, a list or an object", src, key)
	return nil
}

func (ps *parser) str(src, key string, v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	}
	ps.fail("%s: %s must be a string", src, key)
	return ""
}

func (ps *parser) strList(src, key string, v any) []string {
	switch t := v.(type) {
	case nil:
		return nil
	case string:
		return []string{t}
	case []any:
		var out []string
		for _, e := range t {
			s, ok := e.(string)
			if !ok {
				s = scalar(e)
				if s == "" {
					ps.fail("%s: %s must be a list of strings", src, key)
					return nil
				}
			}
			out = append(out, s)
		}
		return out
	}
	ps.fail("%s: %s must be a list of strings", src, key)
	return nil
}

func (ps *parser) stringMap(src, key string, v any) (map[string]string, bool) {
	switch t := v.(type) {
	case nil:
		return nil, false
	case map[string]any:
		out := map[string]string{}
		for k, e := range t {
			if e == nil {
				continue
			}
			s := scalar(e)
			if s == "" {
				if _, isStr := e.(string); !isStr {
					ps.fail("%s: %s.%s must be a string", src, key, k)
					continue
				}
			}
			out[k] = s
		}
		return out, true
	case []any: // compose list form: KEY=VALUE
		out := map[string]string{}
		for _, e := range ps.strList(src, key, t) {
			k, val, ok := strings.Cut(e, "=")
			if !ok {
				ps.note("%s: %s entry %q has no value (camp doesn't pass your environment)", src, key, k)
				continue
			}
			out[k] = val
		}
		return out, true
	}
	ps.fail("%s: %s must be an object", src, key)
	return nil, false
}

func scalar(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	case int:
		return strconv.Itoa(t)
	case bool:
		return strconv.FormatBool(t)
	}
	return ""
}

func merge(a, b map[string]string) map[string]string {
	if a == nil {
		a = map[string]string{}
	}
	for k, v := range b {
		a[k] = v
	}
	return a
}

func firstNonNil(vs ...any) any {
	for _, v := range vs {
		if v != nil {
			return v
		}
	}
	return nil
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

var devVarRE = regexp.MustCompile(`\$\{([A-Za-z]+)(:[^}]*)?\}`)

// substituteDev expands devcontainer.json ${...} variables. ${localEnv:X}
// never reads the host environment: it becomes its default, or "".
func (ps *parser) substituteDev(v any) any {
	switch t := v.(type) {
	case string:
		return devVarRE.ReplaceAllStringFunc(t, func(m string) string {
			sub := devVarRE.FindStringSubmatch(m)
			arg := strings.TrimPrefix(sub[2], ":")
			switch sub[1] {
			case "localWorkspaceFolder", "containerWorkspaceFolder":
				return Workspace
			case "localWorkspaceFolderBasename", "containerWorkspaceFolderBasename":
				return path.Base(Workspace)
			case "devcontainerId":
				return ps.project
			case "localEnv":
				name, def, _ := strings.Cut(arg, ":")
				ps.note("${localEnv:%s} set to %q: camp doesn't pass your environment", name, def)
				return def
			case "containerEnv":
				name, _, _ := strings.Cut(arg, ":")
				return "${" + name + "}"
			}
			ps.note("unknown variable %s left as is", m)
			return m
		})
	case []any:
		for i := range t {
			t[i] = ps.substituteDev(t[i])
		}
	case map[string]any:
		for k := range t {
			t[k] = ps.substituteDev(t[k])
		}
	}
	return v
}

// validatePlan checks every name, path, user, port and image in the plan.
func (ps *parser) validatePlan() {
	all := append([]*Container{&ps.plan.Dev}, ptrs(ps.plan.Services)...)
	if ps.plan.User != "" && !userRE.MatchString(ps.plan.User) {
		ps.fail("invalid remoteUser %q", ps.plan.User)
	}
	hostPorts := map[int]string{}
	for _, c := range all {
		if !nameRE.MatchString(c.Name) {
			ps.fail("invalid service name %q", c.Name)
		}
		if c.Image != "" {
			if norm, err := NormalizeImage(c.Image); err != nil {
				ps.fail("%s: %v", c.Name, err)
			} else {
				c.Image = norm
			}
		}
		if c.Image == "" && c.Build == nil && len(ps.errs) == 0 {
			ps.fail("%s: needs an image or a build", c.Name)
		}
		if c.Build != nil {
			if _, err := FromImages(c.Build.Text); err != nil {
				ps.fail("%s: %s: %v", c.Name, c.Build.Dockerfile, err)
			}
			for k := range c.Build.Args {
				if slices.Contains(reserved, k) {
					ps.fail("%s: build arg %s is set by camp (the proxy) and can't be overridden", c.Name, k)
				}
			}
		}
		for k := range c.Env {
			if !envKeyRE.MatchString(k) {
				ps.fail("%s: invalid environment variable name %q", c.Name, k)
			}
			if slices.Contains(reserved, k) {
				ps.fail("%s: %s is set by camp (the proxy) and can't be overridden", c.Name, k)
			}
		}
		if c.User != "" && !userRE.MatchString(c.User) {
			ps.fail("%s: invalid user %q", c.Name, c.User)
		}
		if c.WorkDir != "" && !validTarget(c.WorkDir) {
			ps.fail("%s: invalid working_dir %q", c.Name, c.WorkDir)
		}
		for _, p := range c.Ports {
			if validate.Port(p.Host) != nil || validate.Port(p.Container) != nil {
				ps.fail("%s: invalid port %v", c.Name, p)
			}
			if other, ok := hostPorts[p.Host]; ok && other != c.Name {
				ps.fail("port %d is published by both %s and %s", p.Host, other, c.Name)
			}
			hostPorts[p.Host] = c.Name
		}
		targets := map[string]bool{}
		for _, m := range c.Mounts {
			if !validTarget(m.Target) || m.Target == "/work" || strings.HasPrefix(m.Target, "/work/") {
				ps.fail("%s: invalid mount target %q", c.Name, m.Target)
			}
			if targets[m.Target] {
				ps.fail("%s: two mounts at %s", c.Name, m.Target)
			}
			targets[m.Target] = true
			if m.Volume != "" && !nameRE.MatchString(m.Volume) {
				ps.fail("%s: invalid volume name %q", c.Name, m.Volume)
			}
			if m.Volume == "" && !pathRE.MatchString(m.RepoPath) {
				ps.fail("%s: invalid repo path %q", c.Name, m.RepoPath)
			}
		}
		for _, d := range c.DependsOn {
			if ps.service(d) == nil {
				ps.fail("%s: depends on unknown service %q", c.Name, d)
			}
		}
	}
}

func validTarget(t string) bool {
	return strings.HasPrefix(t, "/") && pathRE.MatchString(t) && !slices.Contains(strings.Split(t, "/"), "..") && t != "/"
}

func ptrs(cs []Container) []*Container {
	out := make([]*Container, len(cs))
	for i := range cs {
		out[i] = &cs[i]
	}
	return out
}

// NormalizeImage applies Docker's short-name rules (alpine ->
// docker.io/library/alpine) and refuses local images, which may belong to
// another project.
func NormalizeImage(ref string) (string, error) {
	if !imageRE.MatchString(ref) || strings.Contains(ref, "..") {
		return "", fmt.Errorf("invalid image %q", ref)
	}
	first, _, hasSlash := strings.Cut(ref, "/")
	if !hasSlash || !strings.ContainsAny(first, ".:") && first != "localhost" {
		if !hasSlash {
			ref = "library/" + ref
		}
		ref = "docker.io/" + ref
	}
	if strings.HasPrefix(ref, "localhost/") || strings.HasPrefix(ref, "localhost:") {
		return "", fmt.Errorf("local image %q can't be used (it may belong to another project)", ref)
	}
	if strings.Contains(ref, "@") && validate.Image(ref) != nil {
		return "", fmt.Errorf("invalid image digest in %q", ref)
	}
	return ref, nil
}

// Pinned reports whether ref is already pinned by digest.
func Pinned(ref string) bool { return validate.Image(ref) == nil }

// FromImages lists the external images a Dockerfile's FROM lines use.
func FromImages(dockerfile string) ([]string, error) {
	var out []string
	_, err := rewriteFrom(dockerfile, func(img string) (string, error) {
		out = append(out, img)
		return img, nil
	})
	return out, err
}

// RewriteFrom replaces each external FROM image with pin(image).
func RewriteFrom(dockerfile string, pin func(string) (string, error)) (string, error) {
	return rewriteFrom(dockerfile, pin)
}

func rewriteFrom(dockerfile string, fn func(string) (string, error)) (string, error) {
	stages := map[string]bool{}
	lines := strings.Split(dockerfile, "\n")
	for i, line := range lines {
		f := strings.Fields(line)
		if len(f) == 0 || !strings.EqualFold(f[0], "FROM") {
			continue
		}
		if strings.HasSuffix(strings.TrimSpace(line), "\\") {
			return "", errors.New("FROM lines can't continue onto the next line")
		}
		j := 1
		for j < len(f) && strings.HasPrefix(f[j], "--") {
			j++
		}
		if j == len(f) {
			return "", errors.New("empty FROM line")
		}
		img := f[j]
		earlier := stages[strings.ToLower(img)]
		if j+2 < len(f) && strings.EqualFold(f[j+1], "AS") {
			stages[strings.ToLower(f[j+2])] = true
		}
		if img == "scratch" || earlier {
			continue
		}
		if strings.Contains(img, "$") {
			return "", fmt.Errorf("FROM %s: variables in FROM aren't supported", img)
		}
		norm, err := NormalizeImage(img)
		if err != nil {
			return "", err
		}
		pinned, err := fn(norm)
		if err != nil {
			return "", err
		}
		f[j] = pinned
		lines[i] = strings.Join(f, " ")
	}
	return strings.Join(lines, "\n"), nil
}

// StripJSONC removes // and /* */ comments and trailing commas, leaving
// strings untouched, so encoding/json can read devcontainer.json.
func StripJSONC(in []byte) []byte {
	return stripTrailingCommas(stripComments(in))
}

// scan calls fn for each byte outside strings; fn returns how many bytes it
// consumed (0 = copy this byte).
func scan(in []byte, fn func(i int, out *bytes.Buffer) int) []byte {
	var out bytes.Buffer
	inStr, esc := false, false
	for i := 0; i < len(in); i++ {
		c := in[i]
		if inStr {
			out.WriteByte(c)
			switch {
			case esc:
				esc = false
			case c == '\\':
				esc = true
			case c == '"':
				inStr = false
			}
			continue
		}
		if c == '"' {
			inStr = true
			out.WriteByte(c)
			continue
		}
		if n := fn(i, &out); n > 0 {
			i += n - 1
			continue
		}
		out.WriteByte(c)
	}
	return out.Bytes()
}

func stripComments(in []byte) []byte {
	return scan(in, func(i int, out *bytes.Buffer) int {
		if in[i] != '/' || i+1 >= len(in) {
			return 0
		}
		switch in[i+1] {
		case '/':
			j := i
			for j < len(in) && in[j] != '\n' {
				j++
			}
			return j - i
		case '*':
			j := i + 2
			for j+1 < len(in) && !(in[j] == '*' && in[j+1] == '/') {
				j++
			}
			out.WriteByte(' ')
			return min(j+2, len(in)) - i
		}
		return 0
	})
}

func stripTrailingCommas(in []byte) []byte {
	return scan(in, func(i int, out *bytes.Buffer) int {
		if in[i] != ',' {
			return 0
		}
		j := i + 1
		for j < len(in) && strings.ContainsRune(" \t\r\n", rune(in[j])) {
			j++
		}
		if j < len(in) && (in[j] == '}' || in[j] == ']') {
			return 1 // drop the comma
		}
		return 0
	})
}
