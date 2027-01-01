# 0095: Adopt single-owner values for native programs without a collector

## Status

Proposed. A project can turn the collector off, and its program then frees
its values as their owners finish with them. No kind of value is known to be
left unfreed; the test programs under `compiler/native/testdata/nogc` each
exit with a handful of objects allocated. A fiber that never finishes keeps
what it holds, as a goroutine does.

Implemented so far:

- `[native] collector = false` in `ard.toml` turns the collector off for a
  project. A native build of that project fails on any violation of the move
  and borrow rules, and so does `ard check`; the program it produces never
  runs a collection.
- Such a program frees a value when the binding that owns it is bound or
  assigned again, when a field or pointee holding it is replaced, and when
  the owning function returns. A binding that gave its value up frees
  nothing. A list or map also releases its old storage when it grows, and
  frees an element that is overwritten or deleted. A value that is made and
  never bound, such as a list built in an argument, is freed when its
  statement is done. A closure's environment is freed with the function value
  that holds it, along with what it captured if the closure outlived the call
  that made it. `let xs = &mut []` owns the cell it makes.
- A binding declared in a block is freed when the block ends, and it is an
  error for anything that outlasts the block to still borrow it. Two kinds of
  binding wait for the function to return instead: one in a block whose
  value is a pointer, a function value, or a value read where the block
  holds it, any of which may refer to the binding; and one that deferred
  work mentions. Leaving a loop with `break` skips the end of its block, so
  what the pass held is freed when the function returns.
- A trait value or an `Any` made from a new value, or from one that is taken
  along with it, owns that value and frees it. One made from a value that is
  only lent, as when a binding is passed to a parameter of a trait type,
  refers to the value where it is and frees nothing.
- A function used where one returning nothing is expected is wrapped in an
  adapter the compiler makes. The adapter follows the same rule: it borrows
  the function it adapts unless that function is new or is taken with it.
- The value of `try`, of a conditional, or of a block is freed when its
  statement is done if nothing takes it. `try` on a result that a binding
  holds takes the result when its error owns storage, because a failure
  returns that error to the caller.
- A channel counts the values that refer to it. Copying one of them adds to
  the count and freeing one takes away; the last one frees the channel and
  whatever was sent on it and never received. This is the only count kept at
  run time besides the counted type.
- In a function with deferred work, a binding is freed when it is bound
  again, unless deferred work mentions it. Deferred work sees a binding as it
  was when the `defer` statement ran, so such a binding keeps the value of
  every pass through a loop until the function returns.
- Printing frees the strings it builds.
- A value that copies implicitly is moved instead where it is taken at the
  last use of its binding: no path reads the binding again before it is
  bound again, no pointer, closure, fiber, or deferred work can reach the
  binding, and the statement that takes it reads it nowhere else. The copy
  and the free of the original are both skipped, and no program can tell.
  Where the check cannot prove the use is the last, the value is copied, so
  the rule a program is written to stays the one below. The self-hosted
  lexer, which returns and stores tokens that hold strings, copies 2.6
  million strings a pass over 617 files instead of 6.5 million.
- A name given a part of another binding's value that copies implicitly,
  an element, a pattern's part or a loop's item, reads it where it is, as
  the same kind of optimisation. Where that binding is changed, moved or
  done with while the name, or a pointer to it or a closure that reads
  it, is still in use, the name takes a copy where it is bound instead,
  so it keeps the value it was given. A name given a
  part that owns storage borrows the value it is part of, and that value
  may not be moved, changed or freed while the name is in use.

