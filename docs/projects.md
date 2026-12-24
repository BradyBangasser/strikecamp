# Creating projects, presets and feeling at home

## Your git identity

camp's own commits (a new repo's first commit, WIP commits) and everything
you commit in the container use your `user.name` and `user.email`. camp
reads your global git config on the host (`~/.gitconfig`,
`~/.config/git/config`; never system config, never `include` files) and
writes a filtered `~/.gitconfig` into the container with only:

- `user.name`, `user.email`
- harmless preferences: `core.editor`, `core.pager`, `init.defaultBranch`,
  `pull.rebase`, `push.autoSetupRemote`, `merge.conflictStyle`, `color.*`,
  `alias.*` and a few more (`internal/host/dotfiles/gitconfig.go`)

Credential helpers, `url.*.insteadOf` rewrites (often carrying tokens),
signing keys, includes, hooks paths, `core.sshCommand` and `http.*` are
never copied, and any value that looks like a secret is dropped. A raw
`.gitconfig` on your dotfiles list is refused for the same reason.
Pushes are unchanged: camp pushes the approved commit from the host with
your own git and SSH key, so GitHub sees your account.

## Creating the remote: `camp new <name> --create`

With `gh` installed and logged in (`gh auth login`), camp creates a
private GitHub repo (`--public`, `--owner org`) on the host, then fixes
its URL as the push destination (SSH, or https if `gh config get
git_protocol` says so). In the `camp new` prompts, press Enter at
"Remote" to do the same. gh's token stays on the host: camp only reads
the new repo's URL. Tests use a fake `gh`; nothing real is created.

## Templates

`--template` (or the prompt) writes a starter project into an empty
remote's first commit, authored by you:

| Template | Toolchain (installed in the image build) | Ports |
|---|---|---|
| blank | none (the default) | |
| rust | rust, cargo, rustfmt, clippy, gcc | |
| go | golang | |
| zig | zig (0.17.1, its own release, pinned by SHA-256) | |
| node | nodejs, npm | 3000 |
| python | python3, pip, venv | 8000 |

Zig compiles its own build system on the first `zig build` in a new dev
container, which takes minutes (later ones about a second). `ZIG_DEBUG_CMD=1
zig build` that first time takes seconds instead; the template's `camp run`
build does that.

### Fetched templates and `init`

More templates come from the strikecamp repo's `templates/` folder, fetched
when you pick one (4 seconds at most; the last fetch is kept for offline).
A new one is a folder there, no release: see `templates/README.md`. They are
data only: files, packages per distro, presets, ports and an optional
`init` command; no setup shell (a template that needs one stays built in),
nothing under `.git/` or `.devcontainer/`, size limits. A fetched template
never replaces a built-in one. What it writes is the first commit, reviewed
like any commit.

