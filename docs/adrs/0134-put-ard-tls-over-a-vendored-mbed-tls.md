# 0134: Put ard/tls over a vendored Mbed TLS

## Status

Accepted

## Context

`ard/tls` was a client of TLS 1.3 written in Ard, on `ard/crypto` and
`ard/net`. It ran against BoringSSL's test runner, x509-limbo and
Wycheproof, and passed 30 of 30 public sites. Nobody whose job is breaking
TLS had reviewed it. An independent review found nothing critical, but a
review is not an audit, and its AES used lookup tables, so its timing
depended on the key. The goal is production safety.

These options were considered:

- **Keep the Ard client** and have it audited. That is slow and expensive,
  and the cost comes back with every change.
- **Link the system's library** (OpenSSL, Secure Transport, SChannel).
  A plain build would then need development headers, every system would
  behave differently, and cross-building with zig (ADR 0129) would need
  each target's libraries.
- **Vendor a small TLS library as C source.** A build still needs only a
  C compiler, and cross-building keeps working. Mbed TLS is maintained,
  widely deployed and reviewed, licensed Apache-2.0 OR GPL-2.0-or-later,
  and written for platforms without a system TLS. BearSSL is smaller, but
  its last release was in 2018 and it has no TLS 1.3. BoringSSL makes no
  promise of a stable API and expects to be built with CMake.

A spike put Mbed TLS 4.1.2 under the existing `tls::client` signature, and
https through `ard/http` worked unchanged:

| | before | after |
|---|---|---|
| 30-site https probe (macOS, Linux, collector off) | 30/30 | 30/30, same statuses |
| CPU per connection to example.com | ~200 ms | ~27 ms |
| clean build of an https program (macOS) | 0.45 s | 1.1–1.5 s |
| unchanged and incremental builds | | no change |
| https binary, macOS / linux-amd64 / windows-amd64 | 0.83 / 8.1 / 2.9 MB | 1.17 / 10.4 / 4.6 MB |
| a program without TLS | | no change |
| BoGo: run / passed | 193 / 163 | 354 / 242 |

## Decision

**`ard/tls` is a client of TLS 1.3 and 1.2 over Mbed TLS**, vendored as
C source in `compiler/native/mbedtls` from the signed release tarball,
which already includes the generated files. 4.1 is the long-term branch
(maintained until March 2029). The public API stays as it was, with one
addition, `conn.version`.

- **Ard does the I/O.** Mbed TLS reads from and writes to memory buffers
  and returns WANT_READ when it needs more input. Ard reads and writes the
  `net::Conn` with its own timeouts, so no call into C waits, and fibers
  wait on sockets in the poller as before (ADR 0096, 0098). The glue is
  `rt/ard_mbedtls.c`, reached through `ard/rt` functions, as the rest of
  the runtime is. `use c:` is not used: the native target does not read
  it, and a standard module's C belongs in the runtime, compiled through
  the object cache, not in each program's own.
- **Roots are read in Ard and checked in C.** `x509::system_roots` and
  `x509::roots` read the certificates and hand Mbed TLS their DER. Mbed
  TLS then builds and checks the chain.
- **TLS 1.2 is on**, limited to ECDHE with AEAD ciphers, with extended
  master secret and without renegotiation. Key exchange is X25519 or
  P-256/384/521.
- **`ard/crypto/aead` is re-backed by Mbed TLS**, which removes the
  table-based AES. The hashes, HMAC, HKDF, X25519, the signature checks
  and `x509` (including `verify`) stay in Ard. They are constant-time, or
  operate only on public values, and limbo holds `x509` to a stricter
  standard than Mbed TLS's own verification.
- **Mbed TLS is built only into a program that uses it.** Lowering marks a
  program that calls an `ard_tls_` or `ard_aead_` runtime function, and
  the build compiles the 57 vendored units through the object cache: once
  per compiler, set of flags and target, and only linked after that.
- **Configuration is Ard's own** (`mbedtls/config/`): a client only, with
  no sockets, files or key storage of its own; pthread mutexes, because
  fibers run on several threads; and random bytes from the same system
  source the runtime uses. SHA-1 is enabled only so that a chain ending in
  an old root can be parsed; neither TLS nor the certificate profile
  accepts a SHA-1 signature.
- **Errors are worded the way Ard words them where it matters**: a
  certificate failure, an alert from the server, a reply that is not TLS,
  a connection cut short. Anything else is reported in Mbed TLS's own
  words after `tls: `.
- **Updates**: `scripts/vendor-mbedtls.sh VERSION SHA256` checks the
  tarball against the published checksum and keeps only what the
  configuration compiles on some supported system. A weekly workflow
  (`mbedtls-updates.yml`) fails when the branch has a newer release. A
  security release that affects the configuration ships in an Ard patch
  release.
- **The Ard client becomes an example** (`examples/tls13`), with the tests
  that check its strictness (`TestTLS13ExampleOfAServerThatIsWrong`). It
  is not part of the standard library.

## Consequences

- TLS is maintained by people whose job it is, and a fix reaches Ard
  programs when the vendored copy is updated and released.
- Mbed TLS accepts some things the Ard client refused. On certificates: it
  ignores non-critical name constraints and the extended key usage of
  intermediates, and it accepts some non-DER encodings. On handshakes: it
  accepts duplicate or unsolicited extensions, malformed tickets (it reads
  none), and unlimited warning alerts. Each case is named in `TestTLS` or
  in `bogoDiffers`.
- It also lacks some things the Ard client had: TLS 1.3 KeyUpdate (a
  server that changes its keys ends the connection), the cookie in a
  HelloRetryRequest, handshake messages over 16 KiB, and more than three
  empty records in a row. It sends TLS 1.3 handshake alerts before
  switching to handshake keys, so the server cannot read them.
- What Mbed TLS keeps for a connection is freed on `close`, when the
  server ends the connection, or when a read or write fails. The collector
  does not free it, so a program has to close what it opens. `ard/http`
  now does.
- The compiler binary grows by the 6.2 MB of vendored source it embeds.
  Builds for another system don't drop unused sections yet, which is where
  most of their size increase comes from.
- The conformance suites now test Mbed TLS behind Ard's glue: BoGo through
  `ard/tls`, Wycheproof through `aead`. `x509::verify` and limbo still test
  Ard's own code.
