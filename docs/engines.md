# Other engines: rootless Docker and Apptainer

camp runs on rootless Podman by default. `camp engine docker` switches to
rootless Docker (`camp engine` shows and checks the engine in use;
`STRIKECAMP_ENGINE=podman|docker` overrides it for one run). Projects must be
closed to switch: their containers live on one engine.

## Rootless Docker

camp refuses a rootful daemon: root in a container would be root on your
machine, and the docker group is root-equivalent. It asks the daemon on
every run (`docker info` must list `rootless`), so a changed context can't
slip through. It talks to `$DOCKER_HOST`, or `$XDG_RUNTIME_DIR/docker.sock`,
never your current docker context, and with a client config folder of its
own (`~/.local/share/strikecamp/docker-config`), so `~/.docker/config.json`
(proxy settings Docker would inject into containers, credential helpers)
never applies. Set up rootless Docker with `dockerd-rootless-setuptool.sh
install`.

**Ports must stay on 127.0.0.1.** Rootless Docker on `pasta` (the default
when slirp4netns isn't installed) uses RootlessKit's `implicit` port driver,
which ignores the 127.0.0.1 in `--publish` and listens on every address: a
test run found project ports reachable from the LAN. camp therefore asks
RootlessKit's API (`$XDG_RUNTIME_DIR/dockerd-rootless/api.sock`) for its port
driver on every run and refuses anything but `builtin` (install slirp4netns
and restart rootless Docker to get it). As a second check, after starting a
container with ports camp reads `/proc/net/tcp` and `tcp6`, and stops the
container if any of its ports listens beyond loopback.

camp's code is written against Podman's command line; `internal/host/podman/
engine.go` translates each call for Docker:

| Podman | Docker |
|---|---|
| `--userns keep-id --passwd-entry` (your user in the dev shell) | `--user <uid>:<gid>`, and camp adds your passwd and group entries to the created container before it starts |
| `--env-host=false`, `--http-proxy=false`, `--default-mounts-file` | dropped (Docker has no such defaults) |
| `… exists` | `… inspect` (same exit status) |
| volume `subpath=` mounts | `volume-subpath=` |
| builds join the anchor's network namespace | the classic builder (`DOCKER_BUILDKIT=0`) on the project's internal network by name; BuildKit can't use a custom network |
| ports published from the internal network | a **port relay** (below) |
| `docker.io/library/x@sha256:…` digests | Docker's short `x@sha256:…` names, made full again |
| sudo works with keep-id's entries | camp also adds a locked `/etc/shadow` entry (sudo's PAM account check needs one) |
| `podman cp` of camp's binary into read-only server containers | a **server image** (below) |

**Port relays.** Docker can't publish ports from an `--internal` network.
A container camp creates on internal networks only (staging, the dev shell
with ports, services, VS Code) gets its `--publish` flags moved to a relay,
`<name>-pub`: camp's own code (`internal/sandbox/relay`), on those networks
plus a per-project publish network, listening on the ports (127.0.0.1 only on
the host) and forwarding each connection to the same port on its one
target. It starts, stops and is removed with its target and carries the
project's labels. The project's containers stay on the internal network
only, so they still have no route out but the proxy. The relay has a route
out (its publish network isn't internal), like the proxy; it never dials
anything but its target.

**Server image.** Docker can't copy files into a read-only container, so
staging, the proxies and the relays run from `localhost/camp-server:<hash>`:
the pinned helper image plus camp's binary, built with no network and
nothing from a repo, owned by `_personal` and rebuilt when camp changes.

**Tested:** the integration suite ran on rootless Docker 29.10 (on pasta,
before the port check existed): 27 of 37 tests passed, including every
`done` check, network isolation, the allowlist, no direct routes and the
browser profile. Of the rest, the port test found the problem above, three
were out of date for every engine (fixed), the digest, sudo and
taken-port failures are fixed but not rerun on Docker, and one is open: the
package layer didn't report packages its distro lacks. None can be rerun
here until this machine's rootless Docker has slirp4netns, since camp now
refuses it.

Unchanged on Docker: every security rule, the labels, the hardening flags
(read-only root, no capabilities, no-new-privileges except the dev shell),
and the checks.

## Apptainer (experimental, untested)

`camp engine apptainer` is for HPC systems without Podman. **It was written
without Apptainer to test against**: its unit tests run a fake `apptainer`
that records camp's calls, so the isolation flags and camp's own logic are
checked, Apptainer's behavior isn't. Treat it as experimental until it has
run on a real system (`internal/host/podman/apptainer.go`).

Apptainer has no daemon, labels, volumes or networks, so camp keeps those
itself, as JSON records under `~/.local/share/strikecamp/apptainer`, and runs
each container as an Apptainer instance. What each rule becomes (these
changes were approved for this engine):

1. **Hostile containers:** unchanged.
2. **No host access:** every instance gets `--containall --cleanenv
   --no-mount hostfs,bind-paths,cwd`, and a camp folder as `$HOME`, never
   yours; camp runs `apptainer` without `APPTAINER*`/`SINGULARITY*`
   variables (which could add binds or container variables). The only
   things bound in are the project's volume folders, a socket folder, a
   generated `/etc/hosts` and a read-only copy of camp's own binary (for its
   servers and relays). **Change:** you are you in the container (Apptainer
   always maps your user), with no sudo; nothing runs as root.
3. **Staging:** its own instance with no network; reached over a Unix socket
   (host side: a relay on 127.0.0.1 inside camp). Fetch, fsck and the
   scrubbed git environment are unchanged.
4. **Push:** unchanged.
5. **Egress:** containers on the project network get `--network none`. The
   proxy runs on the host's network (it's the only one) and listens only on
   a Unix socket; containers reach it, and staging, through camp's relay
   inside each container (`camp _net-relay`), which listens on loopback
   addresses that the generated `/etc/hosts` gives each container name.
   **Change:** "only the proxy joins the egress network" becomes "only the
   proxy has a network".
6. **Ports:** relays in the camp process on 127.0.0.1, to each port's socket.
   **Change:** they work only while a camp command runs (`camp open`'s shell,
   `camp browse`).
7. **Config approval:** unchanged.
8. **Images and storage:** images are SIF files pulled by digest (a tag is
   resolved to its digest with an anonymous registry request first).
   **Change:** volumes are folders in camp's state and labels are camp's
   records; camp deletes only resources its records label for the project.
9. **done:** a fresh `apptainer exec` from the project's image, no network,
   volume folders bound read-only; checks unchanged.

**Not available on Apptainer:** image builds (Apptainer's builds always have
the host's network, so a repo Dockerfile, your package layer and `camp
tools` are refused or skipped), the VS Code container, Compose services,
mounting part of a volume, and sudo. camp says so when one is needed.
**Also:** a container's main process and relay are restarted by the next
camp command if they've stopped; the dev shell runs on a terminal camp
creates (`camp _pty`), so its output still goes through camp's filter.
