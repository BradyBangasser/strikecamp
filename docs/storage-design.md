# Repo and storage design (phase A)

Updated 2026-12-19: added the zero-disk exit flow.

Tested on Fedora 45 (kernel 7.3.9), rootless Podman 6.2.1 with netavark
networking and pasta, git 2.56.1 on the host, Go 1.27.5.

## Layout

| Where | What | Who writes it |
|---|---|---|
| `~/.local/share/strikecamp/projects/<name>/project.json` | push URL, branch, image digest (fixed at `new`) | host only |
| `…/<name>/bare.git` | host bare repo | host git only |
| `…/<name>/staging-token` (0600) | random 256-bit staging token | host only |
| `…/<name>/approved.json` | approved dev container plan and image pins | host only |
| volume `camp-<name>-work` | the working repo (`/work/repo`) | project container |
| volume `camp-<name>-staging` | staging bare repo | staging container |
| network `camp-<name>-net` | `--internal`: no internet, host or LAN route | — |
| containers `camp-<name>`, `camp-<name>-staging` | dev shell, staging git server | — |

Every Podman resource carries `strikecamp.managed=1`,
`strikecamp.project=<name>` and `strikecamp.role=…`. Deletion inspects the
labels first and refuses anything not labeled for that project.

## Commit flow

```
project container ──git push (token)──▶ staging server ──fetch, fsck──▶ host bare repo ──push <hash>──▶ remote
     (internal net)                      (internal net,                 (scrubbed env,                   (fixed URL,
                                          127.0.0.1 port)                hooks off)                       user creds)
```

- **Staging server:** the static `camp` binary (`camp _staging-serve`) running
  `git http-backend` via `net/http/cgi` in the pinned default image, with a
  read-only rootfs, all caps dropped, and only its own volume. It gets the
  SHA-256 of the token, not the token itself. It serves one repo with
  `receive.fsckObjects` on.
- **Host fetch:** host git uses no user or system config, `HOME=/nonexistent`,
  only the `http` protocol, no redirects, hooks off, fsck on. The token goes in
  an env-supplied header, not argv.
- **Push:** fetch staging, fetch the real remote, refuse a non-fast-forward,
  show the sanitized log/stat/diff with CI files flagged, ask the user to type
  the first 12 characters of the hash, then
  `git push --force-with-lease=refs/heads/B:<reviewed> <remote> <hash>:refs/heads/B`,
  and confirm with `ls-remote`.

## `done`

