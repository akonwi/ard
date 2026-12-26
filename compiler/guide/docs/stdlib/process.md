---
title: ard/process
description: Ending the program, the signals sent to it, and the programs it runs, on the native target.
---

`ard/process` is part of the [native target](/advanced/native-target/).

## The program itself

### `exit(status: Int)`

Ends the program at once with a status, 0 for success. Fibers are not waited
for and nothing deferred runs.

### `wait_for_signal(signals: [Int]) Int!Str`

Waits until one of `signals` is sent to the program and returns which. From
the first call on, those signals no longer end the program: it is for the
program to do what they ask.

`process::interrupt` is what Ctrl-C sends, `process::terminate` is what
`kill` sends, and `process::hangup` means the terminal has gone.

```ard
use ard/async
use ard/io
use ard/process

fn main() {
  let stopping = Chan::new<Int>(1)
  async::start(fn() {
    let signal = process::wait_for_signal([process::interrupt, process::terminate]).expect("signals")
    stopping.send(signal)
  })
  io::print("running until asked to stop")
  stopping.recv()
  io::print("stopping")
}
```

## Running a program to its end

### `run(program: Str, arguments: [Str]) Output!Str`

Runs a program to its end and returns how it ended and what it wrote.
`program` is found as a shell finds it, and is given no input.

`Output` has `status: Int`, `stdout: [Byte]` and `stderr: [Byte]`. A program
that ran and failed is not a failure to run it: look at `status`, which is 0
for success. A program ended by a signal has 128 more than the signal's
number.

```ard
use ard/io
use ard/process

fn main() {
  let listing = process::run("ls", ["-l"]).expect("ls")
  io::print("ls ended with {listing.status}")
  io::write_bytes(listing.stdout).expect("output")
}
```

## A running program

### `start(program: Str, arguments: [Str]) Child!Str`

Starts a program and returns at once, with the program running.

A `Child` has `stdin`, `stdout` and `stderr`, each a
[`File`](/stdlib/fs/#open-files): write to `stdin` and read the other two as
any other file, a line or a piece at a time. Reading waits for the program
to write, and gives the end of the file once the program has closed its side
or ended.

```ard
use ard/io
use ard/process

fn main() {
  let sorter = process::start("sort", []).expect("sort")
  sorter.stdin.write_text("pear\napple\nfig\n").expect("write")
  sorter.stdin.close().expect("close")
  mut more = true
  while more {
    match sorter.stdout.read_line().expect("read") {
      line => io::print(line),
      _ => { more = false },
    }
  }
  io::print("sort ended with {sorter.wait().expect("wait")}")
}
```

- `wait() Int!Str` closes the program's input, waits for the program to end
  and returns its status. Its output files are closed then too, so read what
  is wanted of them first. A program can be waited for once.
- `stop() Void!Str` asks the program to end. It may take its time or refuse;
  `wait` says when it has.
- `kill() Void!Str` ends the program at once.
- `signal(number: Int) Void!Str` sends it any signal.

Every program started has to be waited for, or the system keeps it and its
files.

A program that writes more than a little to an output nobody reads waits for
a reader. Read both outputs if it may write a lot to both, or use `run`.

Writing to a program that has gone fails with an error.
