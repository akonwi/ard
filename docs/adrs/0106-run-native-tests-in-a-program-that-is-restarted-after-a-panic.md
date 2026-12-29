# 0106: Run native tests in a program that is restarted after a panic

## Status

Proposed

## Context

`ard test` built a Go program that calls each `test fn` and recovers from
one that panics, so the tests after it still run. A native project (ADR
0100) had no way to run its tests: its modules do not resolve for the Go
target, and a native program cannot carry on from a panic. A panic ends
the program.

## Decision

`ard test` in a native project builds one native program that holds every
test and runs them in order.

- The program is built as `ard run` builds one, with the test functions
  in place of `main`. A project that turns the collector off has its tests
  held to the ownership rules and built without the collector.
- The runtime's runner records each test in a file as it goes: that the
  test started, then that it passed or failed, how long it took, and the
  error it returned.
- A test that panics ends the program, which leaves "started" as its last
  record. `ard test` reports that test as panicked, with the message the
  panic printed, and starts the program again from the next test.
- `--filter` and `--fail-fast` mean what they do on the Go target, and the
  results are reported the same way. `--race` is refused.

Running every test in a process of its own was the other way to survive a
panic. It costs a process for each test where this costs one for each
panic.

## Consequences

- A test that deadlocks is reported as panicked, with the runtime's
  message that every fiber is asleep.
- A test that ends the program some other way, as with `process::exit`,
  is reported as panicked.
- What a test leaves behind stays for the tests after it in the same
  program: fibers still running, module-level values, open files. A panic
  wipes that slate, so a test may see a different world after one.
- The time a panicked test took is not known and is reported as nothing.
- What tests print appears as they run, apart from the line announcing a
  panic, which is reported with its test.
- Tests run one after another. There is no running them side by side.
- The test-watch screen starts `ard test` as before and has not been tried
  with a native project.

## Related

- ADR 0095: Adopt single-owner values for native programs without a collector
- ADR 0105: Name a project's target in its manifest
