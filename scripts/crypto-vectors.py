#!/usr/bin/env python3
"""Writes what the programs that test `ard/crypto` and `ard/encoding` are to
print, from implementations that are not Ard's: Python's own, and the
`cryptography` package where Python has none.

The answers the standards give for their examples are asserted here, so a
file this writes agrees with the standard and with Python both.

    python3 scripts/crypto-vectors.py

writes compiler/native/testdata/cases/<name>.out for each test below.

    python3 scripts/crypto-vectors.py --signatures

writes the program that checks signatures, signatures.ard, with keys and
signatures made now by OpenSSL. Those are different every time, so it is
run when the test is to change and not otherwise.

    python3 scripts/crypto-vectors.py --certificates

does the same for the program that checks certificates, certificates.ard.
"""

import base64
import hashlib
import hmac
import os

CASES = os.path.join(os.path.dirname(__file__), "..", "compiler", "native", "testdata", "cases")


def sample(n, seed, step=7):
    return bytes((i * step + n + seed) & 255 for i in range(n))


def hkdf_extract(h, salt, secret):
    return hmac.new(salt or bytes(hashlib.new(h).digest_size), secret, h).digest()


def hkdf_expand(h, key, info, size):
    out, last, counter = b"", b"", 1
    while len(out) < size:
        last = hmac.new(key, last + info + bytes([counter]), h).digest()
        out += last
        counter += 1
    return out[:size]


def hashes():
    lines = []
    names = ("sha256", "sha384", "sha512")
    for h in names:
        lines.append(f"{h} abc: {hashlib.new(h, b'abc').hexdigest()}")
    lines.append(f"sha256 of nothing: {hashlib.sha256(b'').hexdigest()}")
    digest = hashlib.sha256(b"abcdbcdecdefdefgefghfghighijhijkijkljklmklmnlmnomnopnopq").hexdigest()
    assert digest == "248d6a61d20638b8e5c026930c3e6039a33ce45964ff2167f6ecedd419db06c1"
    lines.append(f"sha256 of 56 bytes: {digest}")
    lines.append("sizes: 32 48 64")
    for h in names:
        every = hashlib.sha256()
        for n in range(301):
            every.update(hashlib.new(h, sample(n, 0)).digest())
        lines.append(f"every length: true {every.hexdigest()}")

    tag = hmac.new(b"\x0b" * 20, b"Hi There", "sha256").hexdigest()
    assert tag == "b0344c61d8db38535ca8afceaf0bf12b881dc200c9833da726e9376c2e32cff7"
    lines.append(f"hmac 1: {tag}")
    tag = hmac.new(b"Jefe", b"what do ya want for nothing?", "sha512").hexdigest()
    assert tag.startswith("164b7a7bfcf819e2e395fbe73b56e0a387bd64222e831fd610270cd7ea250554")
    lines.append(f"hmac 2: {tag}")
    tag = hmac.new(b"\xaa" * 131, b"Test Using Larger Than Block-Size Key - Hash Key First", "sha384").hexdigest()
    assert tag.startswith("4ece084485813e9088d2c63a041bc5b44f9ef1012a2b588f3cd11f05033ac4c6")
    lines.append(f"hmac 6: {tag}")
    lines.append("tags: true false false true false false")

    salt = bytes.fromhex("000102030405060708090a0b0c")
    info = bytes.fromhex("f0f1f2f3f4f5f6f7f8f9")
    key = hkdf_extract("sha256", salt, b"\x0b" * 22)
    assert key.hex() == "077709362c2e32df0ddc3f0dc47bba6390b6c73bb50f9c3122ec844ad7c2b3e5"
    lines.append(f"hkdf 1, the key: {key.hex()}")
    out = hkdf_expand("sha256", key, info, 42)
    assert out.hex() == "3cb25f25faacd57a90434f64d0362f2a2d2d0a90cf1a5a4c5db02d56ecc4c5bf34007208d5b887185865"
    lines.append(f"hkdf 1: {out.hex()}")
    out = hkdf_expand("sha256", hkdf_extract("sha256", b"", b"\x0b" * 22), b"", 42)
    assert out.hex() == "8da4e775a563c18f715f802a063c5a31b8a11f5c5ee1879ec3454e5f3c738d2d9d201395faa4b61a96c8"
    lines.append(f"hkdf 3: {out.hex()}")
    for h in names:
        every = hashlib.sha256()
        for n in range(201):
            every.update(hmac.new(sample(n, 3), sample(n * 2, 5), h).digest())
            key = hkdf_extract(h, sample(n % 40, 2), sample(n, 1))
            every.update(hkdf_expand(h, key, sample(n % 7, 9), n * 3))
        lines.append(f"every size: {every.hexdigest()}")
    return lines


