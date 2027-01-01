# 0138: Move a Part Out of a Value a Binding Owns

## Status

Accepted

## Context

ADR 0095 gave native programs built with the collector off one owner per
value, and refused to move a value out of storage the binding does not
own outright. A field of a struct was such storage whatever held the
struct: `let items = bag.items` was refused even when `bag` was a binding
the function had made and was done with. The program had to copy the
field, or, for a list, take its items one by one with `for own`.

Porting the compiler's lexer to Ard showed what that costs. `scan` makes a
`Lexer` with `let lexer = &mut Lexer::new(text)`, fills it, and returns
`(lexer.tokens, lexer.errors)`. Neither help the refusal gave fitted: a
copy of every token, or a borrow, which cannot be returned. The port
rebuilt both lists with `for own`, a second list and a push for every
token. The same shape came up with a binding the function declares, an
`own` parameter, the name a pattern gives the value `s.pop()` returned,
and `self` in a `fn mut` method.

## Decision

### The rule

A part of a value, a field or a tuple's element at any depth, reached
without going through a pointer other than the one a binding holds to a
cell of its own, may be moved out of the value when the value's storage
is owned outright by one binding of the function:

- a binding the function declares, including the item of a `for own`
  loop;
- an `own` parameter;
- a name a pattern binds to the part of a subject the match owns (one
  nothing else holds, as what `s.pop()` returns);
- a binding bound once to `&mut` of a new value, as `let l = &mut
  Lexer::new(text)`, which owns the cell it points at.

The part is left as the zeroes of its type, which is an empty value of
that type (below), and the binding is *partly moved*. Reading the moved
part, a part that holds it, or the whole value, which includes calling a
method on it, borrowing it, capturing it and moving it, is a use after the
move, until the binding is bound again or a value is assigned to the part
(`s.items = ..`), or to a part that holds it; a value assigned to a part
inside the moved one is refused, as nothing holds that part. Reading or
moving any other part is fine. What the binding frees at its end, or when
it is bound again, is what is left: the zeroes free nothing.

A move of a part is judged, as a move of a binding is, in the order its
statement runs, by path: an operand read in place before it from the part,
what holds it or what is in it, is copied where it is read when it copies
implicitly and refused otherwise, and a binding that borrows any of those
may not be used at or after it. The plan's verification of part moves
checks both on its own walk; which bindings borrow what, it takes from the
loans the borrow check records.

So `(lexer.tokens, lexer.errors)` moves both lists, and the lexer's other
fields are freed with it. This is wider than taking a field at the
struct's last use, which it includes: the lexer's own case takes two
fields in one expression.

### What is still refused

- A part of a value the binding does not own outright: the receiver of a
  method (`self`, in `fn` or `fn mut`), a parameter that is not `own`,
  what a pointer the function did not make points at, an element of a
  collection, a module binding, a name that refers to part of another
  value. The help names what to write: `.copy()`; for a parameter,
  declaring it `own`; for a list or a map that the function may change,
  `for own`, which leaves it empty.
- A part of a binding a closure or deferred work reads: they read it when
  they run, which the walk does not see.
- A part moved in the value of a `select`'s arm: every arm's value is made
  before one arm is chosen, so the part would be gone whichever runs.
- A part whose type has no empty value: a function value, a trait value,
  `Any`, a value of a type parameter (which may be either), or a struct,
  tuple, fixed array, Result or union holding one in place. The zeroes of
  a function or trait value are no function to call. A list, map or Maybe
  of them is fine: their zeroes hold none.
- Moving `self` or a field of it in a `fn mut` method stays refused. Doing
  it would change what the caller sees: the field would have to be left
  empty for the caller, as `for own` over a field leaves it, and the
  collector and the Go target would have to do the same. That is a change
  to the language, best made with an explicit form (a take or a swap), not
  implied by a move.

### Empty values

A moved part is left as zeroes, and every type a part may have makes them
an empty value: a string, a list or a map with nothing in it, a Maybe
with nothing in it, a Result that is an error holding an empty value, a
union whose first case is empty, and structs, tuples and fixed arrays of
these and numbers. So a read the check missed would read an empty value
and free nothing twice; a write to an emptied map stops the program with
a panic, as it has no table. Tests run such reads with the check off.

### Checks

The walk keeps the moved parts of each binding, by path, through branches
(joined), loops (a part moved in a pass is moved when the next pass
starts, so a loop that moves a part must put it back, or leave, before the
back edge) and early exits. The borrow check sees the move of the part's
path: a loan of the part or of anything holding it is in the way, a loan
of another field is not. After the walk, a binding a part was moved out
of that did not turn out to own its value is refused.

The plan's verification checks each such move on its own, with nothing
of the walk's: the binding is an owner or a box, the part lies in its
value and has an empty value, no closure or deferred work reads the
binding, and a forward walk of the function, in the order the native
backend evaluates (a call's arguments in their order, a select's arm
values before its bodies), finds no read of the part, of a part holding
it, or of the whole value between the move and the binding being bound
again or the part assigned. Disagreement is an internal error.

### A copy at the last use

A part of a type that copies implicitly, a string or a struct of strings,
is copied where it is taken. When the read is the binding's last use, as
lastuse.go decides for a binding read whole, the copy is a move of the
part instead, with nothing visible changing.

## Consequences

- The lexer returns its lists as they are.
- Collector-on builds and the Go target are unchanged: the rule is
  ownership's, which only a build without the collector runs.
- Two holes in the base check were found on the way and are separate
  work: a move inside a statement checked only against loans used after
  the statement, not later in it, and a `select` whose arm values the walk
  took as alternatives.
