// Package podman manages labeled Podman resources. Every resource camp
// creates carries strikecamp.* labels, and deletion is refused for anything
// not labeled for the project. Nothing here ever prunes or resets.
package podman

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"

	"strikecamp/internal/host/run"
)

// Labels.
const (
	LabelManaged = "strikecamp.managed"
	LabelProject = "strikecamp.project"
	LabelRole    = "strikecamp.role"
	LabelTest    = "strikecamp.test"
)

// Roles. Volumes that are not work or staging are data volumes (service
// state) and are checked separately by done.
const (
	RoleWork    = "work"
	RoleStaging = "staging"
	RoleData    = "data"
	RoleShell   = "shell"
	RoleCheck   = "check"
	RoleNet     = "net"
	RoleEgress  = "egress"
	RoleProxy   = "proxy"
	RoleBuild   = "build"
	RoleCode    = "code"
	RoleAI      = "ai"
	RoleImage   = "image"
	RoleService = "service"
	RoleRelay   = "relay"           // Docker port relay (engine.go)
	LabelSpec   = "strikecamp.spec" // hash of the create arguments
)

// Kind is a Podman resource type.
type Kind string

const (
	Container Kind = "container"
	Volume    Kind = "volume"
	Network   Kind = "network"
	Image     Kind = "image"
)

// Kinds lists every kind, in teardown order.
var Kinds = []Kind{Container, Image, Volume, Network}

// ErrNotFound is returned for a resource that does not exist.
var ErrNotFound = errors.New("not found")

// Hardening is applied to every container camp creates. Podman passes host
// proxy variables into containers by default (--http-proxy) and can be
// configured to pass the whole host environment (--env-host); both are
// forced off. No container ever gets a bind mount of a host path.
var Hardening = []string{
	"--env-host=false",
	"--http-proxy=false",
	"--security-opt", "no-new-privileges",
	"--pull", "never",
}

// HardeningSudo is Hardening without no-new-privileges, for the dev shell
// that runs as the user with sudo.
func HardeningSudo() []string {
	var out []string
	for i := 0; i < len(Hardening); i++ {
		if Hardening[i] == "--security-opt" && Hardening[i+1] == "no-new-privileges" {
			i++
			continue
		}
		out = append(out, Hardening[i])
	}
	return out
}

// Networked is added for containers on a project network: drop the host's
// DNS search domains (e.g. a VPN's) from the container's resolv.conf.
var Networked = []string{"--dns-search", "."}

// Run runs the engine (Podman, or rootless Docker: engine.go) with
// Podman-style args and returns stdout.
func Run(ctx context.Context, args ...string) (string, error) {
	return exec(ctx, nil, args)
}

// RunInput is Run, feeding stdin.
func RunInput(ctx context.Context, stdin io.Reader, args ...string) (string, error) {
	return exec(ctx, stdin, args)
}

// GlobalArgs go before every podman subcommand. mounts.conf (Fedora's
// default mounts /usr/share/rhel/secrets, which holds subscription
// certificates on RHEL) would put host files into every container and
// build; it's switched off.
//
// On macOS camp talks to its own VM instead (machine.go), whose podman has
// no such default mounts (Fedora CoreOS); Verify checks every container's
// mounts either way.
func GlobalArgs() []string {
	if remote {
		return []string{"--connection", MachineName}
	}
	return []string{"--default-mounts-file", "/dev/null"}
}

// Labels returns the labels every resource of project carries.
func Labels(project, role string) map[string]string {
	m := map[string]string{LabelManaged: "1", LabelProject: project, LabelRole: role}
	if id := os.Getenv("STRIKECAMP_TEST_ID"); id != "" {
		m[LabelTest] = id
	}
	return m
}

// LabelArgs returns Labels as --label flags, in a stable order.
func LabelArgs(project, role string) []string {
	m := Labels(project, role)
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	var a []string
	for _, k := range keys {
		a = append(a, "--label", k+"="+m[k])
	}
	return a
}

// LabelList returns Labels as key=value pairs, in a stable order.
func LabelList(project, role string) []string {
	var out []string
	for i, a := range LabelArgs(project, role) {
		if i%2 == 1 {
			out = append(out, a)
		}
	}
	return out
}

