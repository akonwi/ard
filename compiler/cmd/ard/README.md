# Ard CLI

This is the release entry point. Its Ard command catalog uses Cobra through
Go interop. `check` runs in Ard; the other command handlers run in-process
in Go. CI builds the Go bootstrap with `go build .` and uses it to compile
the release binary. For local builds, use installed Ard.

From `compiler/`, with Ard v0.50.0 and Go 1.27:

```sh
(cd cmd/ard && /usr/local/bin/ard deps fetch)
GOWORK=off CGO_ENABLED=0 /usr/local/bin/ard build cmd/ard/main.ard --release --out cmd/ard/ard-out/ard
bin=./cmd/ard/ard-out/ard
"$bin" help
"$bin" help | cat
"$bin" check --help
"$bin" check --platform linux/amd64 samples/fizzbuzz.ard
"$bin" check --all-platforms samples/fizzbuzz.ard
"$bin" version
"$bin" format --check samples/fizzbuzz.ard
```

The build uses module mode and links the current checkout; `go.mod` records
dependencies explicitly because `go mod tidy` cannot see imports from Ard source.

Help and check success go to stdout. Usage errors, diagnostics, and platform
progress go to stderr. For `help` and `check`, styling follows the destination
descriptor. Pipes, `NO_COLOR`, `TERM=dumb`, and nonempty `CI` disable styling.
Delegated commands retain the Go CLI's output policy. Use `ard check --help`
for options and examples. Help does not open a terminal
session.

`ard test --watch [path]` uses Cooper's inline UI to rerun tests when project
sources change. Edit the filter and press Enter to rerun, or clear it and press
Enter to run all tests. Esc exits with the latest completed run's status;
Ctrl+C exits with 130. Watch mode requires an interactive terminal with styling
available; ordinary `ard test` works without one.

`ard build` prints stage progress on stderr in a terminal, then reports the
artifact path, size, and elapsed time. Successful builds stay quiet in pipes
and CI.

The entry points own process exit and both wrap dispatch in `ARD_CPU_PROFILE`,
so profiling can finish before exit. Version metadata still comes from the
Go linker (`dev` by default).
