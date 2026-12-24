#!/bin/sh
# Builds every benchmark for the Go target and the native target, then prints
# wall-clock time (mean of several runs) and peak memory for each.
#
# Usage: native/benchmarks/run.sh <path to ard binary> [benchmark name...]
# Requires hyperfine.
set -eu

ard=${1:?usage: run.sh <ard binary> [benchmark...]}
shift
dir=$(cd "$(dirname "$0")" && pwd)
out=$(mktemp -d)
trap 'rm -rf "$out"' EXIT

if [ $# -eq 0 ]; then
  set -- $(cd "$dir" && ls *.ard | sed 's/\.ard$//')
fi

peak_mb() {
  # macOS reports bytes with -l; GNU time reports kilobytes with -v.
  if /usr/bin/time -l true 2>/dev/null; then
    /usr/bin/time -l "$1" 2>&1 >/dev/null | awk '/maximum resident set size/ { printf "%.0f", $1 / 1048576 }'
  else
    /usr/bin/time -v "$1" 2>&1 >/dev/null | awk '/Maximum resident set size/ { printf "%.0f", $NF / 1024 }'
  fi
}

mean_ms() {
  hyperfine -N --warmup 1 --runs "${RUNS:-5}" --export-json "$out/time.json" "$1" >/dev/null 2>&1
  awk -F'[:,]' '/"mean"/ { printf "%.0f", $2 * 1000; exit }' "$out/time.json"
}

printf '%-12s %10s %10s %7s %9s %9s\n' benchmark go-ms native-ms ratio go-MB native-MB
for name in "$@"; do
  (cd "$dir" && "$ard" build "$name.ard" --out "$out/$name-go" >/dev/null)
  (cd "$dir" && "$ard" build "$name.ard" --target native --release --out "$out/$name-native" >/dev/null)
  if [ "$("$out/$name-go")" != "$("$out/$name-native")" ]; then
    echo "$name: the two targets print different results" >&2
    exit 1
  fi
  go_ms=$(mean_ms "$out/$name-go")
  native_ms=$(mean_ms "$out/$name-native")
  ratio=$(awk -v n="$native_ms" -v g="$go_ms" 'BEGIN { printf "%.2f", n / g }')
  printf '%-12s %10s %10s %7s %9s %9s\n' "$name" "$go_ms" "$native_ms" "$ratio" "$(peak_mb "$out/$name-go")" "$(peak_mb "$out/$name-native")"
done
