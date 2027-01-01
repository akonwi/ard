---
title: Memory without the collector
description: The ownership rules of a native program that turns the garbage collector off.
---

A [native](/advanced/native-target/) program is garbage collected unless its
project turns the collector off:

```toml
target = "native"

[native]
collector = false
```

Without the collector every value has exactly one owner and is freed when
its owner goes out of scope. The compiler checks that a program never uses a
value after it has given it away, and never keeps a value it was only lent.
There are no lifetime annotations.

These rules apply only to a project that turns the collector off, apart
from the warning about [module bindings fibers use](#module-bindings-and-fibers),
which every native program gets. Everywhere else `own` and `move` are accepted
and change nothing, and `.copy()` makes a copy.

`ard ownership --check main.ard` reports where a program breaks the rules, and
so do `ard check` and building it. The language server reports them in the editor as the
file is typed, once the file has no other errors.

## Values have one owner

Structs, lists, maps, tuples, `Maybe`, `Result` and unions belong to the
binding, field or element that holds them.

Binding, storing or returning such a value moves it, when that is the last
use of the binding it came from. Using the binding afterwards is an error:

```ard
let a = [1, 2]
let b = a          // the last use of a: the list is b's now
let c = b.copy()   // b is used again below, so c needs a copy
b.size()
```

Numbers, `Bool`, `Str` and enums are copied wherever they go. So is a struct
that holds only those.

A struct that contains itself is not one of those. Each node of a linked
list owns the node after it, so the struct moves as a list does, and
`.copy()` copies every node:

```ard
struct Node {
  value: Int,
  next: Node?,
}

let a = Node{value: 1, next: Maybe::new()}
let b = a          // the node is b's now
```

## Copies

`.copy()` makes a deep copy. Every type has it whose parts can all be copied:

| Type | `.copy()` |
| --- | --- |
| Lists, maps, structs, tuples, unions, `Maybe`, `Result` | Yes, when their contents can be copied |
| Numbers, `Bool`, `Str`, enums | Yes |
| `&T`, `&mut T`, functions, `Any`, trait values, slices | No |

A channel is a handle to a queue that fibers share. Copying a value that
holds a channel gives a value that holds the same channel.

A value read out of a list or map with `at` or `get` still belongs to the
collection. It can be read where it is, and keeping it needs a copy:

```ard
let names = ["ada", "grace"]
let scores = [[90, 85], [70]]
let first = scores.at(0).or([]).copy()
```

`let row = scores[0]` names the element where it is, and the element
cannot be changed through that name, with `mut row = scores[0]` either:
`row.push(1)`, `row[0] = 1` and assigning a field of it are errors. To
change the element, take a pointer to it, `&mut scores[0]`, from a `mut`
binding; to change a separate value, bind a copy. A `mut` binding that is
also given other values owns what it holds, so an element it is given is
a copy, and has to be written as one when it owns storage:

```ard
mut row = scores[0].copy()
row = [100]
```

A name given a part of another value, an element (`let x = xs[0]`), a
part a pattern names, or a loop's item, holds a value of its own when the
part's type is copied wherever it goes, as a string or a struct of
strings is. The value it was given stays the same whatever then happens
to where it came from:

```ard
mut names = ["ada", "grace"]
let first = names[0]
names = ["alan"]
io::print(first)   // ada
```

When the part owns storage, as a list does, it is never copied without
`.copy()`. The name borrows the value it is part of, which cannot be
changed, moved or freed while the name is in use:

```ard
mut scores = [[90, 85], [70]]
let row = scores[0]
scores = [[100]]   // error: `scores` is assigned while `row` still borrows it
row.size()
```

Both hold however the name gets the part: bound to it, assigned it later
(`row = scores[1]`), or given it by a pattern or a loop. They hold too when
the part is read through a pointer, a `&mut` binding, a `&mut` parameter
or `self` in a `fn mut` method. What counts as a change then is any change
made through the pointer, through a copy of it, by a call it is given to
for writing, or by calling a closure that captured it. A copy of the
pointer is a copy however it is made: bound, assigned, put in a Maybe or
a Result and taken out again, or named by a pattern.

A call changes only the fields the function may write through the
pointer, itself or through the functions it gives the pointer to, so a
name for a part of another field is left alone:

```ard
impl Store {
  fn mut bump() { self.hits =+ 1 }

  fn mut work() Int {
    let row = self.rows[0]
    self.bump()          // writes `hits`, not `rows`
    row.size()
  }
}
```

A write anywhere inside a field writes that field: `self.rows[0][0] =
..`, `self.rows[0].push(..)` and `self.boxes[0].items = ..` all write
`rows` or `boxes`. A function that writes the whole value, or lets the
pointer go anywhere else (keeps it, captures it, returns it, gives it to
a function value), may write every field.

A slice is a view of the list it is of: a name that keeps one borrows
the list, which cannot be changed, moved or freed while the slice is in
use. A slice of a value nothing keeps, such as the list a call returns,
is good only for the statement that makes it. A function given a list by
value may return a slice of it; the slice then borrows the caller's list,
which cannot be a value that may be gone when the statement is done, such
as an `or` whose default is made there (a value the borrow cannot be of,
such as a key given by value to a lookup, can):

```ard
let v = whole(m.or(["d"]))   // error, when `v` is used later: the call returns a borrow,
                             //   and one of its arguments is a value that is gone after
                             //   this statement
```

The same holds for a slice of a value nothing keeps, or a borrow of one,
given to a call that returns a borrow, as it is or inside a Maybe:
`view(make().slice(start: 1).expect(".."))` and `first(Maybe::new(&"t"))`
cannot be kept past their statement, and binding `Maybe::new(&"t")` to a
name is refused. A function
value or a trait method given a list by value may return a slice of it,
as a function may.

Writing through a `&mut` slice replaces elements of the list it views:
other slices of the list see the change, but a loop over the list, or a
slice of one of its elements, cannot be in use while it happens, and a
name for an element, read through a slice or not, is copied. A slice of text, and the bytes of text,
are copies.

An element of a value nothing keeps, such as the list a call returns, is
freed with that value when the statement is done. A name for one holds it
only as a copy: one copied wherever it goes is copied, and one that owns
storage needs `.copy()`:

```ard
let first = names()[0]          // a copy of the string
let row = rows()[0].copy()      // a list needs the copy written
```

An argument is lent to the call for as long as it runs. When another
argument of the same call lends what it was read from for writing, as in
`update(xs[0], &mut xs)`, an argument that is copied wherever it goes is
copied for the call, and one that owns storage is refused: the call could
change it while it reads it.

The same holds for an operand read where it is, of a call or an operator,
while a later operand of the same expression moves or changes what it was
read from: `two(xs[0], clear(&mut xs))` and `s + grow(&mut s)` copy
`xs[0]` and `s` where they are read, and `size(rows[0],
consume(move rows))` is refused. A borrow of a binding, `&xs`, stays good
while its value changes, but not once the binding is moved. An assignment
reads the list it writes an element of before it works out the value, so
the value cannot move or change that list: `xs[0] = take(move xs)` and
`xs[1] = "{clear(&mut xs)}"` are refused; work the value out in a
statement of its own first.

## Changing a value through its binding

Without the collector a `mut` binding is enough to change the value it
holds in place: to call a method that changes its receiver, or `push` on a
list, on the binding itself.

```ard
mut names: [Str] = []
names.push("ada")
mut bag = Bag{items: []}
bag.add(4)                 // fn mut add(n: Int)
```

With the collector, on either target, such a call still needs a `&mut`
pointer, so this code stops building when the collector is turned back on:
"`.push()` requires a `&mut` receiver". Code that has to build both ways
holds the value through a pointer, which every mode accepts:

```ard
let names: &mut [Str] = &mut []
names.push("ada")
let bag = &mut Bag{items: []}
bag.add(4)
```

## Parameters

A parameter borrows its argument. The caller keeps the value. The function
may read it and may not store it, return it or give it away.

A parameter marked `own` takes its argument for good. The caller writes
`move` before a binding it gives up, or passes a copy or a new value:

```ard
struct Bag {
  items: [[Int]],
}

fn total(xs: [Int]) Int {
  mut sum = 0
  for x in xs {
    sum = sum + x
  }
  sum
}

fn keep(bag: &mut Bag, own xs: [Int]) {
  bag.items.push(xs)
}

fn main() {
  mut bag = Bag{items: []}
  let scores = [1, 2, 3]
  total(scores)               // lent: scores is still here
  keep(&mut bag, scores.copy()) // a copy is given, scores is still here
  keep(&mut bag, move scores)   // scores is given away
  keep(&mut bag, [4, 5])        // a new value needs no marker
}
```

What a call does with its arguments is always visible in the signature and
at the call. The built-in methods that store what they are given, `push`,
`prepend`, `set` and a channel's `send`, move a binding as storing it
does, and take it without `move`.

A function type says the same before the parameter's type: `fn(own [Int])
Int`. A function that keeps its argument and one that only reads it have
different types.

A method borrows the value it is called on. It cannot move `self`, or a
field out of it.

A function cannot return a borrow of a parameter it was given by value,
`own` or not, or of `self` in a method that is not `fn mut`, whether
alone, inside a `Maybe` or a `Result`, as the default of an `or`, or as
one result of a match. Such a parameter is the function's own copy and is
gone when it returns. Take the parameter as a borrow to hand back part of
the caller's value, or return a copy:

```ard
fn text_of(t: &Tok) &Str {   // not `t: Tok`
  &t.text
}
```

A pointer to a new value, as in `total(&[1, 2])`, is good for the statement
it is written in, and the value is freed when that statement is done. A call
cannot hand such a pointer back; bind the value to a name first. A binding
keeps the value for as long as the binding lasts: `let xs = &mut []`.

A trait value made from a pointer, as when a `&Square` is passed where a
`Shape` is wanted, refers to the value the pointer points at. It is good
for the call it is passed to and cannot be bound, stored or returned. A
trait value made from the value itself owns it.

## Taking the items of a list

A `for` loop lends each item to its body, so what it walks, a list, a map
or a fixed array, cannot be changed or given away until the loop is done,
unless the change is followed by a `break` on every path, after which the
loop reads nothing more of it.
To keep the items, write `own`
before the loop's variable. The loop then takes the list, and each item is
the body's: to give away with `move`, or to leave, in which case it is freed
as the loop moves on.

```ard
struct Node {
  name: Str,
  children: [Node],
}

fn renamed(own node: Node, prefix: Str) Node {
  mut changed = node
  changed.name = "{prefix}{changed.name}"
  let children: &mut [Node] = &mut []
  for own child in changed.children {
    children.push(renamed(move child, prefix))
  }
  changed.children = children.*
  changed
}
```

Every node of the tree given is in the tree handed back. Nothing is copied.

What the loop takes depends on where the list is:

- A binding is moved, as it would be by `move`. It cannot be used after the
  loop, and it has to be the function's to give: a parameter needs `own`.
- A list that is part of another value, a field or what a `&mut` reference
  points at, is taken out and an empty list is left in its place. That value
  has to be one the function may change. This is how a method empties a list
  it holds: `for own job in self.waiting`.
- A list made where the loop is written, such as a call's result, is simply
  the loop's.

Leaving the loop early is fine. The items it did not reach are freed.

A map is taken the same way, and gives up each key and value:

```ard
for own name, scores in by_name {
  keep(move name, move scores)
}
```

## Taking a tuple apart

`let numbers, name = pair` gives each element a name. An element that is
copied when it is taken, such as a string or a number, is copied, and the
tuple is left as it was. An element that moves, such as a list, takes the
whole tuple with it: `pair` is moved as `let other = pair` would move it,
and it cannot be used again.

```ard
fn longest(own pair: ([Str], Str)) Int {
  let words, title = pair
  // `pair` is gone; `words` and `title` own what it held.
  words.size() + title.size()
}
```

An element named `_` is freed with the rest of the tuple. A tuple the
function may not give away, such as a parameter without `own`, is taken
apart as a copy: `let words, title = pair.copy()`.

## Taking a field out of a value

A field, at any depth, can be moved out of a value one binding of the
function owns outright (a binding it declares, an `own` parameter, the item
of a `for own` loop, a name a pattern gives to a value nothing else holds,
or `let x = &mut T{..}`); the binding is then partly moved, and only the
field, what holds it and the whole value cannot be used until the binding
or the field is given a value again.

```ard
struct Lexer {
  tokens: [Token],
  errors: [ParseError],
  cursor: Int,
}

fn scan(text: Str) ([Token], [ParseError]) {
  let lexer = &mut Lexer::new(text)
  lexer.scan()
  (lexer.tokens, lexer.errors)   // both lists are taken; the rest is freed
}
```

Other fields stay readable, and assigning the moved field itself makes the
value whole again (assigning a field inside it does not, as there is no
value around that field to assign into):

```ard
mut bag = make_bag()
let items = bag.items      // `bag` is partly moved
io::print(bag.name)        // another field: fine
bag.items = []             // whole again
keep(move bag)
```

The field is left empty where it was: an empty string, list or map, a
`Maybe` with nothing in it. A field that has no empty value, a function
value or a trait value, or a struct holding one, is not moved; move the
struct whole, or keep the function in a `Maybe`. A field is not moved
either out of a binding a closure or deferred work reads, since they read
it when they run, or in the value of a `select`'s arm, since every arm's
value is made before one is chosen. Within one statement, moving the field
is a move like any other: an earlier operand that reads it where it is,
as `two(s.names[0], take(s.names))`, is copied there when it is a string and
refused otherwise, and a borrow of it cannot be used once it is moved.

A field that copies implicitly, such as a string, is copied when it is
taken, unless that is the binding's last use, where it is taken out as a
moving one is.

## What cannot be moved

A value cannot be moved out of something the binding does not own outright:
a parameter that is not `own`, `self` in a method, what a pointer the
function did not make points at, a module-level binding, the item a plain
`for` loop is on, or what a closure captured. Those need `.copy()`; a
parameter can be declared `own` instead. A list or a map in a field the
function may change can be taken whole by a `for own` loop, as above, which
leaves it empty.

A part of an element is the collection's as the element is, so
`let items = bags[0].items` needs a copy too. A field of a value that a call
just returned can be taken, since nothing else holds that value: in
`let items = make_bag().items` the list is `items`'s, and the rest of the bag
is freed when the statement is done. So can a field of what `expect`, `or`
or `try` takes out of such a value: `find_bag().expect("there").items`.

## `map`, `and_then` and `map_err`

The function given to `map`, `and_then` or `map_err` reads the value and
returns a new one. On a `Maybe` the result is new altogether, and the
`Maybe` it was made from is still there afterwards:

```ard
let found: [Int]? = find(id)
let sizes = found.map(fn(xs: [Int]) Int { xs.size() })
found.is_some()    // found is still here
```

A `Result` has another side, which carries over into the result as it is.
A message (`Str`) that carries over is copied. A side that owns storage,
such as a list of problems, cannot be in both, so a result that is kept
takes the `Result` it was made from:

```ard
let parsed: [Int]![Str] = parse(text)
let count = parsed.map(fn(xs: [Int]) Int { xs.size() })
// parsed has been moved into count
```

A result that is only read where it is made takes nothing:
`parsed.map(count).is_ok()` leaves `parsed` in place.

## `ok`, `err`, `expect` and `or`

`or` hands out the value it unwraps or, when there is none, its default.
When the default is a binding, or part of one, read where the `or` is,
it takes nothing of either: `none().or(names).size()` leaves `names` in
place. Kept, the `or` takes its default as it takes what it unwraps.

A value that may come from more than one place, as `r.or(fallback)` or a
conditional may, belongs to no one binding, so a name a pattern binds
over it can be read but not moved; moving it needs `.copy()`.

`result.ok()`, `result.err()`, `expect`, `expect_err` and `or` each give
one side of a `Result`. Read where the `Result` is, they take nothing:
`parsed.err().is_some()` leaves `parsed` in place. Kept, the side that owns
storage takes the `Result` with it, and whatever the other side held is
freed:

```ard
let parsed: [Int]![Str] = parse(text)
let problems = parsed.err()
// parsed has been moved into problems
```

## Module bindings

A `mut` module binding owns what it holds, and assigning it frees what it
held. Any call may assign one, the function called or one it calls, so a
name that reads part of a `mut` module binding where it is, a loop over
one, or a borrow of one, is tied to it across calls. A call counts as a
change to it when the function called, or one it calls, assigns or
changes it, and a call of a function value or a trait method counts as a
change to every module binding some function changes. A name for a part
copied wherever it goes then takes a copy, and a part that owns storage,
a loop over the binding, or a borrow of it, is refused across such a
call:

```ard
mut names: [Str] = ["ada"]

fn reset() {
  names = []
}

fn main() {
  let first = names[0]   // a copy, as reset() is called while it is in use
  reset()
  for name in names {
    reset()              // error: `names` is changed by the call while the
  }                      //        loop or match that is reading it still borrows it
}
```

A `mut` module binding is lent, pointed into and read in place by the
same rules as a binding of a function. A function may return a borrow of
one: the caller holds that borrow as a loan of the binding, and a call
that may assign the binding is refused while it is in use. A borrow of
one, `&names` or `&mut names`, is not lent to a call that may assign it;
a name that reads it in place, captured by a closure the call is given,
is not lent, and is copied or refused as across any call that may
assign it. A call into C counts as calling every function the program
exports, and a call of a closure a name holds counts as what that
closure does.

A module binding that is not `mut` is never freed, and is read where it is.

A module binding's initializer is checked as a function that returns the
binding's value, and what it makes along the way is freed as a function's
is. It can't hand on another binding's value, `let b = a`, or keep a slice
of one; write `a.copy()`.

### Module bindings and fibers

Fibers run at once, on as many threads as there are processors, and one
may be stopped between any two steps of another. Two fibers that use the
same `mut` module binding race, and without the collector an assignment in
one frees what the other may be reading. The compiler warns about a read
or an assignment of a `mut` module binding in code a fiber may run: the
function given to `async::start` and what it calls, a function C may call
from a thread of its own, and a handler `ard/http` runs for a connection.
A function value is followed back to the closures it may be, through
names, parameters and captures, so a helper that starts what it is given
roots only what its callers give it.
The program is still built.

The fibers race with the collector too, so this warning is given on the
native target whichever the collector setting. It is the only one of these
rules a collected program is held to. With the collector a fiber may also
capture a borrow of a `mut` module binding, `let p = &mut G`, or be given
one; a use of it in code the fiber runs is warned about too.

To share a value between fibers, keep it in a `sync::Mutex` held by a
module binding that is not `mut`:

```ard
use ard/async
use ard/io
use ard/sync

let hits = sync::Mutex::new(0)

fn main() {
  let done = Chan::new<Bool>(4)
  for i in 0..3 {
    async::start(fn() {
      hits.use(fn(n: &mut Int) {
        n.* = n.* + 1
      })
      done.send(true)
    })
  }
  for i in 0..3 {
    done.recv()
  }
  io::print("{hits.get()}")   // 4
}
```

Or give each fiber the value it needs when it starts, or keep the value in
one fiber and send it what to change over a channel.

## Closures

A closure that stays within the call that made it borrows what it
captures, and one that assigns a `mut` binding it captured gives that
binding a value of its own: the binding owns what it holds, and the
assignment frees the value it replaces. Such a closure borrows the
binding for writing wherever it is kept, bare or inside a Maybe or a
Result, so the binding cannot be read while it is held:

```ard
mut xs = ["a"]
let later: (fn())? = Maybe::new(fn() { xs = [] })
let x = xs[0]           // error: `xs` is read while `later` still borrows it for writing
```

A binding that holds a borrow, a slice or a function value, which a
closure assigns, outlives the closure's call. Inside the closure, it can be
given a borrow only of what the enclosing function keeps: what the closure
captured, or a module binding no code assigns. It can't be given a borrow
of the closure's own bindings, its parameters, a value made for one
statement, or a `mut` module binding. In the enclosing function, from the
point the closure is made, the binding borrows everything the closure
captured, whatever it's given afterwards:

```ard
mut r = first(&xs)
let g = fn() { r = first(&ys) }
g()
ys = ["b"]              // error: `ys` is assigned while `r` still borrows it
let h = fn() {
  let loc = ["c"]
  r = first(&loc)       // error: `r` keeps a borrow of `loc` after the closure returns
}
```

A closure that outlives the call that made it owns copies of what it
captured, and takes a `mut` binding it captured along with the place the
binding lives in: the binding cannot be assigned again afterwards.

```ard
mut s = "a"
let later = [fn() { s = "c" }]
s = "b"                 // error: `s` is assigned after a closure that outlives this call took it
```

A borrow such a closure returns may be of what it owns, so the borrow is
tied to the closure value as a borrow a function returns is tied to its
`&` argument, wherever the closure is kept: in a name, a list, a map, a
field or a Maybe, or given to the call. The closure, and what holds it,
cannot be replaced or freed while the borrow is in use, and calling a
closure nothing keeps, as in `make()()`, cannot hand back a borrow. A closure that calls a function value it captured returns
what that value returns, so its result borrows that binding too, and a
function given a closure `own` cannot return what the closure returns:
it frees the closure as it returns.

A local function that calls itself keeps its own binding, which is freed
with the function that declares it. It can be called there, passed to a
call and captured by a closure that stays, but not returned or kept:
declare it at module scope instead.

A closure moved into a call, as in `let g = keep(move f)`, belongs to
what the call returns: `f` can be given another closure, and what `g`
returns borrows what the closure borrowed.

`map`, `and_then` and `map_err` hand back what their callback returns,
so a result that borrows what the callback captured is in use as long
as that borrow is:

```ard
mut xs = ["a"]
let m = Maybe::new(0).map(fn(i: Int) Slice<Str> { xs.slice(start: i).expect("s") })
xs = []                 // error: `xs` is assigned while `m` still borrows it
```

A value nothing keeps, such as what a call returns, is freed when the
statement that makes it is done. A borrow of it can be used within that
statement, but not kept past it. That holds for an argument, for a
function value called where it is made, and for the value `map` is called
on when the callback returns a view of what it is given:

```ard
io::print(view(load())[0])                       // fine: used up here
let v = load().map(fn(l: [Str]) Slice<Str> { l.slice().expect("s") })
io::print(v.expect("v")[0])                      // error: the value it is called on
                                                 //        is gone after the statement
let loaded = load()
let w = loaded.map(fn(l: [Str]) Slice<Str> { l.slice().expect("s") })  // fine
let n = load().map(fn(l: [Str]) Int { l.size() })                       // fine
```

A callback that returns a borrow only of what it captured borrows that,
whatever it is called on. A callback that is a parameter or a field may
return a view of what it is given, as far as the compiler can tell.

A method that calls a function value its receiver keeps, as
`fn get() &Str { self.h.f() }`, returns a borrow of what that function
value keeps, and the call is in use as long as the result is: the value it
is called on cannot be changed meanwhile.

A function value called out of an `or` whose default is made on the spot,
as `m.get("k").or(make()).f()`, is gone after the statement when the
default is used, so what it returns can be used only there. To keep it,
bind the default first, `let d = make()`, then `m.get("k").or(d).f()`.

A borrow of a part of what an expression gives, as `&pass(p)[0]` or
`&m.or(p)[0]`, borrows whatever that value is read from, as `&p[0]` does.

A borrow taken through a copy of a pointer, however the copy was made,
is a borrow of what the pointer points at: a change through any copy
cannot be made while it is in use, and neither can one while a closure's
result that reads through a pointer it captured is in use:

```ard
let p: &mut [Str] = &mut ["a"]
let first = fn() &Str { &p[0] }
let r = first()
let q = p
q.* = []                // error: `p` is used for writing while `r` still borrows it
```

## Generic code

Generic code may copy a value of one of its type parameters. Whether that is
allowed is checked where the code is used:

```ard
fn twice(value: $T) [$T] {
  [value.copy(), value.copy()]
}
```

`twice([1])` is fine. `twice` given a function is an error at that call,
because a function has no copy.

Without the collector, a generic function is checked once for every type
it may be used with, first as if each type parameter were a borrow. One
that is sound only when none is, because it keeps a value of one in a
list, a struct or a channel, or returns what a function value makes of a
borrow of its own binding, can be used only with types that own their
values; using it with a borrow or a slice is an error at that use:

```ard
let views = list::map(lists, whole)   // error: `map` cannot be used with `$B` as `Slice<Str>`
```

The help with such an error comes from the reason: change the function
as it says, or use it only with types that hold no borrow or view. A
value taken out of an owned `Maybe` or `Result` by a pattern or `expect`
is that value, so `fn first(own a: $T?) $T` is not plain only.

A borrow or a slice of a temporary cannot be given to a generic function
that may return it. A function given a list by value that hands it to a
function value may return a slice the function value made of it, so a
call to it borrows the list, as a call to one that slices it does.

## Handles for C

A [`c::Handle`](/advanced/c-interop/#handles) owns its value. `c::handle`
takes the value it is given, and `delete()` frees it:

```ard
let handler = fn(code: Int32) { io::print("{code}") }
let handle = c::handle<fn(Int32)>(handler)
// handler has been moved into the handle
```

`value()` lends the value until the end of the statement that calls it.
Call it, call a method on it, or pass it to a parameter that borrows it,
there and then. Binding it to a name, returning it or storing it is an
error; write `.copy()` to keep a copy. A `Str` is copied as it is bound,
and so is a `Str` element or field of the value, as in
`let first = names.value()[0]`. A slice of the value can't be kept past
the statement.

```ard
handle.value()(7)                     // fine
let names = c::handle<[Str]>(["ada"])
let size = names.value().size()       // fine
let lent = names.value()              // error: bind a copy instead
let copied = names.value().copy()     // fine
```

C may give the handle to an export that deletes it while its value is lent,
as may another fiber. The value is then freed when the statement it is lent
to ends. A `for` loop over `value()` is lent the value until the loop is
done.

A handle can't hold a borrow or a slice, or a value that holds one: it
lasts until C deletes it, longer than any borrow can be checked for. Give
the handle the value itself, and reach it through `value()`. A closure
given to `c::handle` owns what it captures, so a `mut` binding it assigns
is the closure's from then on: the function that made the closure can't
read or assign the binding afterwards, where with the collector the two
share it. Keep a value they both change in a `mut` module binding.
`&mut h.value()` is an error, as `&mut` of any value the statement doesn't
own is: a change through it could free what the handle still holds. Copy
the value to change it, or keep state that an export changes in a `mut`
module binding.

```ard
fn context() c::Handle<[Int32]> {
  mut xs: [Int32] = [5, 6]
  c::handle<&mut [Int32]>(&mut xs)   // error: a borrow in a handle
  c::handle<[Int32]>(xs)             // fine: the handle owns the list
}
```

A pointer to Ard data that C is given for a call is checked against what
an export C calls meanwhile may do:

- `&mut` of a `mut` module binding is refused when an export the call may
  run could assign the binding.
- `&mut h.value()` may be given to C, which writes the elements it points
  at; an export that deletes the handle meanwhile waits for the statement.
- A pointer to a function's own binding is out of every export's reach.

C must not keep such a pointer after the call returns. Nothing checks
that: it is C's side of the contract.

## The standard library

`ard/list` copies the items it returns in a project without the collector,
so `list::keep`, `list::drop`, `list::find`, `list::concat` and
`list::partition` need a list whose items can be copied.
