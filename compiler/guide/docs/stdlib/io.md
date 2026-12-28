---
title: ard/io
description: The program's own input and output, and readers and writers of bytes, on the native target.
---

`ard/io` reads the program's input and writes its output and error output.
It also has `Reader` and `Writer`, the traits of everything bytes are read
from and written to, and what works on any of them. It is part of the
[native target](/advanced/native-target/).

```ard
use ard/io

fn main() {
  io::print("What is your name?")
  match io::read_line().expect("input") {
    name => io::print("Hello, {name}!"),
    _ => io::print_error("no name given"),
  }
}
```

What is written goes out at once, one call at a time, so lines written by
several fibers do not mix. A fiber waiting for input does not hold up the
others.

## Writing

### `print(text: Str)`

Writes a line to the output. A failure to write is not reported.

### `print_error(text: Str)`

Writes a line to the error output.

### `write(text: Str) Void!Str`

Writes text to the output as it is, with no line ending added.

### `write_bytes(data: [Byte]) Void!Str`

Writes bytes to the output.

### `write_error(text: Str) Void!Str`

Writes text to the error output as it is.

### `buffer_output()`

Has what is written to the output from here on held back and sent a good
deal at a time: when there is enough of it, on `flush`, and when the program
ends. A program that prints many lines is much quicker this way. The error
output is never held back.

A program that is killed loses what was held back.

### `flush() Void!Str`

Sends out what the output holds back.

## Reading

### `read_line() Str?!Str`

Waits for the next line of the input and returns it without its line ending.
There is no value once the input has ended.

### `read(max: Int) [Byte]!Str`

Waits until some of the input has come and returns it, at most `max` bytes.
An empty list means the input has ended.

## Readers and writers

A file, a connection, the program's input and bytes in memory are all read
the same way: some bytes at a time until there are no more. `Reader` is the
trait of all of them and `Writer` the trait of what is written to, so a
function written for a `Reader` reads any of them.

```ard
trait Reader {
  fn mut read(max: Int) [Byte]!Str
}

trait Writer {
  fn mut write(data: [Byte]) Void!Str
}
```

`read` waits until some bytes have come and returns them, at most `max`. It
returns as soon as there are any, so often fewer than `max`. An empty list
means there are no more. `write` writes all of `data`.

| Type | `Reader` | `Writer` |
| --- | --- | --- |
| [`fs::File`](/stdlib/fs/), which the input and outputs of a [started program](/stdlib/process/) are too | Yes | Yes |
| `net::Stream`, from [`conn.stream()`](/stdlib/net/) | Yes | Yes |
| `io::Input`, from `io::input()` | Yes | |
| `io::Output`, from `io::output()` and `io::error_output()` | | Yes |
| `io::Buffer` | Yes | Yes |
| `io::Buffered` | Yes | |

Reading moves a reader on, so both methods are `fn mut`, and a function
that reads takes a `mut Reader`: pass it a `&mut` pointer.

```ard
use ard/fs
use ard/io

// How many lines there are to read.
fn count(from: mut io::Reader) Int!Str {
  mut lines = 0
  for b in try io::read_all(from) {
    if b == '\n' {
      lines =+ 1
    }
  }
  Result::ok(lines)
}

fn main() {
  mut file = fs::open("notes.txt").expect("open")
  io::print("{count(&mut file).expect("read")} lines in the file")
  io::print("{count(&mut io::input()).expect("read")} lines on the input")
  file.close().expect("close")
}
```

A type of the program's own is a `Reader` once it implements the trait:

```ard
struct Zeros {
  left: Int,
}

impl io::Reader for Zeros {
  fn mut read(max: Int) [Byte]!Str {
    let out: &mut [Byte] = &mut []
    while self.left > 0 and out.size() < max {
      out.push(0)
      self.left =- 1
    }
    Result::ok(out.*)
  }
}
```

### `read_all(from: mut Reader) [Byte]!Str`

Reads until there is no more and returns all of it.

### `copy(from: mut Reader, to: mut Writer) Int!Str`

Writes to `to` everything that comes from `from`, a piece at a time, and
returns how many bytes that was.

### `input() Input`, `output() Output`, `error_output() Output`

The program's input as a `Reader`, and its output and error output as
`Writer`s.

### `Buffer`

Bytes in memory. What is written to it is added at its end and reading
takes from its start, so it collects what something writes, and stands in
for a file where bytes are already at hand, as in a test.

- `Buffer::new() Buffer` is an empty one.
- `Buffer::from(own data: [Byte]) Buffer` holds `data`, to be read.
- `write_text(text: Str)` adds text.
- `size() Int` is how many bytes there are to read.
- `bytes() [Byte]` and `text() Str` are what there is to read, which stays
  there.

### `Buffered`

Reads a line, or an exact count of bytes, at a time from a reader that
gives bytes as they come.

```ard
let conn = try net::dial("example.com:7")
let lines = &mut io::Buffered::new(conn.stream(timeout: 5 * time::second))
try conn.write("hello\n".bytes())
let reply = try lines.read_line()
```

- `Buffered::new(own source: Reader) Buffered` reads from `source`, which
  it takes. A file or a connection is a handle, so the one given with
  `move file` can still be closed afterwards.
- `read_line() Str?!Str` reads on to the end of the line and returns it
  without its line ending. There is no value once there are no more lines.
  A line that is not text in UTF-8 fails, and the next call reads the line
  after it.
- `read_exact(count: Int) [Byte]!Str` reads exactly `count` bytes. It fails
  when there are fewer than that before the end, and those are left to be
  read.
- `read(max: Int) [Byte]!Str` makes it a `Reader` itself.

It asks its reader for a good deal at once and keeps what has not been
asked of it yet. It has then taken more from the reader than it has given,
so read through it alone from there on.
