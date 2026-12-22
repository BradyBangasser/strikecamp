// Package dotfiles collects copies of the user's personal config files
// (shell aliases, prompt, colors, editor and Claude skills) to put in a
// project container's home. Only paths on the list are read, never ones
// on the deny list, never through a symlink that leaves the home folder,
// and never a file that looks like it holds a secret. The container gets
// copies: nothing is mounted and nothing is copied back.
package dotfiles

import (
	"archive/tar"
	"bytes"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"time"
)

// DefaultList is written to the list file the first time camp runs.
const DefaultList = `# Files and folders from your home that camp copies into every project
# container's home at camp open (one per line, relative to your home).
# They are copies: changes in the container never come back. Anything
# copied is readable by code in the container, so camp skips files that
# look like they hold secrets, and never copies keys, tokens or logins
# (~/.ssh, ~/.gnupg, ~/.claude.json, credential files and the like),
# whatever this list says. Missing entries are ignored. Configs for zsh,
# fish, starship, nvim, vim and tmux are only copied when the dev image
# has that program.
#
# Container-only versions go in ~/.config/strikecamp/home/, laid out like
# your home; they replace the files here. Your own files can also check
# $STRIKECAMP, which is 1 in camp containers:
#   [ -z "$STRIKECAMP" ] && exec tmux

# Shell
.bashrc
.bash_aliases
.zshrc
.zsh_aliases
.aliases
.inputrc
.dircolors
.config/fish/config.fish
.config/fish/functions

# Prompt and terminal colors
.config/starship.toml

# Editors
.vimrc
.config/nvim
.config/Code/User/settings.json
.config/Code/User/keybindings.json
.config/Code/User/snippets
.tmux.conf

# Claude Code skills
.claude/skills
`

// denied are never copied, by list entry or through a symlink.
var denied = []string{
	".ssh", ".gnupg", ".pki", ".password-store", ".netrc", ".git-credentials",
	".aws", ".azure", ".config/gcloud", ".kube", ".docker", ".config/containers",
	".local/share/containers", ".config/gh", ".config/hub", ".config/glab-cli",
	".gitconfig", ".config/git", ".npmrc", ".pypirc", ".cargo/credentials", ".cargo/credentials.toml", ".gem/credentials",
	".claude.json", ".claude/.credentials.json", ".claude/settings.json", ".claude/settings.local.json",
	".1password", ".config/op", ".local/share/keyrings", ".mozilla", ".config/BraveSoftware",
	".config/google-chrome", ".config/chromium", ".config/Code/User/globalStorage",
	".config/Code/User/workspaceStorage", ".vscode-server", ".config/strikecamp", ".local/share/strikecamp",
}

// Limits keep a stray huge folder from being copied.
const (
	maxFile  = 1 << 20
	maxTotal = 20 << 20
	maxFiles = 5000
)

// Skipped is a file left out, with the reason.
type Skipped struct {
	Path   string // relative to home
	Reason string
}

// Bundle is what will be copied.
type Bundle struct {
	Files      []string // relative to home, sorted
	Size       int64
	Skipped    []Skipped
	Missing    map[string][]string // tool not in the image -> configs left out for it
	Startup    []Use               // programs the copied shell files run as they start
	Overridden []string            // files taken from the container-only folder
	tar        bytes.Buffer
}

// Options for Collect.
type Options struct {
	// Overlay is a folder of container-only versions, laid out like home;
	// its files replace the home ones and are copied even if not listed.
	Overlay string
	// Have reports whether a program is in the image. Configs for tools
	// it lacks (see NeedsTool) are left out. Nil copies everything.
	Have func(tool string) bool
	// Extra are files camp generates (relative to home, e.g. the filtered
	// .gitconfig). They're added as is; the deny list doesn't apply.
	Extra map[string][]byte
}

// toolFor maps list entries to the program they configure. Entries not
// here (aliases, colors, VS Code, Claude skills) are always copied.
var toolFor = []struct{ prefix, tool string }{
	{".zshrc", "zsh"}, {".zsh_aliases", "zsh"}, {".zprofile", "zsh"}, {".zshenv", "zsh"},
	{".config/fish", "fish"}, {".config/starship.toml", "starship"},
	{".config/nvim", "nvim"}, {".vimrc", "vim"}, {".vim", "vim"},
	{".tmux.conf", "tmux"}, {".config/tmux", "tmux"},
}

