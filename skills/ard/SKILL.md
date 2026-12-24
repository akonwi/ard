---
name: ard
description: Write, fix, review, and test Ard programs using the project's Ard toolchain. Use when editing .ard files, explaining what an Ard expression does, resolving Ard syntax or type errors, or looking up Ard standard-library or Go interop APIs for an application. Not for contributing to the compiler, runtime, formatter, or editor grammar.
---

# Writing Ard programs

## Verify against the project's Ard version

1. Run `ard version`. Use the installed version unless the project specifies one in `ard.toml` or pins one in CI. If `ard` is missing, see [Installation](https://ard.run/getting-started/installation/). If `ard guide --help` works, start with the docs embedded in your CLI: search with `ard guide pattern matching`, then open a result with `ard guide --open '/guide/pattern-matching/'` (substitute the reference you found). If the command is unavailable or the results don't answer your question, use the [language guide](https://ard.run/guide/overview/) or the [Go interop guide](https://ard.run/advanced/go-interop/). Don't infer Ard syntax from Go, Rust, or JavaScript.
2. From the project root, run `ard check main.ard` on the actual entry point, or `ard check <changed-file.ard>` on each changed library module. Fix the first parse error before chasing later diagnostics. Run `ard format <changed-file.ard>` on each changed file, inspect the diff, then run `ard format --check <changed-file.ard>` and recheck the program. For changes to `#platform` declarations or platform-specific APIs, repeat the check with `ard check --all-platforms <file.ard>`.
3. Run `ard test <file.ard>` for focused iteration and `ard test` for the project, including tests outside the entry point's imports. Verify the expected tests actually ran; “No tests found” isn't a failure status. Run tests separately in nested projects with their own `ard.toml`. `check` does not run tests or verify behavior. Use `ard test` for library code; for a CLI smoke test, run the file that defines `fn main()` with `ard run main.ard`. With `ard run`, put Ard flags before the file; arguments after it go to your program. If the CLI isn't available, say what wasn't verified.

## When Ard behaves unexpectedly

Reduce the problem to the smallest `.ard` file and command that reproduce it. Record `ard version`, the command, what you expected, what happened, and the relevant guide section or docs link. If the docs and CLI disagree, say what you verified and what's still uncertain. Check whether the behavior is intentional before calling it a bug: an unclear explanation is a documentation gap, not necessarily a compiler bug. Keep private project details out of the reproduction, and don't file an issue unless asked.

## `not` takes a broad operand

Use `not`, `and`, and `or`, not `!`, `&&`, or `||`. Prefix `not` consumes the expression to its right, not just the next term:

- `not a == b` means `not (a == b)`. Prefer `a != b` for inequality.
- `not a and b` means `not (a and b)`. Write `(not a) and b` to negate only `a`.
- `a and not b or c` means `a and not (b or c)`. Write `(a and (not b)) or c` if `c` should independently make the condition true.

Use explicit grouping when mixing negation with another boolean operator, even if `not` starts in the middle of a condition. The formatter can drop parentheses that only restate the broad grouping. Test a case that distinguishes the meanings, not just one where both are true.

```ard
use ard/testing

fn should_continue(full: Bool, finished: Bool) Bool {
  not (full or finished)
}

test fn stops_at_game_end() Void!Str {
  try testing::assert(should_continue(false, false), "keep playing")
  try testing::assert(not should_continue(false, true), "stop after a win")
  try testing::assert(not should_continue(true, false), "stop on a full board")
  testing::pass()
}
```

## Gotchas

- **Blocks and mutation:** Put each statement in a block on its own line rather than squeezing several onto one line with semicolons. `fn f(arg: T) U` yields its final expression; don't write `-> U` or `return`. Declare writable bindings with `mut`, not `let mut`. In `impl`, use `self.field`. A `fn mut` method requires a writable pointer receiver: with `let count = &mut Count{value: 0}`, call `count.bump()`; a plain `mut` binding isn't enough. To share existing writable storage, pass `&mut value` to an `&mut T` parameter, not the obsolete `mut T` / `mut value` pointer syntax. Explicit dereference is `ptr.*`.
- **Maybe construction vs. patterns:** Declare `T?`; create a present value with `Maybe::new(value)` and an empty one with `Maybe::new<T>()` (or `Maybe::new()` when the type is known). `some(value)` and `none` are match patterns, not constructors. `.or(default)` supplies a fallback only when that fallback actually means the same thing as absence.
- **`try` propagates:** Without a catch, `try` on `T?` needs a Maybe-returning function; `try` on `T!E` needs a compatible Result-returning function. To turn absence into a `Result` error, use `match` or a catch clause such as `try value -> _ { Result::err("missing") }`. Use `Result::ok(value)` / `Result::err(error)` to construct and `ok(value)` / `err(error)` to match.
- **Tuples:** Use `let first, second = pair` instead of `pair.0` or `let (first, second) = pair`. In a tuple match, use `(some(a), some(b))` to bind inner values. A bare name binds the whole slot; `_` matches any value, not just `none`.
- **Strings:** Use `{expr}` for interpolation and `{{` / `}}` for literal braces in both quoted and raw strings. Don't use `<` to order `Str` values; for lexicographic ordering on the Go target, use `use go:strings` and compare `strings::Compare(a, b)` with zero.
- **Qualified calls:** Use `module::function(...)` for package functions and `value.method(...)` for methods. For terminal output, `use go:fmt` and call `fmt::Println(...)`, not `ard/io` or `fmt::println(...)`. Keep Go's exported spelling. Go comparability doesn't carry over: compare relevant fields rather than whole structs, and for a Go interface match on a concrete comparable type before comparing.
