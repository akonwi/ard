# 0093: Run Setup Before `main` with `#init`

## Status

Accepted

## Context

Ard runs nothing that `main` does not reach. A module's top level holds only
declarations; a top-level `let` is initialized before `main`, but its
initializer is an expression, not a place for effects.

Some setup has to happen before `main` starts. AppKit and UIKit must run on
the process's first thread, and a program that hands that thread to the
platform's run loop, as nanotech's host does through `use c:` (ADR 0092),
needs its `main` to run there. Go promises that only through package
initialization. Its runtime pins the main goroutine to the first thread
while every package's `init` functions run, then releases it before calling
`main`:

```text
runtime.main                      on the first thread
  lockOSThread()
  run every package's init()      an init that calls runtime.LockOSThread()
                                  keeps the lock
  unlockOSThread()                releases the runtime's own lock
  main.main()                     still on the first thread only if an init
                                  locked it
```

Go's documentation for `LockOSThread` says so: "All init functions are run
on the startup thread. Calling LockOSThread from an init function will cause
the main function to be invoked on that startup thread." nanotech's Go host
does exactly this in `host_apple.go`. Calling `runtime::LockOSThread()` first
thing in an Ard `main` almost always works, since the goroutine has rarely
moved by then, but nothing promises it.

Registration, such as a module adding itself to a table another module
reads, has the same shape: it belongs to the module, not to every program's
`main`.

## Decision

A top-level function marked `#init` runs once, before `main`:

```ard
use go:runtime

#init
fn lock_main_thread() {
  runtime::LockOSThread()
}
```

- It takes no parameters and returns nothing. It cannot be generic, a test,
  or exported to C.
- It runs because its module is part of the program: any module reachable
  through `use` from the program's entry, or from a test, whether or not
  anything calls into it. A module may have several; they run in the order
  they are declared.
- Modules run their `#init` functions after the modules they import, and
  after their own top-level `let`s are initialized, as Go orders package
  initialization. The order between modules that do not import each other
  is unspecified.
- Ard code cannot call or refer to an `#init` function, and another module
  cannot import it. It runs exactly once.
- A module imported only for its `#init` functions is imported as `_`, as in
  Go: `use app/register as _`. Several imports may be named `_`, and the
  formatter, which removes imports nothing refers to, keeps them.
- `#platform` applies as to any declaration, so a module can lock the main
  thread on Apple platforms alone.

An `#init` function lowers to a Go `func init()` in its module's package that
calls it. The Go target imports every module that has one, so Go runs it,
as it already does for modules that export functions to C (ADR 0092).

The attribute, rather than a function named `init` as in Go, reserves no
name: existing Ard code has ordinary functions named `init` that take
arguments and are called explicitly. It also makes visible, at the
declaration, that the function runs on import.

## Consequences

- A library that wraps a platform's UI toolkit locks the main thread itself,
  and every program that imports it gets that, as with Go packages today.
  No program setting is needed.
- Importing a module can now have effects. `#init` functions should do only
  what has to happen before `main`.
- `#init` is a declaration attribute, like `#platform` (ADR 0082) and
  `#export` (ADR 0092).

## Alternatives considered

- **A program setting**, such as `main_thread = true` in `ard.toml`, for
  which the generated `main` package locks the thread. It solves only this
  case, and only the program's own `ard.toml` can set it, so a library that
  wraps AppKit cannot require it.
- **A setting on the C import** (`[c."ffi/host"]`), which follows the C that
  needs it into dependencies, but mixes a rule about threads into C flags
  and solves nothing else.
- **Go's `fn init()`**, recognized by name. It reserves a name existing
  code uses, and a function named `init` with parameters would be either an
  error or a trap.
