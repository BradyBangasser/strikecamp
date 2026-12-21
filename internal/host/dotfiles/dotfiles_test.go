package dotfiles

import (
	"archive/tar"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func write(t *testing.T, root, rel, data string) {
	t.Helper()
	p := filepath.Join(root, rel)
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

func skippedFor(b *Bundle, rel string) string {
	for _, s := range b.Skipped {
		if s.Path == rel {
			return s.Reason
		}
	}
	return ""
}

func TestCollect(t *testing.T) {
	home := t.TempDir()
	outside := t.TempDir()
	write(t, home, ".bashrc", "alias ll='ls -la'\neval \"$(starship init bash)\"\n")
	write(t, home, ".bash_aliases", "export GITHUB_TOKEN=ghp_abcdefghijklmnopqrstuvwxyz0123456789\n")
	write(t, home, ".zshrc", "export OPENAI_API_KEY=supersecretvalue123456\n")
	write(t, home, ".config/starship.toml", "[character]\nsuccess_symbol = \"[➜](bold green)\"\n")
	write(t, home, ".config/nvim/init.lua", "vim.opt.number = true\nlocal token = vim.fn.expand('$X')\n")
	write(t, home, ".config/nvim/lua/plugins.lua", "return {}\n")
	write(t, home, ".config/nvim/.git/config", "[remote] url = https://u:pw123456@github.com/x\n")
	write(t, home, ".claude/skills/review/SKILL.md", "# skill\n")
	write(t, home, ".claude/.credentials.json", "{\"t\":\"x\"}")
	write(t, home, ".ssh/id_ed25519", "-----BEGIN OPENSSH PRIVATE KEY-----\n")
	write(t, outside, "secret.txt", "outside\n")
	// Symlinks: one to the outside, one into .ssh, one stow-style inside home.
	os.Symlink(filepath.Join(outside, "secret.txt"), filepath.Join(home, ".inputrc"))
	os.Symlink(filepath.Join(home, ".ssh/id_ed25519"), filepath.Join(home, ".config/nvim/key.lua"))
	write(t, home, "dotfiles/tmux.conf", "set -g mouse on\n")
	os.Symlink(filepath.Join(home, "dotfiles/tmux.conf"), filepath.Join(home, ".tmux.conf"))
	os.Symlink(filepath.Join(home, ".ssh"), filepath.Join(home, ".config/nvim/sshdir"))

	list := []string{".bashrc", ".bash_aliases", ".zshrc", ".inputrc", ".tmux.conf", ".config/starship.toml",
		".config/nvim", ".claude/skills", ".claude/.credentials.json", ".ssh", "../etc/passwd", "/etc/passwd", ".missing"}
	b, err := Collect(home, list, Options{})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{".bashrc", ".claude/skills/review/SKILL.md", ".config/nvim/init.lua", ".config/nvim/lua/plugins.lua",
		".config/starship.toml", ".tmux.conf"}
	if !slices.Equal(b.Files, want) {
		t.Fatalf("files %v\nwant %v\nskipped %+v", b.Files, want, b.Skipped)
	}
	for rel, why := range map[string]string{
		".bash_aliases":             "GitHub token",
		".zshrc":                    "OPENAI_API_KEY=…",
		".inputrc":                  "outside your home",
		".config/nvim/key.lua":      "never copied",
		".claude/.credentials.json": "never copied",
		".ssh":                      "never copied",
		"../etc/passwd":             "not inside",
		"/etc/passwd":               "not inside",
	} {
		if got := skippedFor(b, rel); !strings.Contains(got, why) {
			t.Errorf("%s: skipped reason %q, want %q", rel, got, why)
		}
	}
	for _, s := range b.Skipped {
		if strings.Contains(s.Reason, "ghp_") || strings.Contains(s.Reason, "supersecret") {
			t.Errorf("reason shows the secret: %q", s.Reason)
		}
	}
	// The archive has exactly those files, with their content, no links.
	tr := tar.NewReader(b.Tar())
	var names []string
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if h.Typeflag != tar.TypeReg && h.Typeflag != tar.TypeDir {
			t.Fatalf("unexpected entry %s type %c", h.Name, h.Typeflag)
		}
		if h.Typeflag == tar.TypeReg {
			names = append(names, h.Name)
			data, _ := io.ReadAll(tr)
			if h.Name == ".tmux.conf" && string(data) != "set -g mouse on\n" {
				t.Errorf("tmux.conf content %q", data)
			}
		}
	}
	if !slices.Equal(names, want) && len(names) != len(want) {
		t.Errorf("archive has %v", names)
	}
}

func TestFindSecret(t *testing.T) {
	for _, bad := range []string{
		"-----BEGIN RSA PRIVATE KEY-----",
		"export ANTHROPIC_API_KEY=sk-ant-api03-abcdefghijklmnopqrstuv",
		"AWS_SECRET_ACCESS_KEY=abcd1234abcd1234abcd1234",
		`"github.token": "abcdefgh12345678"`,
		"password: hunter2hunter2",
		"url = https://bob:s3cretpass@example.com/repo",
		"export SLACK=xoxb-1234567890-abcdef",
		"key = AKIAIOSFODNN7EXAMPLE",
	} {
		if FindSecret([]byte("ok\n"+bad+"\n")) == "" {
			t.Errorf("missed %q", bad)
		}
	}
	for _, good := range []string{
		"alias gs='git status'",
		"export GITHUB_TOKEN=$(pass show github)",
		`export TOKEN="$MY_TOKEN"`,
		"local token = vim.fn.expand('$X')",
		`"editor.tokenColorCustomizations": {`,
		`"git.author": "Brady"`,
		"password = os.getenv(\"PW\")",
		"export PATH=$HOME/.local/bin:$PATH",
		"[aws]\nsymbol = '  '",
	} {
		if why := FindSecret([]byte(good)); why != "" {
			t.Errorf("false positive on %q: %s", good, why)
		}
	}
	if got := FindSecret([]byte("a\nb\nexport X_TOKEN=abcdefabcdef1234\n")); got != "line 3 looks like a secret (X_TOKEN=…)" {
		t.Errorf("reason %q", got)
	}
}

func TestReadListWritesDefault(t *testing.T) {
	p := filepath.Join(t.TempDir(), "cfg", "dotfiles")
	l, err := ReadList(p)
	if err != nil || !slices.Contains(l, ".config/nvim") || !slices.Contains(l, ".claude/skills") || slices.Contains(l, "# Shell") {
		t.Fatalf("%v %v", l, err)
	}
	if fi, err := os.Stat(p); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("list file %v %v", fi, err)
	}
	os.WriteFile(p, []byte("# mine\n.vimrc\n\n"), 0o600)
	if l, _ := ReadList(p); !slices.Equal(l, []string{".vimrc"}) {
		t.Fatalf("%v", l)
	}
}

