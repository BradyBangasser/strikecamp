# Full isolation: browser profile and terminal

## `camp browse <name> [--port N] [--browser PATH]`

This command opens `http://127.0.0.1:<port>/` in a new Chromium-family browser
(`chromium`, `google-chrome`, `brave-browser`, `microsoft-edge`, or
`$STRIKECAMP_BROWSER`), with a throwaway profile.

- **Profile:** a new temp `--user-data-dir`, deleted when the browser exits.
  It has no cookies, logins, history, extensions (`--disable-extensions`) or
  sync. With `--password-store=basic` it never opens your desktop keyring.
- **Network:** the browser's proxy is the project's own proxy, which camp now
  also publishes on `127.0.0.1:<random>`. So the browser has the same
  allowlist as the container. The proxy settings are
  `--proxy-bypass-list=<-loopback>;127.0.0.1:<each published port>`.
  - `<-loopback>` removes Chromium's built-in "localhost goes direct" rule.
    It must come first, because later rules win; we tested both orders.
  - Only the project's own published ports are reached directly. Any other
    localhost port, your LAN, the router or the host's IPs go to the proxy,
    which refuses IPs and non-public addresses.
  - `--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE 127.0.0.1` means the
    browser does no DNS lookups of its own; the proxy resolves names.
  - WebRTC is limited to proxied traffic, and QUIC is off.
- **Ports:** only ports that `podman port` reports as published on 127.0.0.1
  for this project's containers (dev and services) can be opened.
- **Environment:** the browser gets your environment, minus `*_PROXY`.
- **Firefox isn't supported yet.** Its proxy exceptions can't be limited to a
  port, so `--browser firefox` is refused.
- Use `127.0.0.1`, not `localhost`. With local DNS off, `localhost:<port>`
  doesn't load.

### Why

The dev site's JavaScript, which includes every npm dependency, runs in your
browser. Without this, it would run next to your real cookies, and it could
reach your router, local admin services and the host's own ports (CSRF, DNS
rebinding).

### Test (`test/integration/browse_test.go`)

The test uses headless Brave with exactly `camp browse`'s arguments. The
project's page tries to load images and run `fetch` calls against a host
loopback service, `localhost` by name, the host's IPs, the router, a public
IP, an allowlisted domain and an unlisted domain. The test then checks:

- The project page and its same-origin request reach the container directly.
- The host loopback service gets no requests.
- The proxy log shows `ALLOW example.com` and refuses `example.org`, the
  public IP, the other loopback port and the router.
- `camp browse` refuses ports the project doesn't publish.

Headless `--dump-dom` doesn't finish in this Brave build, so the test watches
the servers and the proxy log instead of the page. The test is skipped if no
Chromium-family browser is installed.

## Interactive shell output filter

`camp open` sends the shell's output through `sanitize.Term`, a streaming
filter:

- **Passed:** text, UTF-8, colors (SGR), cursor movement, scrolling, the
  alternate screen, mouse and keypad modes, charset switches, cursor-position
  queries, and window titles (OSC 0/1/2, printable ASCII only).
- **Dropped:**
  - every other OSC: 52 clipboard read and write, 8 hyperlinks, color and
    font queries, notifications, iTerm and kitty extensions
  - DCS, APC, PM and SOS strings (DECRQSS, sixel, graphics and file transfer)
  - `CSI … t` window operations and reports
  - C1 controls, raw or UTF-8 encoded
  - sequences over 4 KB
- After the shell exits, camp says how many sequences it dropped.

Window resizing still works: podman reads the size from stdin, which is
still your terminal. Unit tests cover what passes, what's dropped (including
sequences split across writes, and multi-byte characters), and oversized
sequences.

## Limits

- **Keyboard input** goes to the container unfiltered. That's your typing,
  which is fine. But a program that asks the terminal a question still gets
  answers to the queries the filter allows, such as the cursor position.
- **The interactive shell runs inside the container.** Anything you paste
  into it, the container can read.
- **The browser is still your browser binary**, with its bugs. The profile is
  isolated; the process isn't sandboxed beyond Chromium's own sandbox.

## Personal configs in the container

At `camp open`, camp copies your personal configs into the dev container's
home, so your aliases, prompt, colors, editor and Claude skills work there.
This is the one exception to "no part of your home folder" in rule 2.

- **What:** the list in `~/.config/strikecamp/dotfiles`, written with
  defaults the first time: shell rc and alias files, `.inputrc`,
  `.dircolors`, fish config, `starship.toml`, `.vimrc`, `~/.config/nvim`,
  VS Code User settings, keybindings and snippets, `.tmux.conf` and
  `~/.claude/skills`. Edit it to add or remove entries.
