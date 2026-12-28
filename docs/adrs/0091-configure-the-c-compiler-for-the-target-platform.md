# 0091: Configure the C Compiler for the Target Platform

## Status

Accepted

## Context

Go cross-compiles pure Go code to every `GOOS`/`GOARCH` from any host, so
`--platform` (ADR 0082) needs nothing beyond the host's Go toolchain (ADR
0090). Code that uses cgo also needs a C compiler that produces code for the
target. The `go` command turns cgo off whenever the target is not the host,
even when `CC` is set, unless `CGO_ENABLED=1` is given as well. Ard passes
neither, so today:

- **`ard build --platform ios/arm64` fails for every program**, pure Ard
  included. Go's iOS port always links through the C compiler: "ios/arm64
  requires external (cgo) linking, but cgo is not enabled".
- **cgo programs need hand-written setup to cross-compile.** nanotech's
  `scripts/run-ios-sim.sh` sets `GOOS`, `GOARCH`, `CGO_ENABLED` and a `CC`
  wrapper script (`scripts/ios-sim-cc.sh`, which runs `xcrun --sdk
  iphonesimulator clang -target arm64-apple-ios16.4-simulator`). Even
  `--platform darwin/amd64` on an arm64 Mac turns cgo off, though Apple's clang
  builds x86_64 code with nothing more than `-arch x86_64`.
- **`ard check --platform` reports errors that are not there.** With cgo off,
  Go drops a package's `import "C"` files. `ard check --platform ios/arm64` on
  nanotech reports "undefined: documentChanged" and similar for functions
  those files define. With a C compiler and `CGO_ENABLED=1` the same check
  passes. ADR 0082 noted this.
- **cgo programs built on a Mac run only on that Mac's macOS version or
  newer.** Without a version flag, clang takes the minimum macOS version from
  the SDK. nanotech's `examples/boxes`, built with `ard build` on macOS 27.3
  (Xcode 27.3 SDK), records `minos 27.3` in `LC_BUILD_VERSION`. nanotech's
  `#cgo CFLAGS: -mmacosx-version-min=14.0` does not help, because the link step
  does not see `CFLAGS`. A pure Go program built on the same Mac records
  `minos 13.0`, the minimum Go 1.27's linker writes.

Go cannot name every platform the C compiler needs to tell apart. `GOOS=ios
GOARCH=arm64` covers both iPhones and the iOS Simulator on Apple silicon; Go
uses `ios/amd64` only for the Simulator on Intel Macs. The C compiler needs to
know which (`-target arm64-apple-ios-simulator`), and the SDK differs
(`iphoneos` or `iphonesimulator`). It also needs a minimum OS version, which Go
has no setting for.

cgo in the Ard projects measured for ADR 0090, through `go list -deps`:

| Project | Packages with cgo | Builds for other platforms today |
|---|---|---|
| cooper, dram, yoga | none | yes |
| nanotech | its Objective-C host (`ffi/host`), wgpu | no; Apple platforms only, through a script |
| opus | tree-sitter and its grammars (C sources) | no |
| kit CLI | tree-sitter, libghostty (prebuilt, through pkg-config) | no; released from a CI runner per platform |

### Zig as the C compiler

`zig cc` bundles clang, a linker, and libc sources and headers for many
targets, and Go projects already use it as a cross-compiling `CC`. It was
measured as a toolchain Ard could fetch like Go (Zig 0.17.1 and 0.16.0, Go
1.27.5, on darwin/arm64):

- It worked for Linux glibc (amd64 and arm64, and pinned to glibc 2.28), Linux
  musl (static), Windows (amd64 and arm64), FreeBSD, macOS, and nanotech on the
  iOS Simulator. The Linux binaries ran in Linux containers. C++ through
  `zig c++` and the race detector on Linux also worked.
- Apple platforms still needed Xcode's SDK. Zig ships no `libresolv` (Go's
  runtime links `-lresolv`) and no iOS headers, and its own Darwin headers
  conflict with the current SDK's frameworks unless the SDK's come first. Its
  `--sysroot` prefixes every `-L` path, including absolute ones from Go
  modules, so the SDK has to be passed path by path.
