# 0115: Add JSON, written in Ard

## Status

Accepted

## Context

Ard programs read and wrote JSON through Go: `encoding/json` on structs,
with the names and omissions of ADR 0064 carried to Go struct tags, and a
separate `decode` library that put decoders together over Go's `any`. The
programs to be moved to the native target read and write JSON throughout.

The native target has no Go to call. It needed JSON of its own, and the
Go target is better off with the same one: a program that behaves the same
on both, and a library that can be read in the language it is used from.

The languages Ard draws on:

- Go: `json.Marshal(v)` and `json.Unmarshal(data, &v)` look at the type
  while the program runs. Field names and omissions are struct tags.
- Rust: `serde` derives a serializer and a deserializer for a type when it
  is compiled; `#[serde(rename, skip, skip_serializing_if)]` on fields.
  `serde_json::Value` is JSON whose shape is not known.
- Zig: `std.json.parseFromSlice(T, ...)` and `stringify` are written for
  `T` when compiled, from its fields. `std.json.Value` for the rest.
- Odin: `json.marshal` and `unmarshal` look at the type as the program
  runs, as Go does.

Rust and Zig do the work when the program is compiled. Ard already knows
every field of every struct then, and has no way to look at a type later
on the native target, nor wants one.

## Decision

### `ard/json` has a value type, a reader and a writer

```ard
type Value = Null | Bool | Int | Float64 | Str | Array | Object
```

`json::parse(text)` reads text into a `Value` and `json::to_str(value)`
writes one. A number with no fraction or exponent that fits is an `Int`,
and any other a `Float64`, so that an identifier read and written again is
the same digits. `Object` keeps its members in the order they were
written, and all of them, so that what is read can be written back as it
was. `Array` and `Object` are structs around their lists because a union's
members are told apart by name, and a list has none.

A reader's error is a `json::SyntaxError`, with a message and the offset
of the byte it is about. Nesting stops at 1000 deep.

### `ard/decode` is the decode library, over `json::Value`

The decoders keep their names: `string`, `int`, `float`, `boolean`, `any`,
`nullable`, `list`, `field`, `path`, with `unmarshal`, `from_json` and
`run`. Added are `map`, for an object by its names, `optional_field`, for
a member that may be missing, and a decoder for each narrower number type.
A decoder is `fn(json::Value) T!decode::Err`.

### `json::encode(value)` and `json::decode<T>(text)` take any type

| Ard | JSON |
|---|---|
| a struct | an object of its fields, in the order declared |
| `[T]` | an array |
| `[Str: T]` | an object, names in order |
| `T?` | the value, or `null` |
| an enum | the number of its variant |
| `[Byte]` | an array of numbers |
| `json::Value` | itself |

`encode` returns a `Str`: nothing it is given can fail to be written. A
float that is not a number, or is infinite, is written as `null`, as
JavaScript writes it. `decode` returns `T!Error`.

`#json(name:)`, `#json(omit: none)` and `#json(skip: true)` of ADR 0064
mean what they meant. A struct with a skipped field is read only if that
field may be absent, because Ard has no value to give a field that is not
there.

A function, a channel, a pointer, a `Result`, a map whose keys are not
text, and a union are refused when the program is compiled, in a message
that gives the way to the part at fault. A union is refused because JSON
has nothing to tell its members apart by, and none is to be invented: a
type that holds one is read by a decoder written by hand, or kept as a
`json::Value`. An enum is its variant's number and nothing else; there is
no way to ask for the name.

### The compiler writes the encoders and decoders, in Ard

For each struct and enum a call reaches, the checker writes a function as
Ard source, built from the functions of `ard/json` and `ard/decode`, and
checks it with the rest of the module:

```ard
private fn __json_encode_0(out: &mut [Byte], value: Story) {
  out.write("{\"title\":")
  json::write_text(out, value.title)
  out.write(",\"by\":")
  json::write_text(out, value.author)
  out.write("}")
}
```

