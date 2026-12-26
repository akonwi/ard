---
title: ard/io
description: The program's own input and output, on the native target.
---

`ard/io` reads the program's input and writes its output and error output.
It is part of the [native target](/advanced/native-target/).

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
