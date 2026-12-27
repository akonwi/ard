---
title: Installation
description: How to install and set up Ard on various platforms.
---

## Prerequisites

None. Ard compiles programs through Go, and it brings its own: each Ard release
pins one Go version, and the first command that needs it (`ard check`,
`ard run`, `ard build` or `ard test`) downloads it once, about 74 MB, into
Ard's cache (`~/.ard/cache/toolchains/`, or under `ARD_CACHE_DIR`). A Go
installation already on the system is not used.

To download it ahead of time, for a CI image or a machine that will be
offline:

```bash
ard toolchain fetch
```

The download comes from the Go module proxy and honors `GOPROXY`; it must
match the checksum pinned in Ard. To use an existing Go installation instead,
such as one managed by a package manager, set `ARD_GOROOT` to its root. It must
be the same Go version the Ard release pins; Ard reports the version it needs
otherwise.

Ard compiles and links the Go it generates itself, and leaves the Go code
people wrote to the `go` command. While this is new, setting
`ARD_USE_GO_BUILD=1` makes Ard hand the whole build to `go build` instead. If
a program builds or behaves differently with it set, please report it.

## Downloading Pre-built Binaries (Linux/macOS)

Pre-built binaries for Unix-based systems are available on the [releases page](https://github.com/akonwi/ard/releases). Download the binary for your operating system.

Extract the binary and add it to your PATH, or move it to a directory already in your PATH like `/usr/local/bin/`.

## Installing from Source

Building from source needs Go 1.27 or later to compile the bootstrap compiler.
Clone the repository, build the Go bootstrap, then use it to build the Ard CLI:

```bash
git clone https://github.com/akonwi/ard.git
cd ard/compiler
go build -o ard-bootstrap .
(cd ../cli && ../compiler/ard-bootstrap deps fetch)
GOWORK=off ./ard-bootstrap build ../cli/main.ard --release --out ard
```

This creates the release-style `ard` executable in the `compiler` directory.

## Add to PATH

To use Ard from anywhere, add the executable to the system PATH:

## Verify Installation

```bash
ard version
```

## Next Steps

Read the [language overview](/guide/overview/) or browse these docs offline:

Using a coding agent? Ask it to read the [Ard skill (`SKILL.md`)](https://github.com/akonwi/ard/blob/main/skills/ard/SKILL.md) before writing or editing Ard programs. If your agent discovers skills from a local directory, you can place the `ard` skill folder there instead.

```bash
ard guide
ard guide pattern matching
ard guide --open '/guide/types/#tuples'
```

In the viewer, use `/` to search, `o` for the page outline, `l` for links,
and `?` for keyboard help. When redirected, `ard guide` prints a page index.
Search and `--open` print plain text by default. For scripts, run
`ard guide --json pattern matching` to get a ranked array of results. Pass
any result's `ref` to `ard guide --open`.

`ard skill show` prints the Ard agent skill from this binary. `ard skill show --path`
names the skill file in a source checkout, or its public URL otherwise.
