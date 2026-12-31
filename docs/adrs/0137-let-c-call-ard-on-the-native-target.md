# 0137: Let C Call Ard on the Native Target

## Status

Accepted

## Context

ADR 0136 gave the native target calls into C, and refused what needs C to
call Ard: `#export`, Ard functions passed as function pointers, and
`c::Handle`. The Go target has all three (ADR 0092), through cgo, whose
answers come from Go's runtime: goroutines run on threads, C runs on the
thread's own stack, a callback runs on the goroutine that called C, and the
main goroutine can be locked to the process's first thread.

The native runtime answers differently. Fibers have stacks of 1 MiB, which
C does not know about, and a worker thread runs many fibers. Three questions
were left open:

1. **Which thread runs `main`.** macOS user interfaces, and other libraries,
   answer only on the process's first thread. On the Go target a program
   locks `main` there in an `#init` function. The native target has no
   `runtime::LockOSThread`.
2. **Which stack C runs on.** C written for ordinary threads may use more
   than a fiber's stack, and when it calls back, Ard must run again on a
   stack the collector scans.
3. **How a callback reaches a fiber.** C may call back on the thread that
   called it, while a fiber waits for C, or on a thread it made, which no
   fiber is on.

## Decision

### Main keeps the first thread

A program that imports C runs `main` on the process's first thread, worker
0, and runs nothing else there. Other fibers run on the other workers, and
`ARD_THREADS=1` still starts a second, so a program that asks for one thread
gets one for its fibers. A program without C is scheduled as before.

This is done by binding: a fiber may be bound to a worker. A bound fiber
that is made ready is handed to its worker, which waits for it on a
condition variable of its own, and is never queued where another worker
could take it. `main` is bound to worker 0 for the whole program. Worker 0's
scheduler waits only for `main`, its own fibers go to the shared queue, and
it counts as waiting for the virtual clock, the deadlock check, and the
monitor that makes busy fibers give way, which skips it.

### C runs on the thread's stack

`ard_c_call` makes every call into C. It:

- marks the worker stopped for the collector, as ADR 0136's calls did, so
  the collector does not wait for C;
- copies the call's frame (its arguments and result) to the stack C runs
  on, which the collector does not scan, and copies it back after the worker
  is running again, so C writes nothing the collector may be reading;
- binds the fiber to the worker until C returns;
- for any fiber but `main`, switches to the worker thread's own stack with
  `ard_call_on`, an assembly routine for x86-64 and arm64, below where the
  worker's scheduler is suspended. Worker threads of a program that imports
  C get 8 MiB stacks, as a main thread usually has. `main` already runs on
  the process's stack, so its C stays there.

On Windows the thread's stack bounds are kept by the system, so there C
still runs on the fiber's stack, as before.

### A thread in C does not hold up the others

A fiber in C keeps its worker, but under cgo a goroutine in C does not keep
the processor that runs Go: another thread takes it. Without that, C that
waits for callbacks from threads it made, called from the only worker that
runs fibers (`ARD_THREADS=1`, or a machine with two cores), waits forever:
the callbacks' fibers have no worker to run on.

So in a program that imports C, the monitor that makes busy fibers give way
also starts another worker when fibers wait to run and every worker but
main's is held, at least one of them by a call into C. A program has room
for 64 such workers beyond those it wants. Workers it starts stay for the
rest of the program, idle when there is nothing for them. A worker held by a
callback that waits does not count toward starting one, so the deadlock
below is still reported.

### A callback runs on the fiber that called C

An export is a C function the program's C defines, with the C types
`ard_export.h` declares. It puts its arguments in a frame and calls
`ard_export_call`:

- **On a thread that runs Ard,** C was called by the fiber that thread is
  running. The callback runs on that fiber, back on its own stack below where
  it called C (`ard_call_on` again), with the worker running. The collector
  scans that stack from the callback down to where the fiber started, so the
  callback's frames and those that called C are both seen. A call into C
  that the callback makes starts on the thread's stack below the C that
  called back, so callbacks nest.
- **On a thread C made,** no fiber is there. A new fiber is started for the
  callback and queued for the other workers, and the C thread waits until it
  finishes. Such a thread could later be made a worker of its own, which
  changes no program.

An Ard function's address is the address of its export's C function, which
C may call through a function pointer.

The exports share C's one namespace with the runtime's functions, so an
export named like one of them, such as `ard_sleep`, is refused by name.

