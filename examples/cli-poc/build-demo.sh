#!/usr/bin/env bash
set -euo pipefail

if [[ $# != 1 || ! -f $1/go.mod ]]; then
  printf 'Usage: %s <compiler directory with diagnostic output API>\n' "$0" >&2
  exit 2
fi

compiler=$(cd "$1" && pwd -P)
demo=$(cd "$(dirname "$0")" && pwd -P)
mkdir -p "$demo/ard-out"
stage=$(mktemp -d "$demo/ard-out/bootstrap.XXXXXXXX")
trap 'rm -rf -- "$stage"' EXIT
cp "$demo"/{main.ard,ard.toml,go.mod,go.sum} "$stage/"
(cd "$stage" && go mod edit -replace "github.com/akonwi/ard/compiler=$compiler")

/usr/local/bin/ard check "$stage/main.ard"
CGO_ENABLED=0 /usr/local/bin/ard build "$stage/main.ard" --release --out "$demo/ard-out/ard-poc"
