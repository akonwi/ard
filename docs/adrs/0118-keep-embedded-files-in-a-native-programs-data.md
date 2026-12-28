# 0118: Keep embedded files in a native program's data

## Status

Accepted

## Context

`ard/embed` captures files while a program is checked and makes them part
of it (`embed::text`, `embed::bytes`, `embed::fs`). The checker and AIR do
the capturing for every target: a program carries its blobs and, for each
`embed::fs`, a set of paths that name blobs. The Go target hands these to
Go's `embed` and reads them through `io/fs`.

The native target refused any program that used the module. A command-line
tool with a help text, a server with its pages, and a program with a table
it would rather not parse out of a source literal all want it.

`ard/unsafe` on the native target had neither of the functions the module
has on the Go target. `unsafe::cast<T>` (ADR 0036) is the only
way to take a value back out of an `Any`, so on the native target an `Any`
could be printed and nothing else.

## Decision

### Embedded files

Each blob a program uses is a read-only array of bytes in the program's
data. Each set is a read-only table of entries, a path and the blob it
names, in order of path byte by byte.

- `embed::text` is a string whose bytes are the blob's. Nothing is copied
  or allocated.
- `embed::bytes` copies the blob into a new list, since a list can be
  written.
- `embed::FS` is the table, its length, and the directory of the set the
  filesystem looks from, as a piece of some entry's path. `sub` gives the
  same table with a longer directory. A filesystem holds nothing that was
  allocated, so it is copied and dropped like a number, with or without the
  collector.
- A file is found by halving the table. The entries under a directory lie
  together, so `read_dir` walks them once and sorts the names it found.
  `read_text` and the names in a listing are the program's own bytes.

Only the blobs and sets a program's code reaches are put in it.

The methods fail as they do on the Go target, in the same words: `open
missing: file does not exist`, `read public: is a directory`, `read ../x:
invalid argument`. A test builds one program for the native target and
compares all of what it prints with what the Go target printed for the
same program, which is recorded beside it.

Blobs are written into the generated C as string literals in pieces of 64
bytes. That is the form every C compiler takes, at the cost of a source
file a few times the size of what is embedded.

### `unsafe::cast`

The native target's `ard/unsafe` has `cast<T>(value: Any) T?` as well as
what it had. An `Any` names the type of what it holds by the address of
that type's description, so a cast compares addresses. A type is itself
and no other: an `Int8` is not an `Int`, and an enum is not a number.

The value is read where the `Any` keeps it and stays the `Any`'s. Without
the collector the ownership check treats a cast as it does `at` and `get`:
the value can be read in place, a message is copied where it is kept, and
keeping anything else that owns storage needs `.copy()`.

`unsafe::is_nil` is not there. It asks whether a Go value is nil, which no
value of a native program is.

## Consequences

- A native program that embeds files prints what the same program prints
  on the Go target, and runs with the files nowhere on the disk.
- A filesystem costs nothing to pass around, and reading text from it
  costs nothing but the lookup.
- A program that embeds a great deal has a large C source, which is slow
  to compile. Putting the bytes in an object file directly would avoid
  that and is left until it is needed.
- `embed::FS` is not an `io/fs.FS` on the native target, which has no Go
  to pass one to. A reader shared by files, sockets and embedded files is
  separate work.
