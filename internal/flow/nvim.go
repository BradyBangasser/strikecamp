package flow

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"strikecamp/internal/host/dotfiles"
)

// nvim plugins: if your Neovim config uses lazy.nvim (it has a
// lazy-lock.json), the personal layer build runs it once headless, so the
// plugins in the lockfile are installed in the image instead of being
// downloaded at every open. The config goes through the same deny list
// and secret scan as at open; plugins come from GitHub through the
// build's proxy, at the commits the lockfile pins. Mason's tools are
// installed only if you list them in ~/.config/strikecamp/mason (one
// package per line, "name" or "name@version"); then the build proxy also
// allows the hosts Mason's packages come from (masonHosts).

const (
	nvimConfig   = ".config/nvim"
	nvimLock     = ".config/nvim/lazy-lock.json"
	nvimSeedDir  = "/opt/camp/nvim" // XDG data home of the build run
	NvimPlugins  = nvimSeedDir + "/nvim/lazy"
	nvimTarName  = "camp-nvim.tar"
	nvimMaxBuild = "900" // seconds
)

// nvimSeed returns your nvim config as a tar and its key, or nil if it
// isn't a lazy.nvim config (or nvim isn't among your packages).
func nvimSeed(pkgs []string) (data []byte, key string) {
	if !slices.Contains(pkgs, "neovim") || os.Getenv("STRIKECAMP_NVIM_PLUGINS") == "off" {
		return nil, ""
	}
	home, err := dotfilesHome()
	if err != nil || home == "" {
		return nil, ""
	}
	if _, err := os.Stat(filepath.Join(home, nvimLock)); err != nil {
		return nil, ""
	}
	b, err := dotfiles.Collect(home, []string{"~/" + nvimConfig}, dotfiles.Options{})
	if err != nil || len(b.Files) == 0 {
		return nil, ""
	}
	buf := make([]byte, 0, b.Size)
	r := b.Tar()
	tmp := make([]byte, 32<<10)
	for {
		n, err := r.Read(tmp)
		buf = append(buf, tmp[:n]...)
		if err != nil {
			break
		}
	}
	// Key on content, not the tar (which has mtimes).
	h := sha256.New()
	for _, f := range b.Files {
		c, _ := os.ReadFile(filepath.Join(home, f))
		h.Write([]byte(f + "\x00"))
		h.Write(c)
	}
	return buf, hex.EncodeToString(h.Sum(nil))
}

// nvimScript runs as root in the build after the packages. It prints
// "camp-nvim: <n> plugins" or "camp-nvim-failed: <why>".
func nvimScriptFor(mason []string) string {
	return "CAMP_MASON='" + strings.Join(mason, " ") + "'\n" + nvimScript
}

const nvimScript = `set -u
command -v nvim >/dev/null 2>&1 || { echo "camp-nvim-failed: no nvim"; exit 0; }
command -v git >/dev/null 2>&1 || { echo "camp-nvim-failed: no git"; exit 0; }
w=$(mktemp -d) && mkdir -p ` + nvimSeedDir + ` && tar -xf /tmp/` + nvimTarName + ` -C "$w" || { echo "camp-nvim-failed: config"; exit 0; }
export HOME="$w" XDG_CONFIG_HOME="$w/.config" XDG_DATA_HOME=` + nvimSeedDir + ` XDG_STATE_HOME="$w/state" XDG_CACHE_HOME="$w/cache"
timeout ` + nvimMaxBuild + ` nvim --headless "+Lazy! restore" +qa >"$w/log" 2>&1 || echo "camp-nvim-failed: nvim exited $? (last: $(tail -n 1 "$w/log" | tr -cd '[:print:]' | cut -c1-120))"
# Treesitter parsers your config asks for (nvim-treesitter main): compiled
# here once, so nvim doesn't try at every start.
if [ -d ` + NvimPlugins + `/nvim-treesitter ] && command -v tree-sitter >/dev/null 2>&1 && command -v cc >/dev/null 2>&1; then
  timeout ` + nvimMaxBuild + ` nvim --headless -c "lua ` + tsInstall + `" >"$w/ts" 2>&1 || echo "camp-nvim-failed: treesitter parsers (last: $(tail -n 1 "$w/ts" | tr -cd '[:print:]' | cut -c1-120))"
fi
if [ -n "$CAMP_MASON" ]; then
  CAMP_MASON="$CAMP_MASON" timeout ` + nvimMaxBuild + ` nvim --headless -c "lua ` + masonInstall + `" >"$w/mason" 2>&1 || echo "camp-nvim-failed: mason (last: $(tail -n 1 "$w/mason" | tr -cd '[:print:]' | cut -c1-120))"
  for n in $CAMP_MASON; do [ -d ` + nvimSeedDir + `/nvim/mason/packages/${n%%@*} ] || echo "camp-nvim-failed: mason package ${n%%@*} not installed"; done
else
  rm -rf ` + nvimSeedDir + `/nvim/mason
fi
rm -rf "$w" /tmp/` + nvimTarName + `
n=$(ls ` + NvimPlugins + ` 2>/dev/null | wc -l)
t=$(ls ` + nvimSeedDir + `/nvim/site/parser 2>/dev/null | wc -l)
echo "camp-nvim: $n plugins, $t parsers"
chmod -R a+rwX ` + nvimSeedDir + ` 2>/dev/null
exit 0
`

