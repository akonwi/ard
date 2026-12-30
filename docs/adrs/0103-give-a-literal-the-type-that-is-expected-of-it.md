# 0103: Give a literal the type that is expected of it

## Status

Proposed

## Context

A number written in a program took the type its place expected in some
places and was an `Int` in the rest. `let b: Byte = 255` was a `Byte`, and
so was a literal in a struct field, an assignment, beside a `Byte` in an
expression, or passed to a parameter of an integer or float type. A
literal passed to a `Byte?` parameter or returned from a function of type
`Byte` was an `Int`, and so an error. The same held for every sized
integer type.

Code that handled bytes therefore wrote `Byte::from(10)` wherever it named
one, or gave up on `Byte` and worked in `Int`. A Markdown parser written
to try the native target did the second, and is full of `c == 91 or c ==
93` for want of a way to say `[` and `]`.

A match on a `Byte` took integers from 0 to 255 and ranges of them, and
a match on a sized integer type was refused outright.

## Decision

This extends the rules the language has for literal arguments and for
matches on a `Byte`; it does not set rules beside them. A program those
rules already cover means what they say, and is told what they tell it
when it is wrong: `takes(256)` and a `Byte` pattern of `256` are the
errors they were.

### A number takes the type its place expects

An integer literal, with or without a sign, is of the integer type that
is expected where it is written. To the places where that already held,
which include an argument for a parameter of an integer or float type
(`maybe.or(0)`, `list.push(10)`), are added:

- an argument for a nullable parameter, which expects its inner type;
- the value a block ends with where the block's type is known, which
  covers a function's result and the arms of a `match` or `if`.

The literal is checked against the type when the program is compiled. A
literal with a point takes a float type in the same places.

A nullable parameter expects its inner type. A parameter whose type is a
type parameter expects nothing, and the literal is an `Int` as before.

Only literals take a type this way. A binding of type `Int` is still
converted with `from`, `try` or `fit`.

A type that Go names, such as `time::Month`, is not taken by a literal
argument. That was decided before and is kept: such a type is reached by
a conversion that says so.

### A character is a Byte where one is expected

A character literal is a `Rune`. Where a `Byte` is expected it is the
`Byte` that encodes it, provided it is an ASCII character: in a binding,
an argument, a result, a list of bytes, and beside a `Byte` in an
expression. A character beyond ASCII is an error there, since it is more
than one byte.

A character beside a number is still a `Rune`, so `'a' + 1` is the
arithmetic it was.

### Every integer type can be matched

A `match` on a `Byte` takes integers from 0 to 255 and ranges of them,
and one outside that range is reported as it was ("Byte pattern 256 is
out of range (0..255)"). To these patterns is added an ASCII character,
alone or as the end of a range, as a character is a `Byte` wherever one
is expected. A `Rune` is matched with rune literals and ranges of them,
as it was.

A `match` on a sized integer takes the patterns a match on `Int` takes:
literals, ranges and enum variants. Each literal has to be a value of the
subject's type.

## Consequences

- All of this is in the checker. A literal has its type before the
  program reaches either backend, and the tests of a match on an integer
  were already written for any integer type.
- Everything newly accepted was an error before, so no program changes
  its meaning.
- An integer literal does not become a float: `let x: Float64 = 3` is
  still an error. That is a question of whether integers and floats mix,
  and is left alone.
- A match on a `Byte` needs a `_` arm even when its patterns cover every
  value from 0 to 255.
- A character literal is a `Byte` and no other integer type. `'a'` is not
  an `Int32`.

## Related

- ADR 0080: Add bitwise operators
- ADR 0083: Compile match patterns to decision trees
