//go:build integration

package integration

import (
	"context"
	"strings"
	"testing"

	"strikecamp/internal/flow"
	"strikecamp/internal/host/podman"
	"strikecamp/internal/host/project"
)

// camp os: the next open recreates the dev container on the new image
// without a prompt (the host chose it; rule 7 is about the repo's config),
// keeping the work volume and uncommitted work in it.
func TestSwitchOS(t *testing.T) {
	// A repo with no devcontainer.json (one camp creates names its image).
	f := newConfigFixture(t, project.NewOptions{}, map[string]string{"README.md": "hi\n"}, nil)
	f.sh(`echo wip > /work/repo/unsaved.txt`)
	fed, _ := project.FindOS("fedora")
	if err := f.p.SetImage(fed.Image); err != nil {
		t.Fatal(err)
	}
	ui := &scriptUI{confirm: func(string) bool { return false }}
	if err := flow.Open(f.ctx, f.name, flow.OpenOptions{UI: ui}); err != nil {
		t.Fatal(err)
	}
	if len(ui.asked) != 0 {
		t.Errorf("asked %v", ui.asked)
	}
	out, err := podman.Run(context.Background(), "container", "inspect", "--format", "{{.ImageName}}", f.p.ShellName())
	if err != nil || strings.TrimSpace(out) != fed.Image {
		t.Errorf("container runs %q (%v), want %s", out, err, fed.Image)
	}
	if out := f.sh(`cat /work/repo/unsaved.txt; grep -o 'Fedora Linux' /etc/os-release | head -1`); !strings.Contains(out, "wip") || !strings.Contains(out, "Fedora Linux") {
		t.Errorf("after switch: %q", out)
	}
}
