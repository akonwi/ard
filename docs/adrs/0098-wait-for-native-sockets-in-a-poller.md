# 0098: Wait for native sockets in a poller

## Status

Proposed

## Context

Fibers run on a few threads (ADR 0096), and a fiber that waits must give its
thread to another. A fiber waiting for a connection or for bytes would
otherwise hold a thread for as long as the other end takes, and a server
with more idle connections than threads would stop.

The native target's library is Ard's own modules over a small set of runtime
functions (ADR 0097). Sockets are the second module, after `ard/time`.

## Decision

### The runtime

Every socket is non-blocking. A call that cannot go on parks its fiber. One
thread, the poller, runs no fibers: it waits for the system to report which
sockets can be read or written and makes the fibers waiting on them ready,
through the queue all workers share. The poller is started when the first
socket is opened.

- **Each change is reported once.** A socket is registered with the poller
  when it is opened and stays registered until it is closed. A fiber tries
  its call, and waits only when the system says there is nothing to do; a
  report that arrives before the fiber has parked is kept for it.
- **One reader and one writer at a time.** Since a report comes once however
  much there is to read, two fibers waiting for the same report could leave
  one of them waiting with data at hand. Fibers that read the same socket,
  or accept on the same listener, take turns; so do fibers that write it.
- **A socket is named by a handle, not its descriptor.** The system gives a
  closed descriptor's number to the next socket opened. A handle is a slot
  in a table and the slot's generation, so a handle to a closed socket is
  refused instead of reaching someone else's connection.
- **Closing ends calls that are waiting.** They fail with "the socket is
  closed", as does every later call with the handle. The descriptor is
  closed when the last call using it has returned. Closing a listener is how
  a fiber waiting in `accept` is told to stop.
- **A fiber waiting for a socket is not deadlocked.** It counts as a
  sleeping fiber does.
- **Looking up a host by name blocks its thread.** The system's resolver has
  no form that does not block. The thread is marked as stopped for the
  duration, so a collection does not wait for it, and other workers take the
  fibers queued behind it. A host given as numbers is not looked up.

The poller uses kqueue on macOS and the BSDs and epoll on Linux. What
differs between them is kept to a handful of functions: making the poller,
having it watch a socket, waiting for reports, and reading a report. Both
are asked to report each change once. On any other system every call
returns the error "sockets are not supported on this system yet".

Linux was first run after the rest of the target was written. Besides the
poller it showed that the collector missed the main function's own locals
where a compiler made the program's entry part of `main`; the program now
runs in a function that is never inlined there.

### `ard/net`

TCP only.

- `listen(address) Listener!Str` and `dial(address) Conn!Str`. An address is
  `host:port`, with an IPv6 host in brackets. `listen(":8080")` listens on
  every address of the machine, for IPv4 and IPv6; port 0 lets the system
  pick a port.
- `Listener`: `accept() Conn!Str`, `address() Str`, `close()`.
- `Conn`: `read(max) [Byte]!Str`, `write(data: [Byte]) Void!Str`,
  `close()`, `local_address() Str`, `remote_address() Str`.
- Data is carried as `[Byte]`. Text is turned into bytes with `.bytes()`
  and back with `Str::from`.
- `read` returns as soon as any bytes have arrived, at most `max`, and an
  empty list once the other end has finished sending. `write` returns when
  all of `data` is sent.
- Errors are the system's messages as `Str`.
- Nothing in a signature marks a call that waits (ADR 0097).

## Consequences

- A fiber per connection is the way to write a server, and an idle
  connection costs a parked fiber and no thread.
- An echo workload (64 connections, 256,000 round trips) took 1.52s against
  Go's 1.46s on all cores when the machine was otherwise quiet, and 1.7s to
  1.9s against Go's 1.3s when it was busy with other work: the runtime
  loses more than Go does when its threads compete for processors. On one
  thread it took 1.61s against 1.48s; there each wake-up goes from the
  poller thread to the worker, which Go avoids by polling from its
  scheduler.
- `read` makes a new list each call. A program moving large amounts of
  data would do better reading into a buffer it keeps; that is a later
  addition to the module.
- A read or write could not be given a time limit; ADR 0104 adds one as a
  parameter. A `select` cannot wait on a socket.
- Connections that arrive faster than they are accepted wait in the
  system's queue (128 on macOS) and are reset beyond it. On one thread, a
  burst of fibers that all dial at once runs before the accepting fiber
  does.
- A program that loses its `Listener` or `Conn` without closing it leaks the
  descriptor; the collector does not close sockets.
- No UDP, Unix sockets or TLS.
- The poller and the timer thread are two threads. They can become one that
  waits in the poller with a time limit.

## Related

- ADR 0096: Run native fibers in parallel
- ADR 0097: Write the native target's standard modules in Ard
- ADR 0104: Give socket calls a timeout parameter