- **How:** a tar archive streamed into `tar -x` running as the shell user in
  the container. Copies only; nothing is mounted and nothing comes back.
  Copied once per container (a marker in `~/.cache` stops later opens from
  overwriting changes you made inside).
- **Never copied:** a deny list that wins over your list (`~/.ssh`,
  `~/.gnupg`, cloud and registry credentials, `~/.config/gh`, `~/.npmrc`,
  `~/.claude.json`, `~/.claude/.credentials.json`, Claude settings, browser
  profiles, keyrings, camp's own state); any `.git` or `node_modules` inside
  listed folders; symlinks that leave your home or point into a denied
  place (symlinked files inside home, e.g. stow, are followed).
- **Secret scan:** a file with a private key, a known token format
  (GitHub, GitLab, Anthropic, OpenAI-style, AWS, Google, Slack, npm), a
  password in a URL, or a literal assignment to a secret-named variable
  (`API_TOKEN=abc…`, not `$(pass show …)` or `$VAR`) is skipped. camp
  names the file, line and variable, never the value.
- **Only what the image can use:** configs for zsh, fish, starship, nvim,
  vim and tmux are copied only if the image has that program (camp asks the
  container with `command -v`; it's the container's answer, so it only
  decides what to copy). camp lists what it left out.
- **Startup files can't lock you out:**
  - The copied `.bashrc` starts with `shopt -s execfail; export
    STRIKECAMP=1`, so an `exec tmux` (or `exec zsh`) for a missing program
    fails that line instead of closing the shell. This was a real crash.
  - camp scans copied shell files for programs they run at startup
    (`exec x`, `$(x …)`, `<(x …)`, `a | b` pipelines) and warns, with line
    numbers, about any the image lacks. It's a heuristic, only for warnings.
  - If the shell still exits within 5 seconds with a non-zero status
    (`exit`, `set -e`), camp says so and offers a plain shell
    (`bash --noprofile --norc`) instead of going straight to the save
    prompt.
- **Container-only versions:** files in `~/.config/strikecamp/home/`, laid
  out like your home, replace the home copies (and are copied even if not
  listed). Same deny list, secret scan and symlink rules. The shell also
  gets `STRIKECAMP=1`, so your own files can guard host-only lines:
  `[ -z "$STRIKECAMP" ] && exec tmux`.
- **Limits:** 1 MiB per file, 20 MiB and 5,000 files in all. Tools your
  configs call (starship, nvim plugins) must be in the image, and plugin
  managers download through the proxy, so their hosts need allowlisting.
  Configs for a tool you install inside the container after the first open
  aren't copied until the container is recreated. Anything copied is
  readable by code in the container.
- Tests: `dotfiles` unit tests (list, deny list, symlinks out of home and
  into `~/.ssh`, `..` and absolute paths, secret patterns and false
  positives, tool filtering, container-only versions, the `.bashrc`
  preamble, startup-program detection on a copy of the crashing `.bashrc`)
  and `TestConfigsCopiedWithoutSecrets`, which plants fake secrets in a
  fake home and checks none reach the container, that configs for missing
  tools stay out, and that a `.bashrc` with `exec <missing>` still gives a
  working shell. The plain-shell fallback was checked by hand in a
  pseudo-terminal (it needs a real terminal).

## OS images and your packages

**Picking an OS.** `camp new` asks for one (or `--os`, also on
`camp open <git-url>`). Every choice is pinned by digest in
`internal/host/project/os.go`:

| Key | Image | Notes |
|---|---|---|
| `fedora` (default) | Toolbx Fedora 45 | dnf; same as the host |
| `ubuntu` | Toolbx Ubuntu 24.04 | apt |
| `debian` | Toolbx Debian 12 | apt |
| `arch` | Toolbx Arch | pacman |
| `devcontainer-ubuntu` | Dev Containers base, Ubuntu 24.04 | user `vscode` |
| `devcontainer-debian` | Dev Containers base, Debian 12 | user `vscode` |

All six have git and tar (`done`'s checks run git in the project image).
The choice goes into the first commit's `devcontainer.json`, and a repo's
own `devcontainer.json` still wins. `--image` takes any other pinned image.

`camp os <name>` shows a project's OS; `camp os <name> <os>` (or
`--image`) switches it. The next `camp open` recreates the dev container on
it, keeping the work volume. It isn't shown for approval: the host chose
it, and rule 7 covers config from the repo. If the repo's (last approved)
`devcontainer.json` names its own image, `camp os` says that file wins; the
setting then only picks the image `done`'s checks run in. Tests:
`TestOSCommand`, `TestSwitchOS`.

**Your packages.** `~/.config/strikecamp/packages` lists packages to add
to every dev container (`dnf:`, `apt:` or `pacman:` prefixes limit one to
that package manager). Programs your copied configs are for (starship,
tmux, neovim, zsh, fish, vim) are added when you have their config.

- camp builds `FROM <dev image>` + one `RUN` of its own install script, as
  a read-only image `localhost/camp-personal:<hash of base, user and
  packages>`, owned by `_personal`. Projects on the same base share it; a
  changed list builds a new one and removes the old.
- The build runs in an anchor's network namespace whose only way out is a
  short-lived proxy allowing only `dl.fedoraproject.org`,
  `archive.ubuntu.com`, `security.ubuntu.com`, `ports.ubuntu.com`,
  `deb.debian.org`, `security.debian.org` and `geo.mirror.pkgbuild.com`.
  The script points dnf and pacman at those fixed hosts first (Fedora's
  metalink and Arch's mirrorlist would pick arbitrary mirrors). The proxy,
  anchor and networks are removed after the build.
- Packages a distro doesn't have are skipped and reported.
- **Release binaries:** starship isn't in Fedora's, Ubuntu 24.04's or
  Debian 12's official repos, so camp installs the project's own static
  Linux build instead, on every distro: version 1.28.1, its URL and SHA-256
  pinned in `personal.go` for amd64 and arm64. The build checks the hash
  before installing into `/usr/local/bin`. Only builds that need a release
  get `github.com`, `release-assets.githubusercontent.com` and
  `objects.githubusercontent.com` added to their allowlist. Updating it
  means changing the pin in camp.
- Failure never blocks `camp open`: you get the plain image and a warning.

**Shell defaults.** The copied `.bashrc` starts with colored `ls`, `ll`
and `grep` aliases, then the image's own `/etc/skel/.bashrc` where there's
no `/etc/bashrc` (Debian, Ubuntu, Arch). If the image has no
`~/.bash_profile` or `~/.profile` (Arch's root), camp adds a one-line
`~/.bash_profile` so the login shell reads `.bashrc`. Checked by hand in a
terminal on Fedora, Ubuntu and Arch toolbx images.

Tests: `TestOSCatalog`, `TestWantedPackages`, the wizard's OS step, `--os`
in `TestOpenByURL` (which now opens the real Fedora default), and
`TestPersonalPackages` (a real apt build through the mirror proxy: listed
and config-derived packages installed, missing ones reported, the layer
owned by `_personal`, nothing left from the build, reused on reopen).

## Output

camp's own output is colored and shows each step with a spinner and its
time, then a banner when the project is ready (published ports, how to
browse, how to leave). Setup commands show their latest output line while
they run and their last 30 lines if they fail. Push reviews color the diff
and highlight CI and dev container changes. Color and spinners appear only
on a terminal; `NO_COLOR` or a pipe gives plain text. All text from the
container or repo is sanitized before camp adds its own colors.

## Neovim plugins (lazy.nvim)

If `~/.config/nvim` is on your dotfiles list and has a `lazy-lock.json`,
the personal layer build runs nvim once, headless, with a copy of that
config (deny list and secret scan as at open): `Lazy! restore` installs
the plugins at the commits the lockfile pins, from GitHub through the
build's proxy. If the config uses nvim-treesitter's main branch, the build
also installs gcc and the tree-sitter CLI and compiles the parsers in its
`ensure_installed`. The result sits in `/opt/camp/nvim` in the image;
at open, `~/.local/share/nvim/lazy` and `site` link to it (writable in
that container, so `:Lazy update` works there). The layer is rebuilt
when the config or lockfile changes.

Mason's tools: list packages in `~/.config/strikecamp/mason` (one per
line, `name` or `name@version`, `#` comments), e.g. `lua-language-server`,
and the same build runs `MasonInstall` for them, headless, after the
plugins. Only when the list is non-empty, the build's proxy also allows
Mason's hosts (api.github.com, raw.githubusercontent.com, npm, PyPI,
crates.io, the Go proxy, RubyGems). Packages that build from source need
their toolchain in your packages list (npm, python, cargo...); one that
fails is reported at the end of the build. `~/.local/share/nvim/mason`
links to the result at open. Left out of the image build otherwise: Mason's tools (language servers come with the project's
toolchain; Mason in the container reaches out only if the allowlist lets
it: `camp allow <name> mason` adds the hosts Mason's registry and packages
use; `:MasonInstall` then works in the container), and parsers a config asks for only at runtime (LazyVim's Rust extra
adds `ron` when you open a Rust file). `STRIKECAMP_NVIM_PLUGINS=off`
skips the step.

