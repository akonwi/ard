---
title: Strings
---

Ard's `Str` type has quoted and raw interpolated literals. Both forms use
`{expression}` for interpolation and doubled braces for literal braces.

## Quoted strings

Double-quoted strings process character escapes:

```ard
let greeting = "Hello, {name}!\n"
let literal_braces = "{{name}}"
```

Use quoted strings when escapes such as `\n`, `\t`, and `\\` are convenient.

## Raw strings

Backtick-delimited strings preserve backslashes, double quotes, and other text
without processing character escapes:

```ard
let path = `C:\Users\{username}\files`
let pattern = `^\w+\s+\d+$`
```

The path interpolates `username`. Its backslashes remain literal; a backslash
does not disable interpolation.

Raw strings use the same brace rules as quoted strings:

```ard
let greeting = `Hello, {name}!`
let literal_braces = `{{name}}`
let wrapped = `{{{name}}}`
```

These evaluate to `Hello, Ada!`, `{name}`, and `{Ada}` when `name` is `Ada`.

## Error interpolation

A builtin `Error` value interpolates through its `error() Str` method:

```ard
let message = "request failed: {error}"
```

This is an interpolation-only conversion. An `Error` cannot otherwise be assigned or passed as `Str`; call `error.error()` when a message value is required. Existing `to_str` and `ToString` behavior takes precedence for concrete values supporting both contracts.

## Multiline raw strings

A raw string enters multiline mode when its opening backtick is immediately
followed by a newline:

```ard
let query = `
  SELECT id, name
  FROM users
  WHERE owner = '{owner}'
  `
```

The indentation before the closing backtick defines the margin removed from
each nonblank content line. The value above begins with `SELECT` and has no
trailing newline.

Indentation beyond the closing margin is preserved:

```ard
let text = `
  first
    nested
  `
```

Its value is `first\n  nested`. A nonblank line indented less than the closing
margin is a compile error.

The newline after the opening backtick and the newline before the closing line
are delimiters, not content. Add an extra blank line when the value needs a
leading or trailing newline.

## Methods

A string is not changed by any of these: each gives a new value.

| | |
|---|---|
| `s.size()` | how many bytes it has |
| `s.is_empty()` | whether it has none |
| `s.at(index)` | the character at a place, or nothing |
| `s.slice(start, end)` | the part from one byte up to another, or nothing if they are not in it |
| `s.bytes()`, `s.runes()` | its bytes, or its characters, as a list |
| `s.contains(sub)` | whether another string is in it |
| `s.starts_with(str)`, `s.ends_with(str)` | |
| `s.index_of(sub)`, `s.last_index_of(sub)` | the byte where another string first or last starts in it, or nothing |
| `s.replace(old, new)`, `s.replace_all(old, new)` | with the first, or every, `old` made `new` |
| `s.to_lower()`, `s.to_upper()` | in lower or upper case, for every alphabet that has them |
| `s.trim()`, `s.trim_start()`, `s.trim_end()` | without the white space at both ends, or one |
| `s.trim_prefix(str)`, `s.trim_suffix(str)` | without `str` at the start or end, if it is there |
| `s.repeat(count)` | the string `count` times over |
| `s.pad_start(width, fill)`, `s.pad_end(width, fill)` | at least `width` characters long, with `fill` put before or after it as many times as it takes |

`index_of` gives a place counted in bytes, which is what `slice` takes:

```ard
let line = "name=Ada Lovelace"
let key = line.slice(0, line.index_of("=").or(0)).or("")   // "name"
```

### Splitting and joining

Both are functions on `Str`, not methods of a string.

`Str::split(input, separator)` is the pieces of a string between each place
the separator is found, empty ones included. With an empty separator the
pieces are the string's characters.

`Str::join(parts, separator)` is the strings of a list with the separator
between each and the next.

```ard
Str::split("a,b,,c", ",")          // ["a", "b", "", "c"]
Str::split("hé", "")               // ["h", "é"]
Str::join(["a", "b", "c"], ", ")   // "a, b, c"
```

### Comparing

`==` and `!=` test whether two strings are the same. `<`, `<=`, `>` and `>=`
put them in order byte by byte, which for UTF-8 is the order of their
characters' code points. A string comes before any longer string it begins,
and every capital letter in ASCII comes before every small one. There is no
order by language or locale.

```ard
"apple" < "banana"   // true
"app" < "apple"      // true
"Zebra" < "apple"    // true
names.sort(fn(a: Str, b: Str) Bool { a.to_lower() < b.to_lower() })
```

### Building text

Putting a string together a piece at a time with `"{so_far}{piece}"` copies
everything so far at each step. A list of bytes is the place to build in: it
grows as it goes, and `write` adds the bytes of a string to it.

```ard
let out: &mut [Byte] = &mut []
out.write("<ul>")
for name in names {
  out.write("<li>")
  out.write(name)
  out.write("</li>")
}
out.write("</ul>")
let html = Str::from(out.*)
```

When the size is known, `let out = &mut List::new<Byte>(cap: count)` makes
room ahead of time.

## Limitations

A raw string cannot contain a backtick directly because backslashes are
literal. Concatenate a quoted backtick when needed:

```ard
let markdown = `Run ` + "`ard test`" + ` to execute the tests.`
```
