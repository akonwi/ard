# 0126: Give each side of a Result with `ok`, `err` and `expect_err`

## Status

Accepted

## Context

A `Result` gave up its value in four ways: `expect`, `or`, `try` and
`match`. Its error could be reached only with `match` or by `try`
returning it. Two things that came up while writing the command-line
tools needed more:

- A test of what a failure says had to be a `match` with an arm that
  panics, where the test of a value is `parse(x).expect("parses")`.
- Code that wants only one side, such as "the problem, if there was
  one", had to write a `match` whose other arm makes an empty `Maybe`.

Rust has `ok()`, `err()`, `expect_err` and `unwrap_err` on `Result`.
Zig and Go have no `Result` type to put them on. Swift's `Result` has
neither; its users write `try? result.get()` for the first.

## Decision

- **`expect_err(message) $E`** gives the error, or panics with the
  message when the result holds a value. Like `expect`, the message is
  evaluated only when it is needed (ADR 0079).
- **`ok() $T?`** gives the value as a `Maybe` and discards an error.
- **`err() $E?`** gives the error as a `Maybe` and discards a value.

There is no `unwrap` or `unwrap_err`: a panic without a message is not
something `Maybe` and `Result` offer for a value either.

`ok` and `err` are lowered to what AIR already had: the `Result` is
evaluated once into a hidden binding, and a `Maybe` is made around the
side that an `expect` or `expect_err` takes out of it once that side is
known to be there. A target gains one expression, `ExprResultExpectErr`,
and nothing for `ok` and `err`.

Without the collector (ADR 0090) the three follow `expect` and `or`: read
where the `Result` is, they take nothing, and kept, they take the
`Result`. What the other side held is freed.

## Consequences

- A `Result` becomes a `Maybe` of either side in one call.
- `ok` and `err` are also the names of the patterns of a `match` on a
  `Result` and of its constructors, `Result::ok`. A method call cannot
  be read as either.
- While this was being built, `result.or(fallback)` was found to lose
  the error of a `Result` it had taken, in a program without the
  collector. It now frees it.

## Related

- `docs/adrs/0079-evaluate-or-and-expect-arguments-only-when-absent.md`
- `docs/adrs/0090-adopt-single-owner-values-for-native-programs-without-a-collector.md`