## VS Code in the browser (`camp code`)

If your VS Code settings are on the dotfiles list (the vscode bundle in
`camp setup`), or you ask for it with `camp code` or `camp sandbox --code`, the personal layer also gets Microsoft's VS Code CLI and
the matching web server, version 1.151.1, both pinned by SHA-256. `camp
open` then starts a sidecar container, `camp-<name>_code`, from the
project's dev image, running `code serve-web` on the project's volume
with your settings. `camp open` opens it in its own app window as the shell starts; `camp code <name>` reopens it (the
throwaway browser profile in app mode: no tabs or address bar), and
starts it if it isn't running. Closing the window, or Ctrl-C, ends
`camp code` and deletes the profile. The first time, camp asks
you to accept Microsoft's VS Code Server license; the answer is kept in
`profile.json`.

The sidecar is treated like the dev container: same image and volume, no
host paths or credentials, `no-new-privileges` (no sudo), and it runs as
you. It has its own network and proxy (`camp-<name>_code-proxy`), which
allows the project's allowlist plus VS Code's update, marketplace and CDN
hosts, so the dev container's allowlist doesn't widen; the browser goes
through that proxy too. Its port is on 127.0.0.1 and needs a random token
(`code-token` in the project's host folder); requests without it get 403.
The underscore in its names can't appear in a project name, so no
project's resources can collide with them. `close`, `done` and `clean`
remove it with the rest; `done` stops it before checking the volume.

Microsoft's CLI sits off `PATH` in the image (`/opt/camp/vscode/bin`),
for the sidecar only. Typing `code` in the dev shell prints that VS Code
opens from the host with `camp code <name>`: nothing in a container can
open windows on your machine.

Limits: VS Code's terminal runs in the sidecar, not the dev container
(same image and files, but its own processes and proxy). Extensions you
install in the window live in the sidecar until close; when you leave the
shell, camp lists the new ones and asks at the host terminal whether to
install them again next time (`extensions` in the project's config; only
the IDs are kept, checked as `publisher.name`, and the next sidecar
installs them through its proxy). `camp ext <name>` lists them;
`camp ext <name> add|rm <id>` changes the list. Sandboxes ask too. The server is about 600 MB in
the layer. `STRIKECAMP_VSCODE=off` turns it off.

## How the personal layer is built

Up to three stacked images, each cached on its own inputs: your packages,
then VS Code (camp's pinned version), then your nvim plugins (your
config). A change rebuilds its stage and the ones after it, so editing
your nvim config rebuilds only the plugins (seconds), while changing the
package list rebuilds everything. dnf downloads 10 packages at a time.
The first build is the slow one: it downloads every package from the
distro's main mirror through the build proxy. Toolchains (compilers, Go,
MPI, SciPy) make the layer gigabytes big; they're better in the project's
template, where only that project pays for them.