def encodings():
    every = hashlib.sha256()
    for n in range(101):
        data = sample(n, 1, step=37)
        every.update(base64.b64encode(data))
        every.update(base64.urlsafe_b64encode(data).rstrip(b"="))
        every.update(data.hex().encode())
    return [
        f"every length: true {every.hexdigest()}",
        "aGkh aGk= aA== [] -_8",
        "in lines: 68656c6c6f",
        "with no filling: 6869",
        "in capitals: deadbeef",
        "one letter: base64: the text ends part of the way through",
        "a letter after the end: base64: a letter at 3 after the end",
        "too much filling: base64: the text ends part of the way through",
        "the other alphabet: base64: what is at 0 is not a letter of the alphabet",
        "and the first in its place: base64: what is at 0 is not a letter of the alphabet",
        "an odd count: hex: an odd count of digits",
        "no digit: hex: what is at 3 is not a digit",
    ]


def ciphers():
    from cryptography.hazmat.primitives.ciphers import Cipher, algorithms, modes
    from cryptography.hazmat.primitives.ciphers.aead import AESGCM, ChaCha20Poly1305
    from cryptography.hazmat.primitives.poly1305 import Poly1305

    def chacha(key, nonce, counter, data):
        # The package takes the count and the nonce as one, the count first.
        full = counter.to_bytes(4, "little") + nonce
        return Cipher(algorithms.ChaCha20(key, full), None).encryptor().update(data)

    lines = []
    key = bytes(range(32))
    sunscreen = (
        b"Ladies and Gentlemen of the class of '99: If I could offer you only one tip for the future, "
        b"sunscreen would be it."
    )
    block = chacha(key, bytes.fromhex("000000090000004a00000000"), 1, bytes(64))
    assert block.hex().startswith("10f1e7e4d13b5915500fdd1fa32071c4")
    lines.append(f"a block: {block.hex()}")
    secret = chacha(key, bytes.fromhex("000000000000004a00000000"), 1, sunscreen)
    assert secret.hex().startswith("6e2e359a2568f98041ba0728dd0d6981") and secret.hex().endswith("874d")
    lines.append(f"the stream added: {secret.hex()}")
    lines.append("and again: true")
    tag = Poly1305.generate_tag(
        bytes.fromhex("85d6be7857556d337f4452fe42d506a80103808afb0db2fd4abff6af4149f51b"),
        b"Cryptographic Forum Research Group",
    )
    assert tag.hex() == "a8061dc1305136c6c22b8baf0c0127a9"
    lines.append(f"a tag: {tag.hex()}")
    sealed = ChaCha20Poly1305(bytes(range(0x80, 0xA0))).encrypt(
        bytes.fromhex("070000004041424344454647"), sunscreen, bytes.fromhex("50515253c0c1c2c3c4c5c6c7")
    )
    assert sealed.hex().endswith("1ae10b594f09e26a7e902ecbd0600691")
    lines.append(f"sealed: {sealed.hex()}")

    text = bytes.fromhex("00112233445566778899aabbccddeeff")
    wanted = {
        16: "69c4e0d86a7b0430d8cdb78070b4c55a",
        24: "dda97ca4864cdfe06eaf70a0ec0d7191",
        32: "8ea2b7ca516745bfeafc49904b496089",
    }
    for size in (16, 24, 32):
        out = Cipher(algorithms.AES(bytes(range(size))), modes.ECB()).encryptor().update(text)
        assert out.hex() == wanted[size]
        lines.append(f"aes with {size * 8} bits: {out.hex()}")

    out = AESGCM(bytes(16)).encrypt(bytes(12), bytes(16), b"")
    assert out.hex() == "0388dace60b6a392f328c2b971b2fe78ab6e47d42cec13bdf53a67b21257bddf"
    lines.append(f"gcm of zeros: {out.hex()}")
    out = AESGCM(bytes.fromhex("feffe9928665731c6d6a8f9467308308")).encrypt(
        bytes.fromhex("cafebabefacedbaddecaf888"),
        bytes.fromhex(
            "d9313225f88406e5a55909c5aff5269a86a7a9531534f7da2e4c303d8a318a72"
            "1c3c0c95956809532fcf0e2449a6b525b16aedf5aa0de657ba637b391aafd255"
        ),
        b"",
    )
    assert out.hex().endswith("4d5c2af327cd64a62cf35abd2ba6fab4")
    lines.append(f"gcm of four blocks: {out.hex()}")

    for make, size in ((ChaCha20Poly1305, 32), (AESGCM, 16), (AESGCM, 32)):
        every = hashlib.sha256()
        for n in range(151):
            every.update(make(sample(size, n)).encrypt(sample(12, n + 1), sample(n, 2), sample(n % 23, 3)))
        lines.append(f"every length: true true {every.hexdigest()}")
    lines.append("aead: what was sealed is shorter than its tag")
    lines.append("aead: the message is not what was sealed")
    return lines


