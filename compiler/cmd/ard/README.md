# Ard CLI

This entry point implements `help` and `check` in Ard. The other commands call
[`cli.Run`](../../cli/cli.go) in-process with the original arguments. The Go
bootstrap entry point remains available with `go build .` from `compiler/`.
Neither the default release build nor the installed CLI changes.

From `compiler/`, with Ard v0.50.0 and Go 1.27:

```sh
GOWORK=off CGO_ENABLED=0 /usr/local/bin/ard build cmd/ard/main.ard --release --out cmd/ard/ard-out/ard
bin=./cmd/ard/ard-out/ard
"$bin" help
"$bin" help | cat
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
Delegated commands retain the Go CLI's output policy. `check --help` remains an
unknown flag; top-level `--help` and `-h` show help. Help does not open a terminal
session. Cooper's live inline mode owns the controlling terminal and is not a
writer for these streams.

The entry points own process exit and both wrap dispatch in `ARD_CPU_PROFILE`,
so profiling can finish before exit. Version metadata still comes from the
Go linker (`dev` by default). Unknown commands retain the Go usage output.
The Ard and bootstrap help catalogs stay separate while both entry points
exist. Switching the default entry point or release bootstrap is separate work.