While a callback runs, the call into C that it came from does not count as
a call the program waits on, so a virtual clock moves for a callback that
sleeps.

### A callback that waits keeps its thread

A callback that parks (on a channel, a sleep, I/O) cannot let its worker run
other fibers: the thread's stack holds the C that called back, and must stay
as it is until the callback returns. So the fiber is bound to the worker,
the worker's queued fibers go to the shared queue, and the thread waits for
that fiber alone. Another fiber, on another worker, wakes it.

If every worker that runs fibers is held so, and no other fiber can run, the
program can never go on. While a worker is idle it is not: a thread C made
may yet call the program, and that worker would run the callback. The scheduler reports it as a deadlock that names
the callback:

```
panic: all fibers are asleep - deadlock! The callback ard_wait waits for
another fiber, and no worker is free to run one: a callback from C that
waits needs another worker free to wake it
```

With `ARD_THREADS=1` this happens to the first callback that waits on
another fiber. Each worker records the callback it is held in, so a later
change could start another worker instead of panicking.

A program that exports functions may be waiting for C to call it from a
thread of its own, so with exports, "every fiber is asleep" is not a
deadlock unless callbacks hold every worker.

### Handles

`c::handle(v)` puts `v` in a box and returns an address that stands for it.
The addresses come from address space reserved and never made usable, a
byte each, so no handle is ever a pointer C could mistake for memory, and a
deleted handle's address is never given out again. A table maps addresses to
boxes, and the collector marks every box in it. `value()` and `delete()` on a
handle that is not live panic, as on the Go target. The table also keeps
the name of the value's type, and `value()` and `delete()` panic on a handle
of another, which C may pass where an export takes a handle: the Go target
panics there too, on its type assertion. The native target's
`unsafe { ... }` does not catch a panic, so there it ends the program even
inside one, where the Go target gives an error.

With the collector, `value()` gives the value the handle holds, as on the
Go target: what a list's elements, a map and a closure's captures refer to
is shared with the handle, and a struct is copied.

### A handle owns its value without the collector

Without the collector, the handle owns its value (ADR 0095):

- `c::handle(own v)` takes the value. The ownership check treats `ard/c`'s
  `handle` as taking its argument, so a binding passed to it is moved, and
  a new value or a copy is given up.
- `value()` lends the value until the statement that calls it ends. It may
  be called (`h.value()(code)`), have a method called on it, or be passed to
  a parameter that borrows. Binding it, returning it, storing it, sending it
  or passing it to a parameter that takes it is an error that says to write
  `.copy()`. A value that copies implicitly, such as a `Str`, is copied as
  it is bound.
- `delete()` frees the value. The table counts the statements a handle's
  value is lent to: each `value()` takes a lend, and the end of its
  statement gives it back. A handle deleted while its value is lent is
  marked deleted, and its value is freed when the last lend is given back.
  Using or deleting a handle that is deleted, freed or not, panics.

A function is held as it is: called where it is lent, it is the one
closure, with the captures it owns. A closure given to `c::handle` outlives
the call that made it, as one that is returned does, so it owns what it
captured; it cannot capture a borrow.

A handle cannot hold a borrow or a view, or a value that holds one: a
pointer, a slice, a Maybe, list, map, tuple or union of one, or a type
parameter a call instantiates with one. A handle lasts until C deletes it,
which no loan of the program's can be held for, so it is refused as a
borrow stored in a collection, a channel or a field is. The way to give C
a context it hands back is to give the handle the state itself, and have
the export read it with `context.value()`. `value()` lends for reading:
`&mut h.value()` is refused, since the pointer would be to a copy of the
value's descriptor that shares its storage, and a change that grows or
replaces that storage would free what the handle still holds (`&mut` of
any value the statement does not own is refused alike). A C function given
`&mut h.value()` for a call may write the elements it points at, which
cannot grow or free Ard's storage. State an export changes lives in a
`mut` module binding, which the checker refuses to lend to a call that may
assign it.

A `for` loop over `h.value()`, or over a part of it, holds the lend until
the loop is done, however it is left: its header is one statement with the
loop, in the checker and the lowering alike (`air.WalkedUntil`). So is a
value made for the header that the loop reads in place.

Deleting a handle frees the box its value is kept in, whether or not the
value owns storage of its own.

A program that builds without the collector prints the same on every
target: what `value()` lends cannot be changed without a copy, there as
everywhere, and the copy is the program's own.

#### Why the lend is counted at run time

