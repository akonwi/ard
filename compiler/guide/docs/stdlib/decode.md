---
title: ard/decode
description: Typed values out of JSON, one decoder at a time.
---

`ard/decode` reads typed values out of JSON by putting decoders together.
It is what [`json::decode`](/stdlib/json) is made of, and is there for JSON
whose shape does not match a struct: a value deep inside, a field under one
of two names, a shape that depends on another field.

It is the same on every target.

```ard
use ard/decode

let text = `{{"owner": {{"name": "ak"}}, "tags": ["a", "b"]}}`

let name = decode::unmarshal(text, decode::path(["owner", "name"], decode::string))
let tags = decode::unmarshal(text, decode::field("tags", decode::list(decode::string)))
```

A decoder is a function from a `json::Value` to a value or a `decode::Err`:
`fn(json::Value) T!decode::Err`. Any function of that shape is one.

```ard
use ard/decode
use ard/json

struct Owner {
  name: Str,
  admin: Bool,
}

fn owner(data: json::Value) Owner!decode::Err {
  let name = try decode::field("name", decode::string)(data)
  let admin = try decode::field("admin", decode::boolean)(data)
  Result::ok(Owner{name: name, admin: admin})
}

let owners = decode::unmarshal(text, decode::field("owners", decode::list(owner)))
```

## Running a decoder

| | |
|---|---|
| `decode::unmarshal(text, decoder)` | reads the text as JSON and decodes it; an `Error` for either going wrong |
| `decode::from_json(text)` | the text as a `json::Value`, to decode more than once |
| `decode::run(value, decoder)` | decodes a value; a `decode::Err` if it does not fit |

## Decoders

| | |
|---|---|
| `decode::string` | a `Str` |
| `decode::int` | an `Int`; a number with a fraction of nothing, `3.0`, is one |
| `decode::float` | a `Float64`; a whole number is one |
| `decode::boolean` | a `Bool` |
| `decode::any` | the `json::Value` as it is |
| `decode::int8` … `decode::uint64`, `decode::byte`, `decode::float32` | a number of that type, which has to fit it |

| | |
|---|---|
| `decode::list(decoder)` | a list, each item read by the decoder |
| `decode::map(decoder)` | an object's values by their names, a `[Str: T]` |
| `decode::nullable(decoder)` | nothing for `null`, and otherwise what the decoder reads |
| `decode::field(name, decoder)` | the member of an object with a name |
| `decode::optional_field(name, decoder)` | the same, and nothing when the member is missing or `null` |
| `decode::path(names, decoder)` | a value reached through several objects |

## Reading straight from text

The decoders above work on a `json::Value`, which is read whole first.
`json::decode` does not: the readers it is made of take values out of the
text as it is read. They are there for a reader written by hand as well. A
reader is a `fn(&mut json::Parser) T!decode::Err`, and
`decode::read_all(text, reader)` runs one over a text.

| | |
|---|---|
| `decode::read_string`, `read_int`, `read_float`, `read_bool`, `read_any`, `read_int8` … | a value of that kind |
| `decode::read_list(r, reader)`, `read_map(r, reader)`, `read_nullable(r, reader)` | a list, an object by its names, or nothing for `null` |
| `decode::open_object(r)`, `read_name(r)`, `next_member(r)`, `skip(r)` | going through an object's members one at a time |
| `decode::member(r, names, guess)` | which of several names the member here has, compared where it is in the text |
| `decode::required(found, name)` | the value of a member that has to be there |

## Errors

A `decode::Err` has what was `expected` and the `path` to where it was not
found, a list of names and positions. As text it reads
`expected a string at owners.1.name`. `decode::nest(err, name)` puts a name
at the front of an error's path, for a decoder written by hand that goes
into a value itself.
