package ownership

import (
	"fmt"
	"strings"
	"testing"
)

// moveLines renders diagnostics as "line: message" lines, followed by the
// related line and note when there is one.
func moveLines(diagnostics []Diagnostic) []string {
	lines := make([]string, 0, len(diagnostics))
	for _, d := range diagnostics {
		line := fmt.Sprintf("%d: %s", d.Pos.Line, d.Message)
		if d.Related.Line > 0 {
			line += fmt.Sprintf(" [%d: %s]", d.Related.Line, d.RelatedNote)
		}
		lines = append(lines, line)
	}
	return lines
}

const bagDecl = `struct Bag {
  items: [Int],
}

impl Bag {
  fn total() Int {
    self.items.size()
  }
}

fn sum(xs: [Int]) Int {
  xs.size()
}

fn take(own xs: [Int]) Int {
  xs.size()
}

fn peek(xs: &[Int]) Int {
  xs.size()
}
`

func TestCheckMoves(t *testing.T) {
	// Line numbers in want count from the first line of body, which follows
	// bagDecl.
	tests := []struct {
		name string
		body string
		want []string
	}{
		{
			name: "a binding moves at its last use",
			body: `fn main() {
  let a = [1, 2]
  let b = a
  b.size()
}`,
		},
		{
			name: "a binding used after it is bound elsewhere",
			body: `fn main() {
  let a = [1, 2]
  let b = a
  a.size()
  b.size()
}`,
			want: []string{"4: `a` is used after it was moved [3: moved here: bound to `b`]"},
		},
		{
			name: "one move is reported at its first later use only",
			body: `fn main() {
  let a = [1, 2]
  let b = a
  a.size()
  a.size()
  b.size()
}`,
			want: []string{"4: `a` is used after it was moved [3: moved here: bound to `b`]"},
		},
		{
			name: "an argument stays with the caller",
			body: `fn main() {
  let a = [1, 2]
  sum(a)
  a.size()
}`,
		},
		{
			name: "an own parameter takes its argument",
			body: `fn main() {
  let a = [1, 2]
  take(move a)
  a.size()
}`,
			want: []string{"4: `a` is used after it was moved [3: moved here: passed to `take`]"},
		},
		{
			name: "a borrowed argument stays with the caller",
			body: `fn main() {
  let a = [1, 2]
  peek(&a)
  a.size()
}`,
		},
		{
			name: "a method borrows its receiver",
			body: `fn main() {
  let bag = Bag{items: [1]}
  bag.total()
  bag.total()
}`,
		},
		{
			name: "values without storage copy freely",
			body: `struct Point {
  x: Int,
  name: Str,
}

fn show(p: Point) Int {
  p.x
}

fn main() {
  let p = Point{x: 1, name: "a"}
  show(p)
  show(p)
  let s = "text"
  let t = s
  s.size() + t.size()
}`,
		},
		{
			name: "a move on one branch counts after the branches join",
			body: `fn main() {
  let a = [1, 2]
  if a.size() > 1 {
    take(move a)
  }
  a.size()
}`,
			want: []string{"6: `a` is used after it was moved [4: moved here: passed to `take`]"},
		},
		{
			name: "a move on every branch with no later use",
			body: `fn main() {
  let a = [1, 2]
  if a.size() > 1 {
    take(move a)
  } else {
    take(move a)
  }
}`,
		},
		{
			name: "a move inside a loop reaches the next pass",
			body: `fn main() {
  let a = [1, 2]
  mut i = 0
  while i < 2 {
    take(move a)
    i = i + 1
  }
}`,
			want: []string{"5: `a` was moved in an earlier pass through this loop [5: moved here: passed to `take`]"},
		},
		{
			name: "a binding made inside the loop is new on each pass",
			body: `fn main() {
  mut i = 0
  while i < 2 {
    let a = [i]
    take(move a)
    i = i + 1
  }
}`,
		},
		{
			name: "a move before a break does not reach the next pass",
			body: `fn main() {
  let a = [1, 2]
  mut i = 0
  while i < 2 {
    if i == 1 {
      take(move a)
      break
    }
    i = i + 1
  }
}`,
		},
		{
			name: "assigning a new value makes the binding usable again",
			body: `fn main() {
  mut a = [1, 2]
  let b = a
  a = [3]
  a.size() + b.size()
}`,
		},
		{
			name: "a struct is not used whole after a field is moved out of it",
			body: `fn main() {
  let bag = Bag{items: [1]}
  let items = bag.items
  items.size() + bag.total()
}`,
			want: []string{"4: `bag` is used after `bag.items` was moved [3: moved here: bound to `items`]"},
		},
		{
			name: "taking a tuple apart takes it when an element moves",
			body: `fn main() {
  let pair = ([1], "one")
  let items, name = pair
  let again, _ = pair
  items.size() + name.size() + again.size()
}`,
			want: []string{"4: `pair` is used after it was moved [3: moved here: taken apart]"},
		},
		{
			name: "a tuple whose elements are all copied is read where it is",
			body: `fn main() {
  let pair = ([1], "one")
  let _, name = pair
  let items, also = pair
  items.size() + name.size() + also.size()
}`,
		},
		{
			name: "a borrowed tuple cannot be taken apart",
			body: `fn first(pair: ([Int], Str)) Int {
  let items, _ = pair
  items.size()
}`,
			want: []string{"2: `pair` cannot be moved: it belongs to the caller"},
		},
		{
			name: "a tuple in a field can be taken apart",
			body: `struct Kept {
  pair: ([Int], Str),
}

fn main() {
  let kept = Kept{pair: ([1], "one")}
  let items, _ = kept.pair
  items.size()
}`,
		},
		{
			name: "keeping a side of a Result takes the Result",
			body: `fn parse() [Int]![Str] {
  Result::ok([1])
}

fn main() {
  let parsed = parse()
  let values = parsed.ok()
  values.is_some() and parsed.is_ok()
}`,
			want: []string{"8: `parsed` is used after it was moved [7: moved here: bound to `values`]"},
		},
		{
			name: "a side of a Result is read where the Result is",
			body: `fn parse() [Int]![Str] {
  Result::ok([1])
}

fn main() {
  let parsed = parse()
  parsed.ok().is_some() and parsed.err().is_none() and parsed.is_ok()
}`,
		},
		{
			name: "a side cannot be kept from a Result that is borrowed",
			body: `fn problems(parsed: [Int]![Str]) Int {
  let found = parsed.err()
  found.or([]).size()
}`,
			want: []string{"2: `parsed` cannot be moved: it belongs to the caller"},
		},
		{
			name: "the error taken from a Result takes the Result",
			body: `fn parse() [Int]![Str] {
  Result::err(["bad"])
}

fn main() {
  let parsed = parse()
  let found = parsed.expect_err("an error")
  found.size() + parsed.or([]).size()
}`,
			want: []string{"8: `parsed` is used after it was moved [7: moved here: bound to `found`]"},
		},
		{
			name: "a method cannot give away its receiver's field",
			body: `impl Bag {
  fn take() [Int] {
    self.items
  }
}`,
			want: []string{"3: `self.items` cannot be moved out of `self`: it belongs to the method's caller"},
		},
		{
			name: "a field of a temporary can be moved out",
			body: `fn make() Bag {
  Bag{items: [1]}
}

fn main() {
  let items = make().items
  items.size()
}`,
		},
		{
			name: "storing a binding moves it",
			body: `fn main() {
  let a = [1, 2]
  let bag = Bag{items: a}
  a.size() + bag.total()
}`,
			want: []string{"4: `a` is used after it was moved [3: moved here: stored in field `items` of a new `Bag`]"},
		},
		{
			name: "a field that takes a binding is named when a later part of the statement uses it",
			body: `fn main() {
  let a = [1, 2]
  let both = (Bag{items: a}, a.size())
  both
}`,
			want: []string{"3: `a` is used after it was moved [3: moved here: stored in field `items` of a new `Bag`]"},
		},
		{
			name: "moving a pattern binding moves the subject",
			body: `fn main() {
  let m = Maybe::new([1, 2])
  match m {
    xs => take(move xs),
    _ => 0,
  }
  m.is_some()
}`,
			want: []string{"7: `m` is used after it was moved [4: moved here: passed to `take`]"},
		},
		{
			name: "a pattern binding over a field cannot be moved",
			body: `struct Box {
  inner: [Int]?,
}

fn main() {
  let box = Box{inner: Maybe::new([1])}
  match box.inner {
    xs => take(move xs),
    _ => 0,
  }
}`,
			want: []string{"8: `xs` cannot be moved out of `box.inner`"},
		},
		{
			name: "a loop variable is an element in place",
			body: `fn main() {
  let rows = [[1], [2]]
  for row in rows {
    take(move row)
  }
}`,
			want: []string{"4: `row` cannot be moved out of the collection being iterated"},
		},
		{
			name: "an element read by its index is an element in place",
			body: `fn main() {
  let rows = [[1], [2]]
  let first = rows[0]
  take(move first)
}`,
			want: []string{"4: `first` cannot be moved out of the collection it was read from"},
		},
		{
			name: "an element written by its index is stored",
			body: `fn main() {
  let rows: &mut [[Int]] = &mut [[1]]
  let row = [2]
  rows[0] = row
  take(move row)
}`,
			want: []string{"5: `row` is used after it was moved [4: moved here: stored in rows]"},
		},
		{
			name: "a list is moved while a loop walks it",
			body: `fn main() {
  let a = [1, 2]
  for x in a {
    take(move a)
  }
}`,
			want: []string{
				"3: `a` was moved in an earlier pass through this loop [4: moved here: passed to `take`]",
				"4: `a` is moved while the loop or match that is reading it still borrows it [3: borrowed here]",
			},
		},
		{
			name: "a closure called during the call borrows what it captures",
			body: `fn apply(f: fn() Int) Int {
  f()
}

fn main() {
  let a = [1, 2]
  apply(fn() Int { a.size() })
  a.size()
}`,
		},
		{
			name: "a returned closure owns what it captures",
			body: `fn counter() fn() Int {
  let a = [1, 2]
  let f = fn() Int { a.size() }
  a.size()
  f
}`,
			want: []string{"4: `a` is used after it was moved [3: moved here: captured by a closure that outlives this call]"},
		},
		{
			name: "a closure cannot move what it captures",
			body: `fn apply(f: fn() Int) Int {
  f()
}

fn main() {
  let a = [1, 2]
  apply(fn() Int { take(move a) })
}`,
			want: []string{"7: `a` cannot be moved: it belongs to the enclosing function"},
		},
		{
			name: "deferred work keeps a binding in place",
			body: `fn main() {
  let a = [1, 2]
  defer {
    peek(&a)
  }
  take(move a)
}`,
			want: []string{"6: `a` is moved while deferred work still uses it [3: deferred here]"},
		},
		{
			name: "a builder gives its value up once",
			body: `fn build() [Int] {
  let xs: &mut [Int] = &mut []
  xs.push(1)
  xs.*
}`,
		},
		{
			name: "a builder is used after its value is given up",
			body: `fn main() {
  let xs: &mut [Int] = &mut []
  xs.push(1)
  let out = xs.*
  xs.push(2)
  out.size()
}`,
			want: []string{"5: `xs` is used after it was moved [4: moved here: bound to `out`]"},
		},
		{
			name: "a parameter cannot be returned",
			body: `fn keep(xs: [Int]) [Int] {
  xs
}`,
			want: []string{"2: `xs` cannot be moved: it belongs to the caller"},
		},
		{
			name: "a parameter cannot be stored",
			body: `fn wrap(xs: [Int]) Bag {
  Bag{items: xs}
}`,
			want: []string{"2: `xs` cannot be moved: it belongs to the caller"},
		},
		{
			name: "a function value takes what its type owns",
			body: `fn apply(f: fn(own [Int]) Int) Int {
  let a = [1, 2]
  let n = f(move a)
  n + a.size()
}`,
			want: []string{"4: `a` is used after it was moved [3: moved here: passed to a function value]"},
		},
		{
			name: "a function value leaves what its type borrows",
			body: `fn apply(f: fn([Int]) Int) Int {
  let a = [1, 2]
  let n = f(a)
  n + a.size()
}`,
		},
		{
			name: "an untyped closure parameter is own when the function type says so",
			body: `fn apply(f: fn(own [Int]) [Int]) Int {
  f([1]).size()
}

fn main() {
  apply(fn(xs) { xs })
}`,
		},
		{
			name: "a trait method takes what it owns",
			body: `trait Sink {
  fn put(own xs: [Int]) Int
  fn peek(xs: [Int]) Int
}

fn fill(sink: Sink) Int {
  let a = [1, 2]
  let n = sink.peek(a) + sink.put(move a)
  n + a.size()
}`,
			want: []string{"9: `a` is used after it was moved [8: moved here: passed to `put`]"},
		},
		{
			name: "an element read cannot be kept",
			body: `fn main() {
  let rows = [[1], [2]]
  let first = rows.at(0).or([])
  first.size()
}`,
			want: []string{"3: an element cannot be moved out of the collection it is read from"},
		},
		{
			name: "an element that moves cannot be assigned to a binding",
			body: `fn main() {
  let rows = [[1], [2]]
  mut row: [Int] = [9]
  row = rows[1]
  row.size()
}`,
			want: []string{"4: an element cannot be moved out of the collection it is read from"},
		},
		{
			name: "an element that moves cannot be the first value of a binding assigned another",
			body: `fn main() {
  let rows = [[1], [2]]
  mut row = rows[0]
  row.size()
  row = [3]
  row.size()
}`,
			want: []string{"3: an element cannot be moved out of the collection it is read from"},
		},
		{
			name: "a binding bound only to elements names them where they are",
			body: `fn main() {
  let rows = [[1], [2]]
  mut row = rows[0]
  row = rows[1]
  row.size()
}`,
		},
		{
			name: "an element read can be kept as a copy",
			body: `fn main() {
  let rows = [[1], [2]]
  let first = rows.at(0).or([]).copy()
  take(rows.at(1).expect("row").copy())
  first.size()
}`,
		},
		{
			name: "an element read can be used in place",
			body: `fn main() {
  let rows = [[1], [2]]
  sum(rows.at(0).or([])) + rows.at(1).expect("row").size()
}`,
		},
		{
			name: "an element read by index cannot be kept",
			body: `fn first(rows: [[Int]]) [Int] {
  rows[0]
}

fn main() {
  let rows = [[1], [2]]
  take(rows[1]) + first(rows).size()
}`,
			want: []string{
				"2: an element cannot be moved out of the collection it is read from",
				"7: an element cannot be moved out of the collection it is read from",
			},
		},
		{
			name: "an element read by index can be kept as a copy or used in place",
			body: `fn first(rows: [[Int]]) [Int] {
  rows[0].copy()
}

fn main() {
  let rows = [[1], [2]]
  take(rows[1].copy()) + first(rows).size() + sum(rows[0]) + rows[1].size()
}`,
		},
		{
			name: "a part of an element read cannot be kept",
			body: `fn main() {
  let bags = [Bag{items: [1]}]
  let items = bags[0].items
  let nested = [[Bag{items: [2]}]]
  take(nested[0][0].items) + items.size() + bags.size()
}`,
			want: []string{
				"3: an element cannot be moved out of the collection it is read from",
				"5: an element cannot be moved out of the collection it is read from",
			},
		},
		{
			name: "a part of an element read can be kept as a copy or used in place",
			body: `fn main() {
  let bags = [Bag{items: [1]}]
  let items = bags[0].items.copy()
  items.size() + bags[0].items.size() + sum(bags[0].items)
}`,
		},
		{
			name: "a part of an element of a list that nothing holds cannot be kept",
			body: `fn bags() [Bag] {
  [Bag{items: [1]}]
}

fn main() {
  let items = bags()[0].items
  items.size()
}`,
			want: []string{"6: an element cannot be moved out of the collection it is read from"},
		},
		{
			name: "a part of what was unwrapped cannot be kept",
			body: `fn main() {
  let found = Maybe::new(Bag{items: [1]})
  let items = found.expect("a bag").items
  items.size() + found.is_some().to_str().size()
}`,
			want: []string{"3: a part cannot be moved out of a value that nothing holds"},
		},
		{
			name: "a part of a value that nothing holds can be kept as a copy or used in place",
			body: `fn bag() Bag {
  Bag{items: [1]}
}

fn main() {
  let items = bag().items.copy()
  items.size() + bag().items.size() + sum(bag().items)
}`,
		},
		{
			name: "a matched element cannot be moved",
			body: `fn main() {
  let rows = [[1], [2]]
  match rows.at(0) {
    row => take(move row),
    _ => 0,
  }
}`,
			want: []string{"4: `row` cannot be moved out of the collection it was read from"},
		},
		{
			name: "a map value read cannot be kept",
			body: `fn main() {
  let scores = ["ada": [1]]
  let ada = scores.get("ada").or([])
  ada.size()
}`,
			want: []string{"3: an element cannot be moved out of the collection it is read from"},
		},
		{
			name: "plain elements are read freely",
			body: `fn main() {
  let xs = [1, 2]
  let first = xs.at(0).or(0)
  first + xs.size()
}`,
		},
		{
			name: "a value of a type parameter moves like one that owns storage",
			body: `fn twice(own item: $T) [$T] {
  let first = item
  [first, item]
}

fn main() {
  twice(1).size()
}`,
			want: []string{"3: `item` is used after it was moved [2: moved here: bound to `first`]"},
		},
		{
			name: "a generic function cannot keep an element it reads",
			body: `fn first(xs: [$T], fallback: $T) $T {
  xs.at(0).or(fallback)
}

fn main() {
  first([1], 2)
}`,
			want: []string{
				"2: an element cannot be moved out of the collection it is read from",
				"2: `fallback` cannot be moved: it belongs to the caller",
			},
		},
		{
			name: "a generic function keeps a copy of an element it reads",
			body: `fn first(xs: [$T], fallback: $T) $T {
  match xs.at(0) {
    found => found.copy(),
    _ => fallback.copy(),
  }
}

fn main() {
  first([1], 2)
}`,
		},
		{
			name: "a generic function copies a value it borrows",
			body: `fn twice(item: $T) [$T] {
  [item.copy(), item.copy()]
}

fn main() {
  let a = [1]
  twice(a).size() + a.size()
}`,
		},
		{
			name: "a generic function may pass a value through",
			body: `fn wrap(own item: $T) [$T] {
  [item]
}

fn main() {
  let a = [1]
  wrap(move a).size() + wrap(1).size()
}`,
		},
		{
			name: "a call cannot return a borrow of a value made in its arguments",
			body: `fn items(bag: &Bag) &[Int] {
  &bag.items
}

fn main() {
  let r = items(&Bag{items: [1]})
  peek(r)
}`,
			want: []string{"6: the call returns a borrow, and one of its arguments is a value that is gone after this statement [6: `r` still borrows it here]"},
		},
		{
			name: "a name a pattern binds in a binding's wrapper moves the binding",
			body: `fn main() {
  let a = [1, 2]
  match Maybe::new(a) {
    s => take(move s),
    _ => 0,
  }
  a.size()
}`,
			want: []string{"7: `a` is used after it was moved [4: moved here: passed to `take`]"},
		},
		{
			name: "a name a pattern binds in a block's value cannot be moved",
			body: `fn main() {
  let a = [1, 2]
  let b = [3]
  match (match a.size() > 1 {
    true => Maybe::new(a),
    false => Maybe::new(b),
  }) {
    s => take(move s),
    _ => 0,
  }
}`,
			want: []string{"8: `s` cannot be moved out of the value the match looks at"},
		},
		{
			name: "a call may return a borrow of a value that is bound",
			body: `fn items(bag: &Bag) &[Int] {
  &bag.items
}

fn main() {
  let bag = Bag{items: [1]}
  let r = items(&bag)
  peek(r)
}`,
		},
		{
			name: "a copy leaves the binding in place",
			body: `fn main() {
  let a = [1, 2]
  let b = a.copy()
  take(a.copy())
  a.size() + b.size()
}`,
		},
		{
			name: "a field can be copied out",
			body: `fn main() {
  let bag = Bag{items: [1]}
  let items = bag.items.copy()
  take(bag.items.copy())
  bag.total() + items.size()
}`,
		},
		{
			name: "a parameter can be kept as a copy",
			body: `fn wrap(xs: [Int]) Bag {
  Bag{items: xs.copy()}
}`,
		},
		{
			name: "a loop that takes its items gives each to the body",
			body: `fn main() {
  let rows = [[1], [2]]
  for own row in rows {
    take(move row)
  }
}`,
		},
		{
			name: "a list is gone once a loop has taken it",
			body: `fn main() {
  let rows = [[1], [2]]
  for own row in rows {
    take(move row)
  }
  rows.size()
}`,
			want: []string{"6: `rows` is used after it was moved [3: moved here: taken by `for own`]"},
		},
		{
			name: "a loop cannot take a list that belongs to the caller",
			body: `fn each(rows: [[Int]]) {
  for own row in rows {
    take(move row)
  }
}`,
			want: []string{"2: `rows` cannot be moved: it belongs to the caller"},
		},
		{
			name: "a loop takes a list the caller gave up",
			body: `fn each(own rows: [[Int]]) {
  for own row in rows {
    take(move row)
  }
}`,
		},
		{
			name: "a loop takes a list out of a field and leaves the rest",
			body: `struct Shelf {
  rows: [[Int]],
  name: Str,
}

fn each(own shelf: Shelf) Str {
  mut mine = shelf
  for own row in mine.rows {
    take(move row)
  }
  mine.rows = [[3]]
  mine.name
}`,
		},
		{
			name: "a loop takes a list from behind a reference",
			body: `fn each(rows: &mut [[Int]]) {
  for own row in rows {
    take(move row)
  }
  rows.push([1])
}`,
		},
		{
			name: "a loop cannot take a list that a loop around it will want again",
			body: `fn main() {
  let rows = [[1], [2]]
  for n in 1..2 {
    for own row in rows {
      take(move row)
    }
  }
}`,
			want: []string{"4: `rows` was moved in an earlier pass through this loop [4: moved here: taken by `for own`]"},
		},
		{
			name: "a method of a generic struct takes what its parameter says it owns",
			body: `struct Slot<$T> {
  held: Chan<$T>,
}

impl Slot {
  fn fill(own value: $T) {
    let _ = self.held.send(value)
  }
}

fn main() {
  let slot = Slot{held: Chan::new<[Int]>(1)}
  slot.fill([1])
}`,
		},
		{
			name: "an item taken twice",
			body: `fn main() {
  for own row in [[1], [2]] {
    take(move row)
    take(move row)
  }
}`,
			want: []string{"4: `row` is used after it was moved [3: moved here: passed to `take`]"},
		},
		{
			name: "a loop takes the entries of a map",
			body: `fn keep(own name: Str, own xs: [Int]) Int {
  xs.size() + name.size()
}

fn main() {
  let named: [Str: [Int]] = ["a": [1]]
  for own name, xs in named {
    keep(move name, move xs)
  }
}`,
		},
		{
			name: "a map is gone once a loop has taken it",
			body: `fn main() {
  let named: [Str: [Int]] = ["a": [1]]
  for own name, xs in named {
    take(move xs)
  }
  named.size()
}`,
			want: []string{"6: `named` is used after it was moved [3: moved here: taken by `for own`]"},
		},
		{
			name: "a loop element can be kept as a copy",
			body: `fn main() {
  let rows = [[1], [2]]
  for row in rows {
    take(row.copy())
  }
}`,
		},
		{
			name: "a copy of a moved binding is still a use",
			body: `fn main() {
  let a = [1, 2]
  take(move a)
  a.copy().size()
}`,
			want: []string{"4: `a` is used after it was moved [3: moved here: passed to `take`]"},
		},
		{
			name: "a closure can keep its own parameter",
			body: `fn main() {
  let hold = fn(own xs: [Int]) [Int] {
    xs
  }
  hold([1]).size()
}`,
		},
		{
			name: "a closure cannot keep any other parameter",
			body: `fn main() {
  let hold = fn(xs: [Int]) [Int] {
    xs
  }
  hold([1]).size()
}`,
			want: []string{"3: `xs` cannot be moved: it belongs to the caller"},
		},
		{
			name: "an own parameter can be returned",
			body: `fn keep(own xs: [Int]) [Int] {
  xs
}`,
		},
		{
			name: "an own parameter is gone once it is passed on",
			body: `fn keep(own xs: [Int]) Int {
  take(move xs)
  xs.size()
}`,
			want: []string{"3: `xs` is used after it was moved [2: moved here: passed to `take`]"},
		},
		{
			name: "a parameter cannot be passed on to an own parameter",
			body: `fn relay(xs: [Int]) Int {
  take(move xs)
}`,
			want: []string{"2: `xs` cannot be moved: it belongs to the caller"},
		},
		{
			name: "try takes a result whose error owns storage",
			body: `fn parse(n: Int) [Int]!Str {
  Result::ok([n])
}

fn twice(n: Int) Int!Str {
  let outcome = parse(n)
  let first = (try outcome).size()
  Result::ok(first + (try outcome).size())
}`,
			want: []string{"8: `outcome` is used after it was moved [7: moved here: unwrapped by `try`, which returns its error]"},
		},
		{
			name: "a channel is still usable after it is stored or captured",
			body: `struct Pipe {
  out: Chan<Int>,
}

fn link(n: Int) Int {
  let ch = Chan::new<Int>(1)
  let pipe = Pipe{out: ch}
  let later = fn() Int {
    ch.recv().or(0)
  }
  ch.send(n)
  pipe.out.recv().or(0) + later()
}`,
		},
		{
			name: "try reads an optional in place",
			body: `fn find(n: Int) [Int]? {
  Maybe::new([n])
}

fn twice(n: Int) Int? {
  let found = find(n)
  let first = (try found).size()
  Maybe::new(first + (try found).size())
}`,
		},
		{
			name: "a value of a type that contains itself moves",
			body: `struct Node {
  value: Int,
  next: Node?,
}

fn main() {
  let a = Node{value: 1, next: Maybe::new()}
  let b = a
  a.value + b.value
}`,
			want: []string{"9: `a` is used after it was moved [8: moved here: bound to `b`]"},
		},
		{
			name: "so does one of two types that contain each other",
			body: `struct Folder {
  first: Entry?,
}

struct Entry {
  size: Int,
  inside: Folder?,
}

fn main() {
  let a = Entry{size: 1, inside: Maybe::new()}
  let b = a
  a.size + b.size
}`,
			want: []string{"13: `a` is used after it was moved [12: moved here: bound to `b`]"},
		},
		{
			name: "a pointer to a new value is good for the call it is passed to",
			body: `fn main() {
  peek(&[1, 2]) + peek(&mut [3])
}`,
		},
		{
			name: "a call cannot hand back a pointer to a new value it was passed",
			body: `fn same(xs: &[Int]) &[Int] {
  xs
}

fn main() {
  let kept = same(&[1, 2])
  kept.size()
}`,
			want: []string{"6: the call returns a borrow, and one of its arguments is a value that is gone after this statement [6: `kept` still borrows it here]"},
		},
		{
			name: "a result that is kept takes what map was called on",
			body: `fn parse(n: Int) [Int]![Int] {
  Result::err([n])
}

fn main() {
  let outcome = parse(1)
  let sized = outcome.map(fn(xs: [Int]) Int { xs.size() })
  sized.is_ok()
  outcome.is_ok()
}`,
			want: []string{"9: `outcome` is used after it was moved [7: moved here: bound to `sized`]"},
		},
		{
			name: "a result read where it is made leaves what map was called on",
			body: `fn parse(n: Int) [Int]![Int] {
  Result::err([n])
}

fn main() {
  let outcome = parse(1)
  outcome.map(fn(xs: [Int]) Int { xs.size() }).is_ok()
  outcome.and_then(fn(xs: [Int]) [Int]![Int] { Result::ok([xs.size()]) }).is_ok()
  outcome.map_err(fn(xs: [Int]) Int { xs.size() }).is_ok()
  outcome.is_ok()
}`,
		},
		{
			name: "matching what map made takes what map was called on",
			body: `fn parse(n: Int) [Int]![Int] {
  Result::err([n])
}

fn main() {
  let outcome = parse(1)
  match outcome.map(fn(xs: [Int]) [Int] { [xs.size()] }) {
    ok(sizes) => sizes.size(),
    err(codes) => codes.size(),
  }
  outcome.is_ok()
}`,
			want: []string{"11: `outcome` is used after it was moved [7: moved here: matched]"},
		},
		{
			name: "a parameter cannot be given to a result that is kept",
			body: `fn sizes(outcome: [Int]![Int]) Int![Int] {
  outcome.map(fn(xs: [Int]) Int { xs.size() })
}`,
			want: []string{"2: `outcome` cannot be moved: it belongs to the caller"},
		},
		{
			name: "map of a Maybe makes a new one and leaves the one it was called on",
			body: `fn find(n: Int) [Int]? {
  Maybe::new([n])
}

fn sizes(found: [Int]?) [Int]? {
  found.map(fn(xs: [Int]) [Int] { [xs.size()] })
}

fn main() {
  let found = find(1)
  let made = found.map(fn(xs: [Int]) [Int] { [xs.size()] })
  let next = found.and_then(fn(xs: [Int]) [Int]? { Maybe::new([xs.size()]) })
  made.is_some() and next.is_some() and found.is_some() and sizes(found).is_some()
}`,
		},
		{
			name: "so does map of a Result whose other side is a message",
			body: `fn parse(n: Int) [Int]!Str {
  Result::ok([n])
}

fn sizes(outcome: [Int]!Str) Int!Str {
  outcome.map(fn(xs: [Int]) Int { xs.size() })
}

fn main() {
  let outcome = parse(1)
  let made = outcome.map(fn(xs: [Int]) [Int] { [xs.size()] })
  made.is_ok() and outcome.is_ok() and sizes(outcome).is_ok()
}`,
		},
		{
			name: "a trait value made from a pointer is good where it is passed",
			body: `trait Sized {
  fn size() Int
}

impl Sized for Bag {
  fn size() Int {
    self.items.size()
  }
}

fn measure(sized: Sized) Int {
  sized.size()
}

fn through(bag: &Bag) Int {
  measure(bag)
}`,
		},
		{
			name: "a trait value made from a pointer cannot be kept",
			body: `trait Sized {
  fn size() Int
}

impl Sized for Bag {
  fn size() Int {
    self.items.size()
  }
}

fn keep(bag: &Bag) Sized {
  bag
}`,
			want: []string{"12: a trait value made from a pointer only borrows the value, so it cannot be kept"},
		},
	}
	offset := strings.Count(bagDecl, "\n")
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			program := lowerForTest(t, bagDecl+tt.body)
			diagnostics := Check(program, Options{})
			for i := range diagnostics {
				diagnostics[i].Pos.Line -= int32(offset)
				if diagnostics[i].Related.Line > 0 {
					diagnostics[i].Related.Line -= int32(offset)
				}
			}
			got := moveLines(diagnostics)
			if strings.Join(got, "\n") != strings.Join(tt.want, "\n") {
				t.Errorf("diagnostics:\n  %s\nwant:\n  %s", strings.Join(got, "\n  "), strings.Join(tt.want, "\n  "))
			}
		})
	}
}