func tarFile(t *testing.T, b *Bundle, name string) string {
	t.Helper()
	tr := tar.NewReader(b.Tar())
	for {
		h, err := tr.Next()
		if err != nil {
			return ""
		}
		if h.Name == name {
			d, _ := io.ReadAll(tr)
			return string(d)
		}
	}
}

// The user's real crash: .bashrc runs `exec tmux`, which the image lacks.
func TestSmartConfigs(t *testing.T) {
	home := t.TempDir()
	overlay := t.TempDir()
	write(t, home, ".bashrc", "[[ $- == *i* ]] || return\n"+
		"grep -qF 'x' ~/.tmux.conf 2>/dev/null || cat >>~/.tmux.conf <<'EOF'\n"+
		"if [[ -t 0 ]] && [[ -z \"$TMUX\" ]]; then\n  exec tmux new-session -A -s $(uuidgen)\nfi\n"+
		"alias cll=\"clear && ls -la\"\n"+
		"fortune -s | cowsay -r | lolcat\neval \"$(starship init bash)\"\n# exec fish\n"+
		"if [ -z \"$STRIKECAMP\" ]; then\n  exec zellij\nfi\n[ -z \"$STRIKECAMP\" ] && exec fish\n")
	write(t, home, ".zshrc", "setopt autocd\n")
	write(t, home, ".tmux.conf", "set -g mouse on\n")
	write(t, home, ".config/nvim/init.lua", "vim.opt.number = true\n")
	write(t, home, ".config/starship.toml", "add_newline = false\n")
	write(t, home, ".inputrc", "set completion-ignore-case on\n")
	write(t, overlay, ".inputrc", "set bell-style none\n")
	write(t, overlay, ".config/extra.conf", "x = 1\n")
	write(t, overlay, ".ssh/config", "Host *\n")

	have := map[string]bool{"nvim": true, "starship": true}
	b, err := Collect(home, []string{".bashrc", ".zshrc", ".tmux.conf", ".config/nvim", ".config/starship.toml", ".inputrc", ".config/fish"},
		Options{Overlay: overlay, Have: func(tool string) bool { return have[tool] }})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{".bashrc", ".config/extra.conf", ".config/nvim/init.lua", ".config/starship.toml", ".inputrc"}
	if !slices.Equal(b.Files, want) {
		t.Fatalf("files %v, want %v", b.Files, want)
	}
	if !slices.Equal(b.Missing["zsh"], []string{".zshrc"}) || !slices.Equal(b.Missing["tmux"], []string{".tmux.conf"}) {
		t.Errorf("missing %v", b.Missing)
	}
	if _, ok := b.Missing["fish"]; ok {
		t.Error("absent fish config reported as left out")
	}
	if got := tarFile(t, b, ".inputrc"); got != "set bell-style none\n" {
		t.Errorf("overlay didn't win: %q", got)
	}
	if !slices.Equal(b.Overridden, []string{".config/extra.conf", ".inputrc"}) {
		t.Errorf("overridden %v", b.Overridden)
	}
	if !strings.Contains(skippedFor(b, ".ssh"), "container-only") {
		t.Errorf("overlay .ssh not refused: %+v", b.Skipped)
	}
	rc := tarFile(t, b, ".bashrc")
	if !strings.HasPrefix(rc, BashPreamble) || !strings.Contains(rc, "exec tmux") {
		t.Errorf("bashrc not wrapped: %q", rc)
	}
	var got []string
	for _, u := range b.Startup {
		got = append(got, fmt.Sprintf("%d:%s:%v", u.Line, u.Cmd, u.Exec))
	}
	wantUses := []string{"4:tmux:true", "4:uuidgen:false", "7:fortune:false", "7:cowsay:false", "7:lolcat:false", "8:starship:false"}
	if !slices.Equal(got, wantUses) {
		t.Errorf("startup uses %v\nwant %v", got, wantUses)
	}
}