def key_exchange():
    from cryptography.hazmat.primitives import serialization
    from cryptography.hazmat.primitives.asymmetric.x25519 import X25519PrivateKey, X25519PublicKey

    def public(key):
        raw = serialization.Encoding.Raw, serialization.PublicFormat.Raw
        return X25519PrivateKey.from_private_bytes(key).public_key().public_bytes(*raw)

    def shared(key, theirs):
        return X25519PrivateKey.from_private_bytes(key).exchange(X25519PublicKey.from_public_bytes(theirs))

    lines = []
    once = shared(
        bytes.fromhex("a546e36bf0527c9d3b16154b82465edd62144c0ac1fc5a18506a2244ba449ac4"),
        bytes.fromhex("e6db6867583030db3594c1a424b15f7c726624ec26b3353b10a903a6d0ab1c4c"),
    )
    assert once.hex() == "c3da55379de9c6908e94ea4df28d084f32eccf03491c71f754b4075577a28552"
    lines.append(f"multiplied: {once.hex()}")
    alice = bytes.fromhex("77076d0a7318a57d3c16c17251b26645df4c2f87ebc0992ab177fba51db92c2a")
    bob = bytes.fromhex("5dab087e624a8a4b79e17f8b83800ee66f3bb1292618b6fd1c2f8b27ff88e0eb")
    assert public(alice).hex() == "8520f0098930a754748b7ddcb43ef75a0dbf3a0d26381af4eba4a98eaa9b4e6a"
    assert public(bob).hex() == "de9edb7d7b7dc1b4d35b61c2ece435373f8343c85b78674dadfc7e146f882b4f"
    secret = shared(alice, public(bob))
    assert secret.hex() == "4a5d9d5ba4ce2de1728e3bf480350f25e07e21c947d19e3376f09b3c1e161742"
    lines.append(f"one side's public half: {public(alice).hex()}")
    lines.append(f"the other's: {public(bob).hex()}")
    lines.append(f"what one works out: {secret.hex()}")
    lines.append(f"what the other does: {shared(bob, public(alice)).hex()}")
    every = hashlib.sha256()
    for n in range(1, 41):
        mine, theirs = sample(32, n), sample(32, n + 100)
        every.update(public(mine))
        every.update(public(theirs))
        every.update(shared(mine, public(theirs)))
    lines.append(f"forty pairs: true {every.hexdigest()}")
    lines.append("x25519: the other side's key gives a secret that is no secret")
    return lines