ADR 0095 can tie a borrow to the binding it came from, and a lend from a
handle could be tied to the handle so. But a handle is an address: it
copies freely, C holds it, and it comes back as a new value in an export's
parameter, or in another fiber. A `delete()` the checker cannot see then
frees a value that is still lent:

```ard
#export
fn on_close(context: c::Handle<[Str]>) {
  context.delete()
}

fn main() {
  let h = c::handle<[Str]>(["a"])
  let names = h.value()             // a borrow of h, as far as the checker sees
  lib::close(h)                     // C calls on_close(h)
  io::print(names.at(0).or(""))     // would read freed memory
}
```

The checker sees `lib::close(h)` read `h`. Only the table sees the
`delete()`, so it is the table that holds the value until it is no longer
lent. Holding a lend to its statement gives the table a place to give it
back that every path through a function reaches, as it frees a temporary
there. Binding the lend is refused, so that the end of a statement is the
end of every lend.

A panic while a value is lent ends the program, on the native target even
inside `unsafe { ... }`, so no later `delete()` sees a lend that was not
given back.

#### What was offered

- **A.** This decision: `c::handle(own v)`, `value()` lends for its
  statement, counted at run time, and a `delete()` meanwhile is put off.
  Chosen.
- **B.** The same, but a `delete()` while the value is lent panics.
- **C.** A scoped lend, `h.with(fn(v) { ... })`, as ADR 0112's `use`. The
  checker already keeps a closure parameter's borrow in its call, but it is
  not main's surface, and needs an addition to main's `ard/c` for both
  targets to mean the same.
- **D.** `take()` and `put(own v)`, moving the value out and back. No lends,
  but a callback that comes during a take, from another thread C made,
  panics.
- **E.** Only values fibers may share, so that `value()` hands out a shared
  one. Under ADR 0095 those are a channel and ADR 0112's mutex, neither of
  which can be `c::Handle`'s type argument in a signature, and a function
  cannot be one at all.
- **As first built:** a handle holds a copy and `value()` returns a copy.
  Sound, but it refuses functions, ADR 0092's own example, and loses changes
  to what a list, a map or a closure shares.

## The remaining overlap with the collector

A `&mut` argument keeps Go's meaning: C writes the Ard value in place, and
the frame copy does not copy what it points to. When that value is in
collected memory, C may write it while another worker's collector reads it.
The collector only reads, and a value C writes is a number, a struct of
numbers or a list's elements, never a pointer the collector must follow
(ADR 0092 does not let C hold one), so it reads either the old value or the
new one, and marks the same objects. The overlap is left as it is.

## Alternatives considered

- **Run C on the fiber's stack.** Simplest, but a C library written for
  threads of 8 MiB overflows a fiber's 1 MiB, and fiber stacks would have to
  grow for every program that imports C.
- **Let a callback that waits give up its thread.** Its C frames are on that
  thread's stack, so the worker could only run other fibers on top of them,
  and could not return to the C until they all left. A fiber that waits on
  another fiber that ran there would deadlock in a way the program cannot
  see.
- **Start a worker for each blocked callback,** as for a worker in C. This
  removes the deadlock with `ARD_THREADS=1`, at the cost of threads the
  program did not ask for. The state for it is kept, so it can replace the
  panic later.
- **Make a thread C made a worker for its callback.** It would need no new
  worker, but a worker whose thread C owns and may end at any time, which
  the collector and the scheduler would have to allow for.
- **Lock `main` with `#init` as on the Go target.** It needs a call the
  native runtime does not have, and a program would have to know which
  libraries need it. Keeping `main` on the first thread always costs one
  thread that waits.

## Consequences

- `#export`, function pointers to exports, and `c::Handle` work on the
  native target, with the collector and without it.
- Without the collector, a program uses what a handle lends in the
  statement that asks for it, or copies it.
- A program that imports C always has at least two workers, and `main` never
  moves. It may start more, up to 64, while its workers are in C.
- A call into C costs more than ADR 0136's did. On an Apple M3 Pro, a call
  to a C function that adds one went from 14 to 27 ns: about 5 for copying
  the frame, 1 to 2 for the switch to the thread's stack, and the rest for
  the bookkeeping that lets C call back.
- A callback that waits holds a worker until it returns.

## Related

- ADR 0092: Call C through `use c:`
- ADR 0132: Run native programs on Windows
- ADR 0136: Call C through `use c:` on the native target
