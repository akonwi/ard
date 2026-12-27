---
title: ard/json
description: Values written as JSON and read from it.
---

`ard/json` is the same on every target, and is written in Ard: it needs
nothing from Go.

## Any value

`json::encode` writes a value as JSON, and `json::decode` reads one of the
type it is asked for.

```ard
use ard/json

struct Story {
  title: Str,
  #json(name: "by")
  author: Str,
  tags: [Str],
  #json(omit: none)
  url: Str?,
}

let story = Story{title: "Ard", author: "ak", tags: ["lang"], url: Maybe::new()}
let text = json::encode(story)
// {"title":"Ard","by":"ak","tags":["lang"]}

match json::decode<Story>(text) {
  ok(back) => io::print(back.title),
  err(e) => io::print("not a story: {e}"),
}
```

| | |
|---|---|
| `json::encode(value)` | the value as JSON text, a `Str` |
| `json::decode<T>(text)` | a `T` read from the text, or an `Error` that says what is wrong and where |

Nothing looks at a value's type while the program runs. For each struct and
enum a call reaches, the compiler writes a function that writes or reads its
fields one by one, and the call is a call of that function. A type no call
reaches has nothing written for it.

### What JSON has a form for

| Ard | JSON |
|---|---|
| `Str` | a string |
| `Int` and the other integer types, `Byte` | a number with no fraction |
| `Float64`, `Float32` | a number; one that is not a number, or is infinite, is `null` |
| `Bool` | `true` or `false` |
| `[T]` | an array |
| `[Str: T]` | an object, its names in order |
| `T?` | the value, or `null` |
| a struct | an object of its fields, in the order they are declared |
| an enum | the number of its variant |
| `json::Value` | itself |

A struct may hold itself, as a tree does, and may take type arguments:
`json::decode<Page<Story>>(text)`.

Anything else is refused when the program is compiled, with the way to the
part that has no form:

```text
[Wrapper] cannot be written as JSON: JSON has no form for fn(), in the field `run` of Handler, in the field `handler` of Wrapper
```

That is a function, a channel, a pointer, a `Result`, a map whose keys are
not text, and a union, which JSON has no way to tell the members of apart.
For one of those, mark the field `#json(skip: true)`, or build a
`json::Value` by hand.

### Fields

A field is written under its own name. [`#json`](/guide/structs#json-field-metadata)
changes that:

- `#json(name: "by")` gives the member another name.
- `#json(omit: none)` leaves the member out when the field is absent, where
  it would otherwise be written as `null`.
- `#json(skip: true)` leaves the field out altogether. A struct with such a
  field can only be read if the field is one that may be absent, since
  there is nothing else to give it.

### Reading

A member the struct has no field for is ignored. A member that is missing
is an error, unless its field may be absent; a field that may be absent is
so when its member is missing and when it is `null`.

A number has to fit its type: `300` is not read into a `Byte`, nor `-1`
into a `Uint`, nor `1.5` into an `Int`. A whole number written with a
fraction of nothing, `3.0`, is read into an integer, and a whole number is
read into a float.

An error says what was expected and the way to it, by the names JSON has:

```text
expected a string at stories.1.by
invalid JSON: expected a name in quotes at byte 1
```

## Bytes

What comes from a file or a connection is bytes, and JSON can be read from
them and written onto them with no text made on the way.

```ard
let bytes = try fs::read_bytes("story.json")
let story = try json::decode_bytes<Story>(move bytes)

let out: &mut [Byte] = &mut []
json::encode_into(out, story)
out.write("\n")
```

| | |
|---|---|
| `json::decode_bytes<T>(bytes)` | a `T` read from bytes |
| `json::parse_bytes(bytes)` | a `json::Value` read from bytes |
| `json::encode_into(out, value)` | the value as JSON, added to the end of a `&mut [Byte]` |

The bytes given to be read become the reader's, which reads them where
they are: a binding is given up with `move`, and bytes still wanted
afterwards are given as `bytes.copy()`.

## Values that arrive in pieces

A `json::Framer` is given bytes as they arrive and hands back each whole
value once all of it is there: one document after another, with or without
new lines between them, however the pieces happen to be cut. It does no
reading itself, so it works with a file, a connection or standard input.

```ard
let framer = &mut json::Framer::new()
mut open = true
while open {
  let chunk = try conn.read(max: 4096)
  if chunk.size() == 0 {
    framer.end()
    open = false
  } else {
    framer.feed(chunk)
  }
  mut more = true
  while more {
    match try framer.next() {
      value => handle(try json::decode_bytes<Event>(move value)),
      _ => { more = false },
    }
  }
}
```

| | |
|---|---|
| `json::Framer::new()` | a framer with nothing in it |
| `framer.feed(chunk)` | gives it the bytes that have arrived |
| `framer.next()` | the bytes of the next whole value, or nothing if the rest has not arrived |
| `framer.end()` | says no more bytes are coming, so that a number at the very end is known to be whole |
| `framer.pending()` | how many bytes have arrived that are not part of a value handed back |

A framer finds where a value ends and no more: whether the value is good
JSON is for `decode_bytes` to say. It fails with a `json::SyntaxError`
for what cannot begin a value, and after `end` for a value that was cut
short.

## Values

`json::Value` is JSON as it is, for text whose shape is not known ahead of
time.

```ard
type Value = Null | Bool | Int | Float64 | Str | Array | Object
```

A number written without a fraction or exponent, and small enough, is an
`Int`; any other is a `Float64`. `Array` has `items: [Value]`. `Object` has
`members: [Member]`, each a `name` and a `value`, in the order they were
written.

```ard
match json::parse(text) {
  ok(value) => match value {
    json::Object(object) => io::print("{object.members.size()} members"),
    json::Array(array) => io::print("{array.items.size()} items"),
    json::Str(s) => io::print(s),
    _ => io::print("something else"),
  },
  err(e) => io::print("{e.message} at byte {e.offset}"),
}
```

| | |
|---|---|
| `json::parse(text)` | the value, or a `json::SyntaxError` with a `message` and the `offset` of the byte it is about |
| `json::to_str(value)` | the value as JSON text |
| `json::write(out, value)` | the same, added to a `&mut [Byte]` |
| `object.get(name)` | a copy of the value with a name, or nothing; of two with one name, the later |
| `object.index_of(name)` | where that member is in `members`, or nothing |

Text nested more than 1000 deep is refused, so that text from outside
cannot use up the stack.

To take typed values out of a `json::Value` one at a time, without a
struct for the whole of it, use [`ard/decode`](/stdlib/decode). That is
also the way to read a type whose JSON is not the one `json::decode` would
give it: write its decoder by hand.
