---
title: ard/http
description: HTTP/1.1, as a server and as a client, and a client of https.
---

`ard/http` is part of the [native target](/advanced/native-target). It is
written in Ard over [`ard/net`](/stdlib/net), and over
[`ard/tls`](/stdlib/tls) for an address that begins `https://`.

## A server

A server is a function that is given a request and fills in a response.

```ard
use ard/http

fn handle(request: http::Request, response: &mut http::Response) {
  if request.path == "/hello" {
    response.headers.set("Content-Type", "text/plain")
    response.write_text("hello, {request.query}")
  } else {
    response.status = 404
  }
}

fn main() {
  http::serve(":8080", fn() {
    handle
  }).expect("a port to listen at")
}
```

Each connection has a fiber of its own, so a handler that waits holds up
only its own client. A connection is kept for the next request unless the
client asks otherwise.

| | |
|---|---|
| `http::serve(address, make)` | listens and answers until listening stops |
| `http::listen(address, max_body:)` | a server that is listening and has not begun to answer |
| `server.address()` | where it is listening, which tells the port when the address said `:0` |
| `server.serve(make)` | answers requests until the server is closed |
| `server.accept()` | waits for the next client and returns its connection; fails with `the socket is closed` once the server is closed, and for the moment when no file descriptor is left |
| `conn.serve(handler)` | answers that connection's requests until the client is done |
| `server.close()` | stops listening; requests being answered are finished |

### A handler for each connection

`serve` is given a function that makes a handler, and calls it once for
each connection. Fibers share no memory, so no two of them are given the
same function value: what a handler captures belongs to its connection.

```ard
// Counts the requests on one connection.
fn counting() fn(http::Request, &mut http::Response) {
  mut seen = 0
  fn(request: http::Request, response: &mut http::Response) {
    seen =+ 1
    response.write_text("{seen} on this connection")
  }
}

fn main() {
  http::serve(":8080", counting).expect("a port to listen at")
}
```

What every connection is to share goes in a
[`sync::Mutex`](/stdlib/sync) or on a channel, which are made to be
shared.

```ard
use ard/http
use ard/sync

fn main() {
  let hits = sync::Mutex::new(0)
  http::serve(":8080", fn() {
    fn(request: http::Request, response: &mut http::Response) {
      hits.use(fn(count) {
        count.* = count.* + 1
      })
      response.write_text("{hits.get()} in all")
    }
  }).expect("a port to listen at")
}
```

The function that makes handlers is called only by the fiber that called
`serve`.

A program that wants to start the fibers itself, to limit how many
connections it has at once or to stop on a request, accepts them.

```ard
use ard/async
use ard/http
use ard/time

fn main() {
  let server = http::listen(":8080").expect("a port to listen at")
  mut open = true
  while open {
    match server.accept() {
      ok(conn) => {
        async::start(fn() {
          conn.serve(fn(request: http::Request, response: &mut http::Response) {
            if request.path == "/stop" {
              server.close()
            }
            response.write_text("hello, {request.path}")
          })
        })
      },
      err(problem) => {
        match problem == "the socket is closed" {
          true => { open = false },
          // Out of descriptors for the moment, as a busy server may be.
          false => time::sleep(10 * time::millisecond),
        }
      },
    }
  }
}
```

A request's body is read whole before the handler is called. One larger
than `max_body`, ten mebibytes unless said, is refused with a 413.

### A request

| | |
|---|---|
| `method` | `GET`, `POST` and so on |
| `target` | what was asked for, `/search?q=ard` |
| `path`, `query` | its two parts, `/search` and `q=ard`, as they were sent |
| `headers` | the headers |
| `body` | the body, as bytes |
| `remote` | the client's address |

### A response

A handler sets `status`, which is 200 until it does, sets headers, and
writes the body.

| | |
|---|---|
| `response.write(bytes)`, `response.write_text(text)` | adds to the body |
| `response.flush()` | sends what has been written and keeps the response open |

Without `flush`, the whole response is sent when the handler returns, with
its length. The first `flush` sends the status and headers, and the body
then goes out a piece at a time, which is how a server sends events as
they happen:

```ard
fn events(request: http::Request, response: &mut http::Response) {
  response.headers.set("Content-Type", "text/event-stream")
  for n in 1..10 {
    response.write_text("data: {n}\n\n")
    if response.flush().is_err() {
      break   // the client has gone
    }
    time::sleep(time::second)
  }
}
```

