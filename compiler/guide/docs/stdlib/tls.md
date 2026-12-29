---
title: ard/tls
description: A client of TLS 1.3 and 1.2, over Mbed TLS.
---

`ard/tls` makes a connection that no one between the two ends can read or
change, to a server that has shown it is the one that was asked for. It is
a client of TLS 1.3 and 1.2, and is part of the
[native target](/advanced/native-target/).

Under it is [Mbed TLS](https://www.trustedfirmware.org/projects/mbed-tls/),
built into the program from source, so a build needs nothing more than a C
compiler, and a build for another system still works. Ard moves the bytes:
Mbed TLS is handed what comes off the connection and gives back what is to
go on it, so a connection waits for the network as any other does, with its
timeouts. A program that does not use TLS is built without it.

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
| `conn.version` | the version of TLS spoken: `"1.3"` or `"1.2"` |

A connection is an [`io::Reader`](/stdlib/io/) and an `io::Writer`, so
`io::read_all`, `io::copy` and `io::Buffered` work on it. Reading and
writing change what the connection keeps, so it is held through a pointer:
`let conn = &mut (try tls::dial(..))`.

**Close what is opened.** What Mbed TLS keeps for a connection is let go
when it is closed, or when the server ends it or a read or write fails, and
not otherwise, the collector included.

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

They are read in Ard, with [`ard/crypto/x509`](/stdlib/crypto/#certificates),
and checked against by Mbed TLS. On a Mac a certificate added to a keychain
since, and one marked there as not to be trusted, are not known of. On
Windows there is no such file, and `SSL_CERT_FILE` has to name one.

When the handshake fails, the error says why:

```text
tls: x509: the certificate is not for example.org
tls: x509: the certificate is out of date
tls: x509: nothing this machine trusts vouches for the certificate of example.com
tls: the server gave up, saying: no way of talking that both sides have
tls: what the server sent is not TLS
```

The common failures are worded so. The others are Mbed TLS's own words
after `tls: `.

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
Each is offered for TLS 1.3, and for TLS 1.2 with a key agreed by ECDHE and
signed with ECDSA or RSA.

```ard
use ard/crypto/aead

let conn = &mut (try tls::dial("example.com:443", ciphers: [aead::Cipher::aes_256_gcm]))
io::print("sealed with {conn.cipher}")
```

A key is agreed over X25519, P-256, P-384 or P-521.

## What it does not do

- **TLS 1.1 and older**, ciphers in blocks with a MAC after, and keys
  agreed with RSA.
- **A server.** There is no listening for TLS.
- **A certificate for the client.** A server that asks for one is told the
  client has none, and decides for itself whether to go on.
- **Picking a session up again.** Every connection does the whole
  handshake.
- **Renegotiating TLS 1.2.** A server that asks is not answered.
- **Changing keys in TLS 1.3.** Mbed TLS cannot, and a connection whose
  server changes its own fails. Few servers do.
- **Asking whether a certificate has been revoked.**

Mbed TLS reads a certificate less strictly than Go does: it does not read
limits on names unless they are marked critical, when it refuses the
certificate whole; it looks at what the server's own certificate is for,
not at what the ones that signed it are for; and it takes some things not
written as DER says. [`x509::verify`](/stdlib/crypto/#certificates) is the
same checking, and gives the same answer for the same chain.

## What it is held to

Beside its own tests, against Go's TLS, OpenSSL's and public servers,
`ard/tls` is run against the test runner of
[BoringSSL](https://boringssl.googlesource.com/boringssl/+/HEAD/ssl/test/README.md),
as Go's `crypto/tls` is. The runner plays a server that is right, or wrong
in one way, some thousands of times over, and says what is to come of each.

Most of its tests are of what is not done here, a server, a session picked
up again, a choice of version or curve, and those are left out. Of the 354
that are run, 242 pass, and 112 do not go as the runner says. Each is named
in the test, with why:

- 21 want a cipher or a version that is not offered.
- 48 are refused, as they are to be, with another alert than the one the
  test names. Mbed TLS sends an alert of the TLS 1.3 handshake before it
  seals with the handshake's keys, so the server cannot read it.
- 30 are of something Mbed TLS takes that BoringSSL refuses, such as an
  extension said twice, a ticket that is wrong, or a curve that was not
  offered.
- 13 are of what Mbed TLS does not do: changing keys, the cookie of a
  HelloRetryRequest, a handshake message over 16 KiB, a handshake in
  records of a byte or so, more than three empty records in a row, an
  answer to a server that asks to renegotiate, and the padding of a hello.

Passing these is not the same as being safe. What is relied on is Mbed TLS,
which is maintained, looked at by many, and fixed when something is found;
see the [releases of Mbed TLS](https://github.com/Mbed-TLS/mbedtls/releases)
for what has been. The version built in is named in the compiler's source,
in `compiler/native/mbedtls/VERSION`.
