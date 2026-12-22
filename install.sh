#!/bin/sh
# Installs camp for you (no sudo): builds the static binary from this
# checkout and puts it in ~/.local/bin, or <prefix>/bin with --prefix.
# camp uninstall removes it again, with every project and camp's storage.
set -eu

prefix="$HOME/.local"
setup=ask
while [ $# -gt 0 ]; do
  case "$1" in
    --prefix) prefix=${2:?--prefix needs a folder}; shift 2 ;;
    --prefix=*) prefix=${1#--prefix=}; shift ;;
    --no-setup) setup=no; shift ;;
    -h|--help)
      echo "usage: ./install.sh [--prefix DIR] [--no-setup]"
      echo "  installs camp to DIR/bin (default ~/.local/bin); camp uninstall removes it"
      exit 0 ;;
    *) echo "install.sh: unknown option $1 (see --help)" >&2; exit 2 ;;
  esac
done

if [ -t 1 ]; then b=$(printf '\033[1m'); g=$(printf '\033[32m'); y=$(printf '\033[33m'); r=$(printf '\033[31m'); n=$(printf '\033[0m')
else b= g= y= r= n=; fi
ok() { printf '  %s✓%s %s\n' "$g" "$n" "$*"; }
warn() { printf '  %s!%s %s\n' "$y" "$n" "$*"; }
die() { printf '  %s✗%s %s\n' "$r" "$n" "$*" >&2; exit 1; }

printf '\n  ⛺  %sInstalling camp%s\n\n' "$b" "$n"
cd "$(dirname "$0")"
[ -f go.mod ] && grep -q '^module strikecamp' go.mod || die "run install.sh from the strikecamp source folder"

# What camp needs on the host.
os=$(uname -s)
if [ "$os" = Darwin ]; then
  [ "$(uname -m)" = arm64 ] || die "on macOS camp supports Apple silicon only"
  command -v podman >/dev/null 2>&1 || die "podman isn't installed (brew install podman)"
  ok "podman $(podman version --format '{{.Client.Version}}' 2>/dev/null) (camp makes its own VM on first use)"
else
  command -v podman >/dev/null 2>&1 || die "podman isn't installed (Fedora: sudo dnf install podman)"
  [ "$(podman info --format '{{.Host.Security.Rootless}}' 2>/dev/null)" = true ] ||
    die "podman isn't running rootless for you; camp needs rootless podman"
  ok "rootless podman $(podman version --format '{{.Client.Version}}' 2>/dev/null)"
  if grep -qi microsoft /proc/version 2>/dev/null; then ok "WSL2"; fi
fi
command -v git >/dev/null 2>&1 || die "git isn't installed"
ok "git $(git --version | cut -d' ' -f3)"
command -v gh >/dev/null 2>&1 && ok "gh (camp new --create can make GitHub repos)" ||
  warn "no gh: camp new --create can't make GitHub repos (everything else works)"

# Build: static (CGO_ENABLED=0), as the staging and proxy containers run it.
if command -v go >/dev/null 2>&1 && [ "$os" = Darwin ]; then
  # camp carries a Linux arm64 build of itself for its containers.
  CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -o internal/flow/camp-linux-arm64 ./cmd/camp || die "build failed"
  CGO_ENABLED=0 go build -trimpath -o bin/camp ./cmd/camp || die "build failed"
  ok "built bin/camp for macOS with $(go version | cut -d' ' -f3)"
elif command -v go >/dev/null 2>&1; then
  CGO_ENABLED=0 go build -trimpath -o bin/camp ./cmd/camp || die "build failed"
  ok "built bin/camp with $(go version | cut -d' ' -f3)"
elif [ -x bin/camp ]; then
  warn "no Go here; installing the existing bin/camp"
else
  die "Go isn't installed and there's no bin/camp to install (Fedora: sudo dnf install golang)"
fi

mkdir -p "$prefix/bin"
install -m 755 bin/camp "$prefix/bin/camp.new"
mv -f "$prefix/bin/camp.new" "$prefix/bin/camp"
ok "installed $prefix/bin/camp"

case ":$PATH:" in
  *":$prefix/bin:"*) ;;
  *) warn "$prefix/bin isn't on your PATH; add this to your shell's rc file:"
     printf '      export PATH="%s/bin:$PATH"\n' "$prefix" ;;
esac

printf '\n  %sNext:%s camp setup sets your defaults and offers tab completion.\n' "$b" "$n"
printf '  camp uninstall removes camp again.\n\n'
if [ "$setup" = ask ] && [ -t 0 ] && [ -t 1 ]; then
  printf '  Run camp setup now? [Y/n] '
  read -r a || a=n
  case "$a" in ""|y|Y|yes) exec "$prefix/bin/camp" setup ;; esac
fi
