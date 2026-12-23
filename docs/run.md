# Your dev container, the project's run container

Two environments with different owners:

- **Dev container: yours.** Your OS (`camp os`) and packages, the same image in
  every project, so it's built once (`camp setup` offers to). A project's
  language tools (`camp tools`) go on top. It holds the source, the staging
  token and your configs.
- **Run containers: the project's.** Built from its Containerfile or compose
  file. They hold the built app and nothing of the dev container.

`camp env <name> repo` makes the dev container the repo's
`devcontainer.json` again (`docs/devcontainer.md`). Projects from before this
split stay that way until you run `camp env <name> mine`.

## Using it

In the dev container (the shell of `camp open`, or VS Code's terminal):

```
camp run                 build and run; Ctrl-C stops it
camp run --live          and copy later edits into the running app
camp run -- npm test     run something else in the same image
camp stop | logs [service] | status
```

On your computer: `camp run <name>`, with the same options, and `camp stop
<name>`. No commit is needed either way: it runs the files as they are,
minus what `.gitignore` excludes.

The first of these at the top of the repo says how: `compose.yaml` (or
`compose.yml`, `docker-compose.*`), `Containerfile`, `Dockerfile`, else the
image `devcontainer.json` builds. With a Containerfile, `EXPOSE` gives the
ports (one below 1024 gets 8000 added on your side) and `CMD` the command.
With compose, the app is the service named `app`, the only one with a
`build`, or the only one. If a port is taken, for example by the dev
container, the next free one is used; `camp run` prints the address.

The app reaches no host on the internet until you allow it: `camp allow
<name> --run api.example.com`. Builds get the project's normal allowlist and
that one.
`camp netlog <name> --run` shows both. `camp browse` opens the app's port
while it's running.

## How it works

1. **Copy.** The host runs `podman exec … camp _sync` in the dev container. It
   lists the files with their SHA-256; the host asks for those it doesn't
   have and stores them in the project's `run/files`. Only regular files
   with clean relative paths are accepted (no `.git`, `..`, control
   characters), up to 50,000 files, 128 MiB each, 512 MiB in all. Symlinks
   and submodules are left out, and camp says how many.
2. **Approve.** The run config is read from that copy and compared with
   `approved-run.json`. New or changed, it's shown as a diff and needs a yes
   in a terminal on your computer. Edits to code never ask. A template's own
   config isn't asked about.
3. **Build** in a network of its own, through its own proxy.
4. **Run** with the hardening of compose services: no new privileges, ports on
   127.0.0.1, no volume but the compose file's named ones. Repo folders a
   compose file mounts are copied in instead.

**From inside.** While `camp open`'s shell is up, the host also runs `camp
_agent` in the container and reads requests from its output. They can only
be `run`, `stop`, `logs` or `status`, for that project, at most four at once.

**Speed.** An unchanged project skips the build. Otherwise unchanged steps come
from the project's layer cache, so copy lockfiles and install dependencies
before `COPY . .`. `RUN --mount=type=cache` folders last between builds. If
the run config is already approved, `camp open` builds in the background.
Measured on the machine this was written on: about 2 s from `camp run` to
the end of a trivial program when nothing changed, about 4 s after an edit
to code.

**`--live`** copies changed files into the app's `WORKDIR` with `tar` and deletes
removed ones, through a process in the app's container. It suits servers
that reload by themselves. Nothing is mounted, so the image's own
`node_modules` stays visible and the app can't read ignored files.

## Keeping projects apart

- Podman's layer cache spans all images. camp puts its project label right
  after every `FROM`, so no later layer matches another project's.
- Podman keeps cache mounts under `TMPDIR`, one folder for everything you
  build. camp points it at the project's `build-cache`. On Docker and macOS
  that isn't possible, so cache mounts are dropped from the build there.
- Images other than the approved ones can't be used in a build
  (`docs/devcontainer.md`).

`close` deletes the copied files, containers and networks; built images and
caches stay until `done`. Compose volumes are data volumes: `close` and
`done` ask about them.

## Limits

- Code you run in the dev container still runs there: `npm install`, build
  scripts, language servers. Use `camp run -- …` to keep it out.
- An `ONBUILD` check reads the base image's history, which its author could
  fake. It would still have to name a local image, and camp's are named by
  hash.
- No input: `camp run` doesn't connect your keyboard to the app.
- A `.env` that git ignores isn't copied, so compose variables from it are empty.
- Not available on Apptainer (no builds).

Tests: `test/integration/run_test.go`, `internal/flow/sync_test.go`,
`internal/config/containerfile_test.go`, `internal/sandbox/inner`.
