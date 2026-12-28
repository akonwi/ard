---
title: ard/regex
description: Patterns to search text with.
---

`ard/regex` searches text with regular expressions. It is the same on every
target, and is written in Ard.

```ard
use ard/io
use ard/regex

fn main() {
  let param = regex::compile(`@(\w+)`).expect("pattern")
  for found in param.captures_all("select * from users where id = @id and name = @name") {
    match found.get(1) {
      name => io::print(name.text),
      _ => (),
    }
  }
}
```

A pattern is written in a raw string so that its backslashes stay as they
are. Ard reads `{` in any string as the start of a value to put in it, so a
brace in a pattern is written twice: `` `\d{{4}}` `` is the pattern `\d{4}`.

## Syntax

The syntax is RE2's, as Go's `regexp` has it.

| Pattern | Matches |
| --- | --- |
| `x`, `xy`, `x\|y` | a character, one after another, either |
| `.` | any character but a new line |
| `[abc]`, `[^a-z]`, `[[:alpha:]]` | a character in a class, or not in it |
| `\d`, `\w`, `\s`, and `\D`, `\W`, `\S` | a digit, a word character, white space, in ASCII, and their opposites |
| `x*`, `x+`, `x?` | none or more, one or more, none or one |
| `x{n}`, `x{n,}`, `x{n,m}` | n, at least n, from n to m; at most 1000 |
| `x*?`, `x+?`, `x??`, `x{n,m}?` | the same, as few as will do |
| `(x)`, `(?P<name>x)`, `(?<name>x)` | a group, a named group |
| `(?:x)` | a group that is not numbered |
| `^`, `$` | the start and end of the text, or of a line with `(?m)` |
| `\A`, `\z` | the start and end of the text |
| `\b`, `\B` | between a word character and another, and not |
| `\n`, `\t`, `\x7F`, `\x{263a}` | a character by its escape or number |
| `\.`, `\*` and other punctuation | the character itself |
| `\Q...\E` | the text between, as it is |

Flags change the rest of the group they are in, or the group they open:
`(?i)` ignores case, `(?m)` makes `^` and `$` lines, `(?s)` lets `.` take a
new line, `(?U)` makes repeats take as few as they can. `(?i-s:x)` sets `i`
and clears `s` for `x`.

There are no backreferences and nothing that looks ahead or behind, so a
search takes time in step with the text, whatever the pattern. Unicode
classes such as `\p{L}` are not supported.

Of the matches that start first, a search gives the one the pattern prefers:
the first choice of an alternation, the longest or, with `?`, the shortest
repeat. This is how Go, Rust and Perl search. POSIX tools such as `grep`
take the longest match instead, so `a|ab` finds `a` in `ab` here and `ab`
there.

`.` and classes take a whole character. `(?i)` folds case as `Str.to_lower`
and `Str.to_upper` do. Positions are counts of bytes.

## Compiling

### `compile(pattern: Str) Regex!Str`

The pattern, ready to search with, or what is wrong with it and the byte it
went wrong at: ``missing closing ) at byte 4 of `(?i)(ab` ``. A pattern is
compiled once, and searched with many times.

### `escape(text: Str) Str`

`text` with every character that means something in a pattern escaped, so
that the pattern matches the text as it is.

## Searching text

| Method | What it gives |
| --- | --- |
| `matches(text: Str) Bool` | Whether the pattern matches anywhere in `text` |
| `find(text: Str) Match?` | The first match |
| `find_all(text: Str) [Match]` | Every match, none overlapping another |
| `captures(text: Str) Captures?` | The groups of the first match |
| `captures_all(text: Str) [Captures]` | The groups of every match |
| `replace_all(text: Str, with: Str) Str` | `text` with every match replaced |
| `split(text: Str) [Str]` | The text between the matches |

A `Match` has `start: Int`, `end: Int` and `text: Str`.

A `Captures` has `get(index: Int) Match?`, `named(name: Str) Match?` and
`size() Int`, the number of groups with group 0, which is the whole match. A
group the match did not go through has no value. Of groups with one name,
`named` gives the first.

In `replace_all`, `with` may name groups: `$1` and `${1}` are the text of
group 1, `$name` and `${name}` that of a named group, and `$$` is a `$`. A
name runs as far as letters, digits and `_` go, so `${1}x`, not `$1x`, puts
an `x` after group 1. A group that is not there, or that the match did not
go through, is replaced with nothing.

```ard
let date = regex::compile(`(?P<year>\d{{4}})-(?P<month>\d{{2}})`).expect("pattern")
date.replace_all("due 2026-12", `${{month}}/${{year}}`)   // "due 12/2026"
```

## Searching bytes

The `_bytes` methods search bytes that need not be UTF-8. A byte that is not
part of a character is one character that only `.` and negated classes
match.

| Method | What it gives |
| --- | --- |
| `matches_bytes(data: Slice<Byte>) Bool` | Whether the pattern matches anywhere in `data` |
| `find_bytes(data: Slice<Byte>) Span?` | The first match |
| `find_all_bytes(data: Slice<Byte>) [Span]` | Every match, none overlapping another |
| `captures_bytes(data: Slice<Byte>) [Span?]?` | Each group of the first match, by number |

A `Span` has `start: Int` and `end: Int`. A `Regex`'s `names` is the name of
each group by number, `""` for one without.

```ard
let lines = text.bytes()
let line = lines.slice(start: from, end: to).expect("a line")
if pattern.matches_bytes(line) {
  // ...
}
```