1. Stop the project container.
2. Host: fetch staging and the real remote (`--prune`).
3. Fresh check container: project's pinned image, `--rm --network none
   --read-only`, all caps dropped except `DAC_READ_SEARCH`, volume mounted
   `:ro`. It builds a **shadow GIT_DIR** in `/tmp` (our config, copied
   HEAD/index, read-only links to objects/refs), so the repo's config, hooks,
   filters and `info/attributes` are never read. It reports:
   - entries in `/work` other than `repo`
   - `.git` being a gitfile/symlink, alternates, grafts, shallow, worktrees,
     submodules, or unknown extensions (all mean "unclear": refuse)
   - status: uncommitted, staged, untracked, ignored
   - assume-unchanged / skip-worktree bits
   - a second status against a fresh index built from HEAD (content
     comparison, which defeats stat tricks)
   - all refs (stash included) and HEAD
4. Host: every volume ref and staging ref must exist in the bare repo and be
   reachable from the **actual remote's** refs.
5. Data volumes (any other volume labeled for the project) must be empty
   unless named with `--discard-volume`.
6. Any failure, missing section, non-zero check or parse error means refuse.
   Otherwise delete labeled containers, volumes and network, then the host
   state folder.

## Exit flow (zero disk when inactive)

When the `camp open` shell exits, or on `camp close <name>`:

1. Ask "Save and delete from disk?" If the answer is no, stop the containers
   and keep everything.
2. Run done's checks (above).
3. **Uncommitted work:** offer a WIP commit on `wip/<name>`, made inside the
   project container from a fresh index (`git add -A`, so ignored files are
   excluded). Its parent is HEAD, so unpushed commits on the current branch
   ride along. An earlier WIP tip that HEAD doesn't contain becomes a second
   parent, so pushing WIP is always a fast-forward and never overwrites older
   WIP. HEAD then moves to the WIP branch with the index reset, so the
   working tree matches HEAD exactly.
4. **Ignored files and non-empty data volumes:** ask before discarding each
   (default no).
5. Container pushes all local branches to staging (no force). The host then
   runs the normal review and approval for each staging branch with commits
   the remote lacks. A new branch is diffed against its merge base with the
   default branch.
6. Re-run done's checks. If clean, delete containers, volumes, network and
   the host bare repo. What remains is `project.json`, `staging-token`,
   `approved.json` (a few KB; it holds the approved Dockerfile text, if any).

Anything declined, failed or unclear means the project is kept, stopped,
with the reason listed. The WIP commit is the container's own work, so done
re-verifies it: a hostile clean filter that makes the WIP store something
else is caught by the content check.

`camp open` on a closed project rebuilds the bare repo from the remote,
seeds a fresh staging repo and clones into a fresh volume. If `wip/<name>`
exists on the remote it says so: `git switch wip/<name>` resumes it.

**Network subnets:** if Podman's default pool (`10.89.0.0/16`) overlaps a
host route (some Wi-Fi networks hand out `10.0.0.0/8`), camp picks a `/24`
from `172.30.0.0/16` that overlaps no host route and no Podman network.

## Test results

`make test-integration` (2026-12-19): all pass; see docs/proxy.md for current counts.

| Rule | Test | Attack or check |
|---|---|---|
| 2 | `TestNoHostSecretsInContainers` | fake `AWS_SECRET_ACCESS_KEY`, `GITHUB_TOKEN`, `SSH_AUTH_SOCK`, proxy URLs with passwords, fake `~/.ssh` key; none visible in either container's env, mounts or filesystem; no Podman socket; staging has only the token hash |
| 1, 3 | `TestMaliciousHooksAndConfigDoNotRunOnHost` | hooks, `core.fsmonitor`, pager, `diff.external`, filter and textconv drivers; proven to run inside the container, never on the host |
| 4 | `TestPushOnlyApprovedHash` | commit added and pushed to staging during approval: remote gets only the approved hash |
| 4 | `TestPushFailsIfRemoteMovedAfterReview` | someone else pushes during review: lease rejects, their commit survives |
| 4 | `TestPushIgnoresChangedRemote` | repo config and container `remote.pushDefault` point at an evil repo: evil repo gets nothing |
| 4 | `TestPushReviewHighlightsWorkflowsAndStripsControlCodes` | OSC/CSI/BEL/bidi in commit message and workflow file: flagged and escaped; declining pushes nothing |
| 4 | `TestPushRefusesNonFastForward` | amended history is refused |
| 5, 6 | `TestNetworkIsolation` | no external DNS, no 1.1.1.1, no host; staging on 127.0.0.1 only; wrong token rejected |
| 8 | `TestProjectsAreSeparated`, `TestImageMustBePinned` | project B can't reach A's staging; no shared mounts; can't delete another project's volume; tags rejected |
| 9 | `TestDoneRefusesPlantedLosses` | one planted loss each: uncommitted, staged, untracked, ignored, stash, unpushed branch, commit on staging only, assume-unchanged, skip-worktree with restored mtime, hostile config hiding untracked, hostile clean filter hiding an edit, file outside repo, remote rewound, corrupt repo, alternates, non-empty data volume |
| 9 | `TestDoneDeletesOnlyThisProjectWhenClean`, `TestSeedsFromExistingRemote` | clean project fully removed, other project untouched, remote intact |
| 9 | `TestCloseFreesDiskAndReopens` | close leaves only 4 host config files and no Podman resources; reopen restores pushed work; a clean close needs no approval |
| 9 | `TestCloseCommitsWIPAndKeepsOlderWIP` | modified, staged and untracked files plus an unpushed commit are saved to `wip/<name>`; a second session's WIP keeps the first as an ancestor |
| 9 | `TestCloseKeepsProjectWhenDeclined` | declined WIP, declined push, kept ignored `.env`, stash, diverged staging: project kept and stopped, remote unchanged |
| 9 | `TestCloseDiscardsIgnoredAndDataOnlyWhenAsked` | ignored `node_modules` and a data volume are discarded only after explicit prompts |
| 1, 9 | `TestCloseHostileFilterCannotFakeWIP` | a clean filter blanks the WIP commit's content: caught, project kept, file intact |
| 8 | `TestCloseIsLabelScoped`, `TestPickSubnetAvoidsUsed` | closing one project leaves another untouched; fallback subnet avoids host routes |
| — | unit tests | sanitizer, report parser (malformed and unclear cases refuse), container args (no bind mounts, no env-host, no http-proxy, ports on 127.0.0.1) |

## Limits and open items

- **Outbound network** is now through the per-project proxy (`docs/proxy.md`),
  and builds come from the repo's dev container config
  (`docs/devcontainer.md`).
- **Interactive shell output** is now filtered (`docs/isolation.md`).
- **Host git parses data from staging.** It sees objects and refs only (never
  config or hooks) and fsck is on, but a git parser bug would still matter.
- **The container can read your username** from `/proc/self/mountinfo` (Podman
  storage paths). No home-folder access.
- **`containers.conf`:** after creation camp verifies mounts and environment,
  but not devices or capabilities that a custom config could add.
- **`done` refuses**, rather than guesses, for Git LFS and other filters (raw
  content differs), submodules, linked worktrees, alternates, shallow clones
  and sha256 repos with other extensions. Ignored files (for example
  `node_modules`) also block unless you pass `--discard-ignored`.
- **Not checked:** commits reachable only from reflogs (for example after
  `reset --hard`), and work outside `/work`.
- **Non-fast-forward pushes are refused;** there is no force option.
- **Close re-downloads nothing yet, but will.** Once the proxy exists, setup
  commands (`npm install` and the like) re-run on every open, because zero disk
  means no cache; a shared cache would break rule 8.
- **WIP saves the working tree.** A staged version that differs from the file
  on disk isn't kept separately. Tags with commits the remote lacks block
  close; push them yourself.
- **While a project is open, new commits on the remote don't reach it.** They
  arrive on the next open.
- **The check container uses camp's pinned tool image** (`project.json`'s
  `image`, set at `camp new`), never an image built from the repo, so a
  hostile Dockerfile can't replace the git that `done` relies on.
- **Pulling images:** camp pulls pinned images on the host at config approval
  (`docs/devcontainer.md`), outside the proxy. Containers and builds use
  `--pull never`.

## Security keys: one touch per camp command

Every git call to an SSH remote used to be its own connection, so a session
with a hardware key (YubiKey) asked for about ten touches. Now camp opens one
OpenSSH control master per SSH remote the first time a command needs it,
and every later git call reuses it (`internal/host/sshmux`):

- `camp new` and `camp push` touch once. `camp open` touches once for the
  whole session: the connection stays open while you work and is reused by
  the exit flow (fetch, every branch push and `done`'s remote checks).
- Before the master connects camp prints "🔑 Connecting to <host> once for
  this session; touch your security key if it blinks". The master runs on
  your terminal, so ssh's touch and PIN prompts are shown.
- It uses the ssh command git would: `GIT_SSH_COMMAND`, then your global
  `core.sshCommand`, then `GIT_SSH`, then `ssh`; camp adds only the
  ControlMaster/ControlPath options. HTTPS and local remotes are unchanged.
- The master dies with camp, even if camp is killed (`Pdeathsig`), and camp
  closes it on exit. A dropped connection (sleep, network change) is reopened
  on next use, which takes one more touch.
- The socket is in a fresh 0700 directory under `$XDG_RUNTIME_DIR`. No
  container mounts it (the credential isolation test covers the runtime dir).
- `open` fetches the remote once (twice before), whether or not the project
  was closed.

Trade-off (chosen): while a session is open, another program running as you
on the host could use the open connection without a touch. Containers can't.
Tests: `sshmux` unit tests with a fake ssh (one authentication across calls,
reconnect after a drop, socket dir private and removed, master dies when
camp is SIGKILLed) and `TestOneTouchPerSession` (new, then open + exit flow
pushing two branches: one authentication each).
