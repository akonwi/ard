---
title: ard/net
description: Connections over TCP and between programs on one machine, and datagrams over UDP, on the native target.
---

`ard/net` listens for and makes connections, over TCP or at a path on the
machine, and sends and receives datagrams over UDP. It is part of the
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
      err(e) => {
        match e == "the socket is closed" {
          true => { open = false },
          // Out of descriptors for the moment, as a busy server may be.
          false => time::sleep(10 * time::millisecond),
        }
      },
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
  with `the socket is closed` once the listener is closed, which is how a
  fiber waiting here is told to stop. It also fails, for the moment, when the
  program has no file descriptors left for the connection, as a busy server
  may not: a server goes on listening, waits a little, and accepts again.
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
- `stream(timeout: Int?) Stream` is the connection as an
  [`io::Reader` and an `io::Writer`](/stdlib/io/#readers-and-writers), for
  what is written for those, such as `io::Buffered` to read it a line at a
  time. Each read and each write through it waits no longer than `timeout`.
  It is the same connection, and closing it is still `conn.close()`.

An address of this machine that reached the program through a listener on
both IPv4 and IPv6 reads as the IPv4 address it is: `127.0.0.1:52100`, not
`[::ffff:127.0.0.1]:52100`.

## Sockets at a path

Two programs on one machine can talk through a socket that is a file,
which is quicker than TCP and is kept from others by the file's
permissions. The connection is a `Conn` and the listener a `Listener`, as
over TCP.

### `listen_unix(path: Str) Listener!Str`

Starts listening at `path`, and makes the file. Nothing may be there
already. The file is removed when the listener is closed, so a program that
ends without closing it leaves the file behind, to be deleted before the
path is listened at again.

### `dial_unix(path: Str, timeout: Int?) Conn!Str`

Connects to whatever is listening at `path`.

`address` and `remote_address` give the path. The end that dialled has no
address of its own, and `local_address` is empty there. A path is at most
about a hundred bytes long; how many depends on the system.

## Datagrams

A datagram is a message of its own, sent to an address without a connection
being made first. It arrives whole or not at all, and nothing says which.
Datagrams may arrive in another order than they were sent in.

```ard
use ard/io
use ard/net
use ard/time

fn main() {
  let socket = net::bind_udp(":0").expect("bind")
  socket.send("ping".bytes(), to: "127.0.0.1:9000").expect("send")
  match socket.receive(max: 1500, timeout: time::second) {
    ok(got) => io::print("{Str::from(got.data)} from {got.from}"),
    err(e) => io::print_error("no answer: {e}"),
  }
  socket.close()
}
```

### `bind_udp(address: Str) UdpSocket!Str`

Opens a socket for datagrams at `address`. Without a host, `":9000"`, it
takes what is sent to any address of the machine. With port 0 the system
picks a free port, which is what a program that only sends asks for.

### `UdpSocket`

- `send(data: [Byte], to: Str, timeout: Int?) Void!Str` sends `data` as one
  datagram to the address `to`. It fails with `Message too long` when
  `data` is more than a datagram holds, which is a little under 65,536
  bytes. Much less than that, about 1,200 bytes, is what crosses the
  internet without being split up.
- `receive(max: Int, timeout: Int?) Datagram!Str` waits for the next
  datagram. One longer than `max` bytes is cut to that, and the rest of it
  is lost. A datagram may be empty.
- `address() Str` is the address the socket is at.
- `close()` closes the socket. A fiber waiting in `receive` on it fails, as
  does any call made on it afterwards.

### `Datagram`

- `data: [Byte]` is what was sent.
- `from: Str` is the address it came from, which is where an answer goes.

A host in `to` that is a name is looked up on each `send`. A socket bound
to an IPv4 address sends only to IPv4 addresses.

A program that loses a `Listener`, `Conn` or `UdpSocket` without closing it
leaks it.
