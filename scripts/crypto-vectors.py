#!/usr/bin/env python3
"""Writes what the programs that test `ard/crypto` and `ard/encoding` are to
print, from implementations that are not Ard's: Python's own, and the
`cryptography` package where Python has none.

The answers the standards give for their examples are asserted here, so a
file this writes agrees with the standard and with Python both.

    python3 scripts/crypto-vectors.py

writes compiler/native/testdata/cases/<name>.out for each test below.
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


TESTS = {"hashes": hashes, "encodings": encodings, "ciphers": ciphers, "key_exchange": key_exchange}

if __name__ == "__main__":
    for name, lines in TESTS.items():
        with open(os.path.join(CASES, name + ".out"), "w") as out:
            out.write("\n".join(lines()) + "\n")
        print("wrote", name + ".out")
