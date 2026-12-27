# 0090: Fetch a Pinned Go Toolchain and Run Its Compiler from Ard

## Status

Accepted

## Context

Ard compiles through Go (ADR 0002, ADR 0031), and every command that does real
work needs a Go installation on the user's machine:

- `ard build`, `ard run` and `ard test` run `go build` on the generated
  workspace (`compiler/go/backend.go`).
- `ard check` and the language server run `go list -export` to resolve
  `use go:` imports (ADR 0035, `compiler/checker/go_packages_resolver.go`).
- The run cache and platform detection call `go env` (ADR 0088,
  `compiler/platform/platform.go`), and `--race` calls `go list -race`.

So installing Ard means installing Go first, and which Go a program is built
with depends on the machine. Ard cannot say which standard library, runtime or
compiler a program gets, and a bug report has to start by asking for
`go version`. Zig, Rust (through rustup) and Odin each give the user one
download that is the whole toolchain. Ard should too, without making the user
aware that Go is underneath.

Speed is the other reason to change the pipeline. On cooper (75k lines of Ard,
measured 2026-12-26 with go1.27.1 on darwin/arm64), `ard check` takes 0.41s.
A rebuild after editing one string in `core/node.ard` takes about 2.5s, of
which about 2s is `go build`, recompiling 46 to 68 of the 66 generated
packages. A no-op `go build` takes 0.13s and linking 0.12s, so the cost is the
recompiling, not the `go` command itself.

The recompiling is not something Ard can schedule away. In a two-package test
module, editing only a function body changed the package's export data
(`__.PKGDEF`), with and without `-gcflags=-l`. Go's linker checks that each
importer was compiled against the exact export data it links with. So every
importer of an edited package must be recompiled, whoever runs the compiler.
Avoiding that needs changes inside Go's compiler, which this ADR does not
make. What it does is put Ard in control of the build so that such a change
has somewhere to go.

Go publishes every release as a module, `golang.org/toolchain`, at versions such
as `v0.0.1-go1.27.1.darwin-arm64`. The `go` command uses these modules to
switch toolchains (`GOTOOLCHAIN`). Each is the official binary distribution for
one host platform, about 74 MB compressed (73–77 MB across darwin-arm64,
linux-amd64 and windows-amd64) and about 270 MB unpacked.

## Decision

### One pinned Go per Ard release

Each Ard release names exactly one Go version. The compiler binary carries that
version and, for every supported host platform, the module hash of its
`golang.org/toolchain` zip: the `h1:` hash that `go.sum` records, as published
in Go's checksum database. Changing the Go version is a deliberate change in
an Ard release, recorded in its release notes, like any other change to the
runtime or standard library.

A user's own Go installation is not used, and its version does not matter.

### Fetched on first use

The first command that needs Go fetches the toolchain for the host platform:
`check`, `build`, `run` and `test` (and the language server when a project
uses `use go:`). Commands that do not need Go, such as `format`, `guide` and
`version`, never trigger a fetch.

- **Source.** The Go module proxy, honoring `GOPROXY` so that a company mirror
  works. Whatever the source, the zip must match the pinned hash; a mismatch
  is an error, never a warning. The archive is unpacked the way the `go`
  command unpacks a toolchain it switches to: files it marks executable stay
  executable, and each `_go.mod` is copied back to `go.mod`.
- **Location.** `<ARD_CACHE_DIR>/toolchains/go<version>-<os>-<arch>/`
  (`~/.ard/cache/` by default, as in ADR 0088). The archive is unpacked into a
  temporary directory beside it and renamed into place. A partial download
  never looks complete, and concurrent `ard` processes do not corrupt each
  other.
- **Progress.** The CLI reports the download on stderr once. The language
  server fetches without asking, starting as soon as the editor connects. It
  reports the download only as work-done progress, or as log messages to an
  editor without work-done progress, and analysis that does not need Go goes
  on meanwhile. A failed download is not retried for a minute, so an editor
  without a network does not start one for every analysis.
- **Ahead of time.** `ard toolchain fetch` fetches the toolchain without
  building anything, for CI images and machines that will be offline.
- **Cleaning.** `ard cache clean` keeps toolchains, as it keeps Git
  dependencies; `ard cache clean --all` removes them.

