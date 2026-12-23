# macOS and Windows (WSL2)

Both are **built but untested**: there is no Mac or Windows machine in
camp's test setup. Unit tests cover the parts that can run on Linux
(camp's VM handling against a fake podman, the address checks, WSL
detection, the arm64 image list), and camp builds and vets for
darwin/arm64.

## macOS (Apple silicon only)

Containers need Linux, so on a Mac they run in a Linux VM. camp uses a VM
of its own, `strikecamp`, never your default podman machine:

- **Nothing from your Mac is mounted.** A default podman machine mounts
  your home folder (and `~/.config/containers`) into the VM, so a
  container that broke out into the VM would find your files there. camp
  makes its VM with `podman machine init strikecamp --rootful=false
  --volume ""` and, on every run, reads `podman machine inspect` and
  refuses the VM if it has any mount or runs containers as root. A VM
  camp just made that still shows mounts is removed again.
- **Rootless inside the VM**, with the same hardening as on Linux.
- **camp always talks to it with `--connection strikecamp`**;
  `CONTAINER_HOST` and similar variables are dropped, so your own
  podman setup never applies.
- **Ports:** containers publish on 127.0.0.1 in the VM, and podman's
  port forwarding brings them to 127.0.0.1 on the Mac. camp doesn't take
  that on trust (Docker showed a 127.0.0.1 port can end up on every
  address): after each start it tries every published port on each of
  the Mac's other addresses and stops the container if one connects.
- **camp's servers in containers:** the macOS binary carries a static
  Linux arm64 build of camp (`make build-macos`, or `./install.sh --source`
  on a Mac), written to camp's state folder and used for staging, the proxies
  and relays.
- **Images:** every OS in the catalog has an arm64 build except Arch
  Linux, which isn't offered on Apple silicon. camp's helper image is
  pinned per architecture.
- **Your user:** containers map you to the VM user's IDs (keep-id), with
  your Mac username and `$SHELL`.
- **Configs:** VS Code settings are read from `~/Library/Application
  Support/Code/User` and copied to `~/.config/Code/User` in containers.
- **Browser:** Brave, Chrome, Chromium or Edge from `/Applications` (or
  `~/Applications`), with the same throwaway profile.
- **SSH:** the shared connection's socket is in a private folder in
  `/tmp` (macOS limits socket paths to 104 bytes). macOS can't end ssh
  when camp dies (no parent-death signal), so a crashed camp can leave
  the connection open until ssh's own timeout; camp closes it on any
  normal exit or Ctrl-C.
- **Engine:** Podman only. Docker and Apptainer are refused on macOS.
- **Uninstall** also deletes camp's VM and the images in it.
- **Not available:** `camp packages import` (needs dnf).

First run downloads the VM image (about 1 GB) and starts it.

## Windows (WSL2)

camp runs inside a WSL2 Linux distribution, exactly as on Linux, with
rootless Podman installed in that distribution. What differs:

- **Browser and VS Code windows open on Windows.** If no Linux browser is
  installed, camp uses Brave, Chrome or Edge from `C:\Program Files`
  through WSL's interop. The throwaway profile is made in Windows' temp
  folder (a Windows browser can't use a Linux path) and deleted after.
- **Ports:** WSL forwards ports listening on 127.0.0.1 to Windows'
  127.0.0.1, so the Windows browser reaches them. camp's 127.0.0.1-only
  rule holds inside WSL; WSL's forwarding is Windows' part and isn't
  checked by camp.
- **Security keys:** a USB YubiKey isn't visible inside WSL unless
  `usbipd-win` attaches it. Without that, use a key on disk or Windows'
  OpenSSH for that remote.
- **Closing the window:** Ctrl-C ends camp's side; the Windows browser
  may stay open until you close it.
- `camp setup` reports WSL2 in its checks.
