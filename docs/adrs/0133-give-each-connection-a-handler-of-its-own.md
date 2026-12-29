# 0133: Give each connection a handler of its own

## Status

Accepted

## Context

`http::serve(address, handler)` took one handler and gave each
connection a fiber that called it. A function value has one owner and is
not copied (ADR 0095), and a fiber takes what it captures, so in a
program without a collector the library itself did not build:

```text
error: `handler` cannot be moved: it belongs to the caller
```

No program with `collector = false` could serve HTTP.

Three ways to keep the signature were weighed:

- **Count a function value's owners**, so that every fiber holds the same
  one. What it captures would then be reached from several threads at
  once, which is the data race ADR 0095 rules out, unless a shared
  function were also forbidden to change what it captures: a second kind
  of function in the language, for one library's sake.
- **Fibers that end before the handler does**, so each could borrow it.
  A borrow does not stop two fibers calling it at once, so the same race
  is there.
- **One connection at a time**, which needs no sharing and gives up what
  a fiber for each connection is for.

Go gives one handler to every connection because it has a collector.
Rust's `hyper` does what is decided here: its `make_service_fn` made a
service for each connection, and since 1.0 the program accepts and calls
`serve_connection` with a service of that connection's own. Where Rust
does share a handler it is an `Arc<dyn Fn + Send + Sync>`, a counted
function with the restriction above written into its type.

## Decision

Nothing is shared, so nothing about function values changes.

- **`serve` takes what makes a handler**: `fn() fn(Request, &mut
  Response)`. It is called once for each connection, by the fiber that
  called `serve` and by no other, and the handler it returns moves into
  that connection's fiber.
- **`server.accept()` returns an `http::Conn`, and `conn.serve(handler)`
  answers its requests**, for a program that starts the fibers itself. A
  closure written inside the fiber, or a function called by name, is that
  fiber's own from the start.
- **What connections share is in a `sync::Mutex` or on a channel**, the
  two things made to be shared between fibers.

```ard
http::serve(":8080", fn() {
  handle
})
```

## Consequences

- A program that called `serve(address, handle)` writes
  `serve(address, fn() { handle })`, and until it does the checker says
  that `make` requires a `fn() fn(Request, &mut Response)`.
- A count a handler captures is a count for its connection. That was
  already so of anything a fiber captured; a handler now shows it.
- An HTTP server builds and runs with the collector off, and frees every
  handler when its connection ends.
- A program can now limit its connections or stop on a request without
  reading requests itself with `http::Stream`.
- A library that takes one function and calls it from many fibers still
  cannot be written without a collector. This decision is for `ard/http`;
  whether a function value may be copied is left for when something needs
  it.