## A client

```ard
let response = try http::get("https://example.com/")
io::print("{response.status} {response.text()}")

let created = try http::post("https://example.com/items", json::encode(item).bytes(), "application/json")
```

| | |
|---|---|
| `http::get(url, timeout:)` | asks for what is at an address |
| `http::post(url, body, content_type, timeout:)` | sends a body to one |
| `http::send(request, timeout:, redirects:)` | sends any request |
| `http::Request::new(method, url)` | a request to fill in and send |

A response has a `status`, `headers`, a `body` of bytes, and `text()` for
the body as text. `timeout` is the longest to wait to connect and then for
each part of the response, in nanoseconds as [`ard/time`](/stdlib/time)
counts them.

`get` and `post` follow a response that sends them on to another address
(301, 302, 303, 307 or 308 with a `Location`), up to ten times, and fail
when sent on once more. `send` returns such a response as it is, unless
`redirects` says how many to follow. A request that is sent on is sent as a
`GET` with no body, except after 307 and 308, which ask for the same
request again. Its `Authorization` and `Cookie` headers are left out when
the new address is at another host.

A request to an `https://` address that is sent on to an `http://` one
fails, and is not sent: what was asked in secret is not asked again in the
open.

An address is a host, and after it a path and a query. What follows a `#`
is not sent. An address with a space or a line's end in it, or with a name
to sign in with before an `@`, is refused.

### https

An address that begins `https://` is reached over TLS 1.3, or 1.2 with a
server that has nothing newer. The server has to show a certificate for the
host asked that one of the machine's trusted certificates vouches for, and
the request fails if it does not; nothing turns that off. Which
certificates are trusted, and what a server has to speak, is in
[`ard/tls`](/stdlib/tls).

```ard
match http::get("https://example.com/") {
  ok(response) => io::print(response.text()),
  err(problem) => io::print_error(problem),   // "tls: x509: the certificate is out of date"
}
```

A server is not served over TLS: `http::serve` speaks plain HTTP, and is
put behind something that speaks TLS for it.

## Queries and forms

A query, and a form sent as a body, write their values so that they hold no
`&`, `=` or space: `q=ard+lang&tag=a%2Fb`.

```ard
fn handle(request: http::Request, response: &mut http::Response) {
  let wanted = request.param("q").or("")        // "ard lang"
  for each in http::parse_query(request.query) {
    response.write_text("{each.name} is {each.value}\n")
  }
}

let found = try http::get("http://example.com/search?q={http::escape("ard & co")}")
```

| | |
|---|---|
| `request.param(name)` | the first value the query has under a name, decoded, or nothing |
| `http::parse_query(text)` | every `Param`, a `name` and a `value`, decoded and in order. For a form: `http::parse_query(Str::from(request.body))` |
| `http::escape(text)` | text written to be one part of a path or query: `a b/c` is `a%20b%2Fc` |
| `http::unescape(text)` | the other way. It fails for a `%` that two digits do not follow, and for bytes that are not UTF-8 |

`parse_query` reads a `+` as a space, as forms write one, and keeps a part
it cannot decode as it was written. `unescape` leaves a `+` alone, as is
right for a path. A request's `path` and `query` are as they were sent:
decode a part of the path with `unescape`.

## Headers

Names are the same whatever their case.

| | |
|---|---|
| `headers.get(name)` | the first value under a name, or nothing |
| `headers.values(name)` | every value under it |
| `headers.has(name)` | whether there is one |
| `headers.set(name, value)` | puts a value in place of any there |
| `headers.add(name, value)` | adds a value beside any there |
| `headers.remove(name)` | takes away every value under a name |

## Underneath

`http::serve` is made of parts that a program can use itself, to own the
loop: `http::Stream::new(conn, timeout)` keeps the bytes of a connection,
`http::read_request(stream, limit)` reads the next request from it, or
nothing when the client is done, and `http::finish(response, keep)` sends
a response. `http::Stream::over(reader)` keeps the bytes of anything that
is an [`io::Reader`](/stdlib/io), as a connection over TLS is.

## With the collector off

A server and a client both build and run with the collector off. No
function value is shared between fibers: each connection's handler is its
own, and is freed when the connection ends.
