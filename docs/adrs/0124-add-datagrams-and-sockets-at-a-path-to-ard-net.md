# 0124: Add datagrams and sockets at a path to `ard/net`

## Status

Accepted

## Context

`ard/net` made and took TCP connections and nothing else (ADR 0098). Two
other kinds of socket are in everyday use: datagrams over UDP, which DNS,
service discovery, metrics and games are built on, and sockets that are
files, which is how a program talks to a daemon on its own machine
(Docker, a database, a language server, an agent).

Go has one `net.Dial(network, address)` for all of them, with the kind as
a string, and returns an interface a program casts to get at
`ReadFrom`/`WriteTo`. Rust has a type for each: `UdpSocket`,
`UnixListener`, `UnixStream`. Zig and Odin have a function for each kind.

## Decision

```ard
fn listen_unix(path: Str) Listener!Str
fn dial_unix(path: Str, timeout: Int?) Conn!Str

struct UdpSocket
struct Datagram { data: [Byte], from: Str }
fn bind_udp(address: Str) UdpSocket!Str
impl UdpSocket {
  fn send(data: [Byte], to: Str, timeout: Int?) Void!Str
  fn receive(max: Int, timeout: Int?) Datagram!Str
  fn address() Str
  fn close()
}
```

- **A socket at a path is a `Listener` and a `Conn`.** Once made, it is
  read, written, timed and closed as a TCP connection is, so code written
  for one serves the other. Only making it differs, so only that has
  functions of its own. Its address is its path.
- **The listener removes its file when it closes**, as Go's does. A file
  left behind makes the next `listen_unix` at the path fail, and every
  program would otherwise have to delete it. It does not delete what it
  finds there before listening: that file may belong to a program that is
  still running.
- **A datagram socket is a type of its own.** It has no connection, no
  other end and no end of stream, so `read`, `write` and `remote_address`
  would each need an exception. `receive` returns the sender with the
  bytes, in a struct, since an answer needs both.
- **`send` takes the address as text**, the form every other call takes
  and the form `Datagram.from` gives, so answering is
  `socket.send(reply, to: got.from)`. An address written in numbers is not
  looked up. There is no connected form of the socket yet.
- **An IPv4 address reads as one** when it came through a socket that
  takes both families: `127.0.0.1:52100`, not
  `[::ffff:127.0.0.1]:52100`. This holds for TCP too, where it was
  written the long way until now. An address a program is given back is
  one it can compare with what it wrote.
- **A UDP port is not shared.** A TCP listener may bind a port that was in
  use a moment ago; the same option on a datagram socket would let two
  programs bind one port and each get some of its datagrams.

## Consequences

- A program can speak to a daemon at a path and can speak UDP protocols.
- `ard/http` still dials and listens over TCP only.
- Broadcast, multicast, datagram sockets at a path, and passing
  descriptors between programs are not there.
- Sending to a host by name looks the name up on each `send`. A program
  that sends many should use the address a reply came from.
