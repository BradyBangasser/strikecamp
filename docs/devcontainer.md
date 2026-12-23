# Dev Containers and Compose

camp reads a repo's standard `.devcontainer/devcontainer.json`, and the
Compose files it names, as the project config. Most repos with a dev
container config work unchanged. The parts that would reach the host are
refused or ignored, and the approval screen lists them.

New projects don't use it for the dev container unless you say so: `camp env
<name> repo`, or `--repo-env` when creating. By default the dev container is
your own (`docs/run.md`).

## Where config is read from

- The config is read on the host from the host bare repo, at the remote's
  current default branch (`git cat-file` in the scrubbed git environment).
  It is never read from the work volume.
- `camp open` fetches the remote first. If the remote can't be reached, it
  uses the last fetched copy.
- First found wins: `.devcontainer/devcontainer.json`, then
  `.devcontainer.json`. Without either, camp runs its default pinned image.
- New repos get camp's initial commit, which holds
  `.devcontainer/devcontainer.json` with `{"image": "<default pinned image>"}`.

## Approval (rule 7)

- The parsed config becomes a *plan*. The approved plan is kept on the host in
  `approved.json`. A plan that differs from it is shown as a line diff of a
  readable summary, which includes Dockerfile contents and every ignored
  setting, and `open` asks before using it.
- Declining leaves everything as it was and starts nothing.
- Without a terminal, `open` refuses a changed config.
- A plan that is only camp's own default image is approved without asking.
- Push reviews flag changes under `.devcontainer/`, which will be asked about
  at the next open.

## Image pinning (rule 8)

The repo doesn't have to pin images. At approval, camp pins every image the
plan uses (`image:`, compose images, Dockerfile `FROM` lines) to the digest of
the local image, pulling it first if it's missing. The pins are stored with
the approved plan. Builds use a copy of the Dockerfile with each `FROM`
rewritten to its pinned digest, and pins change only when you approve a new
plan. Local `localhost/` images are refused, because they may belong to
another project.

`COPY --from=<image>` and `RUN --mount=…,from=<image>` are pinned the same
way. Forms the builder might read differently from camp are refused: an
`escape` directive, quoted, escaped or variable flags and image names, image
names split across lines, a `FROM` in a here-document. So are base images
whose history has `ONBUILD` instructions that copy from other images. `RUN
--mount=type=cache` folders are kept per project.

## What's supported

| devcontainer.json | Handling |
|---|---|
| `image`, `build.dockerfile`/`context`/`args`/`target` | yes; built through the proxy |
| `dockerComposeFile`, `service`, `runServices` | yes (see Compose below) |
| `forwardPorts`, `appPort` (`3000`, `"db:5432"`) | published on 127.0.0.1 only |
| `containerEnv`, `remoteEnv` | yes; proxy variables can't be overridden |
| `remoteUser`, `containerUser` | shell, clone, WIP and lifecycle commands run as this user |
| `onCreateCommand`, `updateContentCommand`, `postCreateCommand` | run after each fresh clone |
| `postStartCommand` | run on every open |
| `customizations.strikecamp.allowlist` | added to the proxy allowlist (plus `camp allow`) |
| `${localWorkspaceFolder}`, `${containerWorkspaceFolder}`, `${devcontainerId}` | `/work/repo`, project name |
| `${localEnv:X}` | its default, or `""`; the host environment is never read (noted) |
| `initializeCommand` | ignored: it would run on the host |
| `runArgs`, `mounts`, `workspaceMount`, `privileged`, `capAdd`, `securityOpt` | refused |
| `features` | refused (they download and run code at build time) |
| anything else | ignored, listed on the approval screen |

| Compose service key | Handling |
|---|---|
| `image`, `build` | yes; built with the repo directory as context |
| `environment`, `env_file` (repo files), `.env` (repo) | yes; `${VAR}` comes from the repo's `.env` only, never the host |
| `command`, `entrypoint`, `working_dir`, `user`, `depends_on` | yes |
| `ports` | 127.0.0.1 only, whatever host IP the file names |
| named volumes | labeled per-project data volumes `camp-<n>-vol-<v>` |
| repo bind mounts (`./db/init:/docker-entrypoint-initdb.d:ro`) | a subpath of the work volume; Podman resolves it inside the volume, so symlinks can't escape |
| the dev service's workspace mount (`..:/workspaces/x`) | the repo is at `/work/repo` instead (noted) |
| host bind mounts, `privileged`, `cap_add`, `devices`, `security_opt`, `network_mode`, `pid`, `ipc`, `userns_mode`, `volumes_from`, `sysctls`, `extra_hosts`, `secrets`, `configs`, volume `driver`/`driver_opts`/`external` | refused |
| `networks`, `links` | ignored: every service is on the project's internal network under its service name |

Services get the same hardening and network as the dev container. Their only
way out is the proxy, and service names are in `NO_PROXY` so containers reach
each other directly. They start after the clone, since they may mount repo
directories, with dependencies first.

## Builds

The build context is the build directory at the approved commit, taken from
the host bare repo (`git archive` → regular files and directories only;
symlinks skipped). It is never taken from the work volume or the host
filesystem. Builds run as described in `docs/proxy.md`: proxy only, no cache,
no host env, `mounts.conf` off. Images are tagged by a hash of the rewritten
Dockerfile, context tree, args and target, and deleted on close.

## Containers are replaced when their definition changes

Each container camp creates carries a hash of its create arguments. If the
approved plan, allowlist or ports change, the container is recreated. Its
volumes, and therefore the work, stay.

## Data volumes and close

Compose named volumes are data volumes. `close` asks before discarding each
one, and keeps the whole project if you say no. `done` checks them.
Databases that seed from repo files, such as `docker-entrypoint-initdb.d`,
start fresh on each open after a close.

## Tests

- **Unit, `internal/config`:**
  - JSONC parsing
  - variables
  - image and Dockerfile builds, and `FROM` pinning
  - Compose: services, `.env`, ports, named and repo volumes, `runServices`
  - one refusal test for each dangerous setting: host paths, `..` escapes,
    privileges, `network_mode`, proxy variable overrides, local images,
    `driver_opts` binds, `${VAR:?}` with nothing set, and more
- **Unit, `internal/flow`:** service container arguments and build arguments.
  The build context never contains a symlink or a `../` path.
- **Podman, `test/integration/devcontainer_test.go`:**
  - A compose service is reachable by name directly, not through the proxy.
  - It's seeded from a read-only repo directory and gets `.env` values.
  - Its forwarded port is on 127.0.0.1 only, and it has no direct internet.
  - Lifecycle commands run in the right order.
  - Its data volume is kept when you decline at close and discarded when you
    approve.
  - Approval:
    - Declining starts nothing.
    - `initializeCommand` never runs on the host.
    - `${localEnv}` never carries host env.
    - An unchanged config isn't asked about again.
    - A pushed change shows up as a diff, and declining keeps the old config.
    - Without a terminal, a changed config is refused.
    - A refused config starts nothing.
- **Podman, `test/integration/proxy_test.go` (repo Dockerfile build):**
  - It goes through the proxy.
  - Its context holds only repo files.
  - The unpinned `FROM` gets pinned.
  - `remoteUser` owns the repo, and closing as that user saves WIP.

## Limits

- **Dev container features aren't supported.** Install those tools in the
  Dockerfile instead.
- **The repo is always at `/work/repo`.** `workspaceFolder` and the workspace
  mount target are ignored.
- **Multiple compose files merge per service key**, without Compose's
  deep-merge rules.
- **Variables in `FROM` (`FROM ${BASE}`) are refused.**
- **Image pulls at approval go from the host straight to the registry**,
  using Podman's own registry login if there is one. This doesn't go through
  the proxy, and nothing from it reaches a container.
- **Lifecycle commands' output is shown sanitized and only after they finish.**
  A failure is reported, not fatal.
- **Build contexts are capped at 64 MiB**, the output limit of a host command.
