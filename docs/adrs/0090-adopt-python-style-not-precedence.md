# 0090: Adopt Python-Style `not` Precedence

## Status

Accepted

## Context

Ard's prefix `not` used to consume the whole expression to its right. For
example, `not a and b` negated the conjunction, and `a and not b and c` parsed
as `a and not (b and c)`. This made ordinary combinations of predicates easy
to misread. Treating `not` like arithmetic unary minus would fix that problem
but would also change the meaning of `not x == y`.

## Decision

`not` binds more tightly than `and` and `or`, but less tightly than comparisons
(including chained comparisons). Repeated negation nests to the right. In the
following grammar excerpt, the other operator levels are unchanged:

```text
or_expr  := and_expr ('or' or_expr)?
and_expr := not_expr ('and' and_expr)?
not_expr := 'not' not_expr | comparison
```

Write `x != y and z` for inequality. With a chained comparison,
`not low < value < high and ready` means `(not (low < value < high)) and ready`.
To negate a conjunction, write `not (a and b)`. To use a negation as a tighter
operand, write parentheses, for example `x == (not y)`. Low-precedence
expressions such as `match`, `select`, and `try` also need grouping when used
as `not` operands.
The formatter preserves grouping required by these rules. The type checker
still requires a `Bool` operand; short-circuit semantics of `and` and `or` are
unchanged.

## Consequences

This is a breaking change, including for code that still compiles: the truth
value and which operands run may change. Review the original source using the
old grouping, then parenthesize the entire old operand before using the new
formatter. For example, `while not full or finished` becomes
`while not (full or finished)` to preserve when the loop stops. Do not use an
older formatter after adding the migration parentheses; it may remove them.
No automatic migration is provided.

Tree-sitter and Zed must use a grammar with the new precedence. The grammar
lives in a separate repository; updating the Ard submodule and Zed grammar
pins requires making the matching grammar revision available first.

## Related

- [ADR 0057](0057-separate-binding-mutability-from-reference-values.md) recorded the historical broad rule in its dereference discussion.
- [Control Flow guide](../../website/src/content/docs/guide/control-flow.md) includes migration examples.