// NeedsTool is the program a home-relative config path is for, or "".
func NeedsTool(rel string) string {
	rel = filepath.ToSlash(rel)
	for _, t := range toolFor {
		if rel == t.prefix || strings.HasPrefix(rel, t.prefix+"/") {
			return t.tool
		}
	}
	return ""
}

// Tools are the programs NeedsTool can name, to look for in the image.
func Tools() []string {
	seen := map[string]bool{}
	var out []string
	for _, t := range toolFor {
		if !seen[t.tool] {
			seen[t.tool] = true
			out = append(out, t.tool)
		}
	}
	return out
}

// BashPreamble starts the copied .bashrc:
//   - a missing program after exec (exec tmux, exec zsh) fails that line
//     instead of closing the shell;
//   - STRIKECAMP lets your own files tell they're in a camp container;
//   - colored ls, ll and grep, then the image's own defaults (Debian, Ubuntu
//     and Arch keep them in /etc/skel/.bashrc; Fedora's /etc/bashrc, which
//     your file may source, has them already). Your file comes after, so
//     what it sets wins.
const BashPreamble = "# Added by camp (see docs/isolation.md); your .bashrc follows.\n" +
	"shopt -s execfail 2>/dev/null; export STRIKECAMP=1\n" +
	"case $- in *i*)\n" +
	"  alias ls='ls --color=auto' ll='ls -l --color=auto' grep='grep --color=auto'\n" +
	"  if [ ! -f /etc/bashrc ] && [ -f /etc/skel/.bashrc ]; then . /etc/skel/.bashrc; fi ;;\n" +
	"esac\n"

// shellFiles are scanned for programs run at startup.
var shellFiles = map[string]bool{
	".bashrc": true, ".bash_aliases": true, ".bash_profile": true, ".profile": true,
	".aliases": true, ".zshrc": true, ".zsh_aliases": true, ".zprofile": true,
	".config/fish/config.fish": true,
}

// Use is a program a shell file runs when the shell starts.
type Use struct {
	File string // relative to home
	Line int
	Cmd  string
	Exec bool // replaces the shell (exec cmd): fatal if missing, without execfail
}

var (
	word   = `([A-Za-z0-9_][A-Za-z0-9_.+-]*)`
	execRE = regexp.MustCompile(`(?:^|[;&|({]\s*|\bthen\s+|\belse\s+|\bdo\s+)exec\s+(?:-[a-z]+\s+)*` + word)
	subRE  = regexp.MustCompile(`(?:\$\(|<\()\s*` + word) // $(x ...) and <(x ...)
	pipeRE = regexp.MustCompile(`^` + word + `[^|;&]*\|[^|]`)
	nextRE = regexp.MustCompile(`(?:^|[^|])\|\s*` + word)
)

// guarded: the line, or the if/&& just before it, checks $STRIKECAMP, so
// it's already skipped in containers.
func guarded(lines []string, i int) bool {
	for j := i; j >= 0 && j >= i-2; j-- {
		if strings.Contains(lines[j], "STRIKECAMP") {
			return true
		}
		if j < i && strings.TrimSpace(lines[j]) != "" && !strings.HasSuffix(strings.TrimSpace(lines[j]), "then") {
			return false
		}
	}
	return false
}