// OwnedBy reports whether labels say a resource belongs to project.
func OwnedBy(l map[string]string, project string) bool {
	if l[LabelManaged] != "1" || l[LabelProject] != project {
		return false
	}
	if id := os.Getenv("STRIKECAMP_TEST_ID"); id != "" && l[LabelTest] != id {
		return false
	}
	return true
}

// LabelsOf inspects a resource and returns its labels, or ErrNotFound.
func LabelsOf(ctx context.Context, kind Kind, name string) (map[string]string, error) {
	out, err := Run(ctx, string(kind), "inspect", "--format", labelsFormat(kind), name)
	if err != nil {
		// Only on failure, tell "missing" apart from other errors.
		if exists, eerr := Exists(ctx, kind, name); eerr == nil && !exists {
			return nil, ErrNotFound
		}
		return nil, err
	}
	var l map[string]string
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &l); err != nil {
		return nil, fmt.Errorf("parse labels of %s %s: %w", kind, name, err)
	}
	return l, nil
}

// Exists reports whether a resource exists.
func Exists(ctx context.Context, kind Kind, name string) (bool, error) {
	_, err := Run(ctx, string(kind), "exists", name)
	if err == nil {
		return true, nil
	}
	if run.ExitCode(err) == 1 {
		return false, nil
	}
	return false, err
}

// CheckOwned returns ErrNotFound if the resource is missing, an error if it
// exists but is not labeled for project, and nil if it is ours.
func CheckOwned(ctx context.Context, kind Kind, name, project string) error {
	l, err := LabelsOf(ctx, kind, name)
	if err != nil {
		return err
	}
	if !OwnedBy(l, project) {
		return fmt.Errorf("%s %s exists but is not labeled for project %q", kind, name, project)
	}
	return nil
}

// Remove deletes a resource only after confirming it carries this project's
// labels. A missing resource is not an error.
func Remove(ctx context.Context, kind Kind, name, project string) error {
	err := CheckOwned(ctx, kind, name, project)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("refusing to delete: %w", err)
	}
	switch kind {
	case Container:
		_, err = Run(ctx, "rm", "--force", "--time", "5", name)
	case Volume:
		_, err = Run(ctx, "volume", "rm", name)
	case Network:
		_, err = Run(ctx, "network", "rm", name)
	case Image:
		_, err = Run(ctx, "image", "rm", name)
	}
	return err
}

// ListOwned returns names of resources of a kind labeled for project.
func ListOwned(ctx context.Context, kind Kind, project string) ([]string, error) {
	return list(ctx, kind, []string{"label=" + LabelManaged + "=1", "label=" + LabelProject + "=" + project},
		func(l map[string]string) bool { return OwnedBy(l, project) })
}

// ListByTestID returns resources carrying a strikecamp.test label of id.
func ListByTestID(ctx context.Context, kind Kind, id string) (map[string]string, error) {
	out := map[string]string{}
	_, err := list(ctx, kind, []string{"label=" + LabelTest + "=" + id}, func(l map[string]string) bool {
		return l[LabelTest] == id
	}, func(name string, l map[string]string) { out[name] = l[LabelProject] })
	return out, err
}

func list(ctx context.Context, kind Kind, filters []string, keep func(map[string]string) bool,
	visit ...func(string, map[string]string)) ([]string, error) {
	var args []string
	switch kind {
	case Container:
		args = []string{"ps", "-a", "--format", "{{.Names}}"}
	case Volume:
		args = []string{"volume", "ls", "--format", "{{.Name}}"}
	case Network:
		args = []string{"network", "ls", "--format", "{{.Name}}"}
	case Image:
		args = []string{"image", "ls", "--format", "{{.Repository}}:{{.Tag}}|{{.ID}}"}
	}
	for _, f := range filters {
		args = append(args, "--filter", f)
	}
	out, err := Run(ctx, args...)
	if err != nil {
		return nil, err
	}
	found := strings.Fields(out)
	for i, n := range found {
		if kind == Image {
			// Layers a build cache keeps have no name: use their ID.
			tag, id, _ := strings.Cut(n, "|")
			if n = tag; strings.Contains(tag, "<none>") {
				n = id
			}
			found[i] = n
		}
	}
	all, err := labelsOfAll(ctx, kind, found)
	if err != nil {
		return nil, err
	}
	var names []string
	for i, n := range found {
		if l := all[i]; l != nil && keep(l) {
			names = append(names, n)
			for _, v := range visit {
				v(n, l)
			}
		}
	}
	return names, nil
}

