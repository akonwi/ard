# Ard CLI prototype

`ard-poc` implements only `help` and `check`. It is not a replacement for the installed CLI.

## Demo

From the repository root, with Ard v0.50.0 and Go 1.27 installed:

```sh
cd compiler
poc=../examples/cli-poc
bin="$poc/ard-out/ard-poc"
CGO_ENABLED=0 /usr/local/bin/ard build "$poc/main.ard" --release --out "$bin"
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

The installed release builds the prototype in one command into one executable.
Ard owns dispatch, flags, help, status, and the loop over representative
platforms. It imports `frontend`, `checker`, `platform`, and `diagnostics`
directly via Go interop, including structs, methods, slices, and Go error
results. No handwritten Go wrappers, subprocess Ard, or second compiler build
are needed. The compiler's normal Go tooling calls (such as `go env` for host
platform detection) still apply. `go.mod` uses a local replacement for the
compiler checkout and explicitly records the graph used by Ard; a naked
require/replace does not supply the needed dependencies and checksums, and
`go mod tidy` in a project with only Ard imports would drop them.

`frontend.LoadModuleWithOptions` renders directly to `os.Stderr`. The prototype
uses a process-local `NO_COLOR` setting when it needs a stricter policy than
the existing renderer's auto mode. It suppresses `AlreadyReported` errors, but
it does not port the production command boundary's joined-error traversal,
hint interfaces, or profiling. Check parity was exercised for 19 cases, including
file-read, parse and type errors, warning-only success, explicit platform and
multi-variant failure, and invalid flags. The PTY tests exercise both redirection
directions without a controlling terminal and verify the terminal mode is unchanged.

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
(installed v0.50.0 and prototype `--release`). The compiler revision is the same.
Run timings are 80 alternating fresh processes per command and binary after 10
warm-ups, with shared warm caches and output discarded. `help` measures startup
plus rendering; `check` measures the whole command on the same sample.

| | Installed | Prototype |
|---|---:|---:|
| Executable bytes | 21,346,252 | 14,018,247 |
| Help median / p95 | 2.50 / 2.90 ms | 1.91 / 2.40 ms |
| Check median / p95 | 54.74 / 67.34 ms | 54.32 / 67.39 ms |

The size comparison is full CLI against help/check only; it does not predict
savings for a full port. Check time is effectively unchanged on this workload.

**Recommendation:** Keep the production CLI untouched. If proceeding, first
make frontend diagnostics injectable (a writer plus render options, or
structured diagnostics), and expand parity coverage before moving more commands.
Use direct one-shot output unless Cooper offers a public passive writer that
accepts a destination stream and works without a terminal session. Evaluate
full-command size and bootstrap/release implications only after that boundary is
settled.
