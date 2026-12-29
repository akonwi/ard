# TLS 1.3 in Ard

A TLS 1.3 client written in Ard for the native target (`tls13.ard`), built on
`ard/net` and the primitives in `crypto/`. It shows that a protocol like TLS
can be written in Ard, down to the record layer, the key schedule, the
ciphers and certificate checking.

Until Mbed TLS replaced them (ADR 0134), this was `ard/tls` and `crypto/` was
`ard/crypto`. None of it is part of the standard library, and nobody whose job
is breaking TLS or cryptography has reviewed it. For real connections use
`ard/tls`; for the primitives, `ard/crypto`.

`crypto/` holds:

- `chacha20`, `poly1305`, `aes` and `aead`: ChaCha20-Poly1305 and AES-GCM.
  `aes` looks up tables by key bytes, so its timing can leak the key.
- `sha2`, `hmac`, `hkdf`: hashes, tags and the key schedule's derivation.
- `x25519`: the key exchange.
- `modular`, `ecdsa`, `rsa`: signature checks for P-256, P-384, RSA PKCS #1
  v1.5 and RSA-PSS.
- `trust`: certificate chain checking, over the certificates
  `ard/crypto/x509` parses and the roots it loads.

What it does: TLS 1.3 only, with X25519 key exchange and ChaCha20-Poly1305 or
AES-GCM. It checks the server's certificate against the machine's trusted
roots, and refuses anything a TLS 1.3 server is not allowed to say.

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

`test/` checks the primitives in `crypto/` against the published test vectors
of the standards that define them (RFC 8439, FIPS 197, the GCM paper, FIPS
180-4, RFC 4231, RFC 5869, RFC 7748):

```sh
ard test .
```
