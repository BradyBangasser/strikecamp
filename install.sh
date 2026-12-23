#!/bin/sh
# Installs camp for you (no sudo): downloads the latest release from GitHub,
# checks its SHA-256 and puts it in ~/.local/bin, or <prefix>/bin with
# --prefix, then runs camp setup the first time. --source builds this
# checkout instead.
#
#   curl -fsSL https://github.com/BradyBangasser/strikecamp/releases/latest/download/install.sh | sh
#
# camp then keeps itself up to date (camp update --auto off stops that).
# camp uninstall removes it again, with every project and camp's storage.
set -eu

# Where releases are; tests point it at a local server.
releases=${CAMP_RELEASES:-https://github.com/BradyBangasser/strikecamp/releases}

usage() {
  echo "usage: install.sh [--prefix DIR] [--version vX.Y.Z] [--source] [--no-setup]"
  echo "  installs camp's latest release (or --version) to DIR/bin (default ~/.local/bin)"
  echo "  --source builds the checkout install.sh is in, with Go, instead"
  echo "  camp setup runs at the end the first time, unless --no-setup"
  echo "  camp uninstall removes it"
}

ok() { printf '  %s✓%s %s\n' "$g" "$n" "$*"; }
warn() { printf '  %s!%s %s\n' "$y" "$n" "$*"; }
die() { printf '  %s✗%s %s\n' "$r" "$n" "$*" >&2; exit 1; }
have() { command -v "$1" >/dev/null 2>&1; }

# fetch URL FILE: https only, also through redirects (unless testing).
fetch() {
  case "$releases" in https://*) only='=https' ;; *) only='=http,https' ;; esac
  if have curl; then curl -fsSL --proto "$only" --proto-redir "$only" -o "$2" "$1"
  elif have wget; then
    if [ "$only" = '=https' ]; then wget -q --https-only -O "$2" "$1"; else wget -q -O "$2" "$1"; fi
  else die "curl or wget is needed to download camp"; fi
}

sha256() {
  if have sha256sum; then sha256sum "$1" | cut -d' ' -f1
  elif have shasum; then shasum -a 256 "$1" | cut -d' ' -f1
  else die "sha256sum or shasum is needed to check the download"; fi
}

# What camp needs on the host.
check_host() {
  if [ "$os" = darwin ]; then
    have podman || die "podman isn't installed (brew install podman)"
    ok "podman $(podman version --format '{{.Client.Version}}' 2>/dev/null) (camp makes its own VM on first use)"
  else
    have podman || die "podman isn't installed (Fedora: sudo dnf install podman)"
    [ "$(podman info --format '{{.Host.Security.Rootless}}' 2>/dev/null)" = true ] ||
      die "podman isn't running rootless for you; camp needs rootless podman"
    ok "rootless podman $(podman version --format '{{.Client.Version}}' 2>/dev/null)"
    if grep -qi microsoft /proc/version 2>/dev/null; then ok "WSL2"; fi
  fi
  have git || die "git isn't installed"
  ok "git $(git --version | cut -d' ' -f3)"
  if have gh; then ok "gh (camp new --create can make GitHub repos)"
  else warn "no gh: camp new --create can't make GitHub repos (everything else works)"; fi
}

# download puts the release's binary in $tmp/camp.
download() {
  # checksums.txt names the files with their version, so "latest" is
  # looked up once and everything else comes from that release.
  if [ "$version" = latest ]; then sums="$releases/latest/download/checksums.txt"
  else sums="$releases/download/$version/checksums.txt"; fi
  fetch "$sums" "$tmp/checksums.txt" || die "couldn't download $sums"
  line=$(grep -E "^[0-9a-f]{64} [ *]camp_v[0-9]+\.[0-9]+\.[0-9]+_${os}_${arch}\$" "$tmp/checksums.txt") ||
    die "the release has no camp for $os $arch"
  want=${line%% *}
  file=${line##*[ *]}
  tag=${file#camp_}; tag=${tag%"_${os}_${arch}"}
  [ "$version" = latest ] || [ "$version" = "$tag" ] || die "asked for $version, got $tag"
  fetch "$releases/download/$tag/$file" "$tmp/camp" || die "couldn't download $file"
  [ "$(sha256 "$tmp/camp")" = "$want" ] || die "$file doesn't match its checksum; nothing was installed"
  ok "downloaded camp $tag (checksum matches)"
}

# build makes $tmp/camp from the checkout: static (CGO_ENABLED=0), as the
# staging and proxy containers run it.
build() {
  cd "$(dirname "$0")"
  { [ -f go.mod ] && grep -q '^module strikecamp' go.mod; } || die "--source needs install.sh run from the strikecamp source folder"
  have go || die "Go isn't installed (Fedora: sudo dnf install golang)"
  if [ "$os" = darwin ]; then
    # camp carries a Linux arm64 build of itself for its containers.
    CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -o internal/flow/camp-linux-arm64 ./cmd/camp || die "build failed"
  fi
  CGO_ENABLED=0 go build -trimpath -o "$tmp/camp" ./cmd/camp || die "build failed"
  ok "built camp with $(go version | cut -d' ' -f3) (it won't update itself)"
}

# Everything runs from main, called on the last line, so a download of this
# script that was cut short does nothing.
main() {
  prefix="$HOME/.local" setup=yes version=latest source=no
  while [ $# -gt 0 ]; do
    case "$1" in
      --prefix) prefix=${2:?--prefix needs a folder}; shift 2 ;;
      --prefix=*) prefix=${1#--prefix=}; shift ;;
      --version) version=${2:?--version needs a release, such as v1.2.3}; shift 2 ;;
      --version=*) version=${1#--version=}; shift ;;
      --source) source=yes; shift ;;
      --no-setup) setup=no; shift ;;
      -h|--help) usage; exit 0 ;;
      *) echo "install.sh: unknown option $1 (see --help)" >&2; exit 2 ;;
    esac
  done
  case "$prefix" in /*) ;; *) prefix="$PWD/$prefix" ;; esac

  if [ -t 1 ]; then b=$(printf '\033[1m'); c=$(printf '\033[1;36m'); g=$(printf '\033[32m'); y=$(printf '\033[33m'); r=$(printf '\033[31m'); n=$(printf '\033[0m')
  else b='' c='' g='' y='' r='' n=''; fi

  printf '\n  ⛺  %sInstalling camp%s\n\n' "$b" "$n"
  case "$(uname -s)" in Linux) os=linux ;; Darwin) os=darwin ;; *) die "camp runs on Linux, macOS and WSL2" ;; esac
  case "$(uname -m)" in x86_64|amd64) arch=amd64 ;; aarch64|arm64) arch=arm64 ;; *) die "no camp for $(uname -m)" ;; esac
  [ "$os $arch" != "darwin amd64" ] || die "on macOS camp supports Apple silicon only"
  check_host

  tmp=$(mktemp -d)
  trap 'rm -rf "$tmp"' EXIT
  trap 'exit 1' HUP INT TERM
  if [ "$source" = yes ]; then build; else download; fi

  mkdir -p "$prefix/bin"
  install -m 755 "$tmp/camp" "$prefix/bin/camp.new"
  mv -f "$prefix/bin/camp.new" "$prefix/bin/camp"
  rm -rf "$tmp"
  ok "installed $prefix/bin/camp"

  case ":$PATH:" in
    *":$prefix/bin:"*) ;;
    *) warn "$prefix/bin isn't on your PATH; add this to your shell's rc file:"
       printf '      export PATH="%s/bin:$PATH"\n' "$prefix" ;;
  esac

  printf '\n  %scamp uninstall%s removes camp again.\n' "$c" "$n"
  # Setup runs right away the first time. Piped from curl, stdin is this
  # script, so setup reads the terminal itself.
  if [ "$setup" = yes ] && [ -t 1 ] && (: </dev/tty) 2>/dev/null; then
    "$prefix/bin/camp" setup --if-needed </dev/tty ||
      warn "setup didn't finish; ${c}camp setup${n} runs it again"
  else
    printf '  %scamp setup%s changes your defaults; %scamp new%s starts a project.\n\n' "$c" "$n" "$c" "$n"
  fi
}

main "$@"
