# 0100: Name a project's target in its manifest

## Status

Proposed

## Context

The native target was reached by a flag, `--target native`, on `ard run`
and `ard build`. Nothing else knew a project was built that way. `ard
check` and the language server checked every project for the Go target, so
a native program showed an unknown module at each import of `ard/io`,
`ard/fs`, `ard/net` and the rest (ADR 0092), and the flag had to be typed
on every run.

`ard.toml` already took a `target` key, which projects set to `"go"` and
nothing read.

## Decision

A project says what it is built for in `ard.toml`:

```toml
name = "server"
ard = ">= 0.13.0"
target = "native"
```

- `ard run`, `ard build`, `ard check`, `ard ownership` and the language
  server go by it. In a native project they find the native target's
  modules, and `use go:` names that target's stand-ins and not Go packages.
- `--target` on `run` and `build` is used over it.
- A project with no `target`, or `target = "go"`, is built for Go, as
  before. A file in no project is built for Go.
- `[native] collector = false` keeps its meaning and does not by itself
  name the target, except to `ard ownership`, which has always taken it to.

Two other ways were weighed. Taking any project with a `[native]` table to
be native needs no key, but a native project that keeps the collector would
write an empty table to say so. Accepting the native modules in every
project needs no setting at all, but a Go project that imported one would
pass the editor and fail only when built.

## Consequences

- A native project is edited without false errors, and run and built
  without a flag.
- `ard test` did not run on the native target when this was decided, and
  said so; ADR 0101 adds it.
- The language server does not apply the ownership rules to a project that
  turns the collector off; `ard ownership --check` and a build do.
- Any other value of `target` is still accepted and built for Go, as it
  was before the key meant anything.
- A project is built for one target. One that wants both keeps the code
  they share free of either target's modules and builds the other with the
  flag.

## Related

- ADR 0092: Write the native target's standard modules in Ard
- ADR 0096: Supply a copying list module without the collector
- ADR 0101: Run native tests in a program that is restarted after a panic
