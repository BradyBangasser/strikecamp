# Strikecamp

`camp` runs each dev project in a disposable rootless Podman (or rootless
Docker, or experimental Apptainer: `docs/engines.md`; macOS on Apple
silicon in camp's own podman machine, and WSL2: `docs/platforms.md`,
untested) container so a
malicious dependency can't steal host credentials or push code without
approval. It limits damage; it doesn't detect malware.

## Current phase

All planned phases done, awaiting review: repo and storage
(`docs/storage-design.md`), egress proxy (`docs/proxy.md`), Dev Containers +
Compose config (`docs/devcontainer.md`), full isolation: throwaway browser
profile via `camp browse` and the shell output filter (`docs/isolation.md`),
project creation: templates, gh remotes, allowlist presets, your identity
and user in the container, `camp setup` profiles and `camp clean`
(`docs/projects.md`, also sandboxes and updates), and the dev/run split: your own cached dev image,
and `camp run` for the project's working files (`docs/run.md`).
No app secrets in containers.

## Security rules (never weaken these to make something work: stop and ask)

1. Treat everything in the container and volumes as hostile, including git
   config, hooks and its own status reports.
2. Never give a container or image build the home folder, SSH agent, host env
   vars, Podman socket or any host credentials. Only exceptions: the
   auto-generated token scoped to that project's local staging server (the
   project container gets the token; the staging container gets only its
   SHA-256), and logins you make for camp with `camp login`, only where you
   turn them on (`--ai`). Claude's goes to the project's broker container
   (model requests to api.anthropic.com only, through the project's proxy;
   over stdin, kept in its tmpfs) and the dev container gets a random key
   that works only there. Copilot's (a fine-grained token, meant for Copilot
   Requests only) goes into the dev shell's and VS Code sidecar's
   environment. Neither goes into command arguments, images, `camp run`,
   staging or builds. The agents' own logins and gh's are never used. Personal configs on the dotfiles list (`~/.config/strikecamp/
   dotfiles`) are copied, never mounted, into the dev container's home at
   open; never back. Files that look like secrets, the deny list (keys,
   tokens, logins, `~/.claude.json`, credentials) and links leaving home or
   into denied folders are skipped. Also copied: your git identity and a
   fixed list of harmless global git settings (never credential helpers,
   url rewrites, signing keys, includes, hooks or ssh commands), and, at
   shell start only, a fixed list of harmless variables (LANG, LC_*, TZ,
   EDITOR, VISUAL, COLORTERM, TERM). The dev shell runs as your name and
   UID (keep-id) with sudo, so it alone drops no-new-privileges; its root
   is a subordinate ID on the host. Never host folders or host programs.
   The dev container's `camp` command reaches the host only over the stdio
   of a `podman exec` the host starts: four verbs (run, stop, logs,
   status), its own project only, nothing it can approve.
3. Never run host git inside the project volume. The host keeps a bare repo;
   commits come in from the project's staging server (over 127.0.0.1) with
   fsck, in a scrubbed git environment with hooks off. `camp run` copies
   working files out without git: regular files only, checked paths (never
   `.git`), sizes and hashes, into the project's `run/` folder, where
   nothing is ever run.
4. The push destination is fixed on the host when the project is created
   (`camp new`, or `camp open <git-url>`); every project has one (a `camp
   sandbox` has no repo, staging or token, so nothing can be pushed). `--create`
   makes it with `gh` on the host; gh's token never reaches a container. Push only the
   exact approved commit hash, with a lease on the reviewed remote commit.
   Highlight CI workflow changes. Strip terminal control codes from displayed
   output.
