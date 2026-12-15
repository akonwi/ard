#!/usr/bin/env bash
set -euo pipefail

demo=$(cd "$(dirname "$0")" && pwd -P)
compiler=$(cd "$demo/../../compiler" && pwd -P)
ard=${ARD:-/usr/local/bin/ard}
mkdir -p "$demo/ard-out"
stage=$(mktemp -d "$demo/ard-out/hybrid.XXXXXXXX")
trap 'rm -rf -- "$stage"' EXIT
cp "$demo"/{cli.ard,ard.toml,go.mod,go.sum} "$stage/"
mkdir -p "$stage/ffi/legacy"

# Stage the exact legacy implementation, changing only its package and entry
# declaration. Refuse to build if those declarations no longer match.
awk '
  /^package main$/    { $0 = "package legacy"; pkg++ }
  /^func main\(\) \{$/ { $0 = "func Run() {"; entry++ }
  { print }
  END { if (pkg != 1 || entry != 1) exit 1 }
' "$compiler/main.go" > "$stage/ffi/legacy/legacy.go"
cat > "$stage/main.ard" <<'ARD'
use cli_poc/cli
use go:example.com/ard-cli-poc/ffi/legacy

fn main() {
  cli::dispatch("ard-hybrid", delegate: fn() { legacy::Run() })
}
ARD

# Add imports used by the legacy Go commands (LSP, formatter, backend, etc.).
# Keep the explicit requirements for the packages imported only from Ard.
export CGO_ENABLED=0 GOWORK=off
(
  cd "$stage"
  go mod edit -replace "github.com/akonwi/ard/compiler=$compiler"
  cat "$compiler/go.sum" >> go.sum
  go list -mod=mod ./ffi/legacy > /dev/null
)
"$ard" format "$stage/main.ard"
"$ard" format --check "$stage/main.ard"
"$ard" build "$stage/main.ard" --release --out "$demo/ard-out/ard-hybrid"
