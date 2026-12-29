# TLS 1.3 in Ard

A TLS 1.3 client written in Ard for the native target (`tls13.ard`), built on
`ard/crypto` and `ard/net`. It shows that a protocol like TLS can be written
in Ard, down to the record layer, the key schedule and certificate checking.

Until Mbed TLS replaced it (ADR 0134), this was `ard/tls`. It is not part of
the standard library, and nobody whose job is breaking TLS has reviewed it. For
real connections use `ard/tls`.

What it does: TLS 1.3 only, with X25519 key exchange and ChaCha20-Poly1305 or
AES-GCM. It checks the server's certificate against the machine's trusted
roots (`ard/crypto/x509`), and refuses anything a TLS 1.3 server is not
allowed to say.

What it doesn't do: TLS 1.2 or older, session resumption, or client
certificates.

## Run

```sh
ard run main.ard example.com
```

The client refuses a connection that ends without the server's `close_notify`,
because someone in between could have cut it short. Some servers, Google's
for example, close without sending one after `Connection: close`, and
`main.ard` reports that as a failure.

## Tests

`compiler/native/tls_raw_test.go` builds this project and runs the client
against a server written one message at a time. Each test has the server get
one thing wrong, then checks the error text the client gives and the alert
it sends.

```sh
cd compiler && go test ./native -run TestTLS13Example
```
