---
title: Native target
description: Build an Ard program to a native executable without the Go toolchain.
---

The native target compiles an Ard program to a native executable by way of C.
It needs a C compiler on the machine that builds, and nothing from Go.

The native target is experimental. It runs on macOS and Linux, on arm64 and
x86-64. Programs can also be built for Windows, which has never been run on
a real one: see [On Windows](#on-windows).

## Choosing the target

A project says what it is built for in `ard.toml`:

```toml
name = "server"
ard = ">= 0.13.0"
target = "native"
```

`ard run`, `ard build`, `ard check`, `ard test` and the editor then work for
the native target. A project with no `target`, or `target = "go"`, is built
for Go.

`--target` on `ard run` and `ard build` builds for the other target once:

```sh
ard run --target native main.ard
ard build --target native --release --out server main.ard
```

## Building for another system

`--platform` builds a program for a system other than the one doing the
build, named as `<os>/<arch>`:

```sh
ard build --release --platform linux/amd64 --out server main.ard
```

| Built for | Needs |
| --- | --- |
| `linux/amd64`, `linux/arm64` | [zig](https://ziglang.org/) on the `PATH`. The program has its C library inside it, and runs on any Linux of that processor |
| `darwin/amd64`, `darwin/arm64` | Nothing more on a Mac. Elsewhere, zig |
| `windows/amd64`, `windows/arm64` | zig. The program needs no library beside it. See [On Windows](#on-windows) |
| `freebsd`, `netbsd`, `openbsd`, `dragonfly` on `amd64` or `arm64` | A C compiler for that system, named by `CC` |

`CC`, when it is set, is the compiler that is run, and is taken to build
for the platform asked for: `CC=aarch64-linux-gnu-gcc ard build --platform
linux/arm64 ...`.

[`#platform`](/guide/platforms/) picks declarations by the platform being
built for.

## On Windows

A program for Windows is built on another system, with `--platform`. It is
meant to behave as it does everywhere else, apart from what Windows does not
have.

Do not rely on it. Nothing built for Windows has been run on Windows: the
tests are run under [Wine](https://www.winehq.org/), which is not the same
system and has faults of its own, and links, sockets at a path, and what a
console does could not be run even there. Expect to find what the tests
could not.

- **Paths.** A path is written with `/` or `\`, and may start at a drive:
  `C:/Users/me/notes.txt`. The paths a program is given back, by `fs::cwd`,
  `fs::abs` and `fs::temp_dir`, are written with `/`. A path is at most 260
  bytes.
- **Text.** Paths, arguments and the environment are UTF-8, as on every
  system, whatever code page the machine is set to. No line ending is
  changed in what a program reads or writes.
- **Permissions.** Windows keeps one: whether a file may be written. A
  file's `mode` is `0666`, or `0444` when it may not be, and `fs::set_mode`
  sets that and nothing else. A file's `owner` and `group` are 0.
- **Links.** `fs::link` needs Developer Mode to be on, or the program to be
  run by an administrator.
- **Programs.** `process::run` and `process::start` find a program as
  Windows does, with `.exe` added to a name that has no ending. A `.bat` or
  `.cmd` file is refused: run `cmd` with `/c` and the file instead, and
  mind that `cmd` reads its arguments by rules of its own.
- **Signals.** Windows sends none. `Child::kill` and `Child::stop` both end
  the program at once, and any other signal is refused.
  `process::wait_for_signal` is given `interrupt` for Ctrl+C and Ctrl+Break,
  and `terminate` when the console closes or the machine shuts down.
- **Sleeping.** A sleep shorter than the tick of the system's clock, about
  16 milliseconds, may take that long.

## What is different

The language is the same. What a program can import is not.

- **Go packages are not available.** `use go:` reaches only `fmt`, `strconv`
  and `strings`, which the native target stands in for with a few functions
  each. Go dependencies in `ard.toml` cannot be used.
- **The native modules take their place:** [`ard/io`](/stdlib/io/),
  [`ard/fs`](/stdlib/fs/), [`ard/net`](/stdlib/net/),
  [`ard/http`](/stdlib/http/), [`ard/tls`](/stdlib/tls/),
  [`ard/crypto`](/stdlib/crypto/), [`ard/encoding`](/stdlib/encoding/),
  [`ard/process`](/stdlib/process/), [`ard/time`](/stdlib/time/) and
  [`ard/env`](/stdlib/env/). These exist only on the native target.
- **The shared modules work on both:** `ard/async`, `ard/list`, `ard/map`
  and `ard/testing`.

```ard
use ard/io
use ard/time

fn main() {
  let start = time::now()
  io::print("hello from a native program")
  io::print("that took {time::since(start) / time::microsecond} microseconds")
}
```

## Concurrency

`async::start` starts a fiber, and channels and `select` work as they do on
the Go target. Fibers run in parallel on as many threads as the machine has
processors. Set `ARD_THREADS` to run a program on a different number:

```sh
ARD_THREADS=1 ./server
```

A call that waits, such as `time::sleep`, a read from a socket or a line of
input, makes only its own fiber wait. Nothing in a function's signature marks
it as one that may wait.

A fiber runs until it waits or ends. One that computes for long without
waiting is made to give way: when it has had its thread for some hundredths
of a second and other fibers are queued, it goes to the back of the queue at
the end of its next pass of a loop. So a program with more busy fibers than
threads still answers its connections and keeps its timers. A fiber gives
way only in a loop, and not while C code that called it is waiting for it
to return.

## Memory

A native program is garbage collected, and nothing about memory has to be
written in the program.

A project can turn the collector off:

```toml
target = "native"

[native]
collector = false
```

Every value then has one owner and is freed when its owner goes out of
scope, and the compiler checks the program against the rules that make that
safe. See [Memory without the collector](/advanced/ownership/).

## Calling C

[`use c:`](/advanced/c-interop/) works on the native target as it does on
the Go target. The same program is checked the same way on either: the native target reads the headers with
clang, where the Go target asks cgo, and the checker sees what cgo would
show it.

Reading headers needs clang or [zig](https://ziglang.org/). The C compiler
the program is built with is used when it is either; otherwise one is
looked for on the `PATH`. A program built with `--platform` has its headers
read for that platform, so `long` is an `Int32` in a build for Windows.

What works:

- `use c:ffi/<dir>` with `.c` sources, and `use c:<library>` with
  `headers`, `cflags`, `ldflags` and per-platform tables. `pkg_config` works
  in a build for the system doing it;
- calls whose parameters and results are numbers, `Bool`, `Str` for
  `char *`, `c::Pointer` and typed pointers;
- C structs, by value, returned, and through `&mut`;
- for a `T *`, a `&mut` of one value, a list copied for the call, or a
  `&mut` list C writes in place;
- enumerators, and macros for numbers and strings;
- `c::null`, `c::is_null`, `c::string`, `c::list` and `c::free`;
- `#export`, exported functions passed as function pointers, and
  `c::Handle`.

What a build refuses, and names:

- a struct C does not lay out as its fields in order, such as an
  over-aligned one, or one with a union field aligned more strictly than
  all its other fields. As on the Go target, a struct holds padding where C
  leaves room, and drops bitfields and the fields of a packed struct it
  cannot place;
- an export with the name of a function of the native runtime, such as
  `ard_sleep`;
- C++, Objective-C and assembly sources;
- `pkg_config` in a build for another system.

A C call keeps the fiber's thread until C returns, as a call through cgo
does, and runs on that thread's own stack rather than the fiber's. Other
fibers run on the other threads meanwhile, and the collector does not wait
for C. When every thread is in C and fibers are waiting, the program starts
another thread for them.

A program that imports C runs `main` on the process's first thread, and
nothing else there, so libraries that answer only on the main thread, such
as macOS user interfaces, work without setup. Such a program always has a
second thread for its other fibers, even with `ARD_THREADS=1`.

When C calls an exported function, the function runs on the fiber that
called C, or, when C calls from a thread it made, on a new fiber while that
thread waits. A callback that waits for another fiber keeps its thread
until it returns, since the C that called it is on that thread's stack. If
every thread is held so, the program stops with a deadlock that names the
callback. Each C import's sources are compiled with its own
flags, into objects that are kept like the program's, and compiled again
when any C file in the import's directory changes.

## Build times

A program is built as one C unit for each of its modules. The units are
compiled at the same time, and the object of each is kept, so the next build
compiles only the modules that changed. The runtime is compiled once.

A build writes the executable and little else. A unit's C goes straight to
the C compiler, and only when its object is not already kept.

Objects are kept under `~/.ard/cache/native/v2/objects`, or under
`ARD_CACHE_DIR` if that is set. The cache holds a few thousand and drops the
ones used longest ago. A build whose object is dropped while it is building
compiles that object again. `ARD_NATIVE_CACHE=off` compiles everything every
time.

A release build made with clang on macOS leaves optimizing to the linker,
which then sees every module and the runtime as one program. Elsewhere a
release build is a single unit.

A list or a map written out with constants in it is data in the program,
however long it is.

## Tests

`ard test` runs a native project's tests on the native target. `--filter` and
`--fail-fast` work as they do for Go. `--race` is the Go target's.

A native program cannot carry on from a panic, so a test that panics ends the
program the tests run in. `ard test` reports the test as panicked and starts
again from the next one. A test after a panic therefore does not see what the
tests before it left behind.

### Tests that wait

A test of a sleep, a retry or a time limit would take as long as the time it
tests. `testing::virtual_time()` makes the clock virtual for the rest of the
test that calls it:

```ard
use ard/net
use ard/testing
use ard/time

test fn a_dial_gives_up_after_its_time() Void!Str {
  testing::virtual_time()
  let start = time::now()
  let result = net::dial("10.255.255.1:81", timeout: 30 * time::second)
  try testing::assert(result.is_err(), "nothing answers there")
  testing::assert(time::since(start) >= 30 * time::second, "it waited its thirty seconds")
}
```

When the program has nothing to do but wait for a time, that time comes at
once, and `time::now` says it has gone by. This test takes a moment, and
finds that thirty seconds passed.

The clock stands still while the program waits for anything else: a file, a
line of input, a child process, or a socket with something to say. So it is
for tests whose waiting is all inside the program. A test that waits on
another program should keep the real clock, which every test has unless it
asks.

## What is missing

- Building on Windows. A program is built for Windows from another system.
- `unsafe::is_nil`, which asks about a state only Go's values have.
- An `unsafe { ... }` block that turns a panic into an error. On the native
  target a panic in one, such as using a deleted `c::Handle`, ends the
  program.
- TLS older than 1.2, and TLS as a server: [`ard/tls`](/stdlib/tls/) is a
  client of TLS 1.3 and 1.2.
