package project

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"
)

// SandboxOptions are the inputs to NewSandbox.
type SandboxOptions struct {
	Name     string   // "" picks the next free box-N
	OS       string   // a key from OSes; default yours
	Kits     []string // languages: tools and registries
	Packages []string // other tools and distro packages, already checked
	Allow    []string // more domains or presets
	Ports    []int
	Code     bool // VS Code beside the shell
}

// sandboxWords are camp sandbox's subcommands, so not names.
var sandboxWords = []string{"list", "rm"}

// NotSandbox is an error if p is a sandbox, for commands about a repo.
func (p *Project) NotSandbox() error {
	if !p.Sandbox {
		return nil
	}
	return fmt.Errorf("%s is a sandbox, with no repo or remote; `camp sandbox %s` opens it and `camp sandbox rm %s` deletes it", p.Name, p.Name, p.Name)
}

// NewSandbox records a sandbox. Its proxy allows its OS's package mirror
// and its languages' registries, plus o.Allow.
func NewSandbox(o SandboxOptions) (*Project, error) {
	if o.OS == "" {
		o.OS = DefaultOSKey()
	}
	base, err := FindOS(o.OS)
	if err != nil {
		return nil, err
	}
	for _, k := range o.Kits {
		if _, ok := FindKit(k); !ok {
			return nil, fmt.Errorf("unknown language %q (languages: %s)", k, KitKeys())
		}
	}
	allow, err := ExpandAllowStrict(slices.Concat([]string{base.Distro}, toolPresets(slices.Concat(o.Kits, o.Packages)), o.Allow))
	if err != nil {
		return nil, err
	}
	if err := validateNetwork(allow, o.Ports); err != nil {
		return nil, err
	}
	if slices.Contains(sandboxWords, o.Name) {
		return nil, fmt.Errorf("%q is a `camp sandbox` command; pick another name", o.Name)
	}
	auto := o.Name == ""
	for n := 1; ; n++ {
		if auto {
			o.Name = fmt.Sprintf("box-%d", n)
		}
		dir, err := projectDir(o.Name)
		if err != nil {
			return nil, err
		}
		if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
			return nil, err
		}
		if err := os.Mkdir(dir, 0o700); os.IsExist(err) {
			if auto {
				continue
			}
			return nil, fmt.Errorf("%q already exists at %s", o.Name, dir)
		} else if err != nil {
			return nil, err
		}
		p := &Project{Name: o.Name, Branch: "main", Image: base.Image, Allowlist: allow, Ports: o.Ports, Kits: o.Kits,
			Packages: o.Packages, Code: o.Code, Env: EnvMine, Sandbox: true, CreatedAt: time.Now().UTC(), dir: dir}
		if err := p.Save(); err != nil {
			os.RemoveAll(dir)
			return nil, err
		}
		return p, nil
	}
}
