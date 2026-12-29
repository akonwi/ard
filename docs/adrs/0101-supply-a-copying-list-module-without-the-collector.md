# 0101: Supply a copying list module without the collector

## Status

Proposed

## Context

`ard/list` is written once for every target. Its functions take items out
of a list they are lent and put them in a new one, so the two lists share
the items. With the collector that is what a program expects. Without it
every value has one owner (ADR 0095), both lists free the item, and the
program stops with "freed an object twice".

The ownership pass did not see this, because it skips the standard
library's modules (ADR 0099), and the module does not pass when it is
included.

Written with `.copy()`, the module follows the rules. But `.copy()` is a
real copy on every target: a Go-target program would pay for copies of
what it shares today, and could no longer use the functions on a list of
functions, pointers, trait values, `Any` or Go types, which have no copy.
Taking the list with `own` and moving the items out would avoid the copies
and change every signature for every program.

## Decision

A target may supply a module only to programs that turn the collector off.
The native target supplies `ard/list` that way: the same functions, with
each item that goes into a new list copied. It takes the place of the
shared module in such a program and nowhere else. A program with the
collector, on the native target or the Go target, has the shared module as
before.

The ownership pass covers the supplied module as it covers the target's
other modules.

`ard/map` needs nothing: its one function makes an empty map.

## Consequences

- A program without the collector can use `ard/list`, and gets the answers
  a program with the collector gets.
- In such a program `concat`, `drop`, `keep`, `find` and `partition` copy
  the items they return, and are refused for a list whose items cannot be
  copied. `map` returns what its function makes and copies nothing. That limit is the mode's own: a value with
  one owner cannot be in two lists.
- There are two sources of `ard/list` to keep in step. A test fails when
  they declare different functions, and a test program is run both ways
  and must print the same.
- A function that took its list with `own` could move items instead of
  copying them. That would be an addition to the module, for both modes.

## Related

- ADR 0095: Adopt single-owner values for native programs without a collector
- ADR 0097: Write the native target's standard modules in Ard
- ADR 0099: Make blocking file calls without stalling fibers
