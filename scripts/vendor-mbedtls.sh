#!/usr/bin/env bash
# Vendors a release of Mbed TLS into compiler/native/mbedtls.
#
#   scripts/vendor-mbedtls.sh 4.1.2 <sha256 of mbedtls-4.1.2.tar.bz2>
#
# The release tarball is used, not the git tag: it carries the files the
# build would otherwise generate with Python and Perl. The checksum is the
# one published beside the release; the script refuses a tarball that does
# not match it.
#
# Only what a TLS client needs is kept: the headers, and the C files that
# compile to something under Ard's configuration (config/). The C files
# that are left out compile to nothing with it; turning more on in config/
# means running this again.
set -euo pipefail

version=${1:?usage: vendor-mbedtls.sh VERSION SHA256}
want=${2:?usage: vendor-mbedtls.sh VERSION SHA256}
root=$(cd "$(dirname "$0")/.." && pwd)
dest=$root/compiler/native/mbedtls
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

url=https://github.com/Mbed-TLS/mbedtls/releases/download/mbedtls-$version/mbedtls-$version.tar.bz2
curl -fsSL -o "$work/release.tar.bz2" "$url"
got=$(shasum -a 256 "$work/release.tar.bz2" | cut -d' ' -f1)
if [ "$got" != "$want" ]; then
  echo "checksum mismatch: got $got, want $want" >&2
  exit 1
fi
tar xjf "$work/release.tar.bz2" -C "$work"
src=$work/mbedtls-$version

# The directories whose headers and C are kept, relative to the release.
dirs=(
  include
  library
  tf-psa-crypto/include
  tf-psa-crypto/core
  tf-psa-crypto/dispatch
  tf-psa-crypto/drivers/builtin/include
  tf-psa-crypto/drivers/builtin/src
  tf-psa-crypto/platform
  tf-psa-crypto/utilities
  tf-psa-crypto/extras
)

# Everything but Ard's own configuration is replaced.
find "$dest" -mindepth 1 -maxdepth 1 ! -name config -exec rm -rf {} +
for dir in "${dirs[@]}"; do
  mkdir -p "$dest/$dir"
  (cd "$src/$dir" && find . -name '*.h' -o -name '*.c') | while read -r file; do
    mkdir -p "$dest/$dir/$(dirname "$file")"
    cp "$src/$dir/$file" "$dest/$dir/$file"
  done
done
cp "$src/LICENSE" "$dest/LICENSE"

# Drop the C files that are empty under Ard's configuration on every system
# a native program is built for: those whose object defines no symbol on
# any of them. Some are for one processor only (aesni.c, aesce.c), so this
# takes zig, which compiles for each.
command -v zig >/dev/null || { echo "vendoring needs zig, to compile for each system" >&2; exit 1; }
targets=(aarch64-macos x86_64-macos x86_64-linux-musl aarch64-linux-musl x86_64-windows-gnu aarch64-windows-gnu)
includes=()
for dir in "${dirs[@]}" config; do includes+=(-I "$dest/$dir"); done
defines=(-DMBEDTLS_CONFIG_FILE='"ard_mbedtls_config.h"' -DTF_PSA_CRYPTO_CONFIG_FILE='"ard_crypto_config.h"')
kept=0
dropped=0
while read -r file; do
  used=no
  for target in "${targets[@]}"; do
    object=$work/object.o
    zig cc -target "$target" -std=c11 -w -c "${includes[@]}" "${defines[@]}" "$file" -o "$object"
    # MinGW gives every object a reference to the stack guard; that is
    # not something of the file's own.
    if [ -n "$(nm -g --defined-only "$object" 2>/dev/null | grep -v ' \.refptr\.' || true)" ]; then
      used=yes
      break
    fi
  done
  if [ $used = no ]; then
    rm "$file"
    dropped=$((dropped + 1))
  else
    kept=$((kept + 1))
  fi
done < <(find "$dest" -name '*.c' ! -path "$dest/config/*" | sort)

cat > "$dest/VERSION" <<EOF
Mbed TLS $version
$url
sha256 $want
EOF
echo "vendored Mbed TLS $version: $kept C files kept, $dropped empty under config/ dropped"
