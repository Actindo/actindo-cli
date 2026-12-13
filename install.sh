#!/bin/sh
# Installs the actindo CLI on macOS and Linux.
#
#   curl -fsSL https://github.com/actindo/actindo-cli/releases/latest/download/install.sh | sh
#   curl -fsSL https://github.com/actindo/actindo-cli/releases/latest/download/install.sh | sh -s -- --version 1.4.0
#
# Options:
#   --version <x.y.z>   install this version instead of the latest
#   --no-modify-path    do not add the install directory to the shell profile
#
# Environment:
#   ACTINDO_INSTALL_DIR   install directory (default ~/.actindo/bin)
#   ACTINDO_RELEASES_URL  release location (default the GitHub Releases of actindo/actindo-cli)
#
# The archive is checked against the release's SHA-256 checksums before it is
# installed. No sudo is needed.
set -eu

releases="${ACTINDO_RELEASES_URL:-https://github.com/actindo/actindo-cli/releases}"
install_dir="${ACTINDO_INSTALL_DIR:-$HOME/.actindo/bin}"
version=""
modify_path=1

say() { printf '%s\n' "$*" >&2; }
fail() { say "actindo install: $*"; exit 1; }

while [ $# -gt 0 ]; do
  case "$1" in
    --version) [ $# -ge 2 ] || fail "--version needs a value"; version="$2"; shift 2 ;;
    --version=*) version="${1#--version=}"; shift ;;
    --no-modify-path) modify_path=0; shift ;;
    -h|--help) sed -n '2,18p' "$0" 2>/dev/null || true; exit 0 ;;
    *) fail "unknown option $1" ;;
  esac
done

case "$(uname -s)" in
  Linux) os=linux ;;
  Darwin) os=darwin ;;
  *) fail "unsupported OS $(uname -s); on Windows use install.ps1" ;;
esac
case "$(uname -m)" in
  x86_64|amd64) arch=amd64 ;;
  arm64|aarch64) arch=arm64 ;;
  *) fail "unsupported architecture $(uname -m)" ;;
esac
if [ "$os" = linux ] && [ "$arch" = arm64 ]; then
  fail "no Linux arm64 build is published; Linux is supported on amd64"
fi

if [ -n "$version" ]; then
  version="${version#v}"
  case "$version" in
    *[!0-9A-Za-z.+-]*|"") fail "invalid version $version" ;;
  esac
  base="$releases/download/v$version"
else
  base="$releases/latest/download"
fi
asset="actindo_${os}_${arch}.tar.gz"

download() {
  if command -v curl >/dev/null 2>&1; then
    curl -fsSL --proto '=https,http' --retry 3 -o "$2" "$1"
  elif command -v wget >/dev/null 2>&1; then
    wget -q -O "$2" "$1"
  else
    fail "curl or wget is required"
  fi
}

sha256() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$1" | awk '{print $1}'
  elif command -v shasum >/dev/null 2>&1; then
    shasum -a 256 "$1" | awk '{print $1}'
  else
    fail "sha256sum or shasum is required to verify the download"
  fi
}

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT INT TERM

say "Downloading $asset ..."
download "$base/$asset" "$tmp/$asset" || fail "download of $base/$asset failed"
download "$base/checksums.txt" "$tmp/checksums.txt" || fail "download of $base/checksums.txt failed"

expected="$(awk -v f="$asset" '$2 == f || $2 == "*" f {print $1}' "$tmp/checksums.txt")"
[ -n "$expected" ] || fail "checksums.txt lists no $asset"
actual="$(sha256 "$tmp/$asset")"
[ "$expected" = "$actual" ] || fail "checksum mismatch for $asset: expected $expected, got $actual"

tar -xzf "$tmp/$asset" -C "$tmp" actindo || fail "cannot unpack $asset"
mkdir -p "$install_dir"
mv -f "$tmp/actindo" "$install_dir/actindo"
chmod 755 "$install_dir/actindo"

say "Installed $("$install_dir/actindo" version 2>/dev/null || echo actindo) to $install_dir/actindo (checksum verified)."

case ":$PATH:" in
  *":$install_dir:"*) exit 0 ;;
esac

line="export PATH=\"$install_dir:\$PATH\""
profile=""
case "$(basename "${SHELL:-sh}")" in
  zsh) profile="${ZDOTDIR:-$HOME}/.zshrc" ;;
  bash) if [ "$os" = darwin ]; then profile="$HOME/.bash_profile"; else profile="$HOME/.bashrc"; fi ;;
  fish) profile="$HOME/.config/fish/conf.d/actindo.fish"; line="fish_add_path \"$install_dir\"" ;;
  *) profile="$HOME/.profile" ;;
esac

if [ "$modify_path" = 1 ]; then
  mkdir -p "$(dirname "$profile")"
  if ! grep -qsF "$line" "$profile"; then
    printf '\n# actindo CLI\n%s\n' "$line" >> "$profile"
  fi
  say "Added $install_dir to PATH in $profile. Open a new shell, or run:"
else
  say "$install_dir is not on your PATH. Add it with:"
fi
say "  $line"