// StartupUses finds programs a shell file runs as it starts: exec targets,
// $(x ...) and <(x ...) generators (eval "$(starship init bash)"), and
// simple pipelines (fortune | cowsay). A heuristic for warnings, not a
// parser.
func StartupUses(file string, data []byte) []Use {
	builtin := map[string]bool{"echo": true, "printf": true, "test": true, "true": true,
		"false": true, "cat": true, "command": true, "builtin": true, "alias": true, "export": true,
		"local": true, "read": true, "type": true, "pwd": true, "dirname": true, "basename": true}
	var out []Use
	seen := map[string]bool{}
	lines := strings.Split(string(data), "\n")
	for i, line := range lines {
		if guarded(lines, i) {
			continue
		}
		t := strings.TrimSpace(line)
		if t == "" || strings.HasPrefix(t, "#") || strings.HasPrefix(t, "alias ") {
			continue
		}
		add := func(cmd string, ex bool) {
			k := fmt.Sprint(i, cmd)
			if !builtin[cmd] && !seen[k] {
				seen[k] = true
				out = append(out, Use{File: file, Line: i + 1, Cmd: cmd, Exec: ex})
			}
		}
		for _, m := range execRE.FindAllStringSubmatch(t, -1) {
			add(m[1], true)
		}
		for _, m := range subRE.FindAllStringSubmatch(t, -1) {
			add(m[1], false)
		}
		if m := pipeRE.FindStringSubmatch(t); m != nil && !builtin[m[1]] && !strings.ContainsAny(t, `"'=`) {
			add(m[1], false)
			for _, n := range nextRE.FindAllStringSubmatch(t, -1) {
				add(n[1], false)
			}
		}
	}
	return out
}

// Tar is the archive to extract in the container's home.
func (b *Bundle) Tar() io.Reader { return bytes.NewReader(b.tar.Bytes()) }

// ListPath is where the list lives.
func ListPath(configDir string) string { return filepath.Join(configDir, "dotfiles") }

// OverlayPath is the folder of container-only versions of your configs.
func OverlayPath(configDir string) string { return filepath.Join(configDir, "home") }

// ReadList reads the list, writing the default one first if there is none.
func ReadList(path string) ([]string, error) {
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return nil, err
		}
		if err := os.WriteFile(path, []byte(DefaultList), 0o600); err != nil {
			return nil, err
		}
		b = []byte(DefaultList)
	} else if err != nil {
		return nil, err
	}
	var out []string
	for _, l := range strings.Split(string(b), "\n") {
		if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, "#") {
			out = append(out, l)
		}
	}
	return out, nil
}

// Collect reads the listed entries under home, and everything in the
// overlay folder.
func Collect(home string, list []string, o Options) (*Bundle, error) {
	home, err := filepath.EvalSymlinks(home)
	if err != nil {
		return nil, err
	}
	c := &collector{home: home, b: &Bundle{Missing: map[string][]string{}}, seen: map[string]bool{}, have: o.Have}
	c.tw = tar.NewWriter(&c.b.tar)
	if o.Overlay != "" {
		if root, err := filepath.EvalSymlinks(o.Overlay); err == nil {
			// Same checks, with the overlay as "home"; seen files then
			// win over the home copies below.
			oc := &collector{home: root, b: c.b, tw: c.tw, seen: c.seen, dirs: map[string]bool{}, overlay: true}
			oc.dir(".", root)
			c.dirs = oc.dirs
		}
	}
	for _, e := range list {
		rel := filepath.Clean(strings.TrimPrefix(e, "~/"))
		if filepath.IsAbs(rel) {
			if r, err := filepath.Rel(home, rel); err == nil {
				rel = r
			}
		}
		if rel == "." || rel == ".." || strings.HasPrefix(rel, "../") || filepath.IsAbs(rel) {
			c.skip(e, "not inside your home folder")
			continue
		}
		c.entry(rel)
	}
	keys := make([]string, 0, len(o.Extra))
	for k := range o.Extra {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if c.seen[k] || len(o.Extra[k]) == 0 {
			continue
		}
		h := &tar.Header{Typeflag: tar.TypeReg, Name: k, Mode: 0o644, Size: int64(len(o.Extra[k])), ModTime: time.Now()}
		if c.tw.WriteHeader(h) == nil {
			if _, err := c.tw.Write(o.Extra[k]); err == nil {
				c.seen[k] = true
				c.b.Files = append(c.b.Files, k)
				c.b.Size += int64(len(o.Extra[k]))
			}
		}
	}
	if err := c.tw.Close(); err != nil {
		return nil, err
	}
	sort.Strings(c.b.Files)
	return c.b, nil
}