- `own` parameters and `move` arguments are parsed, formatted, and checked
  against each other in every program: a binding passed to an `own` parameter
  must be written `move name`, and `move` may mark nothing else. This covers
  functions, methods, closures, trait methods, and function types. The
  built-in methods that store what they are given (`push`, `prepend`, the
  `set` of a list, slice, map or Maybe, a channel's `send`) take a binding
  as storing does, without `move`.
- `.copy()` works on the Go and native targets and in the interpreter. The Go
  target copies by reflection at run time; the native target generates a
  copier per type.
- The move rules and the borrow rules are checked: a value used after it was
  moved, a borrow stored or kept by a closure that outlives the call, a
  borrow of a local returned from its function, and a value moved, changed,
  or borrowed again while a borrow of it is still in use. A borrow counts as
  in use up to its last use, not to the end of its scope, and borrows of
  different fields of one value do not conflict.
- In a project that turns the collector off, a value can be changed in place
  through the `mut` binding that holds it: a list, map, or optional
  operation that changes its subject, and a `fn mut` method, on the binding or
  on a field reached from it. A closure that does so captures the binding
  itself. The change counts as a write for the borrow rules, so it is an
  error while a borrow of the value, or a loop over it, is still in use. A
  project that keeps the collector still needs a `&mut` pointer (ADR 0073).
- A pointer can be borrowed from like any other binding. A borrow made
  through the pointer `p` (`&p.items`, a loop over `p.items`, a copy of `p`,
  or a borrow returned by a call `p` was passed to) is a loan of `p` as well
  as of what `p` borrowed. While it is in use nothing may be changed through
  `p`, and if it is for writing nothing may be read through `p` either.
  Passing `p` to a `&T` parameter only reads through it. Binding `p` to
  another pointer ends the loans made through the old one.
- `ard ownership` measures existing code against the rules, and
  `ard ownership --check` reports violations. Neither affects a build.

## Context

The experimental native target compiles Ard without the Go toolchain or the Go
runtime. Go's garbage collector goes with them, so the target needs its own
answer for when memory is freed. Its first version uses a conservative
mark-sweep collector as a stand-in.

Ard's current semantics assume a collector:

- A pointer can outlive the storage it was taken from. ADR 0073 states that Ard
  has no borrow checker and that `&mut T` is not exclusive.
- List and map copies share storage (ADR 0057), and slices are shared views
  (ADR 0058).
- Closures capture `mut` bindings as shared slots.
- Pointers cross `async::start` freely (ADR 0033).
- Values can form cycles.

The first goal for the native target was no tracing collector and, as far as
possible, no runtime cost for memory management. Three models were compared:

| Model | Language change | Runtime cost |
| --- | --- | --- |
| Tracing collector | None | Pauses, higher peak memory, stack scanning |
| Reference counting everywhere | None; cycles leak | A count update on most pointer copies |
| Single ownership with checked borrows | Large | None |

Measuring existing projects against single ownership (see Measurement) showed
how much code the model rejects, and benchmarks showed the collector is not
the cost it was assumed to be: with the native collector, 9 of 11 benchmark
programs run faster than on the Go target, and peak memory is between level
with Go's and about twice it, apart from programs with very many fibers. The goal was therefore revised on 2026-12-24. The collector
stays, on three conditions:

- Ard keeps its semantics, or improves on the parts that only mirror Go.
- Native programs match or exceed the Go target's performance.
- The collector is the default, and the language has enough features to manage
  memory by hand and to turn the collector off.

Single ownership is how the third condition is met.

Go interoperability is not a constraint on this decision. The native target
excludes Go, so Go-returned pointers and Go callees that retain arguments are
out of scope.

## Decision

A native program is collected by default and keeps Ard's current semantics:
ADR 0057 and ADR 0073 apply unchanged, and nothing below is enforced.

A native program may turn the collector off. The switch is a project setting
in `ard.toml`, so it covers the whole program, dependencies included:

```toml
[native]
collector = false
```

In such a program every value
has exactly one owner and is freed when its owner goes out of scope. `&T` and
`&mut T` become borrows that the checker proves cannot outlive the storage
they point at. There are no lifetime annotations. The rest of this section
describes a program without a collector.

A program that satisfies these rules is meant to behave the same with the
collector on: once a list has one owner, whether two bindings would have
shared its storage can no longer be observed.

### Values

Structs, lists, maps, tuples, `Maybe`, `Result`, and unions are values owned by
the binding, field, or element that holds them.

Lists and maps stop sharing storage between copies. This is the "list and map
value semantics" work ADR 0073 deferred, and it lifts that ADR's restriction:
in-place operations such as `push` are allowed on a `mut` binding, and a
`fn mut` method can be called on one.

```ard
mut names: [Str] = []
names.push("ada")
```

`Str` is immutable, so a copy can never be observed to differ from its source.
`Str` values copy implicitly, and so does any value that holds strings but no
list, map, or other storage. The copy is a real one: where such a value is
read out of the binding, field, or collection that keeps it and bound,
stored, returned, or given to an `own` parameter, the taker gets bytes of its
own. Each string therefore has one owner and is freed with it. Reading a
string in place, such as passing it to a parameter that is not `own`, copies
nothing.

A value whose type is a type parameter moves, like one that owns storage: a
generic function is checked once for every type it may be used with.

### Moves and copies

A value read out of a list or a map with `at` or `get` still belongs to the
collection. It can be read in place, but keeping it, by binding, storing, or
returning it, needs `.copy()`. `let x = xs[i]` names the element in place,
unless the binding is also given other values: it then owns what it holds,
and the element is taken, copied when it copies implicitly and refused
when it owns storage. An element of a value nothing keeps, as in
`let x = rows()[0]`, is taken the same way, as that value is freed when
the statement is done.

No change is made through a name for an element, `mut row = rows[0]`,
whether it frees the storage the element still points at (`push`,
`pop`, a field that owns storage assigned) or writes inside it (`set`, an
element assigned, `sort`, a map's `set` and `delete`): the first frees
what the element still holds, and the second changes the element, where
with the collector the name is a copy. The help offers `&mut rows[i]`,
where the program can take it, and `rows[i].copy()`. A name for a value
that copies implicitly, a string, a struct of strings and numbers, a
Maybe of a string, takes its own copy where it is bound, and a name for
one that owns nothing, a number or a fixed array of numbers, holds its
own; a change through either is the name's alone.

A name given part of another value in place, by a binding, an assignment,
a pattern or a loop, keeps the value it was given when that part copies
implicitly: if what it reads is moved, assigned, changed in place, lent
for writing or freed while the name is in use, the name takes a copy
where it is given the part. A name for a part that owns storage borrows
what it reads, and those changes are errors while it is in use. A change
made through a pointer is a change to what it points at, and so is one
made through a copy of the pointer, by a call the pointer is given to for
writing, or by calling a closure that captured it. A call can change what
an argument read in place was read from, when another argument lends
that for writing; the argument is copied for the call, or refused when
it owns storage.

`or` has two sources, what it unwraps and its default. It is a new value
only when both are, and a name a pattern binds over a value that may come
from more than one place cannot be moved.

Binding, storing, or returning a value that owns storage moves it when that is
the binding's last use. Any other use is an error until the program writes
`.copy()`.

```ard
let a = [1, 2]
let b = a          // last use of a: moved
let c = b.copy()   // b is still used below
b.size()
```

`.copy()` is a method the compiler provides. It makes a deep copy, and exists
on a type when every part of the type can be copied:

| Type | `.copy()` |
| --- | --- |
| Lists, maps, structs, tuples, unions, `Maybe`, `Result`, `own T` | Yes, when their contents can be copied |
| Numbers, `Bool`, `Str`, enums | Yes; it returns the value |
| `&T`, `&mut T`, function values, `Any`, trait values, slices, Go types, the counted type | No |

Channels are handles to shared queues and copy implicitly: a copy of a value
that holds a channel holds the same channel.

Called on a pointer, `.copy()` copies the value it points at. A type that
declares its own method named `copy` keeps that method.

Generic code may copy a value whose type is, or holds, one of its type
parameters. Whether the copy exists is decided where the generic code is
used: a call, a function reference, or a method call that puts a type with no
copy in that parameter's place is an error at that use, and the error points
at the copy too. The requirement follows calls, so a generic function that
passes its own type parameter to one that copies requires the same of its
callers. Nothing is written in the signature; Ard has no constraints on type
parameters, and this decision does not add any.

```ard
fn twice(value: $T) [$T] {
  [value.copy(), value.copy()]
}

twice([1])            // [[1], [1]]
twice(fn() Int { 1 }) // error: fn() Int cannot be copied, and `twice`
                      //        copies a value of $T
```

### Parameters

A parameter borrows its argument. The caller keeps the value, and the callee
may read it but may not store it, return it, or pass it to a parameter that
takes ownership.

A parameter declared `own` takes ownership of its argument. The marker goes
before the parameter's name, which keeps it apart from the `own T` type. At
the call, the caller writes `move` before a binding it gives up, or passes a
copy or a new value.

```ard
fn total(xs: [Int]) Int { ... }          // reads: the caller keeps xs
fn keep(mut self, own xs: [Int]) { ... } // stores: the caller gives xs up

bag.keep(move names)    // names is gone after this call
bag.keep(names.copy())  // names is still usable
bag.keep(["ada"])       // a new value needs no marker
```

A function type marks the same thing before the parameter's type, since its
parameters have no names. Two function types that differ in `own` are
different types: a function that keeps its argument cannot stand in for one
that only reads it, or the reverse. A closure parameter written without a
type takes `own` from the function type it is checked against.

```ard
fn apply(f: fn(own [Int]) Int) Int { ... }

apply(fn(own xs: [Int]) Int { xs.size() })
apply(fn(xs) { xs.size() })   // xs is own, from apply's signature
```

What a call does to its arguments is therefore visible in the signature and
at the call, and never depends on the function's body.

A method borrows its receiver: `fn` reads it and `fn mut` writes it. A method
cannot move `self` or a field out of it.

A call that returns a borrow cannot be given a value made in its own
arguments, because that value is gone when the statement ends; the value has
to be bound to a name first.

A value cannot be moved out of storage the binding does not own outright: a
parameter that is not `own`, a field of another binding, the target of a
pointer, a module binding, the element a `for` loop is visiting, or a
closure's capture. Those need `.copy()`. A name bound by a pattern is part of
the matched value, so moving it moves the matched binding. (Amended by ADR
0138: a field of a value one binding of the function owns outright can be
moved out of it, which leaves that binding partly moved.)

A match on a value nothing holds, such as the result of a call, owns that
value. Each name a pattern binds owns the part it names and may give it
away, and the arm that runs frees whatever its pattern did not name.

### Borrows

A borrow may be a parameter or a local. A function may return a borrow derived
from one of its parameters, and the result is then tied to that argument.
That parameter has to be a borrow itself, `&T` or `&mut T`: a parameter
taken by value, `own` or not, and the receiver of a method that is not
`fn mut`, is the function's own copy and is gone when it returns, like a
local. A borrow of one cannot be returned, whether alone, inside a `Maybe` or a
`Result`, as the default of an `or` or one result of a match, from the
function's body or from a `try`'s catch block. A pattern's name is a copy
of the part it names kept in the function's frame, so a borrow of one
cannot be returned either, even when the matched value is the caller's.

A `mut` module binding owns what it holds, and assigning it frees what it
held. A name that reads part of one in place, a loop over one, or a borrow
of one, is tied to it, and a call counts as a change to it when the
function called, or one it calls, assigns or changes it; a call of a
function value or a trait method counts as a change to every module
binding some function changes, and a call into C as a call of every
function the program exports. A `mut` module binding is a loan root as a
binding is: it is lent, pointed into, read in place and changed by the
same rules, and a borrow a function returns of one is a loan of it the
caller holds. A borrow of one is not lent to a call that may assign it;
a name that reads one in place, captured by or passed to such a call, is
a reader, which the call changes the binding under and which is copied
or refused. A call of a name bound only to closures written in the
function counts as what those closures change. The finer rule for a
borrow lent to a call that may assign the binding (the callee treats
such a call as a change to whatever its pointer parameters reach) was
considered and deferred: `mut` module bindings are rare, and a `&mut` to
one alive across its assignment is against the exclusivity stated here.
Module bindings that are not `mut` are never freed.

A binding holds every loan of the value it is given, whatever gives it:
a declaration, an assignment, a pattern at any depth, or a `try`'s catch.
A pointer copied into a `Maybe` or a `Result` is a copy of the pointer,
and a holder of a loan is one of two kinds: a copy of a pointer, in a
name or inside a value, which still points at the same cell after a
write through another copy; or a reader of the storage, a name for a
part, a loop, a slice, a pattern name over a part, which such a write
can free. A closure that captured a binding for writing is a writer in
waiting: a read of the binding while it is held is refused, and calling
it, bare or taken out of a Maybe, a Result or any value that holds it,
is a change through what it captured. One table says what each access
(a read, a change, a hand-on of a pointer, a change through a copy, a
replacement of elements through a slice) does to each kind of holder (a
copy, a writing copy, a writer, a view, a view of an element, a name
that copies, a reader): nothing, a copy, or a refusal. A value carries
loans whenever it is or holds a pointer or a function value, and the
loans of everything it holds: a part taken out of it, by element, entry,
field or pattern, carries every loan the whole does. A borrow a call
returns carries the loans of every binding its function value, and every
function value it is given, may be read from, since a closure that
outlives its call owns what it captured and may return a borrow of that.
A closure that outlives its call and captures a `mut` binding takes the
cell the binding lives in, so the binding cannot be assigned again. The
plan verifier checks each call that returns a borrow against these rules
worked out independently: each binding the callee or an argument the
result may be of is read from (chosen by the operands' types at the call)
must be among the result's loans, or the call refused; a binding taken
out of a value that carries loans must carry them; and a loan of the
kind a copy of a pointer holds may be held only by a binding that can
hold that pointer. The verifier runs in every build without the
collector, so a plan that disagrees with itself is an error of the
compiler's and is never lowered. A loan is derived from the loan it
came from by one rule: what the binding that holds it can do with it. A
binding that can hold the pointer itself (a copy, a Maybe of one, a
function value that may have captured one) holds a copy's loan, which a
change through another copy leaves valid; anything else derived from a
copy, however the copy was obtained (a borrow of an element, a field or
a slice through it, a call's result, a pattern over it), reads what the
pointer points at, and a change through any copy is refused while it is
in use. A generic body is checked once for all its instantiations, so a
value of a type parameter may be a borrow: what a body returns, and what
a call returns of a type parameter, may be of what it was given or made,
and taking a borrow or a view by an `own` parameter takes the pointer,
not the temporary it points at. A generic body is checked first as if
every type parameter were a pointer, a view or a list a view may be of.
One that fails so is plain only: it is checked, and planned, as if no
type parameter held a pointer, and each use of it (a call, a closure, a
function value) that gives a type parameter a type holding a pointer or
a view is an error at the use. A generic body that hands its own type
parameter to a plain-only function fails the first check, so being
plain only carries up through generic callers; the classes are found
again until none changes. What a function may return a view of
(summarizeViews) includes a list given by value that it hands to a
function value or a trait method, and a body that returns a view of a
by-value list the summary does not show is refused, so the summary is
never trusted further than it was worked out. A generic body is plain
only for a rule it breaks when a type parameter is a borrow; a
disagreement of its plan with itself is the compiler's limitation, named
as such where a use is refused, and a test fails for each one in the
libraries and the test programs. A value of a type parameter taken out of
an owned wrapper (by a pattern, `expect` or destructuring) is that value,
with what it borrows, not a borrow of the wrapper; a value given to a call
whole, not as a list it may view, passes on what it borrows and lends no
place of its own; and a function value read out of a parameter given by
value, by any place, is the caller's, with what it keeps; so is one read
out of a method's receiver, `self`, which every call of the method ties to
where the receiver is (through a pointer it is called on, to what the
pointer is of), whether the method is a struct's, a generic struct's or a
trait's called on the value, on a trait value or through a pointer. A binding moved
into a call is not lent to what the call returns: the result carries what
the moved value carried (what a closure borrows), and the binding, no
longer holding it, may be given another value. Whether a value holds
a function value is one walk of its type (holdsFunction: through lists,
maps, Maybes, Results, tuples, unions, fixed arrays and structs, and a
type parameter in a generic body), used by the callee's `returned` and by
the caller's tie alike: a function may return what a function value read
out of a by-value parameter keeps only because every call given a value
that holds one ties its result to where that value is kept (keptAt),
through any place, a call in the place (`expect`, `at`, `get`, `slice`),
a pattern or a loop name. `map`, `and_then` and `map_err` of a Maybe or a
Result tie their result to the callback as a call given it does, and to
what they are called on; the verifier checks them as calls. Whether a
callback's result may borrow what it is given is asked of the callback as
of a function (summarizeViews, or a parameter that holds a function
value); a callback whose body is not known, a parameter, a field or a
call's result, may. One that returns a borrow only of what it captured is
tied to the captures, whatever it is called on.

A temporary (a value nothing keeps, made in a statement) is freed when
that statement is done, so a borrow of it is refused only if it is still
in use then. That is one rule for every operand of a call a returned
borrow may be of: an argument (a temporary, a borrow or a view of one, an
`or` whose default is new), the function value called (`mk().f()`,
`m.or(make()).f()`) and the value `map`, `and_then` or `map_err` is called
on. The mover records each such operand (mover.gone); the borrow checker
gives the call's result a loan of it, as a root of its own past the
function's bindings, and when the statement is done refuses the loan if a
binding still in use holds it (goneAfter), or if the function returns it.
A borrow used up within the statement, by a match whose arms copy out of
it, an argument to a call that returns nothing borrowed, an
interpolation, a comparison or `.size()`, is built; one bound to a name
used later, or walked by a loop, is refused with the operand's message
and help. The verifier asks the same functions: an operand the result may
refer into that is a temporary must be covered by that loan. Until this
rule, each such operand was refused wherever it was used, which refused
within-statement uses 647b17ec built correctly (a slice of a temporary
passed on, a function value called where it is made, a combinator on a
temporary). A combinator that takes a Result whose other side carries
over frees what the callback was given as soon as it returns, so on a
temporary it is still refused at once.

A name that reads a part of a value in place needs that value to outlive
the name. A binding's value does, until it is changed (the rules above);
a temporary's never does, however the part is reached: an element of a
slice of it, of a slice of a field of it, of an `or` or a block over it.
Such a name takes the part, as a copy when it copies implicitly
(ofTemporary, asking goneAfterStatement), and the verifier walks the place
apart, through views, unwrappings, `or`s and blocks, and requires every
value a name reading in place may be read from to be a binding's, a module
binding's or behind a pointer. Every rule that reasons from what a binding
is bound to asks one function for it (knownDefs): the function's own
`let`s and assignments are all a binding may hold only when it is not a
parameter or a capture, no closure assigns it, and no writable pointer is
taken to it; otherwise it may hold anything its type allows. That is what
whether a binding owns a cell, whether it holds only new values, whether a
name reads an element in place, and whether a pointer is read only use.
Two questions don't depend on when a closure runs, only on which functions
a function value may be: the callback summary and the module bindings a
call of the value may change. They ask everyDef instead (through
functionsOf). It returns every value the function's text gives the binding,
including what closures it makes assign to it at any depth. It's unknown only
for a parameter, a capture, or a binding a writable pointer is taken to.
A function value that a closure gives only `noop` is known not to change
a module binding.

A binding a closure assigns (a capture by slot) outlives the closure's
call. Before round twelve, neither side saw what the closure gave it. The
enclosing function's loans did not include the closure's assignment, and
the closure did not judge a slot capture at its end, where it was not even
in use. So a closure could give the binding a borrow of its own local, its
parameter, a temporary, a `mut` module binding, or a capture the
enclosing function then freed, and the binding read freed memory. This
happened at 647b17ec, with a `&`, a slice, a function value or a callback.
Now, in the closure, a slot capture is in use at the end, and wherever the
closure may return (its end, a catch block, a `try`) slotsKept refuses it if
it holds a loan of anything but a capture, an immutable module binding or
a pointer of the closure's own (whose loans are its own). In the enclosing
function, from the point a closure that stays is made, the binding holds
a loan of every capture of the closure and the closure's loans
(assignedBy, made read-only), added again whenever the binding is given
another value. A closure that outlives the call takes its captures, so
the binding cannot be read after it. The verifier does not read the loans
for either side. It walks every value assigned to the slot capture in the
closure and in closures it makes, through wrappers, results, call
arguments the result may be of, captures, and the definitions of the
closure's own borrow-holding bindings. In the closure, a root that is a
parameter, a binding of its own that holds no borrow, or a `mut` module
binding must have been refused. In the enclosing function, each capture
the walk reaches, mapped back through the closure's capture list, must be
among the roots of the binding's loans after every statement where it's in
use. A test turns both rules off and requires the verifier to report each
hole. Two refusals are conservative: a binding given a borrow of a `mut`
module binding in a closure, even if nothing changes the module binding;
and a binding once given a borrow of a closure's local and later given a
capture's, since assignments add loans rather than replace them. So is a
closure made again in a later pass of a loop: the next closure takes the
capture for writing while the binding still borrows it from the earlier pass.
From round ten through eleven, the verifier also reported an internal
error for `first(&G)`, a call returning a borrow of a module binding or a
part of one: it followed `placeRoot`, which stops at an element. It now
follows the same places bindingUnder does (globalUnder). A closure that
stores its own parameter, as `each(&xs, fn(s: &Str) { best = s })` does,
is refused, since the parameter may be a borrow of the caller's own
binding; the help says to keep a copy or an index. A function value held
in a field or an element and reassigned in a closure is still taken to
change every module binding when called: everyDef answers for bindings
only.

Where a value lies is decided once for every expression kind (storageOf,
with storage resolving what depends on the expression): a binding's or a
module binding's or behind a pointer; a part or a view of its operand's;
a pointer; new; lent until the statement ends; lasting as long as the
program; no storage at all; or handed on from an operand, which is
exactly what eachSource follows. A test fails for a kind added to AIR
until it is placed. fresh, and through it madeHere, are the "new" class;
goneAfterStatement adds the lent one; ofTemporary walks every part kind
to the value the part lies in; and the verifier's storageNamed accepts only
the named, static and storage-free classes. Before round thirteen each
rule listed kinds of its own, and some missed:
- The value a c::Handle lends, `names.value()[0]`, was not counted as gone
  after its statement. A name for a part of it read in place. At 647b17ec
  it read freed memory once the handle was deleted, and from c7fee347 the
  verifier stopped it as an internal error. The name now takes a `Str` or
  a value that copies implicitly, and a slice of it kept past the
  statement is refused with help to copy it first.
- The value an `Any` holds, `unsafe::cast<[Str]>(mkany()).expect("c")[0]`,
  was not a part of the `Any`. The same happened as for the handle.
- Embedded text bound to a name was an internal error from 166d3cf1. It
  is the program's own bytes, which freeing leaves alone, as a literal's.

A borrow of a
part of a value an expression yields, as `&pass(p)[0]` or
`&mp.or(p)[0]`, borrows whatever that value may be read from: each
binding it lies in, and the loans of a call's result. The verifier checks
every borrow or slice of a place a binding takes the same way, walking
the place apart instead of following it. A match
subject is read as a `let` is, before its arms run,
against every borrow an arm still uses. A call that returns a value holding a borrow is tied to every borrow
it is given, as one that returns the borrow itself. A call given a
pointer for writing changes only the first-level fields the function may
write through it, directly or through the functions it gives the pointer
to; a write anywhere in a field, through elements, map entries, slices
and unwrappings, writes that field. A summary is built the safe way
round: every use of the pointer writes everything unless it is
recognised as a read of a value that holds no pointer or function, a
write of a place in a named field, or the pointer given to a known
function, and every expression and statement kind has a decision. A
function that writes the whole value, or lets the pointer escape or
reach a function value, a trait method or C, may write every field. One
resolver says which binding and field a place lies in, for these
summaries and for the borrow check's changes; a place it cannot follow
is the whole binding. A
slice is a borrow of the list it views: a name that keeps one borrows the
list, a slice of a value nothing keeps lasts only for its statement, and
a function given a list by value may return a slice of it, which the
caller's call then borrows; a call whose argument may be a value gone
after the statement (an `or` with a new default, a conditional with a
new value in one branch) is refused when what it returns may borrow it,
as one whose argument is wholly new; an argument a returned borrow
cannot be of, as a key given by value to a lookup, is not in the way.
What may be gone is decided by one predicate for borrows and views alike:
a borrow of a new value, or a slice of a list that may be new, as it is
or inside a Maybe, a Result or a block's value. It applies to what a call
is given, to what a name is bound to and to what a function returns. A
function value or trait method given a list by value may return a view
of it, as a function may. A
write through a slice changes the list it
views, element by element: it leaves other views of that list valid, and
is checked against everything else that reads the list in place. A local function that calls itself keeps the
cell of its own binding, which the frame frees, and cannot be moved out
of it.

A borrow may not be stored in a struct field, a union, a collection, a module
binding, a `c::Handle` (ADR 0137), or `Any`, and a closure that outlives the
call that created it may not capture one. A closure given to `c::handle`
outlives that call.

A module binding's initializer is checked and lowered as a function that
returns the binding's value: what it makes and does not return is freed as
it returns, and it may not hand on another binding's value or keep a view
of one, as a function may not.

While a `&mut` borrow is live, nothing else may read or write the storage it
points at. This reverses ADR 0073's statement that `&mut T` is not exclusive.

`&mut T{...}` remains legal as a borrow of a fresh local value. It can be
passed down but not returned. `&mut` of a value the statement does not own,
such as a binding's value reached through `or`, what an `Any` holds, or
what a `c::Handle` lends, is refused unless only C is given it: the pointer
would be to a cell holding a copy of the value's descriptor, sharing its
storage, and a change that grows or replaces that storage would free what
the owner still holds. C writes the elements a pointer is to and cannot
grow or free them. A `&` or `&mut` kept past its statement (bound,
assigned, captured, stored or returned) must be of a value the statement
owns outright: a new value, or one every source of which is a literal, an
empty Maybe or an expression that never gives a value (`panic()`). Bound to a name, the value is boxed in a
cell the binding owns and frees, so a value someone else holds would be
freed twice.

An operand of a call or an operator that is read where it lies is in use
until the call or operator runs, not only while it is worked out. A
later operand of the same expression that moves what it was read from,
changes it or lends it for writing would have it read after the change:
an operand that copies implicitly is copied where it is evaluated, and
the copy freed with the statement's temporaries; one that owns storage,
or a borrow, is refused, with help to work the later operand out in a
statement of its own. Operands are taken in the order they are evaluated
(ArgOrder), which is the order they are written in; every arm of a
`select` works out its channel and value before the `select` chooses. A
move, a change or a `&mut` lend is judged against what is still in use
once it is done in that order, and against what the rest of the function
uses. What an operand reads is found from the loans the borrow check
gives each value on the way down to it (readRoots), including what a
call's result may borrow of what it was given. An assignment reads the
storage of its target before it works out the value, and the target
counts as used after the value's operands, so `xs[0] = take(move xs)` is
refused. The verifier (verifyOperands) checks each plan against this
with its own account of what an operand may read (mayReadFrom), over
every statement nested in a later operand.

Two kinds of borrow passed on as an operand are in the way of less, each
because the change leaves the place it points at where it was:

- A borrow of a binding's own slot, or of a field of it (`&xs`,
  `&b.items`), where the binding is not itself a pointer or a function
  value, points at the slot, not at the storage the value has at the
  time. A change to the value, one that grows its list or assigns the
  binding, is made in the slot, and the borrow reads the value as it is
  then. A move of the binding empties the slot, so only a move is in the
  way.
- The pointer itself, as the operand is written: `p`, a copy of it bound
  to a name, `&p.*`, or a borrow of a field of what it points at,
  `&p.items`. A name is a copy of `p` only when every value the
  function's text gives it is `p`, `&p.*` or a name that is a copy of
  `p`: one given a pointer a call returns, `let k = kid0(p)` where `kid0`
  returns `&mut n.kids[0]`, points into what `p` points at, even when it
  has `p`'s type, and so does one given such a pointer on any path. Each
  copy points where the pointer does, at the slot of what it
  points at or of a field of that, and a change through that pointer, or
  a copy of it, changes the value there and leaves the slot where it was,
  so `self.push(self.take_identifier())`, whose second call writes
  through `self`, is accepted. A change by another name, or through a
  pointer not copied from it, is still in the way: the rule does not
  follow which names and pointers reach one place. A borrow or a view a
  call makes through the pointer, `first(p)`, `view(p)` or
  `p.slice().expect(..)`, is not one of these: it points into the storage
  the value has, which a change through the pointer may free, and it is in
  the way of every change, through any pointer or name, and of a move of
  what it borrows, whole or a part.

A value read through either is read from what it points at, and is in the
way of any change to it.

Some programs that are correct as run are refused, because the same code
with other values is not:

- `&mut` of a value new on one path and empty or named on another
  (`&mut Maybe::new<[Str]>().or([])`, a match whose arms give an empty
  Maybe and a new value): the cell would own the new side while the
  statement frees it as a temporary. Accepting it needs the target taken
  rather than read.
- A `&` or `&mut` kept past its statement of a Maybe a binding holds, as
  `&{ me }` or `&me.expect(..)`: correct only while the binding is empty,
  and a double free once it is not.
- One value sent on two channels in one `select`: every arm's value is
  worked out before the `select` chooses, so both arms would take it. The
  help gives each arm a copy, or sends the value once after the `select`.
- A borrow or a view a call makes through a pointer, passed on whole,
  while a later operand writes through the pointer only in place
  (`ps(first(p), setfirst(p))`, where `setfirst` assigns `p[0]`): the
  borrow points at a slot of the list the write leaves where it is. To
  accept it the rule would need a summary of each pointer parameter that
  says its function writes only inside the storage it reaches, never
  replacing or growing it, and to know the borrow points at a slot of
  that storage and not into an element's own storage, which such a write
  frees. A possible later loosening.
- A change through a name for an element that writes only in the name's
  copy, and frees nothing: `mut b = bags[0]; b.n = 5`, where `Bag` holds
  a list. With the collector `b` is a copy, and the program prints `5 1`;
  without it the change is refused with the rest, and
  `mut b = bags[0].copy()` prints the same.
- A call that returns the borrow it was given, `pl(idl(&p.items),
  regs(q))`: the borrow points at a field's slot, as `&p.items` does, but
  the rule takes what a call returns to point into the storage. It would
  need to know the call returns its argument's place. So with a pointer:
  `let k = idp(p)`, where `idp` returns its argument, `let k =
  Maybe::new(p).expect("k")`, or a `match` whose every arm gives `p`, is
  not taken for a copy of `p`, and `shown(k, resetn(p))` is refused. A
  possible later loosening: a return summary that can say a function
  returns exactly its argument, not a part of what it points at, and a
  `match` or `if` whose every arm is a copy taken for one.
- A name given a copy of a pointer on one path and something else on
  another, where one operand reads through the pointer or the name and a
  later one writes through the other, even where the value the name holds
  there is the copy or the other: `mut k = kid0(p); k = p` or
  `mut k = p; k = &mut other`, then `shown(k, resetn(p))` or
  `shown(&p.*, resetn(k))`. The rule looks at every value the name is given,
  not at which one reaches the operand. A possible later loosening: the
  values that reach each use (reaching definitions), and the loans each of
  those carries rather than the union of all a name is ever given.

A known limitation: a generic struct instance's name cannot tell `&` from
`&mut`. After checking, `&T` and `&mut T` are one type (one TypeID), and
so are `Wrap<&Str>` and `Wrap<&mut Str>`, so a message that names such an
instance spells its argument `mut`. A call's type arguments are spelled as
the checker saw them (CallExprPayload.TypeArgNames, for messages only).
Making read-only part of a type's identity would fix it, and every
backend would then have to give the two one representation.

### Heap placement

There is no required spelling for an owning pointer. A function that creates a
value returns the value. The compiler places a value on the heap where the type
needs it: a field that makes a type contain itself, and a trait value.

`own T` is available to place a value on the heap deliberately, for example a
large struct that is moved often. An `own T` is still single-owner and is freed
with its holder. It changes where the bytes live, not who may keep them.

### Closures and fibers

A closure that is called before the function it was passed to returns may
capture borrows and `mut` bindings as it does today.

A function-typed parameter follows the parameter rule: unless it is declared
`own`, its closure stays within the call. This holds for declared functions,
function types, and trait methods, so a callback passed to `map` or `each`
needs no annotation. The checker rejects a body that stores a closure
parameter that is not `own`. A struct field of function type always owns its
closure.

```ard
fn each(xs: [Int], f: fn(Int)) { ... }                 // f stays in the call
fn on_click(mut self, own handler: fn(Event)) { ... }  // handler is kept
```

A function value has one owner, like any value that owns storage: it moves
where it is taken and cannot be copied.

A closure that is stored, returned, passed to an `own` parameter, or started
as a fiber owns what it captures. A captured `mut` binding moves into it, so the creator and any other
closure can no longer use that binding. A borrow such a closure returns
may be of what it owns, so it is tied to the closure value as a borrow a
function returns is tied to its argument, and a call of a closure nothing
keeps cannot return a borrow. A closure that stays within the call and
assigns a captured `mut` binding gives it a value of its own: the binding
owns what it holds, and the assignment frees what it replaces.

Fibers share no memory, except a `mut` module binding. `async::start` moves its
captures and channels move the values sent through them. A `mut` module
binding is reached by every fiber, and two that use one race; the compiler
warns about a read or an assignment of one in code a started fiber may run
(the function given to `async::start` and what it may call, directly, as a
function value of the type called, or as an implementation of the trait
method called; an export C may call from a thread of its own; a handler a
library starts a fiber for; a function value is followed back to the
closures it may be through names, parameters of functions only called
directly, and captures, and only a value that cannot be followed stands
for every function of its type), and says to keep the value in a `sync::Mutex`
held by a module binding that is not `mut`. It is a warning: the program is
built, and behaves as before.

The race does not depend on the memory model, so the warning is given on the
native target whichever the collector setting. A program built with the
collector gets this warning and nothing else from these rules: only the reach
of fibers is computed for it, not the move and borrow checks, and what it is
built from does not change. The warning says nothing about freeing, which
only a program without the collector does. The Go target does not give it.

With the collector a fiber may also hold a borrow of a `mut` module binding,
which a program without it refuses (a fiber cannot capture a borrow). A use
of such a borrow in code a fiber may run is warned about as a use of the
binding by name is, where the borrow comes into the function: a capture, or
a parameter. Which bindings hold one is worked out from the program's text,
with no borrow check: a binding given `&G` or `&mut G` (or a field, element
or slice of it), another binding that holds one, or a value made of one (a
struct, tuple, list, map, Maybe, Result, union or trait value, a part taken
out of one, or a block's value); a parameter a direct call gives one; a
capture of a binding that holds one where the closure is made. A borrow a
call returns, one sent over a channel, one given to a closure called as a
value or a trait method, and one bound by a pattern are not followed.

### Shared and graph-shaped data

Two tools are provided, chosen per data structure:

- **Handle tables.** One owner holds every element in a table and everything
  else stores an id. A stale id reads as `none`.
- **An opt-in counted type**, with a non-owning companion for back-links. The
  names `Shared<T>` and `Weak<T>` are placeholders. Because a counted value can
  have several holders, exclusivity cannot be proven for it at compile time:
  writes go through a scoped access that panics if another access to the same
  value is open. Counted values that hold each other are never freed. A counted
  value stays on the fiber that created it.

### Scope

These rules apply to native programs that turn the collector off. Collected
native programs and projects that target `go` keep ADR 0057 and ADR 0073
unchanged; a collected native program gets only the warning about a `mut`
module binding code a fiber runs uses (see Closures and fibers).

`own` parameters, `move` arguments, and `.copy()` are accepted everywhere. In
a collected program the two markers change nothing, and `.copy()` returns a value that shares no storage with its
source. `own T` and the counted type belong to programs without a collector.

Building one source tree for both targets is not a goal. A project picks a
target.

## Measurement

`ard ownership <file.ard>...` reports the constructs these rules reject or
require rewriting. It reads AIR and changes nothing about compilation. Run over
the non-test sources of five projects on 2026-12-24:

| Rule | cooper (34,340 lines) | cooper examples (11,405) | dram (1,409) | migrate (780) | sql (220) | decode (226) |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| Pointer stored in a field, union, or module binding | 160 | 80 | 1 | 0 | 6 | 0 |
| Collection of pointers in a signature or local | 34 | 56 | 0 | 0 | 0 | 0 |
| Outliving closure captures a pointer | 174 | 289 | 6 | 0 | 0 | 0 |
| Fiber captures a pointer | 8 | 25 | 0 | 0 | 0 | 0 |
| Pointer converted to `Any` | 51 | 1 | 3 | 0 | 0 | 1 |
| Returns a pointer to a value it creates | 54 | 25 | 0 | 0 | 0 | 0 |
| List or map read out of a field or pointer where it is taken | 78 | 4 | 8 | 1 | 0 | 0 |
| By-value parameter the callee stores or returns | 40 | 3 | 4 | 0 | 0 | 2 |
| Function value read out of a field where it is taken | 8 | 9 | 9 | 0 | 0 | 0 |

The first five rows have no direct equivalent under the model. The next two
and the last keep their meaning after a local edit.

The by-value parameter row counts the functions that would declare that
parameter `own`.

Constructs the model accepts unchanged, in cooper's library: 1,098 pointer
parameters, 45 closures that stay within the call, and 119 `&mut []` builders
that become plain bindings.

Reading the counts:

- Cooper accounts for almost everything rejected. Its retained node tree stores
  `&mut Node` in parents, children, and widgets, and 62 of its 174 flagged
  closures capture `self`.
- 23 of cooper's stored pointers, and all 6 in sql, point at Go types such as
  `sync::Mutex` and `sql::DB`, which a native target does not have.
- 21 of cooper's 174 closure findings are assumed: the closure is handed to a
  function value or trait method the analysis cannot see into.
- The report is flow-insensitive and infers how far each parameter travels
  from function bodies. The checker described below is flow-sensitive and
  reads `own` from signatures, so the two do not count the same things.

The rules are enforced by `ard ownership <file.ard>... --check`, and by a
native build of a project that turns the collector off. The projects measured
were written before `own` existed, so each parameter a function keeps is
reported. Over the top-level sources of three projects:

| | cooper | dram | migrate |
| --- | ---: | ---: | ---: |
| Move rules, parameters own their arguments (the rule first proposed) | 418 | 34 | 10 |
| Move rules, parameters borrow unless `own` | 149 | 13 | 1 |
| Move and borrow rules | 728 | 42 | 10 |

Of the 780 errors in the last row, 239 are a borrow stored in a field, a
struct, or a collection; 177 are a parameter the function keeps, most of them
function values, which declaring the parameter `own` fixes; 108 read a list,
map, or function value out of a field or pointer into a binding; 69 are a
borrow captured by a closure or fiber that outlives the call; 54 are a
function returning a pointer to a value it creates; and 49 are a borrow
converted to `Any`. Only 13 are a value read while it is borrowed for writing,
nearly all of the form `let w = &mut x` followed by a read of `x`, which
exists because a `mut` binding cannot be changed in place today.

## Consequences

- Existing programs keep working on the native target, because the collector
  is the default.
- A program without a collector needs no stack scanning and frees values at
  scope exit.
- The native target carries two memory models. The collector, the checker for
  these rules, and the code that frees values all have to be maintained.
- Fibers in a program without a collector can run on several cores without
  data races on Ard values, except a `mut` module binding two fibers use,
  which the compiler warns about. Collected programs do not get this, but
  a collected native program is given the same warning.
- Without a collector, list building gets shorter (the `&mut []` pattern
  becomes a `mut` binding), every implicit copy of a list or map becomes
  visible as `.copy()`, and programs built from pointer graphs must be
  restructured around handle tables or use the counted type. Cooper is the
  known case.
- The checker gains move checking, borrow checking, and escape inference for
  closures, with diagnostics for each.
- A library that satisfies these rules can be used by both kinds of program.
  A library that relies on the collector cannot be used without one.

## Open questions

- **A finer switch.** Whether the collector can be turned off for part of a
  program, such as a module or a region of code, and what collected code may
  then call in code written without one.
- **Parameter and `&T`.** A parameter of type `T` and one of type `&T` both
  let the callee read the caller's value. Whether both remain.
- **Element access.** `list.at(i)` and `map.get(k)` hand out an element that
  still belongs to its collection. The checker lets it be read in place and
  requires `.copy()` to keep it. Whether these should return a borrow in
  their type, rather than a value the checker treats specially, is open.
- **Private state.** Dram and cooper hide state by storing a pointer in an
  `Any` field. The replacement is a private field holding the state inline,
  which Ard does not have.
- **Slices.** `Slice<T>` is a shared view. Under these rules it is a
  borrow of the list it views and inherits their restrictions (see
  Borrows).
- **`mut Trait` values.** They hold a hidden `&mut T`. They become either a
  borrow or an owning value.
- **Standard library shape** of the handle table and the counted type.
- **Deferred work and panics.** Whether values are dropped when a panic
  unwinds.

## Related

- `docs/adrs/0020-support-recursive-struct-fields-through-indirection.md`
- `docs/adrs/0033-async-is-goroutines-and-channels.md`
- `docs/adrs/0057-separate-binding-mutability-from-reference-values.md`
- `docs/adrs/0058-represent-list-slices-as-fixed-length-shared-views.md`
- `docs/adrs/0073-adopt-explicit-pointer-types.md`
