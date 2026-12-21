package config

import (
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
)

// Approved is the plan the user approved, plus the digest each image
// reference was pinned to at approval. It is kept on the host only.
type Approved struct {
	Plan Plan              `json:"plan"`
	Pins map[string]string `json:"pins,omitempty"` // image ref -> ref@sha256:...
}

// Equal reports whether two plans would run the same thing.
func Equal(a, b *Plan) bool {
	ja, _ := json.Marshal(a)
	jb, _ := json.Marshal(b)
	return string(ja) == string(jb)
}

// Images lists every external image the plan uses (container images and
// Dockerfile FROM lines), unpinned or pinned, sorted.
func (p *Plan) Images() []string {
	set := map[string]bool{}
	for _, c := range p.All() {
		if c.Image != "" {
			set[c.Image] = true
		}
		if c.Build != nil {
			imgs, _ := FromImages(c.Build.Text)
			for _, i := range imgs {
				set[i] = true
			}
		}
	}
	return sortedKeys(set)
}

// All returns the dev container followed by the services.
func (p *Plan) All() []*Container {
	return append([]*Container{&p.Dev}, ptrs(p.Services)...)
}

// ServiceNames lists the services, which containers reach directly.
func (p *Plan) ServiceNames() []string {
	var out []string
	for _, c := range p.Services {
		out = append(out, c.Name)
	}
	return out
}

// Volumes lists the named data volumes the plan uses.
func (p *Plan) Volumes() []string {
	set := map[string]bool{}
	for _, c := range p.All() {
		for _, m := range c.Mounts {
			if m.Volume != "" {
				set[m.Volume] = true
			}
		}
	}
	return sortedKeys(set)
}

// Render is the plan as the approval screen shows it: one fact per line,
// stable order, so a diff of two renders is readable.
func (p *Plan) Render() string {
	var b strings.Builder
	w := func(format string, a ...any) { fmt.Fprintf(&b, format+"\n", a...) }
	if p.Source == "" {
		w("config: none in the repo (default dev container)")
	} else {
		w("config: %s", p.Source)
	}
	if len(p.Allow) > 0 {
		w("outbound allowlist: %s", strings.Join(p.Allow, ", "))
	}
	if len(p.Extensions) > 0 {
		w("VS Code extensions: %s", strings.Join(p.Extensions, ", "))
	}
	if p.User != "" {
		w("shell user: %s", p.User)
	}
	for _, c := range p.All() {
		label := "service " + c.Name
		if c == &p.Dev {
			label = "dev container"
		}
		w("%s:", label)
		if c.Image != "" {
			w("  image: %s", c.Image)
		}
		if c.Build != nil {
			ctx := c.Build.Context
			if ctx == "" {
				ctx = "(repo root)"
			}
			w("  build: %s (context %s)", c.Build.Dockerfile, ctx)
			for _, k := range sortedKeys(c.Build.Args) {
				w("    arg %s=%s", k, c.Build.Args[k])
			}
			if c.Build.Target != "" {
				w("    target %s", c.Build.Target)
			}
			for _, line := range strings.Split(strings.TrimRight(c.Build.Text, "\n"), "\n") {
				w("    | %s", line)
			}
		}
		if c.User != "" {
			w("  user: %s", c.User)
		}
		if c.WorkDir != "" {
			w("  working dir: %s", c.WorkDir)
		}
		if len(c.Entrypoint) > 0 {
			w("  entrypoint: %q", c.Entrypoint)
		}
		if len(c.Command) > 0 {
			w("  command: %q", c.Command)
		}
		for _, k := range sortedKeys(c.Env) {
			w("  env %s=%s", k, c.Env[k])
		}
		ports := slices.Clone(c.Ports)
		sort.Slice(ports, func(i, j int) bool { return ports[i].Host < ports[j].Host })
		for _, pt := range ports {
			w("  port 127.0.0.1:%d -> %d", pt.Host, pt.Container)
		}
		for _, m := range c.Mounts {
			mode := ""
			if m.ReadOnly {
				mode = " (read-only)"
			}
			if m.Volume != "" {
				w("  data volume %s -> %s%s", m.Volume, m.Target, mode)
			} else {
				w("  repo dir %s -> %s%s", "/"+m.RepoPath, m.Target, mode)
			}
		}
		if len(c.DependsOn) > 0 {
			w("  starts after: %s", strings.Join(c.DependsOn, ", "))
		}
	}
	for _, set := range []struct {
		name string
		cmds []Command
	}{{"on create", p.Create}, {"on start", p.Start}} {
		for _, c := range set.cmds {
			name := ""
			if c.Name != "" {
				name = " [" + c.Name + "]"
			}
			if c.Shell != "" {
				w("runs %s%s: %s", set.name, name, c.Shell)
			} else {
				w("runs %s%s: %q", set.name, name, c.Args)
			}
		}
	}
	for _, n := range p.Notes {
		w("note: %s", n)
	}
	return b.String()
}

// Diff returns a line diff of two texts: "  " unchanged, "- " removed,
// "+ " added.
func Diff(a, b string) string {
	x := strings.Split(strings.TrimRight(a, "\n"), "\n")
	y := strings.Split(strings.TrimRight(b, "\n"), "\n")
	if a == "" {
		x = nil
	}
	// Longest common subsequence; config renders are small.
	n, m := len(x), len(y)
	l := make([][]int, n+1)
	for i := range l {
		l[i] = make([]int, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if x[i] == y[j] {
				l[i][j] = l[i+1][j+1] + 1
			} else {
				l[i][j] = max(l[i+1][j], l[i][j+1])
			}
		}
	}
	var out strings.Builder
	i, j := 0, 0
	for i < n || j < m {
		switch {
		case i < n && j < m && x[i] == y[j]:
			out.WriteString("  " + x[i] + "\n")
			i, j = i+1, j+1
		case j < m && (i == n || l[i][j+1] >= l[i+1][j]):
			out.WriteString("+ " + y[j] + "\n")
			j++
		default:
			out.WriteString("- " + x[i] + "\n")
			i++
		}
	}
	return out.String()
}