type collector struct {
	home    string
	b       *Bundle
	tw      *tar.Writer
	seen    map[string]bool
	dirs    map[string]bool
	have    func(string) bool
	overlay bool // reading the container-only folder
}

func (c *collector) skip(rel, why string) {
	if c.overlay {
		why += " (container-only copy)"
	}
	c.b.Skipped = append(c.b.Skipped, Skipped{Path: rel, Reason: why})
}

func isDenied(rel string) bool {
	rel = filepath.ToSlash(rel)
	for _, d := range denied {
		if rel == d || strings.HasPrefix(rel, d+"/") {
			return true
		}
	}
	return false
}

// resolve follows symlinks and returns the real path if it is inside home
// and not denied.
func (c *collector) resolve(rel string) (string, fs.FileInfo, string) {
	if isDenied(rel) {
		return "", nil, "never copied (credentials or private data)"
	}
	real, err := filepath.EvalSymlinks(filepath.Join(c.home, rel))
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil, ""
		}
		return "", nil, "can't read it"
	}
	realRel, err := filepath.Rel(c.home, real)
	if err != nil || realRel == ".." || strings.HasPrefix(realRel, "../") {
		return "", nil, "links outside your home folder"
	}
	if isDenied(realRel) {
		return "", nil, "links to a folder that is never copied"
	}
	fi, err := os.Stat(real)
	if err != nil {
		return "", nil, "can't read it"
	}
	return real, fi, ""
}

// macSources: where macOS keeps what Linux keeps under ~/.config (the
// container gets the Linux path).
var macSources = map[string]string{".config/Code/User": "Library/Application Support/Code/User"}

// SourceRel is where rel (a path in the container's home) is read from
// in your home on this host.
func SourceRel(rel string) string {
	if runtime.GOOS != "darwin" {
		return rel
	}
	for linux, mac := range macSources {
		if rel == linux || strings.HasPrefix(rel, linux+"/") {
			return mac + strings.TrimPrefix(rel, linux)
		}
	}
	return rel
}

func (c *collector) entry(rel string) {
	if tool := NeedsTool(rel); tool != "" && c.have != nil && !c.have(tool) {
		if _, err := os.Lstat(filepath.Join(c.home, rel)); err == nil {
			c.b.Missing[tool] = append(c.b.Missing[tool], rel)
		}
		return
	}
	real, fi, why := c.resolve(SourceRel(rel))
	switch {
	case why != "":
		c.skip(rel, why)
	case fi == nil: // missing: fine
	case fi.IsDir():
		c.dir(rel, real)
	case fi.Mode().IsRegular():
		c.file(rel, real, fi)
	default:
		c.skip(rel, "not a regular file")
	}
}

