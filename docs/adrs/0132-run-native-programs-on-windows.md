# 0132: Run native programs on Windows

## Status

Accepted

## Context

The native runtime is one C file written to the calls that macOS, Linux
and the BSDs share. Windows has few of them. The language, the checker
and the C that is emitted do not depend on the system, so what a program
needs to run on Windows is all in the runtime and in how a program is
built.

Four parts of the runtime rest on the system, and Windows does each
another way:

- **Fibers.** A fiber is switched to by a few instructions that save the
  registers a function must keep. Windows has functions keep more of
  them, and it keeps, for each thread, the bounds of the stack the thread
  is on, which it reads to grow the stack and to walk it.
- **Sockets.** The poller waits on kqueue or epoll for the system to say
  once that a socket became ready. Windows has neither.
- **Files, the console, arguments and the environment.** Windows names a
  file in UTF-16, and the C library's calls that take a `char *` read it
  in the code page the machine is set to.
- **Starting programs.** There is no `fork` or `posix_spawn`; a program is
  started from one line of text, which it takes apart itself.

## Decision

`--platform windows/amd64` and `windows/arm64` build a native program for
Windows, with zig, against MinGW's headers and the C library that is part
of Windows. Nothing else has to be installed, and the program needs no
library beside it.

What Windows lacks is in one header, `ard_win.h`, which the runtime
includes in place of the system's. It gives the runtime the calls it is
written to, under their own names, so the runtime reads the same for every
system wherever the systems agree. Where Windows does a thing another way
altogether, the runtime has a few lines of its own between `#ifdef`s.

- **Text is UTF-8 everywhere.** A path, an argument and a variable of the
  environment is turned into UTF-16 on the way to the system and back on
  the way out, and the arguments are read from the system and not from
  what `main` is given. Nothing depends on the machine's code page. A
  console is told that what it is written is UTF-8, until the program
  ends.
- **Bytes are bytes.** Every file, and the program's input and output, is
  opened so that no line ending is rewritten.
- **A path the runtime gives is written with `/`.** Windows takes either
  separator, so a path a program is given works however it is written,
  and a program that takes paths apart looks for one kind on every
  system. `fs::cwd`, `fs::abs` and `fs::temp_dir` return `C:/Users/...`.
- **An error says what it says elsewhere.** The system's own numbers, and
  its sockets', are turned into the nearest of `errno`'s, and the text of
  each is the one the other systems give: `No such file or directory`,
  `Connection refused`. One with no counterpart is said in the system's
  words.
- **A fiber's stack grows as Windows grows a thread's.** The room for a
  stack is set aside without being made usable, apart from its top, with
  a guard page below that. `ard_switch` saves and puts back the three
  bounds of the stack that the thread keeps, with the registers, so the
  system finds the guard page of the stack the fiber is on, on whichever
  thread resumes it, and makes the next part usable. Setting the whole
  megabyte aside as usable would count every fiber against the machine's
  memory whether it used the stack or not.
- **Sockets are watched with `WSAEventSelect`.** Each socket has an
  event, which the system sets when the socket has something to read, or
  can be written again after it could not: once for each time that comes
  to be so, which is what the poller is told by kqueue and epoll. A
  thread of the system's waits on the events and makes the fibers ready.
  The rest of the socket code is shared, over calls that leave their
  error in `errno`. An event, and the system's wait for it, belong to
  the place a socket is kept in and are used by every socket kept there
  after, so a socket costs nothing to watch but being told which event
  is its own, and no event is ever closed. A listener's connection is
  taken only once the system has reported one.
- **A program is started with `CreateProcessW`,** from a line on which
  each argument is quoted so that the program reads back what it was
  given. It is handed its three pipes and no other handle of the program
  that started it. A file of commands (`.bat`, `.cmd`) is refused: the
  shell that would run it reads the line by other rules, which no quoting
  meets for every argument.