Cross-compiling needs nothing more. Go builds for every `GOOS`/`GOARCH` from
any host toolchain, so `--platform` (ADR 0082) keeps working with only the
host's download. Programs that use cgo need a C toolchain for the target; that
is the subject of a later ADR.

### An override for packagers

`ARD_GOROOT` names an existing Go installation to use instead of a fetched
one, for distribution packages, air-gapped machines and testing Go release
candidates. Its version must equal the pinned version; otherwise Ard reports
the mismatch and stops. This is an explicit opt-in. Ard never falls back to
`PATH`.

### Ard runs Go with a fixed environment

Every call into the toolchain runs its own `bin/go` (and later its tools
directly). Its environment is set so the result does not depend on the
machine:

- `GOTOOLCHAIN=local`, so a `go` or `toolchain` line in a dependency's
  `go.mod` cannot make Go switch to another version.
- `GOROOT` is the fetched toolchain's directory, never inherited.
- `GOWORK=off` (ADR 0068).
- Module and network settings are inherited, because private modules need
  them: `GOPROXY`, `GOPRIVATE`, `GONOSUMDB`, `GONOSUMCHECK`, `GOINSECURE`,
  `GOFLAGS`, and `GOMODCACHE`.
- `GOCACHE` is inherited, so Go's own cache is shared with the user's other
  Go work. Its keys include the toolchain's identity, so sharing is safe.

### Ard builds the generated packages itself

The build is split between the `go` command and Ard:

- **The `go` command still builds Go code that people wrote:** the standard
  library, third-party modules from `[go.imports]`, a project's `ffi/`
  packages, and anything that uses cgo. It also still resolves and downloads
  modules. Ard asks for these with `go list -export -deps`, which builds each
  package into Go's cache and reports its archive. That archive contains both
  the export data and the object code, so it serves the checker and the
  linker alike.
- **Ard compiles the packages it generates.** It takes the import graph from
  `go list -deps`. The `go` command cannot use an archive it did not build, so
  a generated package that a Go-built package imports, such as the runtime
  package `ffi/` code uses, is left to the `go` command too. For each of the
  rest, Ard writes an import configuration that maps every import to an
  archive and runs the toolchain's `compile` with the flags the `go` command
  would pass, in dependency order, as many at once as the machine has cores.
  It then runs `link` once for the program, with the build information
  (modules, settings, version control) the `go` command would record. When
  the link strips DWARF, Ard also tells the compiler not to produce it.
