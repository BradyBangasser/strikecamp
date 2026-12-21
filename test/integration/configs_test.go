//go:build integration

package integration

import (
	"strings"
	"testing"

	"strikecamp/internal/flow"
)

// --- Rule 2 exception: listed personal configs are copied, never secrets. ---

func TestConfigsCopiedWithoutSecrets(t *testing.T) {
	f := newFixture(t)
	ui := &scriptUI{confirm: yes}
	// The fixture's open already copied them; copy again, with a UI.
	f.sh(`rm -f "$HOME/.cache/strikecamp-configs"`)
	if err := flow.Open(f.ctx, f.name, flow.OpenOptions{UI: ui}); err != nil {
		t.Fatal(err)
	}
	home := strings.TrimSpace(f.sh(`printf %s "$HOME"`))
	for _, rel := range []string{".bashrc", ".claude/skills/demo/SKILL.md", ".inputrc"} {
		if out := f.sh("test -f " + home + "/" + rel + " && echo yes || echo no"); strings.TrimSpace(out) != "yes" {
			t.Errorf("%s not copied", rel)
		}
	}
	// The image has no nvim, starship or tmux: their configs stay out.
	for _, rel := range []string{".config/nvim", ".config/starship.toml", ".tmux.conf"} {
		if out := f.sh("test -e " + home + "/" + rel + " && echo yes || echo no"); strings.TrimSpace(out) != "no" {
			t.Errorf("%s copied though the image lacks its program", rel)
		}
	}
	// .bashrc execs a missing program; the shell survives and reads on.
	if out := f.sh(`bash -ic 'campt; campt2' 2>/dev/null`); !strings.Contains(out, "camp-alias-ok") || !strings.Contains(out, "camp-after-exec") {
		t.Errorf("shell didn't survive the failed exec: %q", out)
	}
	if out := f.sh(`STRIKECAMP= bash -ic 'echo "S=$STRIKECAMP"' 2>/dev/null`); !strings.Contains(out, "S=1") {
		t.Errorf("STRIKECAMP not set by the copied .bashrc: %q", out)
	}
	if out := f.sh(`cat ` + home + `/.inputrc`); !strings.Contains(out, "camp-overlay") {
		t.Errorf("container-only .inputrc didn't replace the home one: %q", out)
	}
	// Nothing secret-looking, denied or linked to a denied place got in.
	out := f.sh(`ls -a ` + home + ` ` + home + `/.claude/skills/demo; grep -rs FAKE ` + home + ` || true`)
	for _, bad := range []string{".bash_aliases", ".ssh", "key.md", ".credentials.json", "FAKESECRET", "ghp_FAKE"} {
		if strings.Contains(out, bad) {
			t.Errorf("container home has %s:\n%s", bad, out)
		}
	}
	// The user was told what was skipped and why, without secret values.
	said := strings.Join(ui.messages, "\n")
	for _, want := range []string{
		"~/.bash_aliases: line 1 looks like a GitHub token",
		"~/.claude/skills/demo/key.md: links to a folder that is never copied",
		"not in the dev image, so their configs weren't copied",
		"nvim (.config/nvim)", "tmux (.tmux.conf)",
		"~/.bashrc runs programs the dev image doesn't have (line 2 camp-missing-tool)",
		"container-only versions: .inputrc",
	} {
		if !strings.Contains(said, want) {
			t.Errorf("not reported: %q in\n%s", want, said)
		}
	}
	if strings.Contains(said, "ghp_FAKE") || strings.Contains(said, "FAKESECRET") {
		t.Errorf("a secret was shown:\n%s", said)
	}
	// Reopening a kept container doesn't overwrite changes made inside.
	f.sh(`echo changed >> "$HOME/.bashrc"`)
	if err := flow.Open(f.ctx, f.name, flow.OpenOptions{UI: ui}); err != nil {
		t.Fatal(err)
	}
	if out := f.sh(`tail -1 "$HOME/.bashrc"`); strings.TrimSpace(out) != "changed" {
		t.Errorf("configs re-copied over the container's changes: %q", out)
	}
}
