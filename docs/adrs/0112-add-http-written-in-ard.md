# 0112: Add HTTP, written in Ard

## Status

Proposed

## Context

Programs written in Ard served and fetched over HTTP through Go's
`net/http`. The native target has no Go to call, so nothing built for it
could do either.

What those programs take from `net/http` is narrow. The web framework
among them has its own requests, responses, headers, routing and
middleware, written in Ard; it uses `net/http` to accept connections,
read requests, write responses, send a response a piece at a time for
server-sent events, limit the size of a body, and learn that a client has
gone. The others use a client to call APIs over `https://`.

The languages Ard draws on:

- Go: `net/http` in the standard library. A handler is
  `(ResponseWriter, *Request)`; TLS is built in.
- Zig: `std.http.Server` is given a connection the program accepted, and
  the program calls `receiveHead` and `respond`. `std.http.Client` has a
  TLS client written in Zig.
- Rust: none in the standard library. `hyper` has a handler take a
  request and return a response.
- Odin: none in its core library.

## Decision

`ard/http` is HTTP/1.1, server and client, written in Ard over `ard/net`,
on the native target.

### A handler is `fn(http::Request, &mut http::Response)`

It is given the request and fills in the response: `status`, `headers`,
and a body it writes to. That is Go's shape and the one the framework
already has. Writing into the response is what lets `response.flush()`
send what there is so far and keep going, which a handler that returned a
response could not do. Until a handler flushes, the response is sent whole
with its length; from the first flush it goes in chunks.

### Two layers

`http::serve(address, handler)` listens and gives each connection a fiber.
(ADR 0129 has it take what makes a handler, and adds a layer between
these two.)
Underneath it, `http::Stream`, `http::read_request` and `http::finish` are
public, so a program can accept connections itself, as Zig's server has
it.

### A request's body is read whole, up to a limit

Ten mebibytes unless the server is told otherwise; more is answered with
413. A body read a piece at a time waits for Ard to have a reader to read
from.

### A client sends a request and is given the response

`http::send(request, timeout:)`, with `http::get` and `http::post` for
the common two. One connection a request. It follows no redirects.

### What is left out

HTTP/2. TLS, which is to come for the client by binding a C library
through `use c:`; a server is expected to sit behind something that ends
TLS for it. Decoding of percent escapes in paths and queries, which are
given as they were sent. Cookies, forms and the rest of what a framework
adds.

## Consequences

- A program on the native target can serve and fetch over HTTP with
  nothing from Go.
- The Go target has no `ard/http`. The module is shaped so that it could
  be given one over `net/http`, which would let one program run on both.
- A server cannot be used with the collector off: its handler is shared by
  every connection's fiber, and the ownership rules cannot share a
  function. ADR 0129 gives each connection a handler of its own,
  and a server then can.
- A server that refuses a request reads past what the client is still
  sending, for up to half a second, before it closes. Closing with bytes
  unread has the system discard the refusal.

## Related

- ADR 0105: C imports, which TLS will come through
- ADR 0111: JSON, which most of what is served and fetched is