- **Ard caches each generated package's archive** in
  `<ARD_CACHE_DIR>/build/`, under a key that covers:
  - the toolchain version,
  - the target platform and its tuning variables,
  - the compiler and linker flags (race, trimpath, build tags, `GOFLAGS`),
  - the package's generated source,
  - and the export data of each import (the archive's `__.PKGDEF` member)
    for imports Ard compiled, or the archive's path in Go's cache, which is
    derived from its content, for the rest.

  The compiler reads only export data from an import, so a package whose
  imports' export data did not change compiles to the same archive. An edit
  to a function body that Go does not inline leaves the export data alone,
  and only the edited package recompiles. The `go` command keys on the whole
  archive instead, and Go's archives carry a build ID that changes with
  every edit, so under `go build` the same edit recompiles every importer.

  This one cache serves `run`, `build` and `test`. ADR 0088's binary cache
  stays.
- **Ard keeps the `go` command's answers.** The package graph from
  `go list -deps` is kept under a key covering what the `go` command reads to
  produce it: the toolchain, the variables it and the C toolchain read, the
  `go env -w` file, `go.mod` and `go.sum`, and each Go file's name, build
  constraints, imports and `//go:embed` lines. Directories outside the
  workspace that the graph depends on, those of modules replaced by local
  paths and those holding embedded files, are recorded with the graph and
  checked before it is reused. The archives from `go list -export` are kept
  under that key plus the full content of the packages the `go` command
  builds whose files can change, and are reused only while they are still in
  Go's cache. A build whose Go-side inputs did not change runs no `go`
  command.

  To check its inputs without reading them all, Ard keeps the digest of each
  file with the file's size, modification time, change time and inode, and
  reads again only a file whose stat differs. As git does, it does not trust
  the stat of a file modified within two seconds of when it was read, so a
  rewrite within one timestamp tick is not missed. Where change time and
  inode are not available, every file is read.
- **Ard links only when the output is out of date.** It records what each
  output was linked from, with the output's size and modification time, and
  links again when either changes, as the `go` command does with build IDs.
- **Only changed files are written to `ard-out`.** The workspace is no longer
  removed and regenerated on every build: a file whose content is unchanged
  is left alone, and files an earlier build wrote that this one does not are
  removed. Generated Go stays on disk for reading and for runtime positions
  (ADR 0087). As before, `ard-out/go` keeps only the workspace of the latest
  command (`run`, `build` or `test`).
- **An escape hatch while this is new.** `ARD_USE_GO_BUILD=1` hands the whole
  build to `go build`, as before this ADR. It is meant to be removed once
  Ard's build has been trusted for a release or two.

A build Ard does not reproduce is left to `go build`, with the same flags:
`GOFLAGS` that change how code is compiled in ways Ard does not apply
(`-toolexec`, `-cover`, other build modes, a PGO profile, `-gcflags` without
a package pattern), a version control system other than Git, and a main
module whose version the `go` command would derive from the repository's
tags. Ard's generated module is never one, since its path is not under the
project's.

Today generated packages never use cgo, so this split is clean. When
`use c:` makes Ard generate cgo, Ard will run `cgo` itself as part of the
same build. That is the subject of a later ADR.

## Consequences

- Installing Ard is one download, and Go is an implementation detail. The
  first command that needs Go costs one download of about 74 MB.
- Every machine builds a given Ard version with the same Go: the same
  standard library, runtime and compiler bugs, and the same code. Bug reports
  no longer depend on the reporter's Go version.
- Bumping Go becomes Ard release work, including following Go's security
  releases quickly.
- The cache directory grows by about 270 MB per pinned Go version kept.
  Toolchains of older Ard releases stay until removed; `ard cache clean --all`
  or a future pruning rule removes them.
- The first use needs network access. Offline machines prepare with
  `ard toolchain fetch`, or set `ARD_GOROOT`.
- Ard now owns build scheduling, caching and the call to `link`, work the `go`
  command did before. Linking a program that uses cgo through `go list`
  archives (external linking, `#cgo LDFLAGS` carried in archives) must be
  checked on every host. It has been checked on macOS with nanotech (cgo,
  Objective-C and system frameworks) and on Linux arm64 with gcc (cgo, a
  system library through `#cgo LDFLAGS`, C++ linked with `CXX`, and the race
  detector). Windows is not checked; Ard is not released for Windows yet, and
  it must be checked before it is.
- Most of the recompile cascade measured on cooper goes away. An edit to a
  function body in `core/node` that `go build` answered in 1.9 to 2.4s
  (every importer recompiled) takes 0.3s, because only `core/node`
  recompiles. Edits that change export data, such as a body Go inlines or a
  declaration, still recompile importers; a later step, such as running a
  modified Go compiler inside `ard`, can make export data change less often.
- Measured on seven projects (the PR has the table), a build with nothing
  changed spends 12–54ms in the Go step, against 61–151ms for `go build`. An
  edit to a function body takes about half the time of `go build` on most of
  them, and much less where many packages import the edited one: 221ms
  against 1.77s on cooper, 1.64s against 6.10s on kit. An edit near the top
  of a large program gains little (1.58s against 1.91s on kit), since what
  remains is compiling the edited package and linking.
- Ard's records of the `go` command's answers trust what they watch. A change
  the `go` command would see but Ard does not, such as a new version of a
  system C library behind a cgo package, is picked up after `ard cache clean`
  or when anything watched changes.

## Related

- ADR 0002: Use AIR as the Backend Boundary
- ADR 0031: Go Backend Lowering Contract
- ADR 0035: Use go/packages for Go FFI Resolution
- ADR 0043: Rebuild the LSP on Snapshot-Based Analysis
- ADR 0068: Do Not Support User Go Workspaces
- ADR 0076: Strip Debug Sections From Development Builds
- ADR 0082: Select Top-Level Declarations by Platform
- ADR 0087: Map Runtime Diagnostics With `//line` Directives
- ADR 0088: Cache `ard run` Binaries by Content
- Knowledge base: `ard/notes/go-backend-roadmap.md` (the larger plan: Zig as
  the C toolchain, `use c:` and `use objc:`, self-hosting, a modified Go
  compiler inside `ard`)
