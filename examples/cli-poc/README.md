# Ard CLI prototype

`ard-poc` implements only `help` and `check`. It is not a replacement for the installed CLI.

## Demo

From the repository root, with Ard v0.50.0, Go 1.27, and a local compiler checkout
with the configurable frontend diagnostic API:

```sh
cd compiler
poc=../examples/cli-poc
bin="$poc/ard-out/ard-poc"
"$poc/build-demo.sh" "${FRONTEND_COMPILER:?set FRONTEND_COMPILER to the compiler directory}"
"$bin" help
"$bin" help | cat
"$bin" check --platform linux/amd64 samples/fizzbuzz.ard
"$bin" check --all-platforms samples/fizzbuzz.ard
"$bin" check "$poc/fixtures/type-error.ard"; echo "status: $?"
CI=1 "$bin" check "$poc/fixtures/type-error.ard"   # same diagnostic, no color
python3 "$poc/test_cli.py" "$bin" --bench           # Linux PTY tests and optional timings
```

Help is grouped and uses bold headings on a terminal. Check uses the existing
compiler source diagnostics: location, source line, labels, and color. Help
and check success go to stdout; usage errors, diagnostics, and platform
progress go to stderr. Styling follows the destination descriptor, not stdin.
Pipes, `NO_COLOR`, `TERM=dumb`, and nonempty `CI` disable styling. Check keeps
the status and argument behavior of Ard v0.50.0; in particular `check --help`
is an unknown flag, whereas top-level `--help` and `-h` work.

## Bootstrap and compatibility

This iteration needs `frontend.LoadOptions.DiagnosticWriter` and
`DiagnosticRenderOptions`, which are not in the base compiler checkout. For
example, set `FRONTEND_COMPILER` to the `compiler/` directory in the sibling
`frontend-diagnostic-output` worktree. The build script stages a copy under the
ignored `ard-out/` directory, overrides the module in that copy, and removes
it after the build. It does not edit either checkout's module files.

The installed release builds the staged prototype into one executable.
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

Linux/amd64, Go 1.27.4, `CGO_ENABLED=0`, debug sections retained on both binaries
(installed v0.50.0 and prototype `--release`). The compiler checkouts have the
same base revision; the prototype additionally uses the diagnostic API patch.
Run timings are 80 alternating fresh processes per command and binary after 10
warm-ups, with shared warm caches and output discarded. `help` measures startup
plus rendering; `check` measures the whole command on the same sample.

| | Installed | Prototype |
|---|---:|---:|
| Executable bytes | 21,346,252 | 14,016,864 |
| Help median / p95 | 1.91 / 2.49 ms | 1.49 / 1.97 ms |
| Check median / p95 | 55.24 / 68.74 ms | 54.32 / 68.56 ms |

The size comparison is full CLI against help/check only; it does not predict
savings for a full port. Check time is effectively unchanged on this workload.

**Recommendation:** Keep the production CLI untouched. The writer and render
options are enough to remove environment mutation; structured diagnostics are
not needed for this prototype. If proceeding, stabilize the frontend API and
expand parity coverage before moving more commands. Use direct one-shot output
unless Cooper offers a passive writer that accepts a destination stream without
opening a terminal session.
