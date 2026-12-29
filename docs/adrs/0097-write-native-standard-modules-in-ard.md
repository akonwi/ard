# 0097: Write the native target's standard modules in Ard

## Status

Proposed

## Context

Ard's shared standard library is deliberately small (ADR 0034): programs
reach time, files and the network through Go packages with `use go:`. The
native target has no Go toolchain, so those imports do not resolve there.
Until now it answered three of them itself (`fmt`, `strconv`, `strings`),
under their Go names, so that existing programs could print and parse.

That does not extend to a real library. Go's packages bring Go's types with
them, such as a duration type with its own arithmetic and a time type with
dozens of methods, and copying those ties the native target to the ecosystem
it exists to do without. The library a native program uses should be Ard's
own.

A project targets Go or native, not both, so a native module does not have
to exist for the Go target on the day it is written.

## Decision

The native target's standard modules are `ard/` modules written in Ard and
shipped with the compiler, under `compiler/native/lib`. They are checked and
compiled like any other module of the program.

What a module cannot express in Ard it gets from the runtime: a small set of
functions the target implements and declares as `ard/rt`, which the modules
import with `use ard/rt`. Only the target's own modules can import it. To a
program `ard/rt` is an unknown module, under that spelling and as
`use go:ard/rt`, so the runtime's functions are reached through the modules
alone and can change without breaking programs.

A target hands its modules to the checker (`CheckOptions.TargetModules`).
An import of an `ard/` path is looked for there first and in the shared
standard library after, so a target can also replace a shared module with
its own.

### `ard/time`

The first module.

- A length of time is an `Int` that counts nanoseconds. The module names the
  units: `nanosecond`, `microsecond`, `millisecond`, `second`, `minute`,
  `hour`, so that `50 * time::millisecond` reads as what it is.
- `Time` is a point in time, a struct holding the system clock's reading and
  the reading of a clock that only moves forward. Differences between times
  are taken on the second, so they are right when the system clock is
  changed in between.
- `now()`, `since(start)`, `sleep(duration)` and `after(duration)`, which
  returns a channel that is sent the time once the duration has passed.
- A call that waits blocks its fiber and returns when it is done. Nothing in
  a signature marks a call as one that waits.

## Consequences

- `use ard/time` resolves on the native target only. On the Go target it is
  an unknown module until a Go-side version is written; programs there keep
  using `go:time`.
- Because a length of time is a plain `Int`, `time::sleep(50)` compiles and
  sleeps for 50 nanoseconds. The units are the guard against that, not the
  type checker.
- A runtime function is declared in the compiler, not in Ard source, so
  adding one means changing the compiler. Declarations without a body in the
  module itself would move that into Ard, at the cost of new syntax; that is
  left until more modules show how many such functions there are.
- The editor does not know a project is native, so it reports `ard/time` as
  an unknown module.
- `after` starts a fiber per call. A timer that sends on a channel without
  one is a later change to the runtime, not to the module's surface.

## Related

- ADR 0034: the standard library reset that left the shared library small
- ADR 0096: Run native fibers in parallel
- ADR 0098: Wait for native sockets in a poller, which adds `ard/net`
- ADR 0099: Make blocking file calls without stalling fibers, which adds
  `ard/fs`
