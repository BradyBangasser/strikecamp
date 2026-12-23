# Egress proxy

Each project's containers reach the internet only through that project's own
proxy, which lets through only allowlisted host names. Tested on Fedora 45,
rootless Podman 6.2.1 (netavark, pasta).

## Layout

```
                        camp-<n>-net (--internal: no route out)
  camp-<n>  (dev shell) ─┬─ camp-<n>-staging   git server, 127.0.0.1 port for the host
  ports on 127.0.0.1     └─ camp-<n>-proxy ── camp-<n>-egress ── internet
```

- The dev container, staging and build anchor are only on the internal
  network. The proxy is the only container on both networks.
- The dev container gets `HTTP(S)_PROXY` (both cases) pointing at the proxy,
  with `NO_PROXY` set to staging and localhost. That is the whole of the
  environment camp adds.
- Proxy container: `camp _proxy-serve` (the static camp binary, copied in
  like staging), read-only rootfs, no capabilities, no volumes. Its only input
  is `CAMP_ALLOW`.

## Proxy rules (`internal/sandbox/proxy`)

- `CONNECT host:443` (TLS, not decrypted) and absolute `http://host[:80]/`
  requests only. Anything else gets a 403.
- The host must match the allowlist: an exact name, or `*.example.com`, which
  matches subdomains but not the apex. IP literals are refused, and so are
  allowlist entries that are IPs.
- The proxy resolves the name itself. If any address is not public unicast
  (loopback, RFC 1918, link-local, CGNAT/Tailscale, ULA, NAT64, 6to4, Teredo,
  documentation or reserved ranges), the request is refused. It dials only
  addresses it checked, so DNS rebinding between check and connect can't
  happen.
- Every decision is logged; `camp netlog <name>` shows the log, sanitized.

## Builds

Rootless `podman build --network <name>` fails with "cannot use networks as
rootless". Instead camp starts an idle labeled anchor container on the
internal network and builds with `--network ns:/proc/<pid>/ns/net`, so the
build sees exactly what the dev container sees: the proxy and nothing else.

- The build gets the proxy by IP, through `--build-arg HTTP(S)_PROXY`. The
  build's resolv.conf is the host's, which it can't reach, so a name wouldn't
  resolve.
- Options:
  - `--pull=never`
  - `--http-proxy=false` (the host's proxy env doesn't leak in)
  - `--no-cache --layers=false` (no layer cache shared between projects)
  - an empty build context (no host files)
- Every `FROM` must be digest-pinned and not a `localhost/` image, so a
  project can't build on another project's image.
- Builds come from the repo's dev container config: the context is extracted
  from the approved commit, and `FROM` lines are rewritten to their approved
  pins. See `docs/devcontainer.md`. Built images are labeled and deleted by
  `close` and `done`.

## mounts.conf

Fedora's default `/usr/share/containers/mounts.conf` mounts the host's
`/usr/share/rhel/secrets` at `/run/secrets` in every container and build. On
RHEL that holds subscription certificates. Every podman call camp makes
passes `--default-mounts-file /dev/null`, and the tests check that no
container has `/run/secrets` mounted.

## Commands

- `camp new <git-url> --allow registry.npmjs.org --port 3000` (or answer the prompts of `camp new`)
- `camp allow <n>` prints the allowlist. `camp allow <n> a.com *.b.com`
  adds entries, and `--remove` takes them out. A running proxy is replaced at
  once.
- `camp netlog <n>`
- `--run` on either is about `camp run`: its app has an allowlist of its own,
  empty at first; its builds use the project's (`docs/run.md`).

The allowlist and ports live in the host's `project.json`, never in the repo.
Reading them from `devcontainer.json`, with a diff-and-approve step, is part of
the next phase.

## Tests (`test/integration/proxy_test.go`, plus unit tests in `internal/sandbox/proxy`)

| Check | Result |
|---|---|
| Allowed name over https and http | 200 |
| Subdomain of allowed name, unlisted name, IPv4 and IPv6 literals | refused, logged |
| Allowlisted name resolving to loopback (`localhost`) | refused: non-public address |
| Allowed name on another port | refused |
| Allowlist change applies to the running project | yes |
| IP address in the allowlist | rejected |
| Direct TCP to public IPs, `host.containers.internal`, 169.254.1.2, 10.0.2.2, every host IP, the router | no route; host listener never hit |
| DNS: `getent`, UDP to 8.8.8.8 / 1.1.1.1 / ISP resolver | fail |
| Dev container on egress network | no |
| Another project's proxy | unreachable |
| Site in container on 127.0.0.1:port | served; not on any host IP; `podman port` shows 127.0.0.1 only |
| Build: allowed download | works |
| Build: unlisted domain, direct IP, DNS, host env, `COPY` of host file, unpinned or local `FROM` | fail |
| Build: `/run/secrets` or `/root` mounts | none |
| Close | removes proxy, egress network and built image (≤ 4 KB left) |

Full suite (2026-12-19): 24 Podman test functions and 35 unit tests, all passing.
Podman tests take about 5 minutes.

## Limits

- **Allowlisted hosts can still receive data.** A registry or code host that
  accepts uploads is a way to send data out. The proxy limits where data goes;
  it doesn't inspect it.
- **TLS isn't inspected.** The proxy can't see paths, so `github.com` allows
  all of GitHub.
- **Tools that ignore `HTTP(S)_PROXY` fail closed.** There is no route around
  the proxy, so such a tool can't connect at all.
- **Image pulls bypass the proxy.** `podman pull` runs on the host. camp uses
  `--pull=never`, so images must already be pulled, pinned by digest.
- **No layer cache.** Every changed Dockerfile is built from scratch, and
  dependencies are downloaded again on each open after a close (zero disk).
- **The proxy runs from the default pinned image**, not the project image, so
  a project can't swap in its own proxy.