// labelsOfAll is LabelsOf for many resources, in one engine call if it can
// be. One gone since it was listed (deleted by another camp, or an image
// layer that went with its image) has nil labels.
func labelsOfAll(ctx context.Context, kind Kind, names []string) ([]map[string]string, error) {
	if len(names) == 0 {
		return nil, nil
	}
	all := make([]map[string]string, len(names))
	if engine != EngineApptainer {
		args := append([]string{string(kind), "inspect", "--format", labelsFormat(kind)}, names...)
		if out, err := Run(ctx, args...); err == nil {
			lines := strings.Split(strings.TrimSpace(out), "\n")
			ok := len(lines) == len(names)
			for i := 0; ok && i < len(lines); i++ {
				all[i] = map[string]string{}
				ok = json.Unmarshal([]byte(lines[i]), &all[i]) == nil
			}
			if ok {
				return all, nil
			}
		}
	}
	for i, n := range names {
		l, err := LabelsOf(ctx, kind, n)
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		all[i] = l
	}
	return all, nil
}

func labelsFormat(kind Kind) string {
	if kind == Container {
		return "{{json .Config.Labels}}"
	}
	return "{{json .Labels}}"
}

// Pid is the process ID of project's running container name, or 0 if it
// exists but isn't running. Like CheckOwned, it fails for a missing
// container or one that isn't the project's.
func Pid(ctx context.Context, name, project string) (int, error) {
	if engine != EngineApptainer {
		out, err := Run(ctx, "container", "inspect", "--format", "{{.State.Running}} {{.State.Pid}} {{json .Config.Labels}}", name)
		if f := strings.SplitN(strings.TrimSpace(out), " ", 3); err == nil && len(f) == 3 {
			var l map[string]string
			pid, perr := strconv.Atoi(f[1])
			if perr == nil && json.Unmarshal([]byte(f[2]), &l) == nil && OwnedBy(l, project) {
				if f[0] != "true" {
					pid = 0
				}
				return pid, nil
			}
		}
	}
	if err := CheckOwned(ctx, Container, name, project); err != nil {
		return 0, err
	}
	return 0, fmt.Errorf("can't tell whether %s is running", name)
}

// RunningOwned lists project's running containers.
func RunningOwned(ctx context.Context, project string) ([]string, error) {
	args := []string{"ps", "--format", "{{.Names}}"}
	for k, v := range Labels(project, "") {
		if k != LabelRole {
			args = append(args, "--filter", "label="+k+"="+v)
		}
	}
	out, err := Run(ctx, args...)
	return strings.Fields(out), err
}

// EnsureVolume creates a labeled volume unless this project already owns it.
func EnsureVolume(ctx context.Context, name, project, role string) error {
	err := CheckOwned(ctx, Volume, name, project)
	if !errors.Is(err, ErrNotFound) {
		return err
	}
	args := append([]string{"volume", "create"}, LabelArgs(project, role)...)
	_, err = Run(ctx, append(args, name)...)
	return err
}

// EnsureInternalNetwork creates the project's --internal network: containers
// on it reach each other but have no route to the internet, host or LAN.
func EnsureInternalNetwork(ctx context.Context, name, project string) error {
	return ensureNetwork(ctx, name, project, RoleNet, true)
}

// EnsureEgressNetwork creates the network only the proxy joins to reach out.
func EnsureEgressNetwork(ctx context.Context, name, project string) error {
	return ensureNetwork(ctx, name, project, RoleEgress, false)
}

func ensureNetwork(ctx context.Context, name, project, role string, internal bool) error {
	err := CheckOwned(ctx, Network, name, project)
	if !errors.Is(err, ErrNotFound) {
		return err
	}
	args := []string{"network", "create"}
	if internal {
		args = append(args, "--internal")
	}
	args = append(args, LabelArgs(project, role)...)
	_, err = Run(ctx, append(args, name)...)
	if err == nil || !strings.Contains(err.Error(), "free subnet") && !strings.Contains(err.Error(), "non-overlapping") {
		return err
	}
	// Another camp process can take the subnet we picked between our look
	// and our create: pick again a few times.
	for range 5 {
		subnet, ferr := fallbackSubnet(ctx)
		if ferr != nil {
			return fmt.Errorf("%w (fallback: %v)", err, ferr)
		}
		_, err = Run(ctx, append(args, "--subnet", subnet, name)...)
		if err == nil || !strings.Contains(err.Error(), "already used") {
			return err
		}
	}
	return err
}

