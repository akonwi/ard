# 0088: Cache `ard run` Binaries by Content

## Status

Proposed (draft for approval).

## Context

`ard run` compiles an Ard program to a Go workspace under `ard-out/go/run`,
invokes `go build` to produce `ard-out/go/run/.bin/<name>`, and executes that
binary. Even when Go's own build cache holds every compiled package, `go build`
still re-links the final binary on every invocation. On a local measurement of
unchanged programs, `ard run` spent 85–227 ms per run—mostly in `go build` and
linking—whereas running the resulting binary takes under 1 ms.

Repeating `ard run` on an unchanged program (or after reverting an edit) is a
common development loop. Skipping `go build` when all build inputs are unchanged
cuts repeated `ard run` latency substantially without altering language
semantics, `ard build` output behavior, or `ard-out/go/run` artifacts.

## Decision

### Cache location

Cached `ard run` binaries are stored under `<ARD_CACHE_DIR>/run/` (defaulting to
`~/.ard/cache/run/`), alongside the existing Git dependency cache under
`<ARD_CACHE_DIR>/git/`. Each entry is named by its SHA-256 cache key (with a
`.exe` suffix on Windows).

### Content-addressed cache key

A cache hit is valid only when every input that can affect the compiled binary
matches. The SHA-256 key covers:

1. Cache format version (`ard-run-cache-v1`).
2. Compiler identity: `version.Get()` plus Go build info (`GoVersion`,
   `vcs.revision`, `vcs.time`, `vcs.modified`).
3. Cleaned generated workspace directory path (so non-trimmed paths in `pclntab`
   remain accurate, including under `--no-source-map`).
4. Effective build options and `go build` arguments: `--race`, `--release`,
   `ard.toml` `[go] build_tags`, `-trimpath` rules (`--no-source-map`),
   effective `GOFLAGS` (including any `-ldflags` / `-gcflags`), and explicit
   target platform (`GOOS`/`GOARCH`).
5. Effective Go toolchain environment read from a single `go env -json` call:
   `GOVERSION`, `GOOS`, `GOARCH`, `CGO_ENABLED`, `GOFLAGS`, `GOEXPERIMENT`,
   `GOWORK`, architecture tuning vars (`GOARM`, `GOAMD64`, `GO386`, `GOARM64`,
   `GOMIPS`, `GOMIPS64`, `GOPPC64`, `GORISCV64`, `GOWASM`), and Cgo toolchain
   vars (`CC`, `CXX`, `CGO_CFLAGS`, `CGO_CPPFLAGS`, `CGO_CXXFLAGS`,
   `CGO_FFLAGS`, `CGO_LDFLAGS`).
6. Every regular file in the generated workspace (`ard-out/go/run`, excluding
   `.bin/`), sorted by relative path. This covers all generated `.go` files
   (including lowered `ard/build` values and `//line` directives), embedded
   resources, copied `ffi/` files, the generated runtime package, `go.mod`, and
   `go.sum`.
7. Every regular file in local directories referenced by `replace` directives in
   the generated `go.mod` (and any active `go.work` `use`/`replace` directories,
   excluding `.git`, `ard-out`, `.ard`, `node_modules`). This ensures edits to a
   local Go dependency invalidate the cache even when the Ard source is
   untouched.

If reading the Go environment or computing the cache key fails, `ard run` falls
back directly to an uncached `go build` so errors are reported identically to
today.

### Execution, storage, and eviction

- **Hit**: Update the cached binary's mtime (for LRU tracking) and materialize
  it at `ard-out/go/run/.bin/<name>` via hard link (falling back to file copy
  across filesystems). Execute `ard-out/go/run/.bin/<name>` with the caller's
  stdin, stdout, stderr, working directory, environment, arguments, and exit
  status handling unchanged.
- **Miss**: Run `go build` as before (reusing the already-queried `GOFLAGS` so
  there is no redundant `go env` call), then atomically store the binary in the
  cache via a temporary file and rename. Cache storage is best-effort: if the
  cache directory cannot be written, `ard run` still runs the built binary.
- **Eviction**: On cache writes, prune stale `.tmp-*` files older than 1 hour,
  entries older than 30 days, and least-recently-used entries when total size
  exceeds 512 MiB.

### CLI cache management

Add `ard cache clean [--all]`:

- `ard cache clean` removes `<ARD_CACHE_DIR>/run/` while preserving cached Git
  dependencies under `<ARD_CACHE_DIR>/git/`.
- `ard cache clean --all` removes the entire `<ARD_CACHE_DIR>` directory.

### Scope

`ard build` is unchanged. `ard test` is not changed in this ADR, though it
builds a generated Go test binary through the same workspace pipeline and could
adopt the same cache helper in a follow-up if desired.

## Consequences

- Repeated `ard run` of an unchanged program skips `go build` and linking,
  cutting wall-clock time from ~85–227 ms down to ~17–66 ms (with the remaining
  time dominated by `go/packages` when `use go:` imports are present).
- First-run (miss) latency is essentially unchanged because the single
  `go env -json` query replaces the existing `go env GOFLAGS` call.
- Disk usage under `~/.ard/cache/run/` is bounded by default (512 MiB / 30 days)
  and can be cleared explicitly with `ard cache clean`.
