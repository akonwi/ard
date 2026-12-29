# 0134: Put ard/tls and ard/crypto over a vendored Mbed TLS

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

Decided by Akonwi on 2026-12-29: Mbed TLS is adopted behind `ard/tls`,
and all of `ard/crypto` moves onto it, so that the standard library has
one externally maintained implementation of its cryptography.

**`ard/tls` is a client of TLS 1.3 and 1.2 over Mbed TLS**, vendored as
C source in `compiler/native/mbedtls` from the signed release tarball,
which already includes the generated files. 4.1 is the long-term branch
(maintained until March 2029). The public API stays as it was, with one
addition, `conn.version`.

- **Ard does the I/O.** Mbed TLS reads from and writes to memory buffers
  and returns WANT_READ when it needs more input. Ard reads and writes the
  `net::Conn` with its own timeouts, so no call into C waits, and fibers
  wait on sockets in the poller as before (ADR 0096, 0098). The glue is
  `rt/mbedtls/`, reached through `ard/rt` functions, as the rest of the
  runtime is. `use c:` is not used: the native target does not read
  it, and a standard module's C belongs in the runtime, compiled through
  the object cache, not in each program's own.
- **Roots are read in Ard and checked in C.** `x509::system_roots` and
  `x509::roots` read the certificates and hand Mbed TLS their DER. Mbed
  TLS then builds and checks the chain, for a connection and for
  `x509::verify` alike.
- **TLS 1.2 is on**, limited to ECDHE with AEAD ciphers, with extended
  master secret and without renegotiation. Key exchange is X25519 or
  P-256/384/521.
- **`ard/crypto` is over Mbed TLS.** `sha2` is Mbed TLS's SHA-2; `hmac`,
  `hkdf`, `aead`, `x25519` and the checks of `ecdsa` and `rsa` signatures
  are PSA's, with a key imported for one call and destroyed after it;
  `hmac::equal` is `mbedtls_ct_memcmp`; and `x509::verify` is Mbed TLS's
  checking of a chain, with the profile, host and checks of the server's
  certificate a connection uses, so the two give the same answer for the
  same chain. The DER of keys, signatures and certificates is still read
  in Ard, strictly, and the policy on RSA keys stays in Ard. `rand` stays
  on the runtime's system source, which Mbed TLS takes its own random
  bytes from too (`MBEDTLS_PSA_CRYPTO_EXTERNAL_RNG`).
- **What Mbed TLS has no public equivalent for leaves.** `chacha20`,
  `poly1305` and `aes` on their own, and `modular`, the arithmetic the
  Ard signatures were written on, are no longer in the standard library;
  `aead` covers what the ciphers are for.
- **`sha2::Hasher` holds Mbed TLS's context as bytes.** A hasher is an Ard
  value, and nothing frees what C allocates for one, so each call gets
  the bytes, works on a context made from them, and gives the bytes back.
  The contexts and the functions over them are in Mbed TLS's private
  headers (`MBEDTLS_DECLARE_PRIVATE_IDENTIFIERS`): this is the one place
  the glue relies on one. `rt/mbedtls/hash.c` asserts at compile time that
  the contexts are the size the Ard value holds, so a release that changes
  them fails the build rather than corrupting a hash, and makes and
  duplicates a context only through `mbedtls_shaXXX_init`, `_starts` and
  `_clone`.
- **The time X.509 checks at is the caller's.** `MBEDTLS_PLATFORM_TIME_MACRO`
  is a function of the glue that gives the system's time, or the `now`
  `x509::verify` was given, pinned on the thread for that call alone.
- **Mbed TLS is built only into a program that uses it, and only as much
  as it uses.** Lowering marks a program with the part of Mbed TLS the
  runtime functions it calls need, and the build compiles that part's
  units through the object cache: once per compiler, set of flags and
  target, and only linked after that. The parts, each taking in those
  before it: hashing (the glue's `hash.c`, Mbed TLS's SHA-256 and SHA-512,
  and `platform_util.c`: four units), crypto (all of tf-psa-crypto),
  X.509 (Mbed TLS's certificates) and TLS (every unit). SHA-2 uses the
  processor's SHA instructions on 64-bit Arm.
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
  is not part of the standard library. It keeps the Ard primitives it is
  written on under `crypto/`, the chain search of the old `x509::verify`
  among them, with tests of its own against the standards' vectors
  (`TestTLS13ExampleTests`), so the standard library has one
  implementation and the example still shows the other.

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
  `ard/tls`; Wycheproof through every primitive, 7,412 cases with none
  failing; x509-limbo through `x509::verify`.
- **`x509::verify` is more lenient, which Akonwi accepted.** Of
  x509-limbo's 9,749 cases run, 847 now differ from what they want, where
  41 did for the Ard verifier, and each is named in `TestX509Limbo`: 42
  are taken that are to be refused (key identifiers, serial numbers,
  policies, the common name of a certificate without other names, what an
  intermediate is for), and 805 refused that are to be taken. 793 of those
  are chains through a certificate with critical name constraints, which
  Mbed TLS cannot read, so a server under one cannot be reached: Akonwi
  accepted that too, over checking such a chain in Ard. The rest are
  where its search takes the first
  issuer it finds and does not go back, wants the chain in the order a
  server sends it, or counts a self-issued certificate against a path
  length. The errors name the certificate at fault less often: Mbed TLS
  reports what was wrong, not where.
- Other changes to what callers see: `rsa::public_key` refuses keys over
  4096 bits or not a whole number of bytes, which PSA will not check with;
  `hkdf::expand` takes only a key as long as the digest, as `extract`
  makes, and it and `hkdf::derive` now give a result, with an error for
  such a key or for more bytes than a key gives, where they ended the
  program; and `x509::verify` looks for a certificate's issuer only after
  it in the chain.
- A program that only hashes (a `sha256sum`) builds as before and hashes
  faster. On Apple silicon, over 256 MiB, built with `--release`: 324 to
  1,600 MiB/s, binary 74,512 to 92,240 bytes, clean build about the same
  (0.55 s to 0.56–0.66 s). Without `--release`: 7 to 225 MiB/s.
