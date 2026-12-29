# 0125: Read and write bytes through two traits

## Status

Accepted

## Context

A native program reads bytes from a file, a connection, its own input and
the output of a program it started. Each had a `read(max)` of its own, and
nothing said they were the same. So nothing could be written once for all
of them: `ard/http` has a type of its own that reads a connection a line at
a time, and the tools written in Ard have a function that reads everything
with one loop for the input and a copy of it for a file. Code that reads
could not be tested without a file on disk.

Go has `io.Reader` and `io.Writer`, one method each, and builds
`bufio`, `io.Copy` and `io.ReadAll` on them. Rust has `Read` and `Write`,
whose methods take `&mut self`. Zig passes a reader as a value with a
function inside.

## Decision

`ard/io` declares the two traits, and what is built on them:

```ard
trait Reader {
  fn mut read(max: Int) [Byte]!Str
}

trait Writer {
  fn mut write(data: [Byte]) Void!Str
}

fn read_all(from: mut Reader) [Byte]!Str
fn copy(from: mut Reader, to: mut Writer) Int!Str
fn input() Input              // a Reader
fn output() Output            // a Writer
fn error_output() Output
struct Buffer                 // bytes in memory: a Reader and a Writer
struct Buffered               // lines and exact counts from any Reader
```

`fs::File` implements both, and so do the pipes of a started program,
which are files. `net::Conn` gives a `net::Stream` that implements both.

- **`read` is the method the types already had.** Some bytes, at most
  `max`, as soon as there are any, and an empty list at the end. A file's
  `read` and `write` moved into the trait's implementation unchanged, so
  no call to them changes.
- **The methods are `fn mut`.** Reading moves a reader on. For a file that
  is the system's business and the `File` value does not change, but for
  bytes in memory, or a reader that keeps what it read ahead, it is the
  value itself that changes. A trait without `mut` could be implemented
  only by handles. An implementation that changes nothing, as a file's,
  may still leave `mut` out (ADR 0065).
- **A function that reads borrows the reader**: `from: mut Reader`, given
  a `&mut` pointer. The caller keeps the reader and sees how far it was
  read.
- **A type that reads for as long as it lives owns its reader**:
  `Buffered::new(own source: Reader)`. Without the collector a borrowed
  reader cannot be kept in a struct, and one design has to serve both. A
  file or connection is a handle and is copied in, so the caller's own is
  still there to close.
- **A connection is not a `Reader` itself.** Its `read` takes the time it
  may wait as a parameter (ADR 0104), which a trait's method has no place
  for. `conn.stream(timeout: ...)` is a value that holds the connection
  and the time, and passes the time to every call.
- **`Buffered.read_line` is `File.read_line`**: the line without its
  ending, no value at the end, and a failure for a line that is not UTF-8.

Two things in the compiler were needed. The native backend could not call
a `fn mut` method of a trait value kept in a field; it can now. And
without the collector, `&mut Value{}` given where a `mut Trait` is wanted
was never freed.

## Consequences

- A function that takes a `mut io::Reader` reads a file, the input, a
  connection or a test's bytes.
- A program reads a connection a line at a time without writing the
  buffering.
- `ard/http` still has its own buffering, and `ard/json` and `ard/decode`
  still take text that is all in memory. Both are shared with the Go
  target, which has no `ard/io`.
- Reading through a trait value costs a call through a table for each
  `read`. `File.read_line` stays the quicker way to read a file by lines.
- There is no `Seeker` or `Closer` trait, and no writer that holds back
  what it is given; a file and the output each have their own.
