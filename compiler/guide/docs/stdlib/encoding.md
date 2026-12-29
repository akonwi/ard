---
title: ard/encoding
description: Bytes written as text, and the formats certificates and keys are kept in.
---

The modules under `ard/encoding` write bytes as text and read them back,
and read the formats certificates and keys are kept in. They are part of
the [native target](/advanced/native-target/).

## Base sixteen

```ard
use ard/encoding/hex

hex::encode([0xde, 0xad])      // "dead"
hex::decode("DEAD")            // the two bytes
hex::decode("xyz")             // an error
```

`decode` takes letters of either case, and fails for an odd count of
digits and for what is not a digit.

## Base sixty-four

```ard
use ard/encoding/base64

base64::encode("hi!".bytes())      // "aGkh"
base64::decode("aGkh")             // the three bytes
base64::encode_url([0xfb, 0xff])   // "-_8"
```

| | |
|---|---|
| `base64::encode(data)`, `decode(text)` | the usual alphabet, with `=` filling the end out |
| `base64::encode_url(data)`, `decode_url(text)` | `-` and `_` for `+` and `/`, and nothing filling the end out |

`decode` passes over the ends of lines, and takes text with the `=` left
off.

## PEM

A file of text that holds certificates or keys: a line that says what
begins, bytes in base sixty-four, and a line that says it has ended.

```ard
use ard/encoding/pem

for block in pem::decode(text) {
  if block.label == "CERTIFICATE" {
    // block.bytes
  }
}

let text = pem::encode("CERTIFICATE", bytes)
```

What is written between one block and the next is passed over, and so is a
block that does not end or whose bytes cannot be read.

## DER

`ard/encoding/asn1` reads DER, the way certificates and keys are written:
values one inside another, each a tag that says what it is, a length, and
its contents.

```ard
use ard/encoding/asn1

let outer = &mut asn1::reader(bytes)
let fields = &mut asn1::reader(try outer.expect(asn1::sequence))
let version = try asn1::int(try fields.expect(asn1::integer))
let name = asn1::text(try fields.expect(asn1::utf8))
```

A reader goes over values that lie one after another, and a value that
holds others is read with a reader of its own.

| | |
|---|---|
| `asn1::reader(bytes)` | a reader at the start of some bytes |
| `reader.done()` | whether every value has been read |
| `reader.peek()` | the tag of the next value, or -1 |
| `reader.next()` | the next value: its `tag`, its `contents`, and the `whole` of it |
| `reader.expect(tag)` | the contents of the next value, which has to have this tag |
| `asn1::int(contents)` | a small number |
| `asn1::unsigned(contents)` | the bytes of a number that is not negative |
| `asn1::bits(contents)` | the bytes of a BIT STRING |
| `asn1::object(contents)` | an identifier as it is written, `"1.2.840.113549.1.1.11"` |
| `asn1::text(contents)` | the text of a string |
| `asn1::seconds(tag, contents)` | the time a UTCTime or GeneralizedTime says, in seconds since 1970 |

The tags have names: `asn1::sequence`, `set`, `integer`, `bit_string`,
`octet_string`, `oid`, `boolean`, `null`, `utf8`, `printable`, `ia5`,
`utc_time` and `generalized_time`. `asn1::context(number, holds)` is the
tag of a value told by its place, `[0]`, `[1]` and so on.

Only what DER allows is read: a length written any way but the shortest is
refused. There is no writing of DER.