- **Windows keeps one permission.** A file's mode is `0666`, or `0444`
  when it may not be written, and a directory's `0777`; `fs::set_mode`
  sets that one bit. Users and groups have no numbers, so a file's are 0
  and `env::user_name` knows nobody.
- **Windows sends no signals.** `Child::kill` and `Child::stop` end the
  program, which then ends with the status a shell gives for the signal;
  any other signal is refused. `process::wait_for_signal` is given
  Ctrl+C and Ctrl+Break as an interrupt, and the console closing or the
  machine shutting down as being asked to end.

### Tested

The runtime's tests build each of their programs for Windows and run
them under Wine when `ARD_WINDOWS_RUNNER` names something to run them
with (`scripts/wine-run.sh`). They pass for both processors: the programs
the native target is tested with everywhere, the ones that free their own
memory, and programs about what is Windows' own. The fibers' stacks were
seen to grow, and to be used again once grown, on arm64.

Not run anywhere: a real Windows. Under Wine these could not be run, and
are written to the documentation alone:

- symbolic links (`fs::link`, `fs::read_link`), which Wine does not make;
- sockets that are files, which Wine does not have;
- a console: the code page, and Ctrl+C;
- that a file marked read-only refuses to be written.

Wine for x86-64 was run under Rosetta, which cannot hand Wine a fault, so
the growing of a stack was run on arm64 only. The instructions that carry
the stack's bounds are run on both. Wine 10.0 for arm64 needed one of its
own instructions put right before a program with several threads could
exit under it; `scripts/wine-run.sh` says which.

Two things the runtime does are there because of Wine 10.0, and cost
little on Windows. Wine reports a connection that was taken before it got
round to reporting it, and after a report it says nothing more of a
listener until a connection is taken, so a listener that was asked for a
connection and had none was never heard from again: one run in a hundred
of a test of a server never ended. That is in Wine's source, and was made
to happen with a program in C that used nothing of the runtime. And
Wine's waiting thread can go on to wait on an event it was just told to
forget, taking whatever has been given the closed event's number since.
That is in Wine's source too, and is the likeliest reason that making a
socket failed in one run in seven hundred of the same test while each
socket still had an event of its own: it was not made to happen apart
from the runtime, and has not happened in nine thousand runs since.

## Consequences

- Windows is supported in hope and not in fact. Nobody working on Ard
  has a Windows machine, so what is here is what Wine let through, and
  the guide says not to rely on it. What breaks on a real Windows is to
  be put right when someone who has one says so.
- A native program is built for Windows from any machine with zig.
- The compiler itself does not yet build native programs when it runs on
  Windows without `CC` naming a compiler: it looks for `cc`.
- The system waits on at most 63 events with one thread, so a program
  that has had thousands of sockets open at once has dozens of threads
  waiting, and keeps them. Waiting
  on a completion port, as the system's own servers do, would take one.
  It needs calls that are not documented, and is left for when it is
  wanted.
- Windows wakes a sleeping thread on its clock's tick, about every 16
  milliseconds unless something asks for finer, so a short `time::sleep`
  may take that long.
- A path is at most 260 bytes, the system's old limit.
- A fiber that runs out of stack ends the program with the system's
  status for that, and says nothing. On arm64 that was seen under Wine,
  which first had to be able to find the top of a fiber's stack; on
  x86-64 it was not run.
- The switch between fibers has no record of how to walk back past it. A
  running fiber's stack ends at its entry, so the system never has to,
  but a debugger shown a fiber that is waiting sees no further than the
  switch.
- The switch does not carry how floating-point numbers are rounded, which
  Windows has a function keep, as it does not on any other system. Ard
  has no way to change it; code in C that did would change it for
  whichever fiber next ran on the thread.
- A write to a socket is given to the system 64 KiB at a time. Windows
  takes all of what it is handed while it holds nothing else, so a large
  write would otherwise never wait for the other end, nor time out.
