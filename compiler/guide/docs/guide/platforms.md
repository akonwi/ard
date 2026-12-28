---
title: Platform-specific code
description: Select declarations by operating system and architecture.
---

Some Go APIs exist only on some platforms. `syscall.SIGWINCH`, for example, is
defined on unix systems but not on Windows. Every Ard declaration is
type-checked against the Go packages for the platform being built, so code
that names such a symbol needs to say which platforms it is for.

## `#platform`

Write `#platform(...)` on the line before a top-level declaration or a `use`
line. The declaration is compiled only for the listed platforms:

```ard
use go:os
use go:syscall

fn watched() [os::Signal] {
  [os::Interrupt]
}

#platform(unix)
fn watched() [os::Signal] {
  let signals = &mut List::new<os::Signal>()
  signals.push(os::Interrupt)
  signals.push(syscall::SIGWINCH)
  signals.*
}
```

On unix platforms `watched` returns both signals. Everywhere else, including
Windows, the declaration without `#platform` is used. Declarations for other
platforms are not type-checked or compiled for the current platform, so
`syscall::SIGWINCH` causes no error when building for Windows.

The attribute takes one or more platform names and matches when any of them
matches:

| Name | Matches |
| --- | --- |
| `linux`, `darwin`, `windows`, ... | That operating system (any Go `GOOS`) |
| `linux_amd64`, `darwin_arm64`, ... | That operating system and architecture |
| `unix` | Go's unix systems: aix, android, darwin, dragonfly, freebsd, hurd, illumos, ios, linux, netbsd, openbsd, solaris |

As with Go build constraints, `linux` also matches Android, `darwin` also
matches iOS, and `solaris` also matches illumos. Unknown names are errors.

`#platform` may be used on functions, `let` and `mut` bindings, type
declarations, structs, enums, traits, `impl` blocks, tests, and `use` lines.
A platform-specific `use` loads its package only on those platforms, which
matters for Go packages that do not build everywhere:

```ard
#platform(windows)
use go:golang.org/x/sys/windows
```

## Platform-specific versions of a declaration

Declarations with the same name form one group:

- The declaration without `#platform` is the fallback. It is used on every
  platform that none of its siblings list. There can be only one.
- The annotated declarations must not overlap: no platform may match two of
  them.
- Without a fallback, the name does not exist on unlisted platforms.

Every version must have the same signature, so code that calls it checks the
same way on every platform. This is checked on every build, whatever the
platform:

- functions must have identical headers: parameter names and types, and the
  return type;
- `let` and `mut` bindings need an explicit, identical type;
- `impl` blocks must declare the same method signatures;
- `type` declarations must have the same name and visibility, while the type
  they name may differ;
- structs, enums, and traits can be limited to some platforms, but cannot
  have per-platform versions.

## Choosing and checking platforms

By default Ard builds for the platform the Go toolchain targets, which follows
`GOOS` and `GOARCH`. Pass `--platform` to `ard check` or `ard build` to choose
another:

```sh
ard build main.ard --platform windows/amd64
```

A Windows build without `--out` is named with an `.exe` suffix.

Code for other platforms is not checked by an ordinary build. To check it,
run:

```sh
ard check main.ard --all-platforms
```

This checks one platform for each distinct combination of `#platform`
declarations in the program, such as `linux/amd64` and `windows/amd64` for the
example above. Each check resolves Go packages for its platform; the first
check for a platform compiles Go's export data for it, which the Go build cache
keeps.

The language server checks declarations for other platforms too. Diagnostics
inside them are labeled with the platform they were found on, and hover and
go-to-definition work inside them.

## C code and Apple platforms

Go packages that use C through cgo, in a project's `ffi/` directory or in a
dependency, and [C imports](/advanced/c-interop/) need a C compiler for the
platform being built. Ard turns cgo on
only when the program needs it: when a package outside Go's standard library
uses cgo or has files built only with or without it, or the platform
requires it. Programs that do not need cgo build
without a C compiler, on any host, and on Linux they are static binaries.

On a Mac, Ard uses Xcode's clang for macOS and iOS, set up for the platform.
macOS builds need Xcode or its Command Line Tools; iOS builds need Xcode.
The iOS Simulator has its own platform names:

```sh
ard build main.ard --platform ios-sim/arm64
```

`ios/arm64` builds for devices. `#platform(ios)` matches both, as Go cannot
tell them apart.

Set the oldest OS version a program supports in `ard.toml`. The defaults are
macOS 13.0 and iOS 15.0:

```toml
[platforms.darwin]
min_version = "14.0"

[platforms.ios]
min_version = "16.4"
```

`[platforms.ios]` applies to devices and the Simulator. Prefer it to
`-mmacosx-version-min` in a package's `#cgo CFLAGS`, which reaches only the C
compiler, not the linker.

For other platforms, Ard has a C compiler only for the host. To build a
program that uses cgo for another platform, name one with `--cc`, and with
`--cxx` when a package has C++ files. [Zig](https://ziglang.org) builds for
many platforms:

```sh
ard build main.ard --platform linux/amd64 \
  --cc "zig cc -target x86_64-linux-gnu" \
  --cxx "zig c++ -target x86_64-linux-gnu"
```

`ard check`, `ard run`, and `ard test` take the same flags. Without them, Ard
reports which packages use cgo. `CC` and `CXX` from the environment also work,
and `CGO_ENABLED` still overrides Ard's choice.
