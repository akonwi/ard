# Ard CLI

This is the release entry point. Its Ard command catalog uses Cobra through
Go interop. `check` runs in Ard; the other command handlers run in-process
in Go.

It is built by the Ard release pinned in `scripts/bootstrap.lock` (ADR 0095),
never by the `ard` on the `PATH`. `scripts/bootstrap.sh` fetches that release
and prints its path. CI builds the compiler with it (stage 1), then builds the
release binaries with stage 1.

From `compiler/`:

```sh
ard0=$(../scripts/bootstrap.sh)
(cd ../cli && "$ard0" deps fetch)
GOWORK=off "$ard0" build ../cli/main.ard --release --out ../cli/ard-out/ard
bin=../cli/ard-out/ard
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
available; ordinary `ard test` works without one. The live footer follows the
terminal theme when the terminal reports its colors and `COLORTERM` advertises
truecolor; otherwise it keeps the terminal's default text color. Each completed watch run
keeps a PASS or FAIL label in scrollback, using the terminal's ANSI green or red
slot; test details stay plain.

To exercise watch mode's terminal behavior on Unix, run
`python3 scripts/test-watch-pty.py /path/to/built/ard` from the repository root.

`ard guide` opens the Cooper documentation viewer with an interactive stdin and
stdout. Otherwise it prints a page index (including on `TERM=dumb`). The Go
bootstrap supports this index, search, and `--open` without the Cooper UI.
Use `ard guide --json --limit 3 '"pattern matching"'` for a ranked JSON array
with `ref`, `page`, `section`, and `snippet` fields. Pass a result's `ref` to
`ard guide --open`. No matches returns `[]` and exits successfully; invalid
queries write diagnostics to stderr and exit nonzero.

The viewer opens the overview, with a sidebar and on-page outline when there
is room. Tab switches panes; `b`, `o`, and `l` open the page index, outline,
and links at any width. `/` searches all docs. Click a page, heading, link, or
search result to open it, and use the wheel to scroll the pane under the pointer.
Code cards highlight Ard and Go and use a tinted background on truecolor
terminals. With `NO_COLOR`, code cards keep their border and selection remains
visible.
Both entry points embed the same official Markdown/MDX used by the website, so
ordinary builds and packaged binaries require no docs generation or runtime
network. Run `python3 scripts/test-guide.py /path/to/ard` from the repository
root to verify a standalone release binary and the Unix terminal flows.

`ard skill show` prints the Ard agent skill embedded in the CLI, and
`ard skill show --path` names the file in a source checkout or its public URL.

The entry points own process exit and both wrap dispatch in `ARD_CPU_PROFILE`,
so profiling can finish before exit. Version metadata still comes from the
Go linker (`dev` by default).
