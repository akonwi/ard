# 0106: Let a test ask for a virtual clock

## Status

Proposed

## Context

A test of code that waits takes as long as the wait. A test that a dial
gives up after thirty seconds takes thirty seconds, and so nobody writes
it with the real limit: the limit is made a parameter and the test passes
a short one, which tests something other than what ships.

The compiler's own native tests had this. Programs that slept, or gave a
socket a time limit, made up a large part of the forty-nine seconds the
suite took.

The languages Ard draws on answer it differently. Go has
`testing/synctest`: a test runs its body in a function, and the goroutines
started there share a fake clock that moves when all of them are blocked.
Rust has nothing in its standard library; Tokio's `time::pause()` is
called by a test and stops the runtime's clock, which then advances when
the runtime is idle. Zig and Odin have none, and a program that wants one
passes a clock to whatever needs the time.

## Decision

### A test opts in with a call

`testing::virtual_time()` makes the clock virtual for the rest of the test
that calls it. The next test has the real clock again. A test that does
not ask has the real clock.

A call, as in Tokio, and not a function that runs the body, as in Go. Go
needs the function because its clock belongs to a group of goroutines.
Ard's belongs to the program, and a program's tests run one at a time, so
there is nothing to scope: the test runner turns the clock back when the
test ends. A call also leaves the test's body where `try` works in it.

It is opt-in so that a test's clock is never a surprise. A test that waits
on another program wants real time, and should not have to say so.

### What the clock does

The clock is the real one plus a skew. The skew grows only when the whole
program is waiting and nothing but a timer can wake it:

- no worker has a fiber to run, and none is queued;
- no call that was moved off the workers, a read of a file or of input, a
  wait for a child, is still being made;
- the system holds no report for a socket that the runtime has not read.

Then the skew grows by the time left until the earliest timer. The wait is
over at once, and `time::now` says the time went by. Sleeps and the time
limits of socket calls (ADR 0099) are both timers, so both are covered.

While the program waits for anything else the clock stands still.

Before it moves the clock, the runtime watches for 200 microseconds of
real time for a fiber that is about to be woken. This covers the moment
between the system reporting a socket and the fiber being queued.

A test's duration is reported on the real clock.

### For a whole program

`ARD_VIRTUAL_TIME` in the environment gives a whole program a virtual
clock. The compiler's tests of the native target run their programs this
way. It is a tool for testing the runtime, and is not documented for
programs.

## Consequences

- A test of a time limit can use the limit the program really has.
- The native test suite takes about eight seconds, from forty-nine. The
  rest of that came from building in parts and running tests together.
- It is the native target's. The Go target's `ard/testing` has no
  `virtual_time`, and a project built for both cannot call it. Go's
  `synctest` would need the test's body in a function, which is the shape
  this decision turned down for native.
- The 200 microseconds are a margin and not a proof. A fiber that takes
  longer than that to be woken, by something that is none of the three
  things above, would find a time limit already past.
- A fiber left sleeping when its test ends wakes by the real clock.

## Related

- ADR 0099: Give socket calls a timeout parameter
- ADR 0101: Run native tests in a program that is restarted after a panic
