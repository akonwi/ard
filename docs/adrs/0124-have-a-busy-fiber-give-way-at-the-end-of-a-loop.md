# 0124: Have a busy fiber give way at the end of a loop

## Status

Accepted

## Context

A native fiber ran until it waited (ADR 0091). A fiber that computed for
long kept its thread, and once every thread had such a fiber nothing else
ran: connections went unanswered, timers fired late, and a program
limited to one thread stopped altogether until the computation ended.
Nothing in a program says which loops are long, so this could not be left
to the programmer.

Go stopped goroutines only at function calls until 1.14, and has since
used a signal to stop one anywhere, which needs the compiler to describe
every instruction's registers to the collector. Erlang counts reductions
and stops a process when it has used its share. Cooperative runtimes
(Tokio, Zig's event loop) leave it to the program.

Generated code already reads one flag, `ard_poll`, at the end of each pass
of every loop, so that a loop that allocates nothing still stops for the
collector.

## Decision

The same read serves both. `ard_poll` holds two bits: one for the
collector, one for giving way.

- **A monitor thread** looks at the workers every 10 milliseconds. A
  worker that has not switched fibers since the last look, while fibers
  are queued anywhere, is asked to give way.
- **The fiber gives way at its next read of the flag**: it is put at the
  back of the shared queue, and its thread runs what was waiting. Fibers
  that all compute take turns of 10 to 20 milliseconds.
- **Only loops written in Ard give way.** The compiler also writes
  functions of its own, which compare, hash, copy and free values, and
  the runtime calls those in places where it holds on to what belongs to
  its thread. Their loops stop for the collector and for nothing else.
  Allocation is treated the same.
- **A fiber that C called does not give way** until it has returned to C,
  whose frames are on its stack and may count on the thread they were
  called on.
- **A request is dropped after one look** if it was not taken up, and made
  again at the next. While a request stands, every loop in the program
  calls into the runtime to see whether it is the one asked, so a fiber
  that never reads the flag, as in a long call into C, must not leave a
  request standing.
- **The monitor sleeps while no worker runs**, and is woken by the first
  that does. It is started with the program's second fiber. A program
  that waits for connections is not woken a hundred times a second.

No signals are used, so nothing changes for the collector: a fiber stops
only where it could already stop.

## Consequences

- A program with more busy fibers than threads keeps answering, with or
  without the collector.
- A fiber gets no shorter turn for having waited: one whose sleep is over
  joins the queue behind the busy ones, and may wait a turn for each.
- A fiber that computes with no loop, by recursion alone, still keeps its
  thread, and so does one inside a call to C.
- Code that was only correct because a fiber could not be interrupted
  between two waits is now wrong on one thread as it always was on two.