SIGNATURES_PROGRAM = '''use ard/crypto/ecdsa
use ard/crypto/rsa
use ard/crypto/sha2
use ard/encoding/hex
use ard/io

// Signatures made by OpenSSL, through Python's `cryptography`, with keys
// made for this test. scripts/crypto-vectors.py --signatures writes this
// file again, with other keys.
struct Signed {
  // "rsa", "rsa-pss", "p256" or "p384".
  kind: Str,
  hash: sha2::Hash,
  // The public half of the key, as a certificate holds it.
  key: Str,
  message: Str,
  signature: Str,
}

fn unhex(text: Str) [Byte] {
  hex::decode(text).expect("digits")
}

// Whether a signature is taken for this key's over a digest.
fn taken(signed: Signed, key: [Byte], digest: [Byte], signature: [Byte]) Bool {
  match signed.kind {
    "rsa" => match rsa::public_key(key) {
      ok(public) => public.verify(signed.hash, digest, signature),
      err(_) => false,
    },
    "rsa-pss" => match rsa::public_key(key) {
      ok(public) => public.verify_pss(signed.hash, digest, signature),
      err(_) => false,
    },
    "p256" => ecdsa::verify(ecdsa::Curve::p256, key, digest, signature),
    _ => ecdsa::verify(ecdsa::Curve::p384, key, digest, signature),
  }
}

// The bytes with one bit of the byte at `at` changed.
fn changed(bytes: [Byte], at: Int) [Byte] {
  let out: &mut [Byte] = &mut bytes.copy()
  out[at] = out[at] ^ 0x10
  out.*
}

fn check(signed: Signed) {
  let key = unhex(signed.key)
  let signature = unhex(signed.signature)
  let digest = signed.hash.sum(signed.message.bytes())
  let good = taken(signed, key, digest, signature)
  // Nothing else is taken: not the signature, the digest or the key with
  // a bit changed, at the start, the middle or the end; not a signature
  // cut short or with a byte more.
  mut refused = true
  for at in [0, signature.size() / 2, signature.size() - 1] {
    if taken(signed, key, digest, changed(signature, at)) {
      refused = false
    }
  }
  // A curve uses as much of a digest as its numbers are long, so the bit
  // changed is within the first 32 bytes.
  for at in [0, 31] {
    if taken(signed, key, changed(digest, at), signature) {
      refused = false
    }
  }
  for at in [key.size() / 2, key.size() - 1] {
    if taken(signed, changed(key, at), digest, signature) {
      refused = false
    }
  }
  let short: &mut [Byte] = &mut []
  short.append(signature, end: signature.size() - 1)
  let long: &mut [Byte] = &mut signature.copy()
  long.push(0)
  if taken(signed, key, digest, short.*) or taken(signed, key, digest, long.*) or taken(signed, key, digest, []) {
    refused = false
  }
  io::print("{signed.kind} with a key of {key.size()} bytes: {good}, and nothing else taken: {refused}")
}

fn main() {
  let all = [
VECTORS  ]
  for signed in all {
    check(signed)
  }

  // A signature made the older way is not taken as one made with PSS, nor
  // the other way about.
  let old = all[0]
  let pss = all[OTHER]
  let old_key = rsa::public_key(unhex(old.key)).expect("a key")
  let pss_key = rsa::public_key(unhex(pss.key)).expect("a key")
  io::print(
    "one way taken for the other: {old_key.verify_pss(old.hash, old.hash.sum(old.message.bytes()), unhex(old.signature))} {pss_key.verify(pss.hash, pss.hash.sum(pss.message.bytes()), unhex(pss.signature))}",
  )
  // A signature that is all ones is no number below the key's.
  let ones: &mut [Byte] = &mut []
  for i in 1..old_key.size() {
    ones.push(0xff)
  }
  io::print("a signature past the key: {old_key.verify(old.hash, old.hash.sum(old.message.bytes()), ones.*)}")
  // Zero is no part of a signature on a curve, though it would pass the
  // arithmetic for any message.
  let curve_key = unhex(all[CURVE].key)
  io::print(
    "zeros on a curve: {ecdsa::verify(ecdsa::Curve::p256, curve_key, sha2::sha256([]), [0x30, 0x06, 0x02, 0x01, 0x00, 0x02, 0x01, 0x00])}",
  )
  io::print(
    "a key too small: {rsa::public_key(unhex("SMALL")).err().or("taken")}",
  )
  // A key is a modulus and an exponent and no more, inside or after.
  let after: &mut [Byte] = &mut unhex(old.key)
  after.push(0)
  io::print("a key with more after it: {rsa::public_key(after.*).err().or("taken")}")
}
'''


