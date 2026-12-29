---
title: ard/tls
description: A client of TLS 1.3, written in Ard.
---

`ard/tls` makes a connection that no one between the two ends can read or
change, to a server that has shown it is the one that was asked for. It is
a client of TLS 1.3, and is part of the
[native target](/advanced/native-target/).

It is written in Ard from the bottom up, on [`ard/crypto`](/stdlib/crypto/)
and [`ard/net`](/stdlib/net/). Nothing of the system's is used but its
random bytes and the certificates it trusts: there is no OpenSSL underneath.

```ard
use ard/io
use ard/tls

fn page() Str!Str {
  let conn = &mut (try tls::dial("example.com:443"))
  try conn.write("GET / HTTP/1.1\r\nHost: example.com\r\nConnection: close\r\n\r\n".bytes())
  let all = try io::read_all(conn)
  conn.close()
  Result::ok(Str::from(all))
}
```

For `https://` there is [`ard/http`](/stdlib/http/), which does this and
reads the response.

| | |
|---|---|
| `tls::dial(address, timeout:, roots:, protocols:, ciphers:)` | connects to a host and port, and does the handshake |
| `tls::client(conn, host, timeout:, roots:, protocols:, ciphers:)` | does the handshake over a connection there already is |
| `conn.read(max)` | waits for bytes and returns them, at most `max`; none means the server has finished |
| `conn.write(data)` | sends all of `data` |
| `conn.close()` | tells the server this side has finished, and ends the connection |
| `conn.protocol` | the protocol the server chose of those asked for, or `""` |
| `conn.cipher` | the cipher the connection is sealed with |

A connection is an [`io::Reader`](/stdlib/io/) and an `io::Writer`, so
`io::read_all`, `io::copy` and `io::Buffered` work on it. Reading and
writing change what the connection keeps, so it is held through a pointer:
`let conn = &mut (try tls::dial(..))`.

`timeout` is the longest to wait to connect and then for the server at any
one step, in nanoseconds as [`ard/time`](/stdlib/time/) counts them.

## The certificate

The handshake fails unless the server shows a certificate that

- is for the host that was asked, by one of the names or addresses it
  lists,
- holds today, and
- is signed by a certificate the machine trusts, or by one that is, through
  as many as the server shows.

Nothing turns this off. A program that is to trust a certificate the
machine does not, as a test does, or a company with a certificate of its
own, says which with `roots`:

```ard
use ard/crypto/x509
use ard/fs
use ard/tls

let roots = x509::roots(try fs::read("our-ca.pem"))
let conn = &mut (try tls::dial("internal.example:8443", roots: roots))
```

Without `roots`, the certificates trusted are

1. the file of PEM that the environment variable `SSL_CERT_FILE` names,
   when it is set;
2. on a Mac, the certificates the system came with;
3. elsewhere, the file the system keeps: `/etc/ssl/certs/ca-certificates.crt`,
   `/etc/pki/tls/certs/ca-bundle.crt`, `/etc/ssl/ca-bundle.pem`,
   `/etc/pki/ca-trust/extracted/pem/tls-ca-bundle.pem` or
   `/etc/ssl/cert.pem`.

On a Mac a certificate added to a keychain since, and one marked there as
not to be trusted, are not known of. On Windows there is no such file, and
`SSL_CERT_FILE` has to name one.

When the handshake fails, the error says why:

```text
tls: x509: the certificate is not for example.org
tls: x509: the certificate is out of date
tls: x509: nothing this machine trusts vouches for the certificate of example.com
tls: the server gave up, saying: no way of talking that both sides have; it may speak only a TLS older than 1.3, which is not spoken here
```

## The end of a connection

A server that is done says so before it closes, and `read` then returns no
bytes. A connection that ends without that fails:

```text
tls: the connection ended without the server saying it had finished
```

Someone between the two could have cut it short, and the bytes read so far
may not be all there were. Some servers close this way always. A program
that knows how much it was to be sent, as [`ard/http`](/stdlib/http/) knows
from a response's length, has no need to read to the end.

A read that fails, as when a record is not what the server sealed or the
server says something it may not, ends the connection: the server is told,
the connection is closed, and every read and write after fails the same
way. The one exception is a read that waited longer than `timeout`, which
took nothing, and can be tried again. A write that fails always ends the
connection, a wait that was too long included: nothing says how much of
what was written went.

## Protocols and ciphers

`protocols` names what the program can speak over the connection, for the
server to choose one, which `conn.protocol` then is:

```ard
let conn = &mut (try tls::dial("example.com:443", protocols: ["http/1.1"]))
```

`ciphers` says which ciphers to offer, the most wanted first. Left out, all
three are offered: ChaCha20-Poly1305, then AES-128-GCM, then AES-256-GCM.
ChaCha20-Poly1305 is first because here it takes the same time whatever
the key is, and AES does not; see [`ard/crypto`](/stdlib/crypto/#timing).

```ard
use ard/crypto/aead

let conn = &mut (try tls::dial("example.com:443", ciphers: [aead::Cipher::aes_256_gcm]))
io::print("sealed with {conn.cipher}")
```

## What it does not do

- **TLS 1.2 and older.** A server with nothing newer is refused. Most
  servers speak 1.3, and some that matter to a program may not.
- **A server.** There is no listening for TLS.
- **A certificate for the client.** A server that asks for one is told the
  client has none, and decides for itself whether to go on.
- **Picking a session up again.** Every connection does the whole
  handshake.
- **Any key exchange but X25519.** A server without it is refused; few
  are.
- **Asking whether a certificate has been revoked.**

A certificate is read strictly: one that says the same thing twice, has
more in it than there is to be, or writes a number another way than the
shortest, is not taken. A server's certificate has to be one for a server,
with a key that may sign, and so does each that vouches for it, where they
say what they are for.

The keys a connection is sealed with are changed for new ones when the
server asks, and after sixteen million records by either side without it.
That limit has not been reached in a test.

A server may ask for the hello again, with something of its own to be sent
back in it, and is given it. One that asks for another key exchange that
way is refused, as there is none.

## What it is held to

Beside its own tests, against Go's TLS, OpenSSL's and public servers,
`ard/tls` is run against the test runner of
[BoringSSL](https://boringssl.googlesource.com/boringssl/+/HEAD/ssl/test/README.md),
as Go's `crypto/tls` is. The runner plays a server that is right, or wrong
in one way, some thousands of times over, and says what is to come of each.

Most of its tests are of what is not done here, a server, an older TLS, a
session picked up again, and those are left out. About 160 are of a client
like this one, and pass. Thirty more are run and do not go as the runner
says:

- 22 want a cipher or a key exchange that is not offered.
- 4 are of tickets that are wrong, which the runner gives only to a client
  that says it can pick a session up.
- 2 are of answers to what a client never offered here.
- 1 is of a server that takes a name it was not given, and the runner is
  always given one.
- 1 is of a hello padded out to a length that servers of one make once
  needed, which is not done.

Where a test is of a server that is wrong, what is checked is that the
connection failed, and that the server was told what the runner says it is
to be told, where it says. Whether it failed for the reason the test is of
is not checked.

The parts under it are held to suites of their own; see
[`ard/crypto`](/stdlib/crypto/#what-it-is-held-to).

Passing these is not the same as being safe. `ard/tls` has not been looked
over by anyone whose work is to break such things, and should not be what
stands between an attacker and something that matters until it has.
