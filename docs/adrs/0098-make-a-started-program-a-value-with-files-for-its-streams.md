# 0098: Make a started program a value with files for its streams

## Status

Proposed

## Context

`process::run` (ADR 0095) runs a program to its end and returns all it
wrote. A program cannot be given input that way, read as it writes, or
stopped. Those need the running program as a value.

On the Go target that value is an `exec::Cmd`, with a pipe to ask for
before it starts for each stream that is wanted, and rules about which of
`Wait` and the reads must come first.

## Decision

`process::start(program, arguments) Child!Str` starts a program and returns
at once.

### Its streams are files

`Child` has `stdin`, `stdout` and `stderr`, and each is an `fs::File`: the
pipe's descriptor in the table of open files (ADR 0094). So a program is
written to and read from with what files already have, `write_text`,
`read`, `read_line`, `buffer_writes`, `close` (ADR 0097), and nothing is
added for pipes.

Two things a pipe needs that a file on a disk does not are now part of
every open file:

- A file whose other end may take as long as it likes, which is any that
  is not a regular file, makes its calls the way waiting for input is made
  (ADR 0095): off the threads that run fibers once the program has a
  second fiber. This also covers a named pipe or a terminal opened by path.
- A write to such a file whose reader has gone fails with an error. The
  system would end the program with a signal; the signal is held off for
  the write and taken away after.

### Waiting and stopping

- `child.wait() Int!Str` closes `stdin`, so the program sees the end of
  its input, waits for it to end, closes `stdout` and `stderr`, and returns
  its status: its own, or 128 more than the number of the signal that
  ended it. A program is waited for once; a second `wait` fails.
- `child.stop()` asks the program to end, `child.kill()` ends it, and
  `child.signal(number)` sends any signal. None of them waits. Sending to
  a program that has been waited for does nothing and is no failure.

A started program is named by a handle with a generation, as files and
sockets are. The system keeps a program's number until it is waited for,
and the table lets go of it under the lock that sending takes, so a signal
never reaches some other program that was given the number since.

### Modules of the target import each other

`ard/process` uses `ard/fs`. The checker held its lock on the target's
modules while it checked one, so a module that imported another waited for
itself. The lock is now held only to look a module up. Modules that import
each other in a ring are reported.

## Consequences

- Reading what is wanted of a program's output comes before `wait`, as
  with Go's pipes. `wait` on a program that is still writing to a pipe
  nobody reads does not return.
- A program that writes a lot to both outputs needs both read, from two
  fibers or with `process::run`.
- A `Child` that is never waited for leaves the program to the system as
  a finished program it still lists, and three descriptors open.
- There is no setting the program's directory or environment, no giving it
  a file or nothing as a stream in place of a pipe, no time limit on
  `wait`, and no asking whether it has ended without waiting.
- `process::run` is unchanged and does not use `Child`: it reads both
  outputs in one call on one thread.

## Related

- ADR 0092: Write the native target's standard modules in Ard
- ADR 0094: Make blocking file calls without stalling fibers
- ADR 0095: Give native programs their streams, arguments and signals
- ADR 0097: Read ahead and hold back writes in the native runtime