`json::encode(story)` is then `json::encode_with(story, __json_encode_0)`.
A list of stories has a function of its own, which is
`json::write_list(out, value, __json_encode_0)`.

A decoder reads straight from the text. A struct's goes through the
members of an object once, as they come, gives each to the reader of the
field it is for and reads past the rest, so no `json::Value` is made on
the way:

```ard
let __json_decode_0_names: [[Byte]] = [[116, 105, 116, 108, 101]]

private fn __json_decode_0(r: &mut json::Parser) Story!decode::Err {
  mut field0: Str? = Maybe::new()
  mut last = -1
  mut going = try decode::open_object(r)
  while going {
    let which = try decode::member(r, __json_decode_0_names, last + 1)
    last = which
    if which == 0 {
      let value = try decode::read_string(r) -> e { Result::err(decode::nest(e, "title")) }
      field0 = Maybe::new(value)
    } else {
      let skipped = try decode::skip(r)
    }
    going = try decode::next_member(r)
  }
  let value0 = try decode::required(move field0, "title")
  Result::ok(Story{title: value0})
}
```

A member's name is compared with the struct's names where it is in the
text, the one after the last found first, so that no string is made for a
name and members in the order the struct declares them are found at once.

The reader of a list, a map or a value that may be absent is a function of
its own too, so that reading makes no function value as the program runs.
One difference follows from reading in one pass: text that has the wrong
kind of value in one place and is not JSON further on is reported for the
first, where reading it whole first would report the second.

Because what is written is Ard, no target knows about JSON: the Go target,
the native target and the ownership rules see ordinary functions. Because
it is written only for what a call reaches, a module that does not use
JSON pays nothing, and one that only writes a type gets no reader for it.

### Bytes, and values that arrive in pieces

`json::decode_bytes<T>(bytes)`, `json::parse_bytes(bytes)` and
`json::encode_into(out, value)` read from and write onto bytes with no
text in between. The bytes to read are taken (`own`), so they are read
where they are under the ownership rules too.

`json::Framer` is given bytes as they arrive and hands back each whole
value: `feed(chunk)`, `next()`, `end()`. It does no reading itself, as
Blood's `Framer` and Zig's `Scanner` do not, so it needs no reader
abstraction and works with a file, a connection or standard input as they
are. A decoder that pulls from a reader, as Go's `json.Decoder` does,
waits for Ard to have a reader to pull from.

## Implementation

`checker/json_derive.go` writes the functions. A struct or enum goes by a
name of its own in generated code, since a type reached through a field
may be one the module never imported. `StructDef.FieldOrder` records the
order fields are declared in, which a struct did not keep before.

Both modules are written to the ownership rules, and the native target
takes them as its own, so a program built without the collector frees what
they make.

## Consequences

- A program that reads and writes JSON needs nothing from Go, and does the
  same on both targets.
- The functions are per type and direction, so a large program that
  encodes many types grows by a function for each.
- `Object.get` and `decode::any` hand out copies, since under the
  ownership rules what they return is the caller's. Reading a large value
  where it is means walking `members`.
- On the Go target, structs still work with `encoding/json` directly.
  Go's and this one agree on names and omissions, but reading a struct
  with a skipped field, Go leaves the field at its zero value where this
  one refuses the struct unless the field may be absent.
- Measured against Go 1.27's `encoding/json` on a 52 KB document of 200
  structs, the native target is ahead at all four of reading into structs,
  writing them, reading into a `json::Value` and writing one. On the Go
  target writing is ahead and reading into structs takes about 1.6 times
  as long, most of it collection, part of which is `text.bytes()` copying
  the text.
- Two faults that had nothing to do with JSON turned up in programs built
  without the collector, and are fixed with it: a function value made only
  to be called, `maker()(x)`, was never freed, and neither was the buffer a
  sort works in.

## Related

- ADR 0064: JSON struct field attributes
- ADR 0034: the FFI reset, which left the standard library minimal
- ADR 0113: writing text into bytes, which the writers are built on
