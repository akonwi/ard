# Ard CLI

This is the release entry point. It checks programs in Ard and calls the Go
command handlers in-process. Both entry points use the same Cobra catalog
for commands, help, and suggestions. CI builds the Go entry point with `go build .` and uses it to compile
the release binary. For local builds, use installed Ard.

From `compiler/`, with Ard v0.50.0 and Go 1.27:

```sh
GOWORK=off CGO_ENABLED=0 /usr/local/bin/ard build cmd/ard/main.ard --release --out cmd/ard/ard-out/ard
bin=./cmd/ard/ard-out/ard
"$bin" help
"$bin" help | cat
"$bin" check --help
"$bin" check --platform linux/amd64 samples/fizzbuzz.ard
"$bin" check --all-platforms samples/fizzbuzz.ard
"$bin" check cmd/ard/fixtures/type-error.ard
"$bin" version
"$bin" format --check samples/fizzbuzz.ard
python3 cmd/ard/test_cli.py
```

The Python smoke test requires Linux PTYs. It builds a fresh executable unless
passed a binary path, and compares status and streams with installed Ard
v0.50.0. Use `--installed` to select another bootstrap executable. The build
uses module mode and links the current checkout; `go.mod` records dependencies
explicitly because `go mod tidy` cannot see imports from Ard source.

Help and check success go to stdout. Usage errors, diagnostics, and platform
progress go to stderr. For `help` and `check`, styling follows the destination
descriptor. Pipes, `NO_COLOR`, `TERM=dumb`, and nonempty `CI` disable styling.
Delegated commands retain the Go CLI's output policy. Use `ard check --help`
for options and examples. Help does not open a terminal
session. Cooper's live inline mode owns the controlling terminal and is not a
writer for these streams.

The entry points own process exit and both wrap dispatch in `ARD_CPU_PROFILE`,
so profiling can finish before exit. Version metadata still comes from the
Go linker (`dev` by default).
