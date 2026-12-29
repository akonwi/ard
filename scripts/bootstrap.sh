#!/bin/sh
# Prints the path of the pinned Ard release that builds the compiler
# (ADR 0095), downloading and verifying it first when it is not cached.
#
#   ard0=$(scripts/bootstrap.sh)
#   "$ard0" build cli/main.ard --out /tmp/ard
#
# The release comes from scripts/bootstrap.lock and is cached under
# $ARD_CACHE_DIR (default ~/.ard/cache) in bootstrap/<version>-<os>-<arch>.
# The ard on the PATH is never used.
set -eu

lock="$(cd "$(dirname "$0")" && pwd)/bootstrap.lock"
version=$(awk '$1 == "version" { print $2 }' "$lock")

os=$(uname -s | tr '[:upper:]' '[:lower:]')
case "$(uname -m)" in
  x86_64 | amd64) arch=amd64 ;;
  aarch64 | arm64) arch=arm64 ;;
  *) echo "bootstrap: unsupported architecture $(uname -m)" >&2; exit 1 ;;
esac
platform="${os}_${arch}"
want=$(awk -v key="$platform" '$1 == key { print $2 }' "$lock")
if [ -z "$version" ] || [ -z "$want" ]; then
  echo "bootstrap: $lock has no release for $platform" >&2
  exit 1
fi

dir="${ARD_CACHE_DIR:-$HOME/.ard/cache}/bootstrap/$version-$os-$arch"
if [ -x "$dir/ard" ]; then
  echo "$dir/ard"
  exit 0
fi

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
archive="ard_${version}_${platform}.tar.gz"
url="https://github.com/akonwi/ard/releases/download/$version/$archive"
echo "bootstrap: fetching Ard $version for $os/$arch" >&2
curl --fail --silent --show-error --location "$url" --output "$tmp/$archive"

if command -v sha256sum > /dev/null; then
  got=$(sha256sum "$tmp/$archive" | awk '{ print $1 }')
else
  got=$(shasum -a 256 "$tmp/$archive" | awk '{ print $1 }')
fi
if [ "$got" != "$want" ]; then
  echo "bootstrap: checksum mismatch for $archive: got $got, want $want" >&2
  exit 1
fi

mkdir -p "$tmp/unpacked" "$dir"
tar -xzf "$tmp/$archive" -C "$tmp/unpacked"
# Move into place last, so an interrupted fetch never leaves a binary behind.
mv "$tmp/unpacked/ard" "$dir/ard.partial"
mv "$dir/ard.partial" "$dir/ard"
echo "$dir/ard"
