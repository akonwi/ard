---
title: Installation
description: How to install and set up Ard on various platforms.
---

## Prerequisites

Ard requires Go 1.27 or later to build and run. Ensure Go is installed on the system:

```bash
go version
```

## Downloading Pre-built Binaries (Linux/macOS)

Pre-built binaries for Unix-based systems are available on the [releases page](https://github.com/akonwi/ard/releases). Download the binary for your operating system.

Extract the binary and add it to your PATH, or move it to a directory already in your PATH like `/usr/local/bin/`.

## Installing from Source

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
