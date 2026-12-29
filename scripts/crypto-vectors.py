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
    lines.append("tags: true false false true")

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


TESTS = {"hashes": hashes, "encodings": encodings}

if __name__ == "__main__":
    for name, lines in TESTS.items():
        with open(os.path.join(CASES, name + ".out"), "w") as out:
            out.write("\n".join(lines()) + "\n")
        print("wrote", name + ".out")