def signatures():
    """Writes the program that checks signatures, with keys made now."""
    from cryptography.hazmat.primitives import hashes, serialization
    from cryptography.hazmat.primitives.asymmetric import ec, padding, rsa

    hashers = {"sha256": hashes.SHA256(), "sha384": hashes.SHA384(), "sha512": hashes.SHA512()}
    rows, lines = [], []

    def row(kind, hash_name, key, message, signature):
        rows.append(
            f'    Signed{{\n      kind: "{kind}",\n      hash: sha2::Hash::{hash_name},\n'
            f'      key: "{key.hex()}",\n      message: "{message}",\n      signature: "{signature.hex()}",\n    }},\n'
        )
        name = kind
        lines.append(f"{name} with a key of {len(key)} bytes: true, and nothing else taken: true")

    # The bits are chosen for where they fall: 1025 and 2047 leave a
    # signature's top byte with one bit and with seven.
    for bits, uses in (
        (2048, (("rsa", "sha256"), ("rsa", "sha384"), ("rsa-pss", "sha256"), ("rsa-pss", "sha384"), ("rsa-pss", "sha512"))),
        (1025, (("rsa", "sha256"), ("rsa-pss", "sha256"))),
        (2047, (("rsa-pss", "sha384"),)),
        (4096, (("rsa", "sha512"), ("rsa-pss", "sha256"))),
    ):
        key = rsa.generate_private_key(65537, bits)
        public = key.public_key().public_bytes(serialization.Encoding.DER, serialization.PublicFormat.PKCS1)
        for kind, hash_name in uses:
            h = hashers[hash_name]
            message = f"signed with {kind} and {hash_name} by a key of {bits} bits"
            pad = padding.PKCS1v15() if kind == "rsa" else padding.PSS(padding.MGF1(h), padding.PSS.DIGEST_LENGTH)
            row(kind, hash_name, public, message, key.sign(message.encode(), pad, h))
    curve_at = len(rows)
    for curve, kind, uses in (
        (ec.SECP256R1(), "p256", ("sha256", "sha384", "sha512")),
        (ec.SECP384R1(), "p384", ("sha384", "sha256")),
    ):
        key = ec.generate_private_key(curve)
        public = key.public_key().public_bytes(
            serialization.Encoding.X962, serialization.PublicFormat.UncompressedPoint
        )
        for hash_name in uses:
            message = f"signed on {kind} with {hash_name}"
            row(kind, hash_name, public, message, key.sign(message.encode(), ec.ECDSA(hashers[hash_name])))

    program = SIGNATURES_PROGRAM.replace("VECTORS", "".join(rows)).replace("OTHER", "2").replace("CURVE", str(curve_at))
    program = program.replace("SMALL", "3048024100" + "c0" + "00" * 62 + "01" + "0203010001")
    with open(os.path.join(CASES, "signatures.ard"), "w") as out:
        out.write(program)
    lines += [
        "one way taken for the other: false false",
        "a signature past the key: false",
        "zeros on a curve: false",
        "a key too small: rsa: a key of 512 bits is too small to trust",
        "a key with more after it: rsa: a key with more in it than a modulus and an exponent",
    ]
    with open(os.path.join(CASES, "signatures.out"), "w") as out:
        out.write("\n".join(lines) + "\n")
    print("wrote signatures.ard and signatures.out; format the program with `ard format`")


def numbers():
    every = hashlib.sha256()
    for size in (1, 2, 3, 4, 5, 8, 9, 16, 31, 32, 33, 48, 64, 100, 256, 512):
        for seed in range(1, 5):
            raw = bytearray(sample(size, seed * 3))
            raw[-1] |= 1
            if size == 1 and raw[0] == 1:
                raw[0] = 3
            n = int.from_bytes(raw, "big")
            length = (n.bit_length() + 7) // 8
            a = int.from_bytes(sample(size + 3, seed), "big") % n
            b = int.from_bytes(sample(size, seed + 50), "big") % n
            e = int.from_bytes(sample(size % 40 + 1, seed + 9), "big")
            for value in (a, b, a * b % n, (a + b) % n, (a - b) % n, (b - a) % n, pow(a, e, n), 65537 % n):
                every.update(value.to_bytes(length, "big"))
    p = 0xFFFFFFFF00000001000000000000000000000000FFFFFFFFFFFFFFFFFFFFFFFF
    x = int.from_bytes(sample(32, 5), "big") % p
    over = pow(x, p - 2, p)
    return [
        f"every size: {every.hexdigest()}",
        "256 bits in 32 bytes",
        f"one over a number: {over.to_bytes(32, 'big').hex()}",
        f"and their product: {(x * over % p).to_bytes(32, 'big').hex()}",
        "one is one: true, and not zero: false true",
        "below: true, the modulus itself: false",
        "past it: modular: the number is not below the modulus",
        "modular: a modulus has to be odd and more than one",
        "false false true",
    ]