- Its linker kept 7.5 MB of LLVM bitcode from wgpu's Rust-built library that
  Apple's linker drops, and it recorded the minimum OS version as the SDK
  version (16.4 instead of 27.3).
- It is a 54 MB download, 429 MB unpacked. The first build for each target
  compiles that target's libc, which took 15 to 85 seconds.

Apple platforms need Xcode's SDK whichever compiler is used, and Xcode's clang
already builds for every Apple platform. What Zig alone adds is a C compiler
for Linux, Windows and BSD targets from another host, which matters only for
cgo code with C sources (opus and kit built from a Mac). That does not justify
a 429 MB toolchain for every Ard user yet. Go 1.28 also adds an experiment,
`GOEXPERIMENT=cgobindings` (golang/go#81450), that calls C functions in
prebuilt libraries without a C compiler. It will not help packages with C
sources, but it may reduce what needs one.

## Decision

Ard decides whether a build uses cgo, from what the program imports, and
chooses the C compiler for the target platform. On Apple platforms that is
Xcode's clang, set up for the platform and minimum OS version. Elsewhere it is
the host's own compiler or one named with `--cc`. `CGO_ENABLED` is no longer
something a user has to set. Ard does not fetch a C toolchain.

### The iOS Simulator gets its own platform names

`--platform` accepts `ios-sim/arm64` and `ios-sim/amd64`.
`ios/arm64` means a device. The name follows Rust's target
(`aarch64-apple-ios-sim`).

- Underneath, the Simulator is `GOOS=ios`. `#platform(ios)`, `#platform(unix)`
  and `#platform(ios_arm64)` match it, as they match the device.
- `#platform` cannot select the Simulator apart from a device. Go's build
  constraints cannot either, so a Go package in `ffi/` could not follow such a
  selection.
- `--platform ios/amd64` is an error suggesting `ios-sim/amd64`, because
  there is no amd64 iPhone. Go's own name for it remains a valid
  `#platform(ios_amd64)` name.

### Minimum OS versions are set in `ard.toml`

```toml
[platforms.darwin]
min_version = "14.0"

[platforms.ios]
min_version = "16.4"
```

- `[platforms.ios]` applies to devices and the Simulator.
- Only the root project's `ard.toml` counts; dependencies' settings are
  ignored.
- When unset, macOS defaults to 13.0, the minimum Go 1.27 writes for pure Go
  programs, so a program's minimum does not depend on whether it uses cgo.
  iOS defaults to 15.0, the oldest deployment target Xcode 27.3's SDKs accept
  for devices and the Simulator; Go does not define one. The defaults are part
  of each Ard release, next to the Go version. They change when Go raises its
  macOS minimum or Xcode raises its iOS floor.
- The setting reaches the C compiler as `-mmacosx-version-min=`,
  `-mios-version-min=` or `-mios-simulator-version-min=` inside `CC`, not in
  the `-target` triple. The `go` command uses `CC` for compiling and linking,
  so the version reaches the link step. Go places a package's `#cgo` flags
  after the environment's, and clang keeps the last version flag, so a package
  that asks for a newer minimum on its own compiles with it. Its `#cgo
  CFLAGS` do not reach the link step, which uses the `ard.toml` version, and
  Apple's linker warns that the package's objects were built for a newer
  version. nanotech's `-mmacosx-version-min=14.0` is such a case; the fix is
  `min_version = "14.0"` in its `ard.toml`.

Pure Go programs keep the minimum Go writes. Go's internal linker has no
setting for it.

### cgo is on when the program needs it

The `go` command turns cgo on whenever it finds a C compiler for the host, and
off for every other platform. Ard instead turns it on when the build needs it,
on any platform:

- a package the program imports, outside Go's standard library, has cgo files
  (`import "C"`), or Go files that only a build with cgo, or only one
  without, has for the target platform, so that cgo changes what the package
  declares,
- the platform links only through a C compiler, as iOS does, or
- the build uses `--race` on a platform where Go's race detector needs cgo
  (everywhere but macOS).

Otherwise cgo is off, on the host too. The standard library's packages that
use cgo when it is on (`net`, `os/user`) have pure Go versions, so a program
that does not need cgo builds the same way from every host, and on Linux it
builds as a static binary with no C compiler installed. Today, turning cgo off
for that is the main reason to set `CGO_ENABLED=0`.

The build decides from the generated program's package graph, as the go
command lists it with cgo on and the build's own flags (`-mod=mod`, `-race`,
`-tags`) and compilers (`--cc` and `--cxx` in place of the environment's),
and caches the answer with that graph (ADR 0090), so it asks the go command
again only when the program's Go inputs change. Packages whose build
constraints name `cgo` are listed again with cgo off, and count only if
their files differ, so a constraint on a file for another platform changes
nothing; with an `-overlay`, whose files the scan for constraints does not
read, every package is compared. When the go command cannot list the program, Ard reports its error
rather than guessing that cgo is off.

`ard check` and the language server resolve Go packages with cgo on whenever
Ard has a C compiler for the platform, and with `-race` for `--race` builds.
Outside the standard library a package's files, and so its types, depend on
cgo only if it has cgo files or files cgo adds or removes, and then the
build turns cgo on too, so the check
and the build see the same types without the check asking first. When Ard
has no C compiler, they resolve with cgo off and then ask the go command
which of the program's packages need cgo by the build's rule, reporting the
build's error at each import that uses one, even when a `!cgo` fallback
would have resolved.

`CGO_ENABLED` from the environment or the go env file still overrides both,
when it is `0` or `1`, as it does for the go command; other values are
ignored as the go command ignores them. No build needs it. When `--race`
needs cgo and the platform has no race detector at all, Ard reports that,
not a missing C compiler.

### Choosing the C compiler

When a build needs cgo, the C compiler is, in order:

1. **`--cc`.** `ard build`, `ard run`, `ard test` and `ard check` take
   `--cc <command>`, such as `--cc "zig cc -target x86_64-linux-gnu"`, and
   `--cxx <command>` for C++. Ard uses the command unchanged, adding no
   target, SDK or version flags. The C++ compiler is chosen by the same
   order on its own: `--cxx` alone keeps Ard's C compiler, and `--cc` alone
   keeps `CXX` from the environment. When `--cc` names a compiler for
   another platform and no C++ compiler goes with it, a program with C++
   files is an error asking for `--cxx`; on the host, the go command's own
   C++ compiler goes with it. `--cc` and `--cxx` replace the environment's
   compilers even when the build does not use cgo, as they do for checking. Which compiler works for a platform depends
   on the machine (whether Zig is installed, and where), so it is given per
   build, not recorded in `ard.toml`. `--cc` cannot be combined with
   `--all-platforms`, because one command cannot build for every platform.
2. **`CC` from the environment or the go env file** (`go env -w CC=…`), with
   `CXX`, used unchanged, as today. CI setups that already set `CC` keep
   working.
3. **Apple platforms on a macOS host.** For `darwin`, `ios` and `ios-sim`,
   host or not, Ard asks `xcrun` where the selected Xcode keeps `clang`,
   `clang++` and the SDK, and sets `CC` to
   `<clang> -isysroot <sdk> -target <arch>-apple-<os>[-simulator]` followed
   by the version flag, and `CXX` to the same with `clang++`. The SDK is
   `macosx`, `iphoneos` or `iphonesimulator`. Naming them by path, rather
   than through `xcrun` at build time, makes the command change when the
   selected Xcode does. macOS targets need only the
   Command Line Tools. iOS needs Xcode. When `xcrun` cannot find the SDK, Ard
   says which to install.
4. **The host platform otherwise.** The `go` command's compiler for the
   host (`go env CC`: `gcc`, or `clang` on macOS and the BSDs), as today.
5. **Anything else.** Ard has no C compiler for the target.

When a build needs cgo and Ard has no C compiler, Ard reports that instead of
the errors Go would produce, in `ard build`, `ard check` and the language
server:

```
error: nanotech/ffi/host uses cgo, and Ard has no C compiler for linux/amd64
  = hint: pass --cc with a C compiler for linux/amd64, such as --cc "zig cc -target x86_64-linux-gnu"
```

The same happens when the host has no C compiler. For an Apple platform on a
host that is not macOS, the message says that the build needs Xcode on a Mac.
The language server takes no flags, so for it the order starts at `CC`.

### Every command uses the same environment

The cgo decision and the C compiler, from `--cc` or Ard's own choice, are part
of the environment Ard gives the toolchain (`compiler/ctoolchain`). The
checker's `go list -export`, Ard's own build (ADR 0090), `go build`, `--race`,
the run cache, `ard test --watch` and `--all-platforms` all use it. Ard's
build cache and the run cache include `CC`, `CXX`, `CGO_ENABLED` and the
`CGO_*` flags in their keys, and with them what the compiler commands run:
each word of the command that names a program on `PATH`, so a wrapper such
as `env cc` is followed to the compiler it starts, the files they name, such
as an SDK, followed through links, and on macOS the selected Xcode. A
different compiler or SDK behind the same command is noticed; a wrapper
script that changes what it runs without changing any of these is not. The
go command's own build cache, which Ard's build and `go build` share for
cgo packages, identifies a compiler by asking the command for its version,
so a wrapper that answers the same for different compilers can get cached
objects built with the other one, as it does with `go build`.
Both caches also read an alternate `-modfile` and the files an `-overlay`
puts in place, which decide what the program is built from. GOFLAGS is read
from the environment or the go env file and split with its quoting, as the
go command does. The language server keeps one Go session per platform and
starts a new one, and checks files again, when the project's build tags,
`[platforms]` settings or the Go and C compiler settings of its
environment change.

### Not in this decision

- **Fetching Zig or another C toolchain.** Users can pass one with `--cc`. This
  should be revisited if Ard programs with C sources need to cross-compile to
  Linux or Windows often enough, or to provide a C compiler on hosts that have
  none.
- **App bundles, signing and launching.** nanotech's script still wraps the
  binary in an `.app`, signs it and runs it in the Simulator. Building is the
  part this ADR covers.
- **Android.** Its C compiler comes from the NDK, which Ard does not locate.
- **`use c:` and `use objc:`** (Go 1.28's `cgobindings` bears on their
  design).

## Consequences

- `ard build --platform ios-sim/arm64` builds nanotech without its
  `CC` script or the `GOOS`, `GOARCH` and `CGO_ENABLED` settings. Its
  self-built wgpu library still needs `CGO_LDFLAGS=-L…`, because the Go
  binding does not ship one for the Simulator.
- Pure Ard programs build for `ios/arm64` and `ios-sim/arm64`.
- `--platform darwin/amd64` on an arm64 Mac, and the reverse, builds cgo
  programs.
- `ard check --platform` and the language server check cgo packages for Apple
  platforms with their cgo files, instead of reporting their functions as
  undefined. For other platforms they report that a C compiler is missing,
  unless `--cc` names one.
- macOS binaries with cgo stop requiring the macOS version they were built on.
  Their minimum becomes 13.0, or what `ard.toml` sets.
- macOS host builds now pass Ard's `CC` instead of Go's default `clang`, so Go
  rebuilds its cached cgo packages once after the change.
- Programs that do not need cgo build without it on the host too. On Linux
  they become static binaries, and Go's own DNS resolver and user lookup
  replace glibc's, which ignore some system configuration (for example NSS
  modules such as LDAP users or mDNS). `CGO_ENABLED=1` restores the old
  behavior. On macOS nothing changes: Go reaches the system's libraries
  without cgo there.
- Cross-compiling a cgo program to Linux or Windows takes a `--cc` instead of
  `GOOS`, `GOARCH`, `CGO_ENABLED` and `CC` in the environment.
- macOS and iOS builds depend on Xcode or the Command Line Tools being
  installed, as they already did in practice for cgo.

## Related

- ADR 0082: Select Top-Level Declarations by Platform
- ADR 0088: Cache `ard run` Binaries by Content
- ADR 0090: Fetch a Pinned Go Toolchain and Run Its Compiler from Ard
- golang/go#81450: cgo without a C toolchain (`GOEXPERIMENT=cgobindings`)
- Knowledge base: `ard/notes/go-backend-roadmap.md` ("Step 3 research")