// tsInstall asks nvim-treesitter (main branch) to install the parsers in
// the config's ensure_installed and waits for it; on master or without
// nvim-treesitter it does nothing.
const tsInstall = `local ok, ts = pcall(require, 'nvim-treesitter'); ` +
	`local P = require('lazy.core.config').plugins['nvim-treesitter']; ` +
	`local list = P and (require('lazy.core.plugin').values(P, 'opts', false).ensure_installed) or {}; ` +
	`if ok and ts.install and type(list) == 'table' and #list > 0 then ts.install(list):wait(600000) end; vim.cmd('qa')`

// masonInstall installs the packages in $CAMP_MASON (names, optionally
// name@version) through mason.nvim and waits for them.
const masonInstall = `pcall(function() require('lazy').load({plugins={'mason.nvim'}}) end); ` +
	`local reg = require('mason-registry'); local names = vim.split(os.getenv('CAMP_MASON') or '', ' ', {trimempty=true}); ` +
	`local function done(n) local ok, p = pcall(reg.get_package, n:match('^[^@]+')); return ok and p:is_installed() end; ` +
	`local function go() for _, n in ipairs(names) do local name, ver = n:match('^([^@]+)@?(.*)$'); ` +
	`local ok, p = pcall(reg.get_package, name); if ok and not p:is_installed() then p:install(ver ~= '' and {version = ver} or nil) end end end; ` +
	`if reg.refresh then reg.refresh(go) else reg.update(go) end; ` +
	`vim.wait(600000, function() for _, n in ipairs(names) do if not done(n) then return false end end return true end, 500); vim.cmd('qa')`

// masonPackageRE is what a Mason package entry may look like.
var masonPackageRE = regexp.MustCompile(`^[a-z0-9][a-z0-9._+-]{0,63}(@[A-Za-z0-9][A-Za-z0-9._+-]{0,63})?$`)

// MasonPath is the list of Mason packages to install in the image.
func MasonPath(configDir string) string { return filepath.Join(configDir, "mason") }

// readMason reads the list (missing file: nothing), sorted without
// duplicates; # starts a comment.
func readMason(path string) ([]string, error) {
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []string
	for _, l := range strings.Split(string(b), "\n") {
		l, _, _ = strings.Cut(l, "#")
		if l = strings.TrimSpace(l); l == "" {
			continue
		}
		if !masonPackageRE.MatchString(l) {
			return nil, fmt.Errorf("%s: %q isn't a Mason package (name or name@version)", path, l)
		}
		out = append(out, l)
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}

// masonHosts are what Mason's registry and the packages' ecosystems reach.
var masonHosts = []string{"api.github.com", "raw.githubusercontent.com", "registry.npmjs.org", "pypi.org", "files.pythonhosted.org",
	"crates.io", "index.crates.io", "static.crates.io", "proxy.golang.org", "sum.golang.org", "rubygems.org", "index.rubygems.org"}

// nvimTools are added to the build's packages for the parsers.
var nvimTools = []string{"gcc", "dnf:tree-sitter-cli", "pacman:tree-sitter-cli", "apt:tree-sitter-cli"}

// nvimHosts are what plugin installs and parser downloads reach.
var nvimHosts = []string{"github.com", "codeload.github.com", "objects.githubusercontent.com", "release-assets.githubusercontent.com"}

// nvimLink is run in the dev container as you at first open: your nvim
// data folder points at the plugins in the image (writable there, so
// :Lazy update still works, in that container only).
const nvimLink = `for d in lazy site mason; do if [ -d ` + nvimSeedDir + `/nvim/$d ] && [ ! -e "$HOME/.local/share/nvim/$d" ]; then ` +
	`mkdir -p "$HOME/.local/share/nvim" && ln -s ` + nvimSeedDir + `/nvim/$d "$HOME/.local/share/nvim/$d"; fi; done`