CERTIFICATES_PROGRAM = '''use ard/crypto/x509
use ard/encoding/pem
use ard/io

// Certificates made for this test by scripts/crypto-vectors.py
// --certificates, with OpenSSL through Python's `cryptography`. Each is
// named for what it is; `now` below is a time at which all of them hold
// but the two that are meant not to.
CERTIFICATES
let now = 1900000000

fn read(text: Str) x509::Certificate {
  let blocks = pem::decode(text)
  x509::parse(blocks[0].bytes).expect("a certificate")
}

fn check(what: Str, chain: [x509::Certificate], trusted: x509::Roots, host: Str) {
  match x509::verify(chain, trusted, host, now) {
    ok(_) => io::print("{what}: trusted"),
    err(e) => io::print("{what}: {e}"),
  }
}

fn main() {
  let trusted = x509::roots(root)
  let the_leaf = read(leaf)
  let middle = read(intermediate)
  io::print(
    "{the_leaf.name}, for {the_leaf.names.size()} names and {the_leaf.addresses.size()} address, may sign: {the_leaf.authority}; {middle.name} may: {middle.authority}",
  )
  io::print("signed by the one above: {the_leaf.signed_by(middle)}, and by itself: {the_leaf.signed_by(the_leaf)}")
  io::print("{trusted.size()} trusted")

  check("a chain", [read(leaf), read(intermediate)], trusted, "example.test")
  check("with others in it, out of order", [read(leaf), read(other_root), read(low), read(intermediate)], trusted, "example.test")
  check("with the root shown too", [read(leaf), read(intermediate), read(root)], trusted, "example.test")
  check("in capitals, with a dot after", [read(leaf), read(intermediate)], trusted, "EXAMPLE.Test.")
  check("a name under a star", [read(leaf), read(intermediate)], trusted, "a.wild.test")
  check("two names under a star", [read(leaf), read(intermediate)], trusted, "a.b.wild.test")
  check("the star's own name", [read(leaf), read(intermediate)], trusted, "wild.test")
  check("an address", [read(leaf), read(intermediate)], trusted, "127.0.0.1")
  check("another address", [read(leaf), read(intermediate)], trusted, "127.0.0.2")
  check("another name", [read(leaf), read(intermediate)], trusted, "example.com")
  check("the name it has in common, which does not count", [read(leaf), read(intermediate)], trusted, "common.test")
  check("no name", [read(leaf), read(intermediate)], trusted, "")

  check("without the one between", [read(leaf)], trusted, "example.test")
  check("no certificate", [], trusted, "example.test")
  check("other roots", [read(leaf), read(intermediate)], x509::roots(other_root), "example.test")
  check("no roots", [read(leaf), read(intermediate)], x509::roots(""), "example.test")
  check("out of date", [read(expired), read(intermediate)], trusted, "example.test")
  check("not yet in date", [read(early), read(intermediate)], trusted, "example.test")
  check("under one that is out of date", [read(under_old), read(old_intermediate)], trusted, "example.test")
  check("signed by one that may not sign", [read(under_leaf), read(leaf), read(intermediate)], trusted, "example.test")
  check("one deeper than is allowed", [read(deep), read(low), read(intermediate)], trusted, "example.test")
  check("for a client", [read(client), read(intermediate)], trusted, "example.test")
  check("with a limit that is not understood", [read(limited), read(intermediate)], trusted, "example.test")
  check("under one with such a limit", [read(under_constrained), read(constrained)], trusted, "example.test")
  check("signed by itself and trusted", [read(alone)], x509::roots(alone), "example.test")
  check("signed by itself and not", [read(alone)], trusted, "example.test")

  // One bit changed in what was signed, and in the signature.
  let bytes = pem::decode(leaf)[0].bytes.copy()
  for at in [bytes.size() / 2, bytes.size() - 3] {
    let changed: &mut [Byte] = &mut bytes.copy()
    changed[at] = changed[at] ^ 1
    match x509::parse(changed.*) {
      ok(forged) => check("changed", [forged, read(intermediate)], trusted, "example.test"),
      err(e) => io::print("changed: {e}"),
    }
  }

  // What is not a certificate.
  let short: &mut [Byte] = &mut []
  short.append(bytes, end: bytes.size() - 1)
  io::print(x509::parse(short.*).err().or("read"))
  let long: &mut [Byte] = &mut bytes.copy()
  long.push(0)
  io::print(x509::parse(long.*).err().or("read"))
  io::print(x509::parse([0x30, 0x03, 0x02, 0x01, 0x05]).err().or("read"))
  io::print(x509::parse([]).err().or("read"))
  io::print("{pem::decode("nothing here").size()} {pem::decode(pem::encode("CERTIFICATE", bytes))[0].bytes.size() == bytes.size()}")
}
'''


