---
title: ard/http
description: HTTP/1.1, as a server and as a client.
---

`ard/http` is part of the [native target](/advanced/native-target). It is
written in Ard over [`ard/net`](/stdlib/net).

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
  http::serve(":8080", handle).expect("a port to listen at")
}
```

Each connection has a fiber of its own, so a handler that waits holds up
only its own client. A connection is kept for the next request unless the
client asks otherwise.

| | |
|---|---|
| `http::serve(address, handler)` | listens and answers until listening stops |
| `http::listen(address, max_body:)` | a server that is listening and has not begun to answer |
| `server.address()` | where it is listening, which tells the port when the address said `:0` |
| `server.serve(handler)` | answers requests until the server is closed |
| `server.close()` | stops listening; requests being answered are finished |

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
let response = try http::get("http://example.com/")
io::print("{response.status} {response.text()}")

let created = try http::post("http://example.com/items", json::encode(item).bytes(), "application/json")
```

| | |
|---|---|
| `http::get(url, timeout:)` | asks for what is at an address |
| `http::post(url, body, content_type, timeout:)` | sends a body to one |
| `http::send(request, timeout:)` | sends any request |
| `http::Request::new(method, url)` | a request to fill in and send |

A response has a `status`, `headers`, a `body` of bytes, and `text()` for
the body as text. `timeout` is the longest to wait to connect and then for
each part of the response, in nanoseconds as [`ard/time`](/stdlib/time)
counts them.

A client does not follow redirects, and does not speak `https://` yet.

## Headers

Names are the same whatever their case.

| | |
|---|---|
| `headers.get(name)` | the first value under a name, or nothing |
| `headers.values(name)` | every value under it |
| `headers.has(name)` | whether there is one |
| `headers.set(name, value)` | puts a value in place of any there |
| `headers.add(name, value)` | adds a value beside any there |

## Underneath

`http::serve` is made of parts that a program can use itself, to own the
loop: `http::Stream::new(conn, timeout)` keeps the bytes of a connection,
`http::read_request(stream, limit)` reads the next request from it, or
nothing when the client is done, and `http::finish(response, keep)` sends
a response.

## With the collector off

A handler is shared by every connection's fiber, and the ownership rules
have no way to share a function yet, so a program built with the collector
off cannot run a server. The client is written to the rules, and has not
been run that way yet.