`init` (Zig's is `zig init`) is offered once, in the dev container and the
project's folder, the first time you open the project: a yes runs it as
you; what it writes is uncommitted work like any other. The command comes
from the host's copy of the template, never from the container.

Each but blank also has a `Containerfile` at the top, for `camp run`
(`docs/run.md`); the ports are its. The rest of this section is about the
dev container when it's the repo's (`camp env <name> repo`).

The toolchain is installed by `.devcontainer/Containerfile` (`FROM` the
chosen OS's pinned image) running `.devcontainer/install-packages.sh`
with the OS's package manager. It's a normal Dev Containers build: it
runs through the project's proxy, whose allowlist gets the language's
preset plus the OS's package mirrors (`fedora`: dl.fedoraproject.org;
dnf is pointed at it instead of the mirror list). Edit the files like
any others; changes go through the usual approval at `camp open`.
camp's own first commit isn't put up for approval: the host made it.

The built image belongs to the project. `camp close` keeps it (so a
reopen doesn't reinstall the toolchain; about 0.5 to 1.5 GB) and
`camp done` deletes it, with any package layer built on it.

## Presets

`camp allow <name> rust` adds a preset's domains; `--remove` takes them
out. Presets: rust (crates.io, index.crates.io, static.crates.io,
static.rust-lang.org, sh.rustup.rs), go (proxy.golang.org,
sum.golang.org, go.dev, dl.google.com), zig (pkg.hexops.org, a mirror on Zig's own list,
builds.zigtools.org, ziglang.org), node, python, ruby, java,
dotnet, github, and the OS mirrors fedora, ubuntu, debian, arch. They
work in `--allow` and the prompts too.

At `camp open`, camp lists the files at the root of the commit (in the
host bare repo) and offers the matching preset: Cargo.toml → rust,
go.mod → go, build.zig → zig, package.json → node, pyproject.toml/requirements.txt →
python, Gemfile, pom.xml/build.gradle, global.json. A no is remembered
in project.json (`declined_presets`).

Limits: an allowed registry is also a place code can upload to (npm,
crates.io and PyPI accept uploads with a token); github is broad. Go
modules fetched directly from a VCS (GOPROXY=direct) also need its host.

## Feeling at home

- **OS:** the default for new projects is your host's distribution
  (Fedora on Fedora), from the pinned catalog.
- **You:** the dev shell runs as your user name and UID (`--userns
  keep-id`), home `/home/<you>`, in your login shell (bash, zsh or fish)
  when the image has it, else bash. Files in the work volume are yours.
  Passwordless `sudo` works; for that the dev container alone runs
  without `no-new-privileges`. Its root maps to a subordinate ID on the
  host, which has less access than you. Proxy, staging, build and check
  containers keep the flag. Images that name a user (Dev Containers'
  `vscode`) keep it; `STRIKECAMP_SHELL_USER=root` turns this off.
- **Environment:** the interactive shell gets LANG, LC_*, TZ (from
  `/etc/localtime`), EDITOR, VISUAL, COLORTERM and TERM (unknown TERMs
  become xterm-256color), each checked against a strict character set.
  Nothing else from your environment.
- **Packages:** `camp packages import` reads your dnf history and adds
  what you asked for with `dnf install` (official Fedora repos; no
  dependencies, kernels or desktop apps) to
  `~/.config/strikecamp/packages` as `dnf:` entries, for the package
  layer. Review the list: each package makes the layer bigger.
- **Not done, on purpose:** host programs and folders are never mounted
  (you chose no host fallback); missing programs come from the image,
  the template or your package layer.

## `camp setup`: your profile

Runs at the end of `install.sh` or, if that was skipped, the first time you
create or open a project in a terminal (Ctrl-D skips it for good; `camp
setup` runs it again). Four steps:

1. **Checks:** rootless Podman and git (needed), your git identity and gh
   (optional; it says what you lose without them).
2. **Default OS** for new projects, your host's distribution first.
   Per project: the OS step in `camp new`, `--os`, or `camp os`.
3. **Profile:** a starting point: *match this machine* (every bundle
   camp finds in your home and PATH), *standard*, *minimal* or *nothing*.
   Rerunning offers *keep your current profile* first.
4. **Bundles:** a checklist to adjust: shell files, starship, CLI tools
   (ripgrep, fd, jq, htop, tree, bat), tmux, Neovim, Vim, VS Code
   settings, Claude Code skills, and the packages you dnf-installed here.

A summary shows the configs that would be copied (files skipped by the
secret scan are named, never their values) and the packages. Saving
writes `profile.json`, the dotfiles list and the packages file in
`~/.config/strikecamp/`; a changed file's old version is kept as `.bak`.
Bundles are personal: language toolchains a project needs to build go in
its repo (templates), so it builds the same for anyone. A profile never
adds allowlist domains; those stay per project.

## `camp clean`

Deletes every project the way `camp done` would: each must pass done's
checks first. A project with uncommitted, untracked, ignored, stashed or
unpushed work, or a non-empty data volume, is kept and listed with the
reasons. `--force` deletes those too, after you type `delete`. Then it
removes camp resources no project owns any more and the package layers
(rebuilt at the next open). It only ever removes resources with camp's
labels, one by one: never a prune.

It reports the space freed: podman's own total (`podman system df`)
before and after, so shared image layers count only when really gone,
plus the host state folders. `--dry-run` reports without deleting, but
stops open projects' shells to check them.

## Tab completion

`camp completion install` writes the completion script where your shell
loads it by itself (no rc-file edits): bash
`~/.local/share/bash-completion/completions/camp` (needs the
bash-completion package), zsh `~/.local/share/zsh/site-functions/_camp`
(camp tells you the `fpath` line to add if that folder isn't on it), fish
`~/.config/fish/completions/camp.fish`. The shell comes from `$SHELL`, or
`--shell`. `camp setup` offers it at the end. It completes commands and
flags, project names (`open`, `push`, `close`, `done`, `os`, `allow`,
`browse`, `netlog`), OS keys (`--os`, `camp os <name>`), presets
(`camp allow <name>`, `--allow`) and templates (`--template`). Completion
only reads camp's host state; it never starts a container.

## Open banner and menus

When a project is up, camp clears the screen (its progress stays in the
scrollback) and the dev shell prints a summary of the commit it opened,
with the ports, VS Code and how to leave, as it starts (camp writes it to `/etc/camp/summary` in the
container; without a shell, `--no-shell`, camp prints it instead): file
and line counts with the top languages, the top-level entries, and the
last three commits. camp computes it with host git on the bare repo
(the commit it just fetched and checked), never from the volume, so a
container can't fake it. File names, subjects and author names are repo
content: they are sanitized and cut to the terminal's width. Line counts
skip binary files, files over 512 KiB and unknown types, and stop after
64 MiB (shown as `17k+ lines`).

Wizard menus use the arrow keys (also j/k, a digit to jump, Space to tick
in checklists, q or Ctrl-C to cancel) when both ends are a terminal;
otherwise (pipes, scripts, tests) they fall back to numbered prompts.
Slow steps (checking a remote, looking at your machine, creating a gh
repo) show a spinner.

## Tools and languages (`camp tools`)

`camp tools <name>` shows a list to tick: languages, command-line tools, AI
agents (Claude Code, Copilot CLI). Typing searches it, and any other name
can be added as a distro package. `camp tools <name> go claude jq` skips the
list, `--list` prints what's set up, `--remove` takes tools off a project.
**Add tools** in the menu when you leave the shell shows the same list and
then brings you back to the shell; programs running in the old one have ended.

- A **project** gets its tools in an image of its own (below). Adding some
  makes the dev container again from the new image: `/work` stays, other
  changes in the container don't.
- A **sandbox** gets them installed in its container, which is never
  replaced. If that fails they wait for the next open. They can't be
  unticked; remove packages inside it.

The picker runs on the host only: the container's `camp` command can't ask
for tools. The agents come from their own releases, with version and SHA-256
pinned in camp (`releases` in `internal/flow/personal.go`), and put the
domains they need on the allowlist (the `claude` and `copilot` presets;
Copilot's includes github.com, where code could also be sent). `camp login`
(below) signs them in.

### Languages

When `camp open` sees a language's marker at the repo root (Cargo.toml,
go.mod, package.json, pyproject.toml…, read from the host's bare repo), it
offers that language's setup once:

- **in the container:** its toolchain and language server from the distro's
  packages (Rust: rust, cargo, rustfmt, clippy, rust-analyzer), built into an
  image of the project's own on top of your package layer. The build goes
  through a proxy that reaches only the package mirrors; packages a distro
  lacks are skipped and named. The image stays through `close` (reopening
  doesn't rebuild it) and `done` deletes it.
- **in VS Code:** its extensions (Rust: rust-analyzer, Even Better TOML),
  installed in the project's VS Code sidecar from the marketplace.
- **on the allowlist:** its registry (the preset of the same name).

A no is remembered; `camp tools` sets it up later. Projects made
from a template start with its language. The repo's own
`customizations.vscode.extensions` (the Dev Containers standard) are
installed too; they're part of the config you approve.

## AI logins (`camp login`)

`camp login claude` and `camp login copilot` save a login made just for camp
in `~/.config/strikecamp/logins/` (readable by you only). It's off until you
turn it on for a project or sandbox: `--ai claude,copilot` on `camp open` or
`camp sandbox`, or a yes when you pick the agent there. That's remembered;
`--ai none` stops it from the next open.

- **Claude Code:** a subscription token from `claude setup-token` (lasts a
  year), or an API key (billed per use). It never enters your container. A
  broker container on the project's network (`camp-<name>-ai`) holds it in
  memory and puts it on requests to api.anthropic.com, only for model
  requests (`/v1/messages`, `/v1/models`), not your account, usage or files.
  Your shell gets a random key that works only at that broker. So code in the
  container can spend your quota while it's open, but can't take the login.
- **Copilot CLI:** a fine-grained GitHub token with the account permission
  *Copilot Requests* and nothing else. It goes into the shell's environment,
  where code in the container **can read and send it**; it can't reach your
  repos. camp refuses other kinds of GitHub token but can't see a token's
  permissions, so give it no others.

VS Code's terminal gets both too (with a broker of its own); the Copilot
extension doesn't, so sign in there by hand if you want it. `camp run`, staging and
image builds get neither. `camp logout <agent>` deletes the login and stops
the brokers; revoke the token itself where you made it. Not on Apptainer.

## Discarding work

Leaving the shell shows a menu: **Save** (review, push, free the disk),
**Keep** (stopped, on disk) or **Discard**. `camp discard <name>` does the
same from anywhere. Discard lists what would be lost (uncommitted and
untracked files, unpushed commits, stashes, data volumes; the list comes
from the check container, so it's information, not a guarantee), asks you
to type the project's name (`--yes` skips that), then deletes the
containers and volumes as `close` does. The remote isn't touched; `camp
open` starts again from it. q or Ctrl-C in the menu keeps the project.

## Sandboxes

`camp sandbox` makes a container to play around in: your OS, packages and
configs, sudo, a shell. There's no repo, remote, staging server or token, so
nothing in it can be pushed.

```
camp sandbox                       pick tools for a new one, named box-1, ...
camp sandbox demo                  open demo, or make it
camp sandbox --tools go,ripgrep    with languages or packages installed
camp sandbox --code                with VS Code beside the shell
camp sandbox --ai claude           logged in (after camp login claude)
camp sandbox --rm                  delete it at the end without asking
camp sandbox list | rm <name>
```

Leaving the shell asks: **Save** keeps the container, stopped, with what you
installed; **Add tools** installs more and returns to the shell; **Delete** removes it, its files and its images. q or Ctrl-C
saves. camp never replaces a saved sandbox's container, so changes to your
packages or configs reach only new ones. `camp clean` and `camp uninstall`
treat a saved sandbox as unsaved work: they keep it unless `--force`.

Its proxy allows the OS's package mirror and what the picked tools need
(languages' registries, agents' services); `camp allow <name> <domain>` adds more, also while it's open.
`--os`, `--port` and `--allow` work as in `camp new`; `camp browse` and `camp
netlog` work too.

VS Code (`--code`, a yes after picking tools, or `camp code <name>` later) is
remembered per sandbox. It runs in its own container, as for projects, on a
fresh image with the same tools: it shares `/work` with the sandbox, but not
packages you installed by hand or files elsewhere. Commands about a repo refuse it. Not on Apptainer.

### Adding a remote later

`camp sandbox attach <name> <git-url>` (or `--create`: a new private GitHub
repo made with `gh`) turns a sandbox into a project. The remote must be
empty and is fixed then, as with `camp new`. camp copies `/work/repo` out
the way `camp run` does (regular files, checked names, never `.git`, never
run; at most 64 MB), shows what it found, and asks. Those files become the
project's first commit in the host's bare repo, reviewed before any push;
nothing in that commit (a `.devcontainer`, a `Containerfile`) is trusted as
camp's own. `camp open <name>` then replaces the container, which holds
nothing of yours but what you installed by hand, and turns `/work/repo` into
a clone of that commit, keeping the files. A `.git` the sandbox had is moved
to `.git-from-sandbox`.

## Installing and uninstalling

```
curl -fsSL https://github.com/BradyBangasser/strikecamp/releases/latest/download/install.sh | sh
```

`install.sh` checks for rootless Podman and git (and says whether gh is
there for `--create`), downloads the latest release for your computer, checks
its SHA-256 against the release's `checksums.txt` and installs it to
`~/.local/bin/camp`, with no sudo. Options (after `sh -s --` when piped):
`--prefix DIR` for `DIR/bin`, `--version vX.Y.Z`, `--source` to build the
checkout it's in with Go instead. From a terminal, also when piped from
curl, it then runs `camp setup` if it has never run (`--no-setup` skips
that), which offers tab completion.

Releases are made by `.github/workflows/release.yml` on every push to main:
the binaries, `checksums.txt` and `install.sh`.

### Updates

camp updates itself. At most once a day, when you run it in a terminal, it
looks for a newer release in the background, checks it as `install.sh` does,
makes sure it runs, and swaps it in with a rename. The next command uses it
and says so. A session that's open keeps its own version. A failed update
changes nothing and is tried again a day later.

`camp update` does it now, `camp update --check` only looks, `camp update
--auto off` turns the automatic part off (`STRIKECAMP_NO_UPDATE=1` does so for
one command). Builds from source never update themselves, nor does a camp
in a folder you can't write to.

The checksum catches a damaged or swapped download. It doesn't protect you
from someone who can publish releases in the GitHub repo: they could change
`checksums.txt` too, and automatic updates would bring their camp to you.

### Uninstalling

`camp uninstall` asks you to type `uninstall`, then deletes every project as
`camp clean` does. If any has unsaved work it stops there, with nothing of
camp removed, unless `--force`. Then it removes camp's leftovers and package
layers, its state folder (`~/.local/share/strikecamp`), the tab completion
files it installed and the `camp` binary (not a `bin/camp` inside a source
checkout). Your settings (`~/.config/strikecamp`) go only if you say so or
pass `--purge`. The images camp pulled (its helper image and the OS images)
carry no camp label and other tools such as toolbox use them, so they're
listed with the `podman rmi` command instead of deleted. Your remotes are
never touched.
