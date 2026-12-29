# 0102: Read ahead and hold back writes in the native runtime

## Status

Proposed

## Context

A `File` (ADR 0099) and the program's output (ADR 0100) made one call into
the system for every read and every write. A program that read a file a
few bytes at a time, or wrote or printed many short lines, paid for each
call, and there was no way to read a file a line at a time short of reading
all of it.

On the Go target a program wraps the file in a `bufio` reader or writer.
That is a second value that has to be kept with the file, flushed before
the file is closed, and not shared between goroutines.

## Decision

Buffering belongs to the `File` and to the output themselves, in the
runtime. There is no reader or writer type.

### Reading

Every `File` reads up to 64KB at a time and keeps what was not asked for.

- `read(max)` takes from what is kept, and reads more only when there is
  nothing kept. A read of 64KB or more with nothing kept goes straight
  into its own list.
- `read_line() Str?!Str` returns the next line without its ending, and no
  value at the end of the file, as `io::read_line` does. A line that is not
  text in UTF-8 fails, as `fs::read` does, and the next call reads the line
  after it.
- `seek`, `position` and a write take account of what is kept, so the
  place a program sees in the file is the one it would see without it.

The end of a file is not remembered: a later read asks the system again,
so a file that grows can be followed.

### Writing

Writes go straight to the system unless the program asks otherwise.

- `file.buffer_writes()` has the file hold back what is written to it and
  store up to 64KB at a time. `file.flush()` stores what is held. So do
  `close`, and a read, `seek`, `position` or `size` on the same file.
- `io::buffer_output()` and `io::flush()` do the same for the program's
  output. The error output is never held back.
- What is still held when the program ends is written then: when `main`
  returns, on `process::exit`, and on a panic.

Holding back is asked for and not the default because it changes what a
program can rely on. A line written to a log is not in the file, and a
line printed is not on the screen, until enough has gathered. A write that
fails is reported by a later call. A program that is killed loses what was
held.

### Fibers

A `File` stays safe to use from several fibers. Each file has a lock that
one call holds while it deals with what the file keeps or holds back,
through the call into the system if there is one. A call that finds what
it needs already kept, or has room to add to what is held, takes the lock
without waiting and stays on its thread. Any other call is made the way a
blocking call is (ADR 0099), and waits for the lock there, where waiting
does not hold up a collection. Lines written by several fibers to one file
or to the output arrive whole.

Writes to the output are now made the way blocking calls are too, so a
reader that is slow to take the output no longer holds up a collection.

## Consequences

- Ten passes over a 95MB file in pieces of 2KB took 0.11s against Go's
  0.25s reading the file directly. This was the case that ADR 0099
  measured at a third slower than Go.
- Three million lines written through `buffer_writes` took 0.30s against
  0.32s for Go with a `bufio` writer. A million lines printed took 0.06s
  held back against 0.71s sent at once, and 0.07s for Go with a `bufio`
  writer.
- Reading the three million lines back took 0.14s against Go's 0.06s with
  a `bufio` reader. For each line about a third of the time goes to making
  the string, a quarter to the locks that let fibers share the file, and
  an eighth to checking the line is UTF-8.
- An open file that has been read holds 64KB, and another 64KB if it holds
  back writes, until it is closed.
- A file that another program changes may be read up to 64KB stale.
- A program that turns on `buffer_writes` or `buffer_output` and is killed
  by a signal loses what was held. One that handles the signal
  (`process::wait_for_signal`) and returns from `main` does not.
- There is no way to turn holding back off again, to choose how much is
  held, or to have the output held by lines when it goes to a terminal.
- Sockets are not buffered: `Conn` has no `read_line`.

## Related

- ADR 0096: Run native fibers in parallel
- ADR 0099: Make blocking file calls without stalling fibers
- ADR 0100: Give native programs their streams, arguments and signals
