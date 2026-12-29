---
title: ard/crypto
description: Hashes, ciphers, key exchange, signatures and certificates.
---

The modules under `ard/crypto` are part of the
[native target](/advanced/native-target/). The cryptography under them is
[Mbed TLS](https://www.trustedfirmware.org/projects/mbed-tls/)'s, built
into a program from source, as [`ard/tls`](/stdlib/tls/) is; `rand` asks
the system. What is read before it gets there, the DER of keys,
signatures and certificates, and the certificates a machine trusts, is
read in Ard. A program is built with only as much of Mbed TLS as it uses:
one that only hashes gets Mbed TLS's SHA-2 and nothing more.

| | |
|---|---|
| [`ard/crypto/rand`](#random-bytes) | bytes that cannot be guessed |
| [`ard/crypto/sha2`](#hashes) | SHA-256, SHA-384 and SHA-512 |
| [`ard/crypto/hmac`](#tags-and-keys) | a tag that only who holds a key can make |
| [`ard/crypto/hkdf`](#tags-and-keys) | keys made from a secret |
| [`ard/crypto/aead`](#sealing-a-message) | ChaCha20-Poly1305 and AES-GCM |
| [`ard/crypto/x25519`](#sharing-a-secret) | two sides coming to share a secret |
| [`ard/crypto/rsa`](#signatures), [`ard/crypto/ecdsa`](#signatures) | signatures checked |
| [`ard/crypto/x509`](#certificates) | certificates read and checked |

ChaCha20, Poly1305 and AES on their own are not here, only in the
ciphers `aead` builds of them: Mbed TLS gives no reviewed way to use them
apart. The TLS 1.3 client written in Ard,
[`examples/tls13`](https://github.com/akonwi/ard/tree/main/examples/tls13),
keeps the Ard versions of these and of the rest of `ard/crypto`, with
their tests.

Bytes are written as text, and read back, with
[`ard/encoding`](/stdlib/encoding/).

## Random bytes

```ard
use ard/crypto/rand

let key = rand::bytes(32)
```

The bytes come from the system's own source, which is what keys and nonces
are to be made from. A system that has none to give ends the program.

## Hashes

```ard
use ard/crypto/sha2
use ard/encoding/hex

let digest = sha2::sha256("abc".bytes())
io::print(hex::encode(digest))   // ba7816bf8f01cfea...
```

| | |
|---|---|
| `sha2::sha256(data)`, `sha384`, `sha512` | the digest of some bytes |
| `sha2::Hash::sha256`, `sha384`, `sha512` | one of the hashes, for what is told which to use |
| `hash.sum(data)` | the digest of some bytes |
| `hash.size()`, `hash.block()` | the bytes in a digest, and in what the hash takes in at a time |
| `hash.new()` | a hasher that nothing has been written to |
| `hasher.write(data)` | takes more of what is being hashed |
| `hasher.sum()` | the digest of all that has been written |

What comes a piece at a time is written to a hasher, which is held through
a pointer since writing changes it. `sum` leaves the hasher as it was, so
more may be written and the sum taken again:

```ard
let hasher = &mut sha2::Hash::sha256.new()
hasher.write(first)
let so_far = hasher.sum()
hasher.write(second)
let all = hasher.sum()
```

The hashes use the processor's own instructions for SHA-2 where there are
any, as on 64-bit Arm.

## Tags and keys

`hmac::sum(hash, key, message)` is a tag for a message that only one who
holds the key can make. Two tags are compared with `hmac::equal(a, b)`,
which takes the same time wherever they differ; `==` stops at the first
byte that does, and how long it took tells someone guessing a tag how much
of it they have right.

```ard
use ard/crypto/hmac
use ard/crypto/sha2

let tag = hmac::sum(sha2::Hash::sha256, key, message)
if hmac::equal(tag, received) {
  // the message is from who holds the key, and is as it was sent
}
```

`ard/crypto/hkdf` makes keys from a secret that is not fit to be one as it
is, such as what a key exchange gives:

| | |
|---|---|
| `hkdf::derive(hash, secret, salt, info, size)` | `size` bytes from a secret |
| `hkdf::extract(hash, salt, secret)` | a key of the hash's size from a secret |
| `hkdf::expand(hash, key, info, size)` | `size` bytes from such a key |

`info` says what the bytes are for, so that keys for two uses are not the
same key. The key `expand` takes is one `extract` made, as long as the
hash's digest; one of another length ends the program, as asking for more
than 255 digests' worth does.

## Sealing a message

`ard/crypto/aead` keeps a message secret and tells whether it was changed.

```ard
use ard/crypto/aead
use ard/crypto/rand

let key = aead::Cipher::chacha20_poly1305.key(rand::bytes(32))
let sealed = key.seal(nonce, "the message".bytes(), "what goes with it".bytes())
let message = try key.open(nonce, sealed, "what goes with it".bytes())
```

| | |
|---|---|
| `aead::Cipher::chacha20_poly1305`, `aes_128_gcm`, `aes_256_gcm` | the ciphers |
| `cipher.key_size()` | how long its key is: 32 bytes, or 16 for `aes_128_gcm` |
| `cipher.key(bytes)` | a key made ready |
| `key.seal(nonce, message, extra)` | the message made secret, with a tag of 16 bytes after it |
| `key.open(nonce, sealed, extra)` | the message, or a failure |

`extra` is sent in the open and is covered by the tag, so that a message
cannot be moved to go with something else; it may be empty. `open` fails,
and gives nothing of the message, when the key, the nonce, the extra or any
bit of what was sealed is not what it was.

**A nonce is 12 bytes and is used once with a key.** A count of the
messages sealed serves. Two messages sealed with one key and one nonce
give each other away, and give away what makes the tags.

Mbed TLS uses the processor's own AES instructions where there are any,
and takes the same time whatever the key is where there are not.

## Sharing a secret

Two sides who have never met come to share a secret over a line anyone may
listen to. Each makes a key and sends the other its public half:

```ard
use ard/crypto/rand
use ard/crypto/x25519

let mine = rand::bytes(32)
send(x25519::public_key(mine))
let secret = try x25519::shared(mine, theirs)
```

What is shared goes through `hkdf` before it is used as a key. `shared`
fails for a public half that gives the same answer whatever the key, which
one who wants to know the secret might send.

## Signatures

`ard/crypto/rsa` and `ard/crypto/ecdsa` check that a signature over a
digest is the work of whoever holds the private half of a public key. They
do not sign.

```ard
use ard/crypto/ecdsa
use ard/crypto/rsa
use ard/crypto/sha2

let digest = sha2::sha256(message)

let key = try rsa::public_key(der)
key.verify(sha2::Hash::sha256, digest, signature)       // PKCS #1 v1.5
key.verify_pss(sha2::Hash::sha256, digest, signature)   // PSS

ecdsa::verify(ecdsa::Curve::p256, point, digest, signature)
```

An RSA key is the DER a certificate holds, a modulus and an exponent, of
1024 to 4096 bits and a whole number of bytes, which are the keys Mbed TLS
checks with; `public_key` refuses another. A key on a curve is a point as
certificates write it, a byte of 4 and the two coordinates, on P-256 or
P-384, and its signature is the DER of two numbers. The DER is read
strictly, in Ard, before Mbed TLS checks the signature.

## Certificates

`ard/crypto/x509` reads certificates and checks a chain of them against
the ones a machine trusts, which is what [`ard/tls`](/stdlib/tls/) does
with what a server shows.

```ard
use ard/crypto/x509
use ard/encoding/pem
use ard/time

let roots = try x509::system_roots()
let chain: &mut [x509::Certificate] = &mut []
for block in pem::decode(text) {
  chain.push(try x509::parse(block.bytes))
}
try x509::verify(chain.*, roots, "example.com", time::now().unix())
```

| | |
|---|---|
| `x509::parse(der)` | a certificate from its bytes |
| `x509::verify(chain, roots, host, now)` | checks the first of a chain, through the others |
| `x509::system_roots()` | the certificates this machine trusts |
| `x509::roots(text)` | the certificates in a text of PEM, as ones to trust |
| `certificate.name`, `names`, `not_before`, `not_after` | who it is for and when it holds |
| `certificate.matches(host)` | whether it is for a host |
| `certificate.signed_by(other)` | whether another's key signed it |

`verify` checks that the first certificate is for the host; that it holds
at `now`; that it may be a server's and its key may sign; and that one of
`roots` signed it, or signed one of the chain that did, each of those in
date and allowed to sign. The checking is Mbed TLS's, the same `ard/tls`
does of what a server shows, so the two give the same answer for the same
chain. The rest of the chain is looked through in the order a server
sends it: the one that signed a certificate is looked for after it.

Which certificates `system_roots` gives is in
[`ard/tls`](/stdlib/tls/#the-certificate).

Mbed TLS checks less than the browsers have agreed to:

- A certificate may limit which names those below it are for (name
  constraints). Mbed TLS does not keep such limits. It passes over one that
  does not say it has to be understood, and cannot read a certificate that
  says it does, as RFC 5280 has it: no chain through such a certificate is
  trusted.
- A certificate that lists no names it is for is taken for the name it has
  in common. Where it lists names, the common name is not compared with
  them.
- It takes the first certificate it finds that signed one, and does not go
  back to try another when that way ends short of a trusted one.
- Key identifiers, serial numbers, policies, and what a certificate between
  is for are not asked about.
- Whether a certificate has been revoked is not asked.

`verify` is held to [x509-limbo](https://x509-limbo.com/), the cases Go's
own `crypto/x509` is held to. Of the 9,749 cases run, 847 go otherwise
than they are to, and each is named in the test with why: 42 are taken
that are to be refused, and 805 refused that are to be taken, 793 of those
because of limits on names. The cases that are of what is not done are
left out: a certificate for a client, revocation, a limit on how long a
chain may be, and a certificate checked for no name.

## What it is held to

X25519, ChaCha20-Poly1305, AES-GCM, HMAC, HKDF, and the checking of ECDSA
and RSA signatures are run against the cases of
[Project Wycheproof](https://github.com/C2SP/wycheproof), which are made
to find the mistakes such code is known to make, through `ard/crypto` and
so through Mbed TLS. All of the cases that are of what there is here go as
they are to, 7,403 of them. The ones left out are of what there is not:
AES with a key of 192 bits, nonces and tags of other lengths than the
usual, and asking HKDF for more than it can give, which ends a program
here.

Certificates are held to x509-limbo, as above, and
[`ard/tls`](/stdlib/tls/#what-it-is-held-to) to BoringSSL's test runner.
What `ard/tls` checks of a server's certificate is Mbed TLS's checking, not
`x509::verify`.

The suites are fetched when the tests are run, at the versions Go's own
tests use, and are passed over where there is no network to fetch them.

## Timing

How long a computation takes can tell someone who can time it closely
about the secret it worked on. What takes a secret here, sealing and
opening, the hashes, HMAC, HKDF, X25519 and `hmac::equal`, is Mbed TLS's,
written to take the same time whatever the secret is. RSA and ECDSA here
only check signatures, which is done with numbers everyone knows, so their
timing tells nothing; they do not sign.