def certificates():
    """Writes the program that checks certificates, with certificates made now."""
    import datetime
    import ipaddress

    from cryptography import x509
    from cryptography.hazmat.primitives import hashes, serialization
    from cryptography.hazmat.primitives.asymmetric import ec, rsa
    from cryptography.x509.oid import ExtendedKeyUsageOID, NameOID, ObjectIdentifier

    long_ago = datetime.datetime(2020, 1, 1)
    far_off = datetime.datetime(2120, 1, 1)

    def name(common):
        return x509.Name([x509.NameAttribute(NameOID.COMMON_NAME, common), x509.NameAttribute(NameOID.ORGANIZATION_NAME, "Ard")])

    def make(common, key, issuer, issuer_key, authority=False, path=None, sans=True, begins=long_ago, ends=far_off, extra=(), digest=None):
        builder = (
            x509.CertificateBuilder()
            .subject_name(name(common))
            .issuer_name(issuer)
            .public_key(key.public_key())
            .serial_number(x509.random_serial_number())
            .not_valid_before(begins)
            .not_valid_after(ends)
            .add_extension(x509.BasicConstraints(ca=authority, path_length=path), critical=True)
        )
        if authority:
            usage = x509.KeyUsage(False, False, False, False, False, True, True, False, False)
            builder = builder.add_extension(usage, critical=True)
        elif sans:
            listed = [
                x509.DNSName("example.test"),
                x509.DNSName("*.wild.test"),
                x509.IPAddress(ipaddress.ip_address("127.0.0.1")),
            ]
            builder = builder.add_extension(x509.SubjectAlternativeName(listed), critical=False)
        for extension, critical in extra:
            builder = builder.add_extension(extension, critical=critical)
        return builder.sign(issuer_key, digest or hashes.SHA256())

    root_key = ec.generate_private_key(ec.SECP384R1())
    other_key = ec.generate_private_key(ec.SECP256R1())
    middle_key = rsa.generate_private_key(65537, 2048)
    low_key = ec.generate_private_key(ec.SECP256R1())
    leaf_key = ec.generate_private_key(ec.SECP256R1())
    spare = ec.generate_private_key(ec.SECP256R1())

    serve = x509.ExtendedKeyUsage([ExtendedKeyUsageOID.SERVER_AUTH])
    made = {}
    made["root"] = make("the root", root_key, name("the root"), root_key, authority=True, digest=hashes.SHA384())
    made["other_root"] = make("another root", other_key, name("another root"), other_key, authority=True)
    made["intermediate"] = make("the one between", middle_key, name("the root"), root_key, authority=True, path=0, digest=hashes.SHA384())
    made["leaf"] = make("common.test", leaf_key, name("the one between"), middle_key, extra=((serve, False),))
    # One below the one between, which allows none below it to sign.
    made["low"] = make("one too low", low_key, name("the one between"), middle_key, authority=True)
    made["deep"] = make("deep.test", spare, name("one too low"), low_key)
    made["expired"] = make("old.test", spare, name("the one between"), middle_key, ends=datetime.datetime(2021, 1, 1))
    made["early"] = make("early.test", spare, name("the one between"), middle_key, begins=datetime.datetime(2100, 1, 1))
    old_key = ec.generate_private_key(ec.SECP256R1())
    made["old_intermediate"] = make("an old one between", old_key, name("the root"), root_key, authority=True, ends=datetime.datetime(2021, 1, 1), digest=hashes.SHA384())
    made["under_old"] = make("under-old.test", spare, name("an old one between"), old_key)
    made["under_leaf"] = make("under-leaf.test", spare, name("common.test"), leaf_key)
    client = x509.ExtendedKeyUsage([ExtendedKeyUsageOID.CLIENT_AUTH])
    made["client"] = make("client.test", spare, name("the one between"), middle_key, extra=((client, False),))
    unknown = x509.UnrecognizedExtension(ObjectIdentifier("1.2.3.4.5"), b"\x05\x00")
    made["limited"] = make("limited.test", spare, name("the one between"), middle_key, extra=((unknown, True),))
    constrained_key = ec.generate_private_key(ec.SECP256R1())
    constraint = x509.NameConstraints([x509.DNSName("example.test")], None)
    made["constrained"] = make("one with a limit", constrained_key, name("the root"), root_key, authority=True, extra=((constraint, True),), digest=hashes.SHA384())
    made["under_constrained"] = make("under-limit.test", spare, name("one with a limit"), constrained_key)
    made["alone"] = make("alone.test", spare, name("alone.test"), spare)

    texts = []
    for label, certificate in made.items():
        text = certificate.public_bytes(serialization.Encoding.PEM).decode().strip()
        body = "\n".join("  " + line for line in text.split("\n"))
        texts.append(f"let {label} = `\n{body}\n  `\n")
    with open(os.path.join(CASES, "certificates.ard"), "w") as out:
        out.write(CERTIFICATES_PROGRAM.replace("CERTIFICATES\n", "\n".join(texts)))

    nothing = "x509: nothing this machine trusts vouches for the certificate of"
    lines = [
        "common.test, for 2 names and 1 address, may sign: false; the one between may: true",
        "signed by the one above: true, and by itself: false",
        "1 trusted",
        "a chain: trusted",
        "with others in it, out of order: trusted",
        "with the root shown too: trusted",
        "in capitals, with a dot after: trusted",
        "a name under a star: trusted",
        "two names under a star: x509: the certificate is not for a.b.wild.test",
        "the star's own name: x509: the certificate is not for wild.test",
        "an address: trusted",
        "another address: x509: the certificate is not for 127.0.0.2",
        "another name: x509: the certificate is not for example.com",
        "the name it has in common, which does not count: x509: the certificate is not for common.test",
        "no name: x509: the certificate is not for ",
        f"without the one between: {nothing} common.test",
        "no certificate: x509: no certificate was shown",
        f"other roots: {nothing} the one between",
        f"no roots: {nothing} the one between",
        "out of date: x509: the certificate is out of date",
        "not yet in date: x509: the certificate does not hold yet",
        "under one that is out of date: x509: the certificate of an old one between is out of date",
        "signed by one that may not sign: x509: the certificate of common.test may not sign others",
        "one deeper than is allowed: x509: the certificate of the one between has more below it than it allows",
        "for a client: x509: the certificate is not one for a server to show",
        "with a limit that is not understood: x509: the certificate has a limit, 1.2.3.4.5, that is not understood",
        "under one with such a limit: x509: the name *.wild.test is one the certificate of one with a limit does not let those below it have",
        "signed by itself and trusted: trusted",
        f"signed by itself and not: {nothing} alone.test",
        f"changed: {nothing} common.test",
        f"changed: {nothing} common.test",
        "asn1: a value that runs past the end",
        "x509: more after the signature than there is to be",
        "x509: what is signed is not a sequence",
        "asn1: the bytes end where a value was to begin",
        "0 true",
    ]
    with open(os.path.join(CASES, "certificates.out"), "w") as out:
        out.write("\n".join(lines) + "\n")
    print("wrote certificates.ard and certificates.out; format the program with `ard format`")


TESTS = {
    "hashes": hashes,
    "encodings": encodings,
    "ciphers": ciphers,
    "key_exchange": key_exchange,
    "numbers": numbers,
}

if __name__ == "__main__":
    import sys

    if "--signatures" in sys.argv:
        signatures()
        sys.exit(0)
    if "--certificates" in sys.argv:
        certificates()
        sys.exit(0)
    for name, lines in TESTS.items():
        with open(os.path.join(CASES, name + ".out"), "w") as out:
            out.write("\n".join(lines()) + "\n")
        print("wrote", name + ".out")