// dir walks a listed folder. Inside it, symlinked files are followed (with
// the same checks); symlinked folders are not.
func (c *collector) dir(rel, real string) {
	filepath.WalkDir(real, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		sub, _ := filepath.Rel(real, p)
		r := filepath.Join(rel, sub)
		if r == "." {
			return nil
		}
		if d.IsDir() {
			if d.Name() == ".git" || d.Name() == "node_modules" {
				return filepath.SkipDir
			}
			if isDenied(r) {
				c.skip(r, "never copied (credentials or private data)")
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 {
			if real2, fi, why := c.resolve(r); why != "" {
				c.skip(r, why)
			} else if fi != nil && fi.Mode().IsRegular() {
				c.file(r, real2, fi)
			}
			return nil
		}
		if fi, err := d.Info(); err == nil && fi.Mode().IsRegular() {
			c.file(r, p, fi)
		}
		return nil
	})
}

func (c *collector) file(rel, real string, fi fs.FileInfo) {
	if c.seen[rel] {
		return
	}
	switch {
	case fi.Size() > maxFile:
		c.skip(rel, fmt.Sprintf("larger than %d MiB", maxFile>>20))
		return
	case c.b.Size+fi.Size() > maxTotal || len(c.b.Files) >= maxFiles:
		c.skip(rel, "over the total size or file count limit")
		return
	}
	data, err := os.ReadFile(real)
	if err != nil || int64(len(data)) > maxFile {
		c.skip(rel, "can't read it")
		return
	}
	if why := FindSecret(data); why != "" {
		c.skip(rel, why)
		return
	}
	slash := filepath.ToSlash(rel)
	if shellFiles[slash] {
		c.b.Startup = append(c.b.Startup, StartupUses(slash, data)...)
	}
	if slash == ".bashrc" {
		data = append([]byte(BashPreamble), data...)
	}
	if c.overlay {
		c.b.Overridden = append(c.b.Overridden, slash)
	}
	c.addDirs(filepath.Dir(rel))
	mode := int64(0o644)
	if fi.Mode()&0o111 != 0 {
		mode = 0o755
	}
	h := &tar.Header{Typeflag: tar.TypeReg, Name: filepath.ToSlash(rel), Mode: mode, Size: int64(len(data)), ModTime: fi.ModTime()}
	if c.tw.WriteHeader(h) != nil || func() error { _, err := c.tw.Write(data); return err }() != nil {
		c.skip(rel, "can't archive it")
		return
	}
	c.seen[rel] = true
	c.b.Files = append(c.b.Files, rel)
	c.b.Size += int64(len(data))
}

func (c *collector) addDirs(dir string) {
	if dir == "." || dir == "" {
		return
	}
	if c.dirs == nil {
		c.dirs = map[string]bool{}
	}
	if c.dirs[dir] {
		return
	}
	c.addDirs(filepath.Dir(dir))
	c.dirs[dir] = true
	c.tw.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: filepath.ToSlash(dir) + "/", Mode: 0o755})
}

var secretPatterns = []struct {
	re   *regexp.Regexp
	what string
}{
	{regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY`), "a private key"},
	{regexp.MustCompile(`\b(ghp|gho|ghu|ghs|ghr)_[A-Za-z0-9]{30,}|\bgithub_pat_[A-Za-z0-9_]{30,}`), "a GitHub token"},
	{regexp.MustCompile(`\bglpat-[A-Za-z0-9_-]{20,}`), "a GitLab token"},
	{regexp.MustCompile(`\bsk-ant-[A-Za-z0-9_-]{20,}`), "an Anthropic API key"},
	{regexp.MustCompile(`\bsk-(proj-)?[A-Za-z0-9_-]{32,}`), "an API key (sk-...)"},
	{regexp.MustCompile(`\b(AKIA|ASIA)[0-9A-Z]{16}\b`), "an AWS access key"},
	{regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{35}`), "a Google API key"},
	{regexp.MustCompile(`\bxox[abposr]-[A-Za-z0-9-]{10,}`), "a Slack token"},
	{regexp.MustCompile(`\bnpm_[A-Za-z0-9]{36}\b`), "an npm token"},
	{regexp.MustCompile(`(?i)//[^/\s:@]+:[^/\s:@]{6,}@[a-z0-9.-]+`), "a password in a URL"},
}

// assignRE finds NAME=value / name: "value" where the name says it's a
// secret and the value is a literal (not $VAR, $(cmd) or a function call).
var assignRE = regexp.MustCompile(`(?i)\b([a-z0-9_]*(?:token|secret|passw(?:or)?d|passwd|api_?key|apikey|access_?key|private_?key|client_?secret|auth_?token|bearer)[a-z0-9_]*)["']?\s*[:=]\s*(?:"([^"\s$]{8,})"|'([^'\s]{8,})'|([A-Za-z0-9_\-./+=]{12,})(?:\s|$|[;,]))`)

// FindSecret returns why data looks like it holds a secret ("line N looks
// like NAME=..."), or "" if it doesn't. It never returns the value.
func FindSecret(data []byte) string {
	for i, line := range strings.Split(string(data), "\n") {
		for _, p := range secretPatterns {
			if p.re.MatchString(line) {
				return fmt.Sprintf("line %d looks like %s", i+1, p.what)
			}
		}
		if m := assignRE.FindStringSubmatch(line); m != nil {
			return fmt.Sprintf("line %d looks like a secret (%s=…)", i+1, m[1])
		}
	}
	return ""
}