## VS Code settings and extensions

Browser VS Code keeps *user* settings in the browser's storage, and `camp
code`'s browser profile is thrown away each time, so camp writes your
`settings.json` as the server's *Remote* settings
(`<server data>/data/Machine/settings.json`), which it reads from disk.
Settings you change in the window's Remote tab last until the project is
closed; ones in the User tab last until the window closes. Browser VS Code
defaults to its light theme, so when your settings don't pick a theme (and
don't follow the OS with `window.autoDetectColorScheme`), camp adds the
desktop's default, "Dark 2026" for the pinned version, as the desktop shows.

The sidecar runs the VS Code server directly (not through `code serve-web`)
with `--disable-workspace-trust`, so the project's folder opens trusted with
no prompt: the sidecar is the sandbox, and trust only gates what code VS
Code runs inside it. Keybindings and
snippets can't be given to browser VS Code this way and aren't carried over.

Extensions (the project's languages', and the repo's
`customizations.vscode.extensions`) are installed by the sidecar before its
server starts, through its proxy (the marketplace hosts). IDs are checked
(`publisher.name`) before they reach the container. VS Code checks each
extension's signature with `vsce-sign`, a .NET program that needs OpenSSL 3
and ICU, so the package layer adds those (`openssl3-libs`, `libicu` on
Fedora 45, which otherwise ships only OpenSSL 4) whenever VS Code is on.
