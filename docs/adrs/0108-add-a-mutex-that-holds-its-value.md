# 0108: Add a mutex that holds its value

## Status

Proposed

## Context

Fibers on the native target run in parallel (ADR 0091), and there was no
way for two of them to share a value they both change. Channels pass
values between fibers; nothing guarded one in place. Ard programs on the
Go target import Go's `sync.Mutex` for this, 37 times across the programs
that were counted.

The languages Ard draws on divide in two:

- Go and Odin have a lock that stands beside the data. `mu.Lock()`,
  change the data, `mu.Unlock()`. Nothing ties the lock to what it guards:
  forgetting to lock, or to unlock on an early way out, compiles.
- Rust and Zig put the data inside the lock. Rust's `Mutex<T>` gives the
  value only through a guard that unlocks when it goes; Zig's convention
  is the same with `defer`.

## Decision

### The value is inside the mutex

`sync::Mutex::new(value)` makes a mutex around a value. The value can be
reached only through the mutex:

- `with(fn(&mut T))` runs a function with the value, which it may change;
- `get()` returns a copy;
- `set(value)` replaces it.

There is no lock to forget and no unlock to miss. The value is held for
exactly the length of the function given to `with`.

This is the shape that fits a program built without the collector
(ADR 0090), where the compiler already says who may change a value. A
lock beside the data would leave the data shared between fibers with
nothing in the rules to say so.

### `with` returns nothing

A method cannot introduce a type parameter of its own, so `with` cannot
return whatever its function returns. A value is taken out with `get`, or
through a binding the function captured.

### It is written in Ard, over a channel

A mutex is a struct holding a channel with room for one value, and the
value is in the channel. `with` receives it, runs the function on it, and
sends it back. A second fiber that wants the value waits on the channel,
as it would on a lock.

This needs nothing new from any target: it is in the standard library
every target shares. It also satisfies the ownership rules as written,
where a lock around a shared cell would not, since a struct cannot hold a
borrow. The value moves out of the channel and back, and is never in two
places.

Measured on the native target, taking and giving back the value costs
about 20 nanoseconds with no other fiber wanting it and 50 with eight
fibers taking turns.

## Consequences

- Code written with a lock beside its data has to be reshaped to move the
  data inside. It is not a renaming.
- The function given to `with` must not use the same mutex: it would wait
  for the value it holds. The runtime reports a program in which every
  fiber is waiting.
- There is no lock for many readers at once, no `try` that gives up, and
  no condition to wait on. Each can be added when a program needs it.
- A dedicated lock in the runtime would be faster than a channel. The
  interface would not change.

## Related

- ADR 0090: Adopt single-owner values for native programs without a collector
- ADR 0091: Run native fibers in parallel
