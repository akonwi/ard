# 0091: Run native fibers in parallel

## Status

Proposed

## Context

The native target ran every fiber on one OS thread. A fiber ran until it
blocked on a channel or returned, and the runtime needed no locks anywhere.
That made fiber switches and channel operations cheap, but a program that
split work across fibers used one processor, where the same program built
for the Go target uses all of them.

Ard's `async` and channel semantics come from the Go target, where fibers
already run in parallel. A native program that behaves differently from the
same source built for Go would be a difference in the language, not in the
backend.

How blocking input and output looks in the language is a standard library
decision that has not been made. The scheduler is the part of the runtime
that decision rests on, so it is settled first.

## Decision

Native fibers run in parallel by default, on as many OS threads as the
machine has processors. `ARD_THREADS` in the environment sets a different
number; `ARD_THREADS=1` gives the old behavior.

### Scheduler

Each thread is a worker with its own queue of fibers that are ready to run.
The queue, the rules for when an idle worker looks for work, and the rules
for waking a sleeping one follow Go's scheduler, because those rules are the
product of years of tuning against the same kind of program:

- A worker's queue is a fixed ring that other workers take half of without
  blocking its owner. A full ring spills into a queue all workers share.
- A fiber made ready goes on the queue of the worker that made it ready. An
  idle worker takes it from there, except that a lone fiber is left for a few
  microseconds: its worker is usually about to run it, as when two fibers
  hand a value back and forth.
- About half as many workers look for work as are busy. The rest sleep. A
  worker is woken only when nobody is looking, and counts as looking from the
  moment it is woken.
- The other threads are created when a program starts its first fiber, so a
  program with one fiber stays on one thread.

A fiber gives up its thread only when it blocks on a channel or returns.
Nothing preempts a fiber that does neither.

When every worker is asleep and no fiber is ready, the program stops with
the same deadlock message as before.

### Sleeping

A fiber that sleeps parks until its time comes, and its thread runs other
fibers meanwhile. One thread that runs no fibers waits for the earliest time
and makes that fiber ready. Workers are not given this job, because a
program whose workers are all busy would then wake nobody. A program with a
sleeping fiber is not deadlocked.

### Channels

A channel has its own lock. A fiber that must wait parks while still holding
it, and the lock is released by whatever runs next on that thread, once the
fiber's stack is no longer in use. No other worker can resume a fiber whose
stack is still running. A `select` locks its channels in address order.

### Memory

Each worker allocates from heap blocks that only it uses, so allocation
takes no lock. A lock guards what workers share: the table of blocks, large
objects, and the pool of blocks a collection leaves behind.

A collection stops every other worker first. A worker stops at a safepoint:
when it allocates, and at the end of every pass of a loop, where generated
code reads one flag. A worker in its scheduler counts as stopped. The
collector then marks and sweeps alone, as it did before.

With the collector off, a value is often freed on a different thread from
the one that allocated it. The freed slot is handed back to the block's
owner, which takes it when it next runs out.

## Consequences

- Programs that split work across fibers use every processor. A stress
  program with sixteen producers and six consumers runs in about 0.10s on
  four threads against 0.33s on one.
- Programs with one fiber pay for the safepoint in loops and for per-thread
  allocator state: about 5% on the two benchmarks that do little but
  allocate, and nothing measurable on the rest.
- A channel operation between two fibers costs more than it did on one
  thread, where it was a plain function call. The `channels` benchmark went
  from about 35ms to about 65ms, against 140ms for the Go target on the same
  machine.
- Starting very short fibers costs more too. The `spawn` benchmark, waves of
  a thousand fibers that each send one value, went from about 50ms to about
  200ms, against 150ms for the Go target.
- Collection is still done by one thread while the others wait, so the
  collector's share of a program's time does not shrink as threads are
  added.
- A fiber's stack is a mapping of its own, with at least one page touched.
  Fibers that are all blocked at once each hold one, and with several
  threads many more fibers get started before the first ones finish. The
  `fibers` benchmark, 100,000 fibers that all block on one channel, takes
  about four times as long as the Go target, which gives each goroutine a
  few kilobytes that grow.
- Shared state is now really shared. In a collected program, two fibers that
  write through pointers to the same value race, as they do on the Go
  target. With the collector off, the ownership rules (ADR 0090) already
  move a value sent over a channel to its receiver, but a fiber's closure
  can still capture a pointer to storage its parent keeps using. That needs
  a rule and is listed below.

## Open questions

- **Blocking input and output.** A call that waits blocks its fiber and
  returns when it is done, as it does on the Go target. A fiber waiting on a
  socket or a file must not hold a thread while it does. Sockets wait in a
  poller (ADR 0093), and sleeping is reachable as `time::sleep` in
  `ard/time` (ADR 0092). A call the poller cannot watch, such as reading a
  file, is made on the worker's thread when another worker stays free and
  on a spare thread otherwise (ADR 0094).
- **Preemption.** The safepoint at the end of a loop pass could also make a
  long-running fiber give way. Nothing asks it to yet.
- **What may cross into a fiber** when the collector is off.
- **Collecting in parallel**, so that the collector scales with the
  program.
- **Fiber stacks** that start small.

## Related

- ADR 0090: Adopt single-owner values for native programs without a collector
- ADR 0092: Write the native target's standard modules in Ard
- ADR 0093: Wait for native sockets in a poller
