#!/usr/bin/env bash
# Relay online installer: downloads the Relay program from GitHub, checks it,
# and runs it. Run on the server as root:
#
#   bash <(curl -Ls https://raw.githubusercontent.com/mohammad1453/Relay-Panel/main/install-online.sh)
#
# Anything after the command goes to "relay install", for example:
#   ... install-online.sh) --restore /root/relay-backup.json
# Other commands:
#   ... install-online.sh) uninstall        remove Relay completely
#   ... install-online.sh) uninstall-old    remove the old Python version
# Set RELAY_VERSION=v2.0.0 to install that release instead of the newest.
set -euo pipefail

REPO="mohammad1453/Relay-Panel"
die() { printf '\033[31mError:\033[0m %s\n' "$*" >&2; exit 1; }

[ "$(uname -s)" = "Linux" ] || die "Relay installs on a Linux server."
[ "$(id -u)" -eq 0 ] || die "Run as root, for example with sudo."
command -v curl >/dev/null || die "curl is needed: apt-get install -y curl"
command -v sha256sum >/dev/null || die "sha256sum is needed (coreutils)."

case "$(uname -m)" in
  x86_64|amd64) arch=amd64 ;;
  aarch64|arm64) arch=arm64 ;;
  *) die "Relay is built for x86_64 and arm64 servers, not $(uname -m)." ;;
esac

if [ -n "${RELAY_VERSION:-}" ]; then
  base="https://github.com/$REPO/releases/download/$RELAY_VERSION"
else
  base="https://github.com/$REPO/releases/latest/download"
fi

dir="$(mktemp -d)"
trap 'rm -rf "$dir"' EXIT
printf '\033[36m==>\033[0m Downloading Relay (%s)\n' "$arch"
curl -fsSL -o "$dir/relay" "$base/relay-linux-$arch" || die "download failed: $base/relay-linux-$arch"
curl -fsSL -o "$dir/relay.sha256" "$base/relay-linux-$arch.sha256" || die "download of the checksum failed"
want="$(cut -d' ' -f1 "$dir/relay.sha256")"
have="$(sha256sum "$dir/relay" | cut -d' ' -f1)"
[ -n "$want" ] && [ "$want" = "$have" ] || die "the download is damaged (SHA-256 does not match). Nothing was changed."
chmod +x "$dir/relay"

cmd="install"
case "${1:-}" in
  uninstall|uninstall-old|status|update|backup|restore) cmd="$1"; shift ;;
esac
"$dir/relay" "$cmd" "$@" </dev/tty
