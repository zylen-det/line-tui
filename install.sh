#!/bin/sh
set -eu

REPO="zylen-det/line-tui"
force=false
if [ "${1:-}" = "--force" ]; then force=true; shift; fi
if [ "${1:-}" = "--help" ]; then
  printf '%s\n' \
    'Usage: install.sh [--force] [DIRECTORY]' \
    'Default: ~/.local/bin. Use --force to replace an existing installation.' \
    'Set VERSION=v0.1.0 to install a specific release (defaults to latest).'
  exit 0
fi
if [ "$#" -gt 1 ]; then printf '%s\n' 'Too many arguments; use install.sh --help' >&2; exit 1; fi

destination=${1:-"$HOME/.local/bin"}
case "$destination" in /*) ;; *) destination="$PWD/$destination" ;; esac

script_dir=$(CDPATH= cd -- "$(dirname -- "$0")" 2>/dev/null && pwd || printf '%s' "$PWD")
if [ -f "$script_dir/build.sh" ] && [ -d "$script_dir/cmd/line-tui" ]; then
  cd "$script_dir"
  filename=line-tui
  if [ "$("${GO:-go}" env GOOS)" = windows ]; then filename=line-tui.exe; fi
  if { [ -e "$destination/$filename" ] || [ -L "$destination/$filename" ]; } && [ "$force" = false ]; then
    printf 'Already exists: %s\nRun with --force to replace it.\n' "$destination/$filename" >&2
    exit 1
  fi
  ./build.sh
  mkdir -p "$destination"
  install -m 755 "bin/$filename" "$destination/$filename"
else
  os=$(uname -s | tr '[:upper:]' '[:lower:]')
  case "$os" in
    linux|darwin) ;;
    *) printf 'Unsupported OS: %s (download binaries manually from GitHub Releases)\n' "$os" >&2; exit 1 ;;
  esac
  arch=$(uname -m)
  case "$arch" in
    x86_64|amd64) arch=amd64 ;;
    aarch64|arm64) arch=arm64 ;;
    *) printf 'Unsupported architecture: %s\n' "$arch" >&2; exit 1 ;;
  esac

  filename=line-tui
  asset="line-tui-${os}-${arch}"
  if { [ -e "$destination/$filename" ] || [ -L "$destination/$filename" ]; } && [ "$force" = false ]; then
    printf 'Already exists: %s\nRun with --force to replace it.\n' "$destination/$filename" >&2
    exit 1
  fi

  if [ -n "${VERSION:-}" ]; then
    base_url="https://github.com/${REPO}/releases/download/${VERSION}"
  else
    base_url="https://github.com/${REPO}/releases/latest/download"
  fi

  tmpdir=$(mktemp -d)
  trap 'rm -rf "$tmpdir"' EXIT INT TERM

  curl -fsSL "${base_url}/${asset}" -o "$tmpdir/$asset"
  if curl -fsSL "${base_url}/SHA256SUMS" -o "$tmpdir/SHA256SUMS" 2>/dev/null; then
    expected=$(awk -v f="$asset" '$2 == f { print $1 }' "$tmpdir/SHA256SUMS")
    if [ -n "$expected" ]; then
      if command -v sha256sum >/dev/null 2>&1; then
        actual=$(sha256sum "$tmpdir/$asset" | awk '{ print $1 }')
      elif command -v shasum >/dev/null 2>&1; then
        actual=$(shasum -a 256 "$tmpdir/$asset" | awk '{ print $1 }')
      else
        actual="$expected"
      fi
      if [ "$actual" != "$expected" ]; then
        printf 'Checksum mismatch for %s\n' "$asset" >&2
        exit 1
      fi
    fi
  fi

  mkdir -p "$destination"
  install -m 755 "$tmpdir/$asset" "$destination/$filename"
fi

printf 'Installed: %s\n' "$destination/$filename"
case ":$PATH:" in
  *":$destination:"*) printf '%s\n' 'Ready: line-tui' ;;
  *) printf '%s\n' 'Add the installation directory to PATH.'
     if [ "$destination" = "$HOME/.local/bin" ]; then printf '%s\n' 'For zsh/bash: export PATH="$HOME/.local/bin:$PATH"'; fi ;;
esac
