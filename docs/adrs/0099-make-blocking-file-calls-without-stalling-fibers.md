# 0099: Make blocking file calls without stalling fibers

## Status

Proposed

## Context

Reading or writing a file holds up the thread that asks, and the system has
no way to be asked and told later that works for files as the poller does
for sockets (ADR 0098). ADR 0096 left this open: a call the poller cannot
watch was to be handed to a spare thread.

Handing every call to another thread costs two wake-ups, which is several
times what a small read costs. Go makes the call on the thread the fiber is
on and gives the rest of that thread's work to another if the call takes
long. The native runtime ties a worker to its thread, so it cannot do the
same without separating the two.

Files are the third of the native target's own modules (ADR 0097), after
`ard/time` and `ard/net`.

## Decision

### The runtime

A call that may block is made in one of two places:

- **On the worker's own thread**, when the fibers that worker would have
  run can still be run by another. A program that never started a fiber has
  none. Otherwise a worker may block as long as at least one other worker
  is not in such a call. The worker counts as stopped for the collector
  while the call runs, and wakes a sleeping worker first if it has fibers
  queued, which the others take as they take any worker's.
- **On a spare thread**, when the worker is the last one not blocked: with
  one thread, or when every other worker is already in a call. The fiber
  parks as it would on a channel, a spare thread makes the call and queues
  the fiber again. Spare threads run no fibers. They are started as calls
  need them, up to 256, and end after ten seconds without work.

So a program always has a worker running fibers, however long a call takes,
and the common call costs what the system call costs.

The call itself runs while a collection may be running and possibly on a
thread that is not a worker. It does not allocate. What it reads and writes
is kept alive by the stack of the fiber that waits for it, so a whole file
is read in steps: one opens the file and reports its size, the fiber
allocates, and the next fills what was allocated.

### `ard/fs`

Most functions name a file by its path, deal with all of it at once and
are done when they return. The names are those of the module Ard had
before the Go interop reset, with bytes added.

- `read(path) Str!Str` and `read_bytes(path) [Byte]!Str`. `read` fails for a
  file that is not text in UTF-8.
- `write`, `append` take a `Str`; `write_bytes`, `append_bytes` take
  `[Byte]`. Each makes the file if it is missing.
- `create_file`, `delete`, `copy`, `rename`.
- `exists`, `is_file`, `is_dir` return `Bool`.
- `create_dir` also makes the missing directories above; `delete_dir`
  removes a directory with all it holds.
- `list_dir(path) [DirEntry]!Str`, in order of name, each entry a `name`
  and `is_file`.
- `cwd()` and `abs(path)`.

An error is the path and the system's message, such as
`notes.txt: No such file or directory`.

A `File` is a file that is open, to read or write a piece at a time:

- `open(path)` to read, `create(path)` to write and read a file that is
  made or emptied, `open_append(path)` to add to the end of one.
- `File.read(max) [Byte]!Str` reads on from where the file is at; an empty
  list is the end of the file, as it is the end of a connection.
- `File.write(data: [Byte])` and `File.write_text(text: Str)`.
- `File.seek(to)` moves to a number of bytes from the start;
  `File.position()` and `File.size()` return `Int!Str`.
- `File.close() Void!Str`, which fails if something written could not be
  stored.

A `File` holds a handle, not the system's descriptor, for the reason a
socket does (ADR 0098): the system gives a closed descriptor's number to
the next file opened. The handle carries the generation of its place in a
table, so every call on a closed file fails with `the file is closed`, and
the descriptor is closed when the last call using it has returned. Errors
from a `File` are the system's message without the path.

### Ownership in the target's modules

A program built without the collector frees what it owns according to the
plan the ownership pass makes (ADR 0095). That pass skipped every `ard/`
module. It now covers the native target's own modules, which are written to
the rules because they run with the collector and without it. The modules
of the standard library that every target shares are still skipped.

A value returned by a function outside the program, which on this target is
a runtime function, counts as a new value that its caller owns.

## Consequences

- A loop that writes, reads and stats a small file ran as fast as the same
  loop in Go: 3.5s to 4.4s against 3.9s to 4.4s for one fiber and then
  sixteen on all cores, and 4.0s to 5.8s against 5.4s to 5.7s on one
  thread, on a machine busy with other work.
- While a worker is in a call, the program runs on one thread fewer. A
  program whose workers are all reading slow files runs its other fibers on
  the one worker that is kept free.
- Writing 300,000 lines to a `File` took 0.51s of processor time against
  Go's 0.57s. Reading 1.3GB in pieces of 2KB took about a third more than
  Go, and in pieces of 64KB up to a tenth more, all of it time in the
  system. ADR 0102 has a `File` read ahead, which makes small pieces
  quicker than Go's.
- Writes to a `File` go straight to the system, one call each. A program
  that writes many small pieces pays for each unless it asks the file to
  hold them back, which ADR 0102 adds along with reading a line at a time.
- `File.read` makes a new list each call, of `max` bytes whatever comes
  back, as `Conn.read` makes one.
- A program that loses a `File` without closing it leaks the descriptor;
  the collector does not close files.
- No permissions, modification times or sizes without reading, no links,
  no temporary files, and no walking a tree of directories.
- `copy` reads and writes in pieces; it does not use the system's faster
  ways to copy a file.
- `list_dir` reports a link as a file whatever it points to.
- The shared standard library's modules still get no plan. `ard/list` is
  not written to the ownership rules, and a program built without the
  collector that called it freed a value twice; ADR 0101 supplies such a
  program with one that is.
- `ard/fs` resolves on the native target only, as `ard/time` and `ard/net`
  do.

## Related

- ADR 0095: Adopt single-owner values for native programs without a collector
- ADR 0096: Run native fibers in parallel
- ADR 0097: Write the native target's standard modules in Ard
- ADR 0098: Wait for native sockets in a poller
- ADR 0101: Supply a copying list module without the collector
- ADR 0102: Read ahead and hold back writes in the native runtime
