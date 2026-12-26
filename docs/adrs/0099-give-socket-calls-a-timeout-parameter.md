# 0099: Give socket calls a timeout parameter

## Status

Proposed

## Context

Every call in `ard/net` waited for as long as the other end took (ADR
0093). A server could not give up on a peer that connected and said
nothing, short of a second fiber that slept and then closed the
connection, and a `dial` to a host that did not answer waited the system's
own minute or more.

Go puts a deadline on the connection, a moment after which its reads fail,
which a program moves forward before each call. Two other shapes were
weighed: a limit set on the connection and applied afresh to each call, and
a read as an arm of `select` beside `time::after`.

## Decision

The calls that may wait take the time they may wait as an optional
parameter:

```ard
conn.read(max: 1024, timeout: 5 * time::second)
conn.write(data: reply, timeout: time::second)
listener.accept(timeout: 100 * time::millisecond)
net::dial("example.com:80", timeout: 3 * time::second)
```

`timeout` is `Int?`, nanoseconds as `ard/time` counts them, and a nullable
parameter may be left out (ADR 0041), so `conn.read(1024)` is still a call
and still waits for as long as it takes. A call that has waited its time
fails with the error "timed out". A timeout of 0 fails at once unless the
call can be done without waiting.

The limit is part of the call it applies to. There is nothing set on the
connection to remember, and nothing for two fibers that share a connection
to disagree about.

### In the runtime

A fiber waiting for a socket is woken by whoever takes it from the place
it waits in: the poller with a report, or `close`. A wait with a limit adds
a timer that tries to take the fiber from the same place when its time
comes. Whichever takes it wakes it, and the other finds it gone.

A timer now sits on the stack of the fiber that waits for it, and the heap
of timers lets one be taken out from anywhere. A wait that ends before its
time takes its timer out, so timers do not pile up behind a busy
connection.

## Consequences

- A read that timed out took nothing: the connection is as it was and the
  next read finds what comes. A write that timed out may have sent part of
  its bytes, and nothing says how much, so the connection is fit only to be
  closed.
- The time is for the whole call. A `write` of a great deal has that long
  for all of it, and a `dial` that tries several addresses has that long
  for all of them.
- Looking up a host's name is not counted against a `dial`'s time, and
  neither is the time a call waits for another fiber's call on the same
  connection to finish.
- There is no deadline that spans several calls. A program that wants "the
  whole request within five seconds" works out what is left before each
  call.
- A `select` still cannot wait on a socket. A fiber that reads and sends
  on a channel does that.
- Files and the pipes of a started program take no timeout.

## Related

- ADR 0041: Use nullable parameter call sugar
- ADR 0091: Run native fibers in parallel
- ADR 0093: Wait for native sockets in a poller
