//go:build integration

package integration

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"strikecamp/internal/flow"
	"strikecamp/internal/host/podman"
	"strikecamp/internal/host/project"
)

// Your packages are installed in a camp-owned layer, through a proxy that
// allows only package mirrors. Configs in the fake home (.tmux.conf,
// nvim, starship.toml) add tmux, neovim and starship; starship comes from
// its pinned, checksummed release (Debian 12 has no package). Needs
// internet (deb.debian.org, github.com).
func TestPersonalPackages(t *testing.T) {
	t.Setenv("STRIKECAMP_PACKAGES", "")
	cfg, _ := flow.ConfigDir()
	list := flow.PackagesPath(cfg)
	os.MkdirAll(filepath.Dir(list), 0o700)
	if err := os.WriteFile(list, []byte("tree\napt:camp-no-such-pkg\ndnf:only-on-fedora\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Remove(list) })
	ui := &scriptUI{confirm: yes}
	f := newConfigFixture(t, project.NewOptions{}, nil, ui)
	if out := f.sh(`for c in tree tmux nvim starship; do command -v $c >/dev/null && echo "has $c" || echo "no $c"; done`); !strings.Contains(out, "has tree") ||
		!strings.Contains(out, "has tmux") || !strings.Contains(out, "has nvim") || !strings.Contains(out, "has starship") {
		t.Fatalf("packages: %s", out)
	}
	if out := f.sh(`starship --version | head -1`); !strings.Contains(out, "1.28.1") {
		t.Errorf("starship version: %q", out)
	}
	said := strings.Join(ui.messages, "\n")
	if !strings.Contains(said, "not installed: camp-no-such-pkg") || strings.Contains(said, "only-on-fedora") {
		t.Errorf("missing packages not reported right:\n%s", said)
	}
	ctx := context.Background()
	img, err := podman.Run(ctx, "container", "inspect", "--format", "{{.ImageName}}", f.p.ShellName())
	img = strings.TrimSpace(img)
	if err != nil || !strings.HasPrefix(img, "localhost/camp-personal:") {
		t.Fatalf("dev container runs %q (%v)", img, err)
	}
	// The layer belongs to camp, not to any project, so done keeps it.
	if l, err := podman.LabelsOf(ctx, podman.Image, img); err != nil || l[podman.LabelProject] != "_personal" {
		t.Errorf("layer labels %v %v", l, err)
	}
	// The build's proxy and networks are gone.
	for _, k := range []podman.Kind{podman.Container, podman.Network} {
		if n, _ := podman.ListOwned(ctx, k, "_personal"); len(n) > 0 {
			t.Errorf("left over %s: %v", k, n)
		}
	}
	// A second open reuses the layer.
	before, _ := podman.Run(ctx, "image", "inspect", "--format", "{{.Id}}", img)
	if err := flow.Open(f.ctx, f.name, flow.OpenOptions{UI: ui}); err != nil {
		t.Fatal(err)
	}
	after, _ := podman.Run(ctx, "image", "inspect", "--format", "{{.Id}}", img)
	if before != after {
		t.Error("layer rebuilt with the same packages")
	}
}
