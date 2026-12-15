# Ard CLI prototype

`ard-poc` implements only `help` and `check`. It is not a replacement for the installed CLI.

## Demo

From the repository root, with Ard v0.50.0 and Go 1.27:

```sh
cd compiler
poc=../examples/cli-poc
bin="$poc/ard-out/ard-poc"
GOWORK=off CGO_ENABLED=0 /usr/local/bin/ard build "$poc/main.ard" --release --out "$bin"
"$bin" help
"$bin" help | cat
"$bin" check --platform linux/amd64 samples/fizzbuzz.ard
"$bin" check --all-platforms samples/fizzbuzz.ard
"$bin" check "$poc/fixtures/type-error.ard"; echo "status: $?"
CI=1 "$bin" check "$poc/fixtures/type-error.ard"   # same diagnostic, no color
python3 "$poc/test_cli.py"                         # build a fresh binary and run Linux smoke tests
```

Help is grouped and uses bold headings on a terminal. Check uses the existing
compiler source diagnostics: location, source line, labels, and color. Help
and check success go to stdout; usage errors, diagnostics, and platform
progress go to stderr. Styling follows the destination descriptor, not stdin.
Pipes, `NO_COLOR`, `TERM=dumb`, and nonempty `CI` disable styling. Check keeps
the status and argument behavior of Ard v0.50.0; in particular `check --help`
is an unknown flag, whereas top-level `--help` and `-h` work.

## Bootstrap and compatibility

The installed release builds the prototype against this checkout.
The builds use module mode (`GOWORK=off`) so the prototype resolves its own
Go dependencies even inside an active Go workspace.
Ard owns dispatch, flags, help, status, and the loop over representative
platforms. It imports `frontend`, `checker`, `platform`, and `diagnostics`
directly via Go interop, including structs, methods, slices, and Go error
results. No handwritten Go wrappers, subprocess Ard, or second compiler build
are needed. The compiler's normal Go tooling calls (such as `go env` for host
platform detection) still apply. `go.mod` uses a local replacement for the
compiler checkout and explicitly records the graph used by Ard; a naked
require/replace does not supply the needed dependencies and checksums, and
`go mod tidy` in a project with only Ard imports would drop them.

The prototype passes `os.Stderr` and an explicit `ColorAlways` or `ColorNever`
to `frontend.LoadModuleWithOptions`. It reads color settings without modifying
the environment. The smoke test checks that `NO_COLOR` is preserved in the
compiler's `go env` subprocess, both when unset and when set to a custom value.

Check parity was exercised for 28 cases, including read, parse, type, import
and manifest errors, warning-only success, explicit platform checks,
multi-variant success and failure, and invalid flags. The PTY tests cover both
redirection directions, including success on stdout alongside warnings or
progress on stderr, and verify terminal settings are unchanged. `AlreadyReported`
errors are suppressed. Profiling is out of scope; joined-error traversal and
hints were not ported because the checked frontend paths do not produce them.

## One executable with the Go commands

From `compiler/`, after setting `poc` as above:

```sh
"$poc/build-hybrid.sh"
hybrid="$poc/ard-out/ard-hybrid"
"$hybrid" help
"$hybrid" check samples/fizzbuzz.ard
"$hybrid" version
"$hybrid" format --check samples/fizzbuzz.ard
python3 "$poc/test_cli.py" --hybrid
```

`ard-hybrid` runs the same Ard help and check code. Other commands call the
existing Go dispatcher in-process with the original arguments. The build
script stages `compiler/main.go` as an importable Go package, changing only
its package and entry declarations in the temporary copy. No production
source or release workflow is changed. The test suite verifies delegation
for `version` (with no `PATH`), `format`, an unknown command, and `run`
with its exit status and separate stdout/stderr. `version` prints `dev`;
unknown commands still use the legacy Go error and usage. Go commands can
still invoke their usual tools, including `go` when needed.

This is a composition test, not a shipping build recipe. A real Ard-first
migration should extract an importable Go dispatcher instead of rewriting a
source copy during builds, and decide where process exit, profiling, version
metadata, and the full command catalog live. A Go-first alternative would
keep the Go entry point and link generated Ard packages for help/check; it
would preserve Go ownership of process lifecycle but needs a supported
package-generation path for runtime and module dependencies. Embedding the
interpreter would introduce a second execution path and require separate FFI
bindings for compiler APIs. None of those production changes are in this demo.

## Why the demo doesn't link Cooper

The read-only Cooper checkout builds with v0.50.0 and **does** support a bounded
primary-buffer inline screen. We tested an external scratch app with
`cooper::app(use_mouse: false, screen: screen::config(screen::Mode::inline, height: 2))`
and a single help text node. In a PTY with stdout and stderr separately piped,
Vaxis put the controlling terminal in raw mode, queried the terminal and required
cursor-position replies before painting. The UI appeared on the controlling
terminal, not either pipe, and restored termios on exit with an emulator that
answered queries. No controlling terminal meant `/dev/tty` could not open;
without cursor replies the origin could not be established. Withholding the
shutdown device-attributes reply also left the probe waiting in raw mode until
the test harness stopped it.

That's useful for a live UI, but not for writing one help block to stdout or
source diagnostics to stderr. `append_output` also requires a live bounded App;
Cooper's headless snapshots expose cells, not a public styled writer. The demo
therefore writes help directly and reuses the existing diagnostic renderer. Neither
path enters raw mode, queries the terminal, redraws, or uses an alternate screen.

## Measurements and recommendation

Linux/amd64, Go 1.27.4, `CGO_ENABLED=0`, debug sections retained. For each
prototype, `test_cli.py --bench` pairs 80 fresh processes per command with
installed v0.50.0 after 10 warm-ups. Output is discarded; caches are warm.

| Pair | Executable bytes: installed / demo | Help median: installed / demo | Check median: installed / demo |
|---|---:|---:|---:|
| Help/check | 21,346,252 / 14,016,394 | 1.85 / 1.39 ms | 49.28 / 48.58 ms |
| Hybrid | 21,346,252 / 21,451,161 | 1.82 / 1.81 ms | 48.81 / 48.76 ms |

The hybrid adds about 105 kB with no material change in these timings. The
smaller help/check binary does not predict full-port size.

**Recommendation:** Keep the production CLI untouched for now. The merged
frontend writer and render options suffice for a first help/check migration.
For a separately approved production step, prefer Ard-first dispatch calling
an importable Go command layer, paired with broader parity coverage. Keep
help passive unless Cooper offers a writer that accepts a destination stream
without opening a terminal session.
