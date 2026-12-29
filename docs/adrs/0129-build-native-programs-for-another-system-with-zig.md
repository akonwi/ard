# 0129: Build native programs for another system with zig

## Status

Accepted

## Context

A Go-target program is built for any system with `--platform`
(ADR 0082), because the Go toolchain builds for all of them. The native
target emits C and runs the system's C compiler, which builds for the
system it is on. `ard build --platform` was refused for a native
project, so a server written on a Mac could not be built for the Linux
machine it runs on without building it there.

A C compiler for another system needs that system's C library and
headers. Clang builds for any processor but has no library to link.
GCC is installed once per target. Zig carries clang and the source of
the C libraries of the systems it builds for, in one download: it is
what Rust (`cargo-zigbuild`) and Go with cgo are commonly cross-built
with.

## Decision

`--platform <os>/<arch>` builds a native program for that system. The C
that is emitted does not depend on the target: every target is 64-bit
and little-endian, and the runtime chooses its poller and its fiber
switch with the C preprocessor. So only the compiler changes.

- **`CC`, when set, is used as it is**, and is taken to build for the
  platform. It is how any system is reached with a compiler of the
  user's own.
- **A Mac builds for the other kind of Mac with its own compiler**,
  `cc -arch`.
- **Otherwise zig is run**, as `zig cc -target`, if it is on the `PATH`.
  For Linux the target is musl, linked into the program, so the result
  has no library to find and runs on any Linux of its processor, as a Go
  program does.
- **Without any of those the build fails** and says what to install. The
  compiler does not download zig.
- **Only what the runtime runs on is accepted**: Linux, macOS and the
  BSDs, on amd64 and arm64.

Link-time optimization, which a release build uses with Apple's clang, is
left out of a build for another system.

## Consequences

- A native project is built for its server from a laptop.
- Cross-building depends on a tool that is not part of Ard. Bundling one
  is a later question.
- A program that imports C has its headers read by the compiler of the
  machine doing the build, and links libraries that must exist for the
  target; nothing checks either.
- A Linux build made this way uses musl, whose name lookups and
  allocator differ from glibc's. A build made on Linux for itself uses
  the system's library.
