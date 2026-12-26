# 0095: Give native programs their streams, arguments and signals

## Status

Proposed

## Context

A program on the Go target reaches its input and output, its arguments, its
environment and its signals through Go's packages: `os::Stdin` with a
`bufio::Scanner`, `os::Stderr`, `os::Getenv`, `os::Args`, `os::Exit`,
`signal::Notify`. The native target has no Go packages. Until now a native
program could write lines to its output through the `fmt` functions the
target stands in for, and nothing else.

Waiting for a line of input, for a signal or for another program to end can
take as long as someone else likes, which the rule for file calls (ADR
0094) does not allow for: it lets a worker block on its own thread while
another stays free.

## Decision

### The runtime

A call that may wait without limit is never made on the thread of a worker
once the program has started a second fiber. It goes to a spare thread, and
its fiber waits as it would for a channel. A program with one fiber makes
the call where it is, since nothing else could run.

- **Input** is read through one buffer in the runtime, so that reading a
  line does not take the bytes after it from the next reader.
- **Output** goes to the system a call at a time, a line and its ending in
  one call, so that lines written by several fibers do not mix.
- **Signals** the program asks for are written to a pipe by a handler and
  read from the pipe by the fiber that waits. From then on they no longer
  end the program.
- **A program that is run** has its output and its error output read
  together as they come, by one call that also waits for it to end.

### The modules

`ard/io`, the program's input and output:

- `print(text)` and `print_error(text)` write a line. `print` is the name
  and the meaning it had in the module Ard had before the interop reset.
- `write(text)`, `write_bytes(data)` and `write_error(text)` write as given
  and return `Void!Str`.
- `read_line() Str?!Str` returns the next line without its ending, and no
  value once the input has ended. `read(max) [Byte]!Str` returns what has
  come, an empty list at the end.

`ard/env`, what the program was started with:

- `get(name) Str?`, `args() [Str]` without the program's own name, and
  `program() Str`.

`ard/process`, the running program:

- `exit(status)`.
- `wait_for_signal(signals: [Int]) Int!Str` waits for one of the signals
  and returns which, with `interrupt`, `terminate` and `hangup` as their
  numbers. A program that shuts down cleanly starts a fiber that waits and
  then tells the rest.
- `run(program, arguments) Output!Str` runs a program to its end.
  `Output` has `status`, `stdout` and `stderr`, the last two as bytes. A
  program that ran and failed is a result with a status other than 0, not
  an error.

## Consequences

- A native program can be a command-line tool or a server that shuts down
  when asked, without Go.
- Each write to the output is a call into the system. A program that
  prints a great deal does better to have its output held back, which ADR
  0097 adds.
- A signal goes to one waiting fiber, and one sent while the pipe is full
  of unread signals is lost.
- There is no way to stop watching a signal. `run` gives a program no
  input, does not give its output as it comes, and cannot stop it; ADR
  0098 adds a running program as a value for those.
- Nothing says whether a stream is a terminal, which programs that colour
  their output ask.
- Printing still also works through `fmt::Println`, which the native
  target stands in for. `ard/io` is the way that does not name a Go
  package.
- The three modules resolve on the native target only, as `ard/time`,
  `ard/net` and `ard/fs` do.

## Related

- ADR 0091: Run native fibers in parallel
- ADR 0092: Write the native target's standard modules in Ard
- ADR 0094: Make blocking file calls without stalling fibers
- ADR 0097: Read ahead and hold back writes in the native runtime
- ADR 0098: Make a started program a value with files for its streams