5. Outbound traffic, including builds, only through the project's
   domain-allowlist proxy (host names only, public addresses only, ports
   443/80). No direct IP or DNS route. Only the proxy joins the egress network.
   The personal package layer builds through its own short-lived proxy that
   allows only fixed hosts: package mirrors, plus GitHub when it installs
   starship or your lazy.nvim plugins (and, only if you list Mason packages in `~/.config/strikecamp/mason`, Mason's registry and package hosts: npm, PyPI, crates.io, Go proxy, RubyGems), plus VS Code's download host when
   it installs VS Code (all release downloads pinned by SHA-256). A
   project's tools (`camp tools`) build the same way, through a proxy
   that allows only the package mirrors, plus an AI agent's release host
   (GitHub, downloads.claude.ai) when it installs one or the mirrors Zig and zls come from, pinned the same. The VS
   Code sidecar has its own proxy: the project's allowlist plus VS Code's
   update and marketplace hosts. `camp run` has two more: its builds get the
   project's and the run allowlist, its app only the project's run allowlist (`camp
   allow --run`, empty at first), each on networks of their own, so neither
   reaches the dev container or staging.
6. Publish ports on 127.0.0.1 only (the VS Code sidecar's also needs a
   random token kept on the host). `camp browse` uses a throwaway profile
   whose only direct route is the project's own ports; everything else goes
   through the project's proxy. On Docker, which can't publish from an internal
   network, a port relay (camp's own code, forwarding only to its one
   container) publishes them; the project's containers stay internal.
   On macOS, containers run in camp's own podman machine, which must mount
   nothing from the Mac and run rootless (camp refuses it otherwise), and
   camp checks after each start that published ports don't answer on the
   Mac's other addresses.

7. Read the repo's dev container config on the host from the bare repo,
   never the volume. Keep the approved plan on the host; if the repo's copy
   changes, show the diff and ask before applying it (camp's own first
   commit, e.g. a template, made on the host, isn't asked about). Never run
   `initializeCommand` or read the host env for `${localEnv}`/compose vars.
   Exception: `camp run`'s config (Containerfile, compose) comes from the
   copied working files, with its own approved copy; new or changed, it
   needs a yes at a host terminal, never from inside the container.
8. Pin images by digest, `COPY --from` and `RUN --mount from=` too. Share no
   volumes or writable caches between projects. `camp run`'s builds keep a
   layer cache (camp's project label after each `FROM` keeps projects' layers
   apart) and cache mounts (in the project's `build-cache/`) until `done`.
   Only shared build: the personal package layer, a read-only image camp
   builds from its own recipe (never repo content) on a pinned base, owned
   by `_personal` (no project's `done` deletes it). A project's built dev
   image and its language tools image are its own (never shared) and stay
   through `close` until `done`.
9. `done` inspects volumes from a fresh container (project's pinned image,
   read-only mount, no network) that never reads the repo's git config;
   checks uncommitted, untracked, ignored, stashed and hidden files, unpushed
   commits on all refs (vs the actual remote, and staging) and data volumes.
   Any failed or unclear check means refuse to delete.

## Layout

```
cmd/camp/            CLI (cobra), one file per command; prompt.go draws
                     the wizards (new, setup)
internal/host/       runs on the host: run (processes), hostgit, podman
                     (engine.go translates for rootless Docker;
                     apptainer.go emulates it on Apptainer, untested;
                     machine.go: camp's macOS VM), platform (Linux,
                     WSL2 or macOS: browsers, Windows temp),
                     project (host config), review (diff review, prompts,
                     colors and progress steps),
                     browser (throwaway profile), sshmux (one SSH
                     auth per camp process, for security keys),
                     logins (camp login's tokens),
                     dotfiles (personal configs to copy in, filtered
                     .gitconfig), gh (creates remotes), update (camp's
                     own releases, checked by SHA-256), templates
                     (starter projects), project also has presets.go
                     (allowlist presets) and hostuser.go
internal/sandbox/    runs in containers, plus parsers for their output:
                     staging (git server), proxy (egress allowlist),
                     broker (holds the Claude login),
                     inner (the `camp` command in the dev container),
                     relay (Docker port relays, Apptainer socket relays),
                     checks (done's script + parser), wip
internal/config/     devcontainer.json + compose -> Plan (pure; parses
                     untrusted repo files, no host access)
internal/flow/       the commands: open, push, close, done, clean, run
                     (run.go; sync.go copies files out, agent.go serves
                     the container's requests); personal
                     package layer (personal.go); setup bundles and
                     checks (setup.go); host package import (hostpkgs.go)
internal/validate/   names, branches, image pins, hashes
internal/sanitize/   terminal-safe output; Term filters the live shell
test/integration/    Podman tests (build tag `integration`)
```

`sandbox` must never import `host` or `flow` (enforced by a test).

## Code rules

- Standard library where practical; the CLI uses cobra. Ask before adding other
  dependencies. Call podman and git with argument lists, never a shell string.
- Write commands in messages as `` `camp open x` `` (backticks inside the
  string): `review.Rich` shows them in bold and a test finds ones without.
- Label every Podman resource (`strikecamp.managed=1`, `strikecamp.project=<name>`);
  delete only resources with this project's labels. Never prune or reset.
- Tests use temp dirs, local bare repos as remotes and fake credentials. Never
  read real credentials or touch real remotes.

## Commands

`camp setup` (defaults: checks, OS, profile bundles; runs at install or on first use),
`camp login [claude|copilot]`, `camp logout <agent>` (logins for AI agents in
containers; `--ai claude,copilot|none` on `camp open` and `camp sandbox` uses
them; `internal/flow/ai.go`, `internal/sandbox/broker`),
`camp clean [--dry-run] [--force]` (every project, as done would; reports space freed),
`camp uninstall [--force] [--purge]` (clean, then camp's storage, completion
and binary; settings only with --purge; pulled base images are listed, not
deleted),
`camp completion install` (tab completion for bash/zsh/fish; setup offers it),
`camp new` (prompts: remote, name, template, OS), `camp new <name>` (prompts, name filled in),
`camp new <name> --create [--template rust]` (GitHub repo via gh, no prompts),
`camp discard <name>` (throw away unpushed work and free the disk; asks
you to type the name; the remote is untouched),
`camp tools <name> [rust claude jq …]` (no names: a searchable list; languages
with toolchain, language server, VS Code extensions and registry, tools, AI
agents, any package; into the project's image, or an open sandbox's container;
also "Add tools" when leaving a shell; `camp open` offers languages when it
sees Cargo.toml, go.mod… ; catalogs in `internal/host/project/kits.go` and
`tools.go`, `internal/flow/tools.go`),
`camp new <git-url>` and `camp open <git-url>` (create from the URL, named
after the repo or `--name`), `camp open|push|close|done <name>`,
`camp run <name> [--live] [-- cmd]` (build and run the working files in their
own container; just `camp run` in the dev container), `camp stop <name>`,
`camp sandbox [name] [--tools go,ripgrep] [--code] [--ai claude] [--rm]`, `camp sandbox list|rm|attach <name> <git-url>|--create` (a
container with no repo to play in; saved or deleted at the end;
`internal/flow/sandbox.go`),
`camp update [--check] [--auto on|off]` (latest GitHub release; release builds
also do it daily in the background),
`camp env <name> [mine|repo]` (whose dev container: yours, the default for
new projects, or the repo's devcontainer.json; `--repo-env` at creation),
`camp allow [--run]`, `camp netlog [--run]`, `camp browse`, `camp code <name>` (VS Code in
the browser, from a sidecar container; `internal/flow/vscode.go`), `camp engine [podman|docker|apptainer]` (show, check or switch the engine; rootless only; Apptainer changes rules 2, 5, 6 and 8 as `docs/engines.md` says), `camp os <name> [os]` (show or
switch a project's base image; a repo devcontainer.json naming one wins). `--os` picks the base image
(Toolbx Fedora/Ubuntu/Debian/Arch or Dev Containers Ubuntu/Debian; catalog
in `internal/host/project/os.go`; default: the host's distro);
`~/.config/strikecamp/packages` lists your extra packages, and
`camp packages import` adds what you `dnf install`ed on the host.
`camp allow <name> rust` takes presets (`internal/host/project/presets.go`);
`camp open` offers them when it sees Cargo.toml, go.mod, package.json….
Templates: blank, rust, go, zig, node, python (`internal/host/templates`), plus
fetched ones from the repo's `templates/` folder (`templates/README.md`; data only, no setup shell;
an `init` command like `zig init` is offered once in the dev container).

## Build and test

```
./install.sh --source   # build and install to ~/.local/bin (--prefix DIR);
                        # without --source: the latest GitHub release
make build              # static binary at bin/camp (CGO_ENABLED=0; required)
make build-macos        # bin/camp-darwin-arm64, with a Linux arm64 build inside
make test               # unit tests, no Podman
make test-integration   # Podman tests (-tags integration), ~4 min
STRIKECAMP_ENGINE=docker make test-integration   # same, on rootless Docker
STRIKECAMP_DEBUG=1 bin/camp ...   # log every podman/git call with timing
```