// Running reports whether a container is running.
func Running(ctx context.Context, name string) (bool, error) {
	out, err := Run(ctx, "container", "inspect", "--format", "{{.State.Running}}", name)
	return strings.TrimSpace(out) == "true", err
}

type mountInfo struct {
	Type        string
	Name        string
	Source      string
	Destination string
}

// Verify checks, after creation, that a container has only the named volumes
// asked for (destination -> volume) and no environment beyond the image's
// own and wantEnv. It guards against containers.conf adding mounts or env.
func Verify(ctx context.Context, name, image string, wantVolumes map[string]string, wantEnv []string) error {
	out, err := Run(ctx, "container", "inspect", "--format", "{{json .Mounts}}\n{{json .Config.Env}}", name)
	if err != nil {
		return err
	}
	parts := strings.SplitN(strings.TrimSpace(out), "\n", 2)
	if len(parts) != 2 {
		return fmt.Errorf("verify %s: unexpected inspect output", name)
	}
	var mounts []mountInfo
	var env []string
	if err := json.Unmarshal([]byte(parts[0]), &mounts); err != nil {
		return err
	}
	if err := json.Unmarshal([]byte(parts[1]), &env); err != nil {
		return err
	}
	for _, m := range mounts {
		if m.Type != "volume" || wantVolumes[m.Destination] != m.Name {
			return fmt.Errorf("container %s has unexpected mount %s %s -> %s; check containers.conf", name, m.Type, m.Source, m.Destination)
		}
	}
	if len(mounts) != len(wantVolumes) {
		return fmt.Errorf("container %s has %d mounts, want %d", name, len(mounts), len(wantVolumes))
	}
	imgOut, err := Run(ctx, "image", "inspect", "--format", "{{json .Config.Env}}", image)
	if err != nil {
		return err
	}
	var imgEnv []string
	if err := json.Unmarshal([]byte(strings.TrimSpace(imgOut)), &imgEnv); err != nil {
		return err
	}
	allowed := map[string]bool{}
	for _, kv := range append(imgEnv, wantEnv...) {
		allowed[kv] = true
	}
	for _, kv := range env {
		k, _, _ := strings.Cut(kv, "=")
		if allowed[kv] || k == "HOSTNAME" || k == "HOME" || k == "TERM" || kv == "container=podman" {
			continue
		}
		return fmt.Errorf("container %s has unexpected environment variable %s; check containers.conf", name, k)
	}
	return nil
}

// ListManaged returns every camp resource of a kind (name -> project);
// under tests, only this run's.
func ListManaged(ctx context.Context, kind Kind) (map[string]string, error) {
	out := map[string]string{}
	_, err := list(ctx, kind, []string{"label=" + LabelManaged + "=1"}, func(l map[string]string) bool {
		if l[LabelManaged] != "1" || l[LabelProject] == "" {
			return false
		}
		if id := os.Getenv("STRIKECAMP_TEST_ID"); id != "" && l[LabelTest] != id {
			return false
		}
		return true
	}, func(name string, l map[string]string) { out[name] = l[LabelProject] })
	return out, err
}

// DiskUsage is the total size podman reports for images, containers and
// volumes. Deltas show what a removal freed (shared image layers only
// count once they're really gone).
func DiskUsage(ctx context.Context) (int64, error) {
	if engine == EngineDocker {
		out, err := Run(ctx, "system", "df", "--format", "{{.Size}}")
		if err != nil {
			return 0, err
		}
		var total int64
		for _, l := range strings.Split(out, "\n") {
			total += parseSize(l)
		}
		return total, nil
	}
	out, err := Run(ctx, "system", "df", "--format", "json")
	if err != nil {
		return 0, err
	}
	var rows []struct{ RawSize int64 }
	if err := json.Unmarshal([]byte(out), &rows); err != nil {
		return 0, err
	}
	var total int64
	for _, r := range rows {
		total += r.RawSize
	}
	return total, nil
}
