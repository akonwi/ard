---
title: ard/net
description: Connections over TCP, on the native target.
---

`ard/net` listens for and makes TCP connections. It is part of the
[native target](/advanced/native-target/).

An address is a host and a port: `"example.com:80"` or `"127.0.0.1:8080"`. A
host that is an IPv6 address is written in brackets, `"[::1]:8080"`.

```ard
use ard/async
use ard/io
use ard/net
use ard/time

fn answer(conn: net::Conn) {
  match conn.read(max: 1024, timeout: 5 * time::second) {
    ok(request) => {
      let _ = conn.write("you said: {Str::from(request)}".bytes())
    },
    err(e) => io::print_error("read: {e}"),
  }
  conn.close()
}

fn main() {
  let listener = net::listen(":8080").expect("listen")
  io::print("listening at {listener.address()}")
  mut open = true
  while open {
    match listener.accept() {
      ok(conn) => async::start(fn() {
        answer(conn)
      }),
      err(e) => { open = false },
    }
  }
}
```

A call that has to wait makes only its own fiber wait, so a server gives
each connection a fiber and writes it as straight-line code.

## Timeouts

The calls that may wait take the time they may wait as a last, optional
parameter, in nanoseconds as [`ard/time`](/stdlib/time/) counts them:

```ard
conn.read(max: 1024, timeout: 5 * time::second)
```

A call that has waited that long fails with the error `timed out`. Without a
timeout it waits for as long as it takes. A timeout of 0 fails at once unless
the call can be done without waiting.

The time is for the whole call. Looking up a host's name is not counted
against a `dial`'s time.

## Listening and connecting

### `listen(address: Str) Listener!Str`

Starts listening at `address`. Without a host, `":8080"`, it listens on every
address of the machine. With port 0 the system picks a free port, which
`Listener.address` then tells.

### `dial(address: Str, timeout: Int?) Conn!Str`

Connects to whatever is listening at `address`.

## `Listener`

- `accept(timeout: Int?) Conn!Str` waits for the next connection. It fails
  once the listener is closed, which is how a fiber waiting here is told to
  stop.
- `address() Str` is the address being listened at.
- `close()` stops listening. Connections already accepted stay open.

## `Conn`

- `read(max: Int, timeout: Int?) [Byte]!Str` waits until bytes have come in
  and returns them, at most `max`. It returns as soon as there are any, so
  often fewer than `max`. An empty list means the other end has finished
  sending. A read that timed out took nothing, and the connection is as it
  was.
- `write(data: [Byte], timeout: Int?) Void!Str` sends all of `data`. A write
  that timed out may have sent some of it, and nothing says how much: close
  the connection after one.
- `close()` ends the connection. A fiber waiting in `read` or `write` on it
  fails with `the socket is closed`, as does any call made on it afterwards.
- `local_address() Str` and `remote_address() Str` are the addresses of this
  end and the other.

A program that loses a `Listener` or `Conn` without closing it leaks it.
