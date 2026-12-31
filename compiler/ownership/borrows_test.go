package ownership

import (
	"strings"
	"testing"
)

const borrowDecl = `struct Bag {
  items: [Int],
}

impl Bag {
  fn total() Int {
    self.items.size()
  }

  fn mut add(n: Int) {
    self.items.push(n)
  }
}

struct Holder {
  bag: &Bag,
}

fn read(xs: &[Int]) Int {
  xs.size()
}

fn grow(xs: &mut [Int]) {
  xs.push(1)
}

fn first(xs: &[Int], ys: &[Int]) &[Int] {
  xs
}

fn both(xs: &mut [Int], ys: &[Int]) Int {
  xs.size() + ys.size()
}

fn take(own xs: [Int]) Int {
  xs.size()
}

fn each(f: fn() Int) Int {
  f()
}

fn keep(own f: fn() Int) Int {
  f()
}
`

func TestCheckBorrows(t *testing.T) {
	// Line numbers in want count from the first line of body, which follows
	// borrowDecl.
	tests := []struct {
		name string
		body string
		want []string
	}{
		{
			name: "a borrow that is finished with frees the binding",
			body: `fn main() {
  mut a = [1, 2]
  let r = &a
  read(r)
  grow(&mut a)
  a.size()
}`,
		},
		{
			name: "a binding cannot be borrowed for writing while a borrow is in use",
			body: `fn main() {
  mut a = [1, 2]
  let r = &a
  grow(&mut a)
  read(r)
}`,
			want: []string{"4: `a` is borrowed for writing while `r` still borrows it [3: borrowed here]"},
		},
		{
			name: "a binding cannot be read while it is borrowed for writing",
			body: `fn main() {
  mut a = [1, 2]
  let w = &mut a
  let n = a.size()
  grow(w)
  n
}`,
			want: []string{"4: `a` is read while `w` still borrows it for writing [3: borrowed for writing here]"},
		},
		{
			name: "two borrows for reading can be in use together",
			body: `fn main() {
  let a = [1, 2]
  let r = &a
  let s = &a
  read(r) + read(s) + a.size()
}`,
		},
		{
			name: "a binding cannot be moved while a borrow is in use",
			body: `fn main() {
  let a = [1, 2]
  let r = &a
  take(move a)
  read(r)
}`,
			want: []string{"4: `a` is moved while `r` still borrows it [3: borrowed here]"},
		},
		{
			name: "a binding cannot be assigned while a borrow is in use",
			body: `fn main() {
  mut a = [1, 2]
  let r = &a
  a = [3]
  read(r)
}`,
			want: []string{"4: `a` is assigned while `r` still borrows it [3: borrowed here]"},
		},
		{
			name: "a field cannot be changed while a borrow is in use",
			body: `fn main() {
  mut bag = Bag{items: [1]}
  let r = &bag
  bag.items = [2]
  r.total()
}`,
			want: []string{"4: `bag` is changed while `r` still borrows it [3: borrowed here]"},
		},
		{
			name: "a mutating method needs the binding to itself",
			body: `fn main() {
  mut bag = Bag{items: [1]}
  let r = &bag
  let w = &mut bag
  w.add(2)
  r.total()
}`,
			want: []string{"4: `bag` is borrowed for writing while `r` still borrows it [3: borrowed here]"},
		},
		{
			name: "a borrow of a field borrows the binding",
			body: `fn main() {
  mut bag = Bag{items: [1]}
  let items = &bag.items
  let w = &mut bag
  w.add(2)
  read(items)
}`,
			want: []string{"4: `bag` is borrowed for writing while `items` still borrows it [3: borrowed here]"},
		},
		{
			name: "borrows of two fields do not overlap",
			body: `struct Pair {
  left: [Int],
  right: [Int],
}

fn main() {
  mut pair = Pair{left: [1], right: [2]}
  let left = &mut pair.left
  let right = &mut pair.right
  let n = pair.right.size()
  grow(left)
  grow(right)
  n
}`,
			want: []string{"10: `pair` is read while `right` still borrows it for writing [9: borrowed for writing here]"},
		},
		{
			name: "a field can be changed while another is borrowed",
			body: `struct Pair {
  left: [Int],
  right: [Int],
}

fn main() {
  mut pair = Pair{left: [1], right: [2]}
  let left = &pair.left
  pair.right = [3]
  read(left)
}`,
		},
		{
			name: "a loop declares its borrow anew on each pass",
			body: `fn main() {
  mut a = [1]
  for i in 1..3 {
    let w = &mut a
    grow(w)
  }
}`,
		},
		{
			name: "a borrow made from a borrow carries the same loan",
			body: `fn main() {
  mut bag = Bag{items: [1]}
  let r = &bag
  let items = &r.items
  let w = &mut bag
  w.add(2)
  read(items)
}`,
			want: []string{"5: `bag` is borrowed for writing while `items` still borrows it [3: borrowed here]"},
		},
		{
			name: "a returned borrow may come from any borrow the call was given",
			body: `fn main() {
  mut a = [1]
  mut b = [2]
  let r = first(&a, &b)
  grow(&mut b)
  read(r)
}`,
			want: []string{"5: `b` is borrowed for writing while `r` still borrows it [4: borrowed here]"},
		},
		{
			name: "one call cannot borrow a binding twice when one borrow writes",
			body: `fn main() {
  mut a = [1]
  both(&mut a, &a)
}`,
			want: []string{"3: `a` is borrowed twice in one call, and one borrow is for writing"},
		},
		{
			name: "a value argument may read what the call borrows for writing",
			body: `fn main() {
  mut a = [1]
  grow(&mut a)
  take(a.copy())
  both(&mut a, &[a.size()])
}`,
		},
		{
			name: "a borrow used on one branch is not in use on the other",
			body: `fn main() {
  mut a = [1]
  let r = &a
  if a.size() > 0 {
    read(r)
  } else {
    grow(&mut a)
  }
}`,
		},
		{
			name: "a borrow used later in a loop is in use for the whole loop",
			body: `fn main() {
  mut a = [1]
  let r = &a
  for i in 1..3 {
    grow(&mut a)
    read(r)
  }
}`,
			want: []string{"5: `a` is borrowed for writing while `r` still borrows it [3: borrowed here]"},
		},
		{
			name: "a borrow made inside a loop ends with each pass",
			body: `fn main() {
  mut a = [1]
  for i in 1..3 {
    let r = &a
    read(r)
    grow(&mut a)
  }
}`,
		},
		{
			name: "a list cannot be changed while a loop walks it",
			body: `fn main() {
  mut a = [1, 2]
  for x in a {
    grow(&mut a)
  }
}`,
			want: []string{"4: `a` is borrowed for writing while the loop or match that is reading it still borrows it [3: borrowed here]"},
		},
		{
			name: "a list can be changed once the loop over it is done",
			body: `fn main() {
  mut a = [1, 2]
  mut n = 0
  for x in a {
    n =+ x
  }
  grow(&mut a)
  n
}`,
		},
		{
			name: "a list cannot be walked while it is borrowed for writing",
			body: `fn main() {
  mut a = [1, 2]
  let w = &mut a
  for x in a {
    grow(w)
  }
}`,
			want: []string{"4: `a` is read while `w` still borrows it for writing [3: borrowed for writing here]"},
		},
		{
			name: "a matched value cannot be changed while its binding is in use",
			body: `fn main() {
  mut maybe: [Int]? = Maybe::new([1])
  match maybe {
    xs => {
      maybe = Maybe::new()
      read(&xs)
    },
    _ => 0,
  }
}`,
			want: []string{"5: `maybe` is assigned while `xs` still borrows it [3: borrowed here]"},
		},
		{
			name: "a copy of a pointer to a new value cannot outlast the binding that made it",
			body: `fn main() {
  let first = &mut [0]
  mut kept = first
  for i in 1..3 {
    let made = &mut [i]
    kept = made
  }
  read(kept)
}`,
			want: []string{"4: `made` is gone at the end of its block while `kept` still borrows it [6: borrowed here]"},
		},
		{
			name: "a pointer to a new value can be copied and used while its binding lasts",
			body: `fn main() {
  let made = &mut [1]
  let alias = made
  grow(alias)
  read(made)
}`,
		},
		{
			name: "a new value cannot be taken out while a copy of its pointer is in use",
			body: `fn main() {
  let made = &mut [1]
  let alias = made
  let out = made.*
  grow(alias)
  out.size()
}`,
			want: []string{"4: `made` is moved while `alias` still borrows it [3: borrowed here]"},
		},
		{
			name: "a closure that stays in the call borrows what it captures",
			body: `fn main() {
  mut a = [1]
  let size = fn() Int { a.size() }
  grow(&mut a)
  each(size)
}`,
			want: []string{"4: `a` is borrowed for writing while `size` still borrows it [3: borrowed here]"},
		},
		{
			name: "a closure that is finished with frees what it captured",
			body: `fn main() {
  mut a = [1]
  let size = fn() Int { a.size() }
  each(size)
  grow(&mut a)
}`,
		},
		{
			name: "deferred work keeps a borrow in use to the end",
			body: `fn main() {
  mut a = [1]
  let r = &a
  defer read(r)
  grow(&mut a)
}`,
			want: []string{"5: `a` is borrowed for writing while `r` still borrows it [3: borrowed here]"},
		},
		{
			name: "a function cannot return a borrow of its own binding",
			body: `fn newest() &[Int] {
  let a = [1]
  &a
}`,
			want: []string{"3: the function returns a borrow of `a`, which does not outlive it [3: borrowed here]"},
		},
		{
			name: "a function cannot return a borrow held in a binding",
			body: `fn newest() &[Int] {
  let a = [1]
  let r = &a
  r
}`,
			want: []string{"4: the function returns a borrow of `a`, which does not outlive it [3: borrowed here]"},
		},
		{
			name: "a function may return a borrow made from a parameter",
			body: `fn items(bag: &Bag) &[Int] {
  &bag.items
}`,
		},
		{
			name: "a function may return a borrow it was given",
			body: `fn pick(xs: &[Int], ys: &[Int]) &[Int] {
  let r = first(xs, ys)
  r
}`,
		},
		{
			name: "a function cannot return a borrow of a parameter it was given by value",
			body: `fn items(bag: Bag) &[Int] {
  &bag.items
}`,
			want: []string{"2: the function returns a borrow of its parameter `bag`, which does not outlive it [2: borrowed here]"},
		},
		{
			name: "a function cannot return a borrow of a whole parameter it was given by value",
			body: `fn whole(bag: Bag) &Bag {
  &bag
}`,
			want: []string{"2: the function returns a borrow of its parameter `bag`, which does not outlive it [2: borrowed here]"},
		},
		{
			name: "a function cannot return a borrow of an optional parameter",
			body: `fn some(m: Int?) &Int? {
  &m
}`,
			want: []string{"2: the function returns a borrow of its parameter `m`, which does not outlive it [2: borrowed here]"},
		},
		{
			name: "a function cannot return a borrow of an own parameter",
			body: `fn items(own bag: Bag) &[Int] {
  &bag.items
}`,
			want: []string{"2: the function returns a borrow of its parameter `bag`, which does not outlive it [2: borrowed here]"},
		},
		{
			name: "a function cannot return a borrow of a parameter held in a binding",
			body: `fn items(bag: Bag) &[Int] {
  let r = &bag.items
  r
}`,
			want: []string{"3: the function returns a borrow of its parameter `bag`, which does not outlive it [2: borrowed here]"},
		},
		{
			name: "a function cannot return a borrow of a parameter through a call",
			body: `fn items(bag: Bag) &[Int] {
  first(&bag.items, &bag.items)
}`,
			want: []string{"2: the function returns a borrow of its parameter `bag`, which does not outlive it [2: borrowed here]"},
		},
		{
			name: "a function cannot return a borrow of a parameter in a Maybe",
			body: `fn items(bag: Bag) (&[Int])? {
  Maybe::new(&bag.items)
}`,
			want: []string{"2: the function returns a borrow of its parameter `bag`, which does not outlive it [2: borrowed here]"},
		},
		{
			name: "a function cannot return a borrow of a local in a Maybe",
			body: `fn items() (&[Int])? {
  let a = [1]
  Maybe::new(&a)
}`,
			want: []string{"3: the function returns a borrow of `a`, which does not outlive it [3: borrowed here]"},
		},
		{
			name: "a catch block cannot return a borrow of a local",
			body: `fn items(n: Int?) (&[Int])? {
  let a = [1]
  let v = try n -> e {
    Maybe::new(&a)
  }
  Maybe::new()
}`,
			want: []string{"4: the function returns a borrow of `a`, which does not outlive it [4: borrowed here]"},
		},
		{
			name: "a catch block cannot return a borrow of a parameter it was given by value",
			body: `fn items(bag: Bag, n: Int?) (&[Int])? {
  let v = try n -> e {
    Maybe::new(&bag.items)
  }
  Maybe::new()
}`,
			want: []string{"3: the function returns a borrow of its parameter `bag`, which does not outlive it [3: borrowed here]"},
		},
		{
			name: "a method cannot return a borrow of its receiver",
			body: `struct Box {
  items: [Int],
}

impl Box {
  fn items_ref() &[Int] {
    &self.items
  }
}`,
			want: []string{"7: the method returns a borrow of `self`, which does not outlive it [7: borrowed here]"},
		},
		{
			name: "a method that changes its receiver may return a borrow of it",
			body: `struct Box {
  items: [Int],
}

impl Box {
  fn mut items_ref() &[Int] {
    &self.items
  }
}`,
		},
		{
			name: "a pattern's name is not in use before the match binds it again",
			body: `fn main() {
  mut m: [Int]? = Maybe::new([1])
  for i in [1, 2] {
    match m {
      xs => xs.size(),
      _ => 0,
    }
    m = Maybe::new([i, i])
  }
}`,
		},
		{
			name: "a pattern's name in use after the match still borrows",
			body: `fn main() {
  mut m: [Int]? = Maybe::new([1])
  let n = match m {
    xs => {
      m = Maybe::new([2])
      xs.size()
    },
    _ => 0,
  }
}`,
			want: []string{"5: `m` is assigned while `xs` still borrows it [3: borrowed here]"},
		},
		{
			name: "a name for an element that owns storage borrows the list",
			body: `fn main() {
  let rows = [[1], [2, 3]]
  let row = rows[1]
  let n = rows.size()
  let gone = rows
  gone.size() + row.size() + n
}`,
			want: []string{"5: `rows` is moved while `row` still borrows it [3: borrowed here]"},
		},
		{
			name: "a pattern over an element that owns storage borrows the list",
			body: `fn main() {
  mut rows = [[1], [2, 3]]
  match rows.at(1) {
    row => {
      rows = [[4]]
      row.size()
    },
    _ => 0,
  }
}`,
			want: []string{"5: `rows` is assigned while `row` still borrows it [3: borrowed here]"},
		},
		{
			name: "a list can be moved once the name for its element is done",
			body: `fn main() {
  let rows = [[1], [2, 3]]
  let row = rows[1]
  let n = row.size()
  let gone = rows
  gone.size() + n
}`,
		},
		{
			name: "a loop over a fixed array of strings borrows it",
			body: `fn main() {
  mut arr: [Str; 2] = ["a", "b"]
  for x in arr {
    arr = ["c", "d"]
    x.size()
  }
}`,
			want: []string{"4: `arr` is assigned while the loop or match that is reading it still borrows it [3: borrowed here]"},
		},
		{
			name: "a loop over a fixed array in a field borrows the field",
			body: `struct Names {
  arr: [Str; 2],
}

fn main() {
  mut names = Names{arr: ["a", "b"]}
  for x in names.arr {
    names.arr = ["c", "d"]
    x.size()
  }
}`,
			want: []string{"8: `names` is changed while the loop or match that is reading it still borrows it [7: borrowed here]"},
		},
		{
			name: "a loop over what a Maybe holds borrows the Maybe",
			body: `fn main() {
  mut found: [Int]? = Maybe::new([1, 2])
  for x in found.or([]) {
    found = Maybe::new([3])
    x
  }
}`,
			want: []string{"4: `found` is assigned while the loop or match that is reading it still borrows it [3: borrowed here]"},
		},
		{
			name: "a fixed array may change after a loop over it",
			body: `fn main() {
  mut arr: [Str; 2] = ["a", "b"]
  for x in arr {
    x.size()
  }
  arr = ["c", "d"]
  arr.size()
}`,
		},
		{
			name: "a range's end may change in the loop",
			body: `fn main() {
  mut n = 2
  for i in 0..n {
    n = n + 1
  }
}`,
		},
		{
			name: "a borrow cannot be stored in a struct",
			body: `fn main() {
  let bag = Bag{items: [1]}
  let holder = Holder{bag: &bag}
  holder.bag.total()
}`,
			want: []string{"3: a borrow cannot be stored in field `bag` of `Holder`"},
		},
		{
			name: "a borrow cannot be stored in a collection",
			body: `fn main() {
  let bag = Bag{items: [1]}
  let all = [&bag]
  all.size()
}`,
			want: []string{"3: a borrow cannot be stored in a collection"},
		},
		{
			name: "a closure that outlives the call cannot capture a borrow",
			body: `fn main() {
  let a = [1]
  let r = &a
  keep(fn() Int { read(r) })
}`,
			want: []string{"4: `r` is a borrow, and a closure that outlives this call cannot capture it"},
		},
		{
			name: "a closure that stays in the call may capture a borrow",
			body: `fn main() {
  let a = [1]
  let r = &a
  each(fn() Int { read(r) })
}`,
		},
		{
			name: "a borrow of an element borrows the list",
			body: `fn main() {
  mut rows = [[1], [2]]
  let row = &mut rows[0]
  rows.push([3])
  grow(row)
}`,
			want: []string{"4: `rows` is changed while `row` still borrows it for writing [3: borrowed for writing here]"},
		},
		{
			name: "a list can be changed once the borrow of its element is done",
			body: `fn main() {
  mut rows = [[1], [2]]
  let row = &mut rows[0]
  grow(row)
  rows.push([3])
}`,
		},
		{
			name: "a borrow of a field of an element borrows the list",
			body: `fn main() {
  mut bags = [Bag{items: [1]}]
  let items = &bags[0].items
  bags.truncate()
  read(items)
}`,
			want: []string{"4: `bags` is changed while `items` still borrows it [3: borrowed here]"},
		},
		{
			name: "the index of a borrowed element is read",
			body: `fn main() {
  mut rows = [[1], [2]]
  let i = [0]
  let row = &mut rows[take(move i)]
  take(move i)
}`,
			want: []string{"5: `i` is used after it was moved [4: moved here: passed to `take`]"},
		},
		{
			name: "a list cannot be changed in place while it is borrowed",
			body: `fn main() {
  mut a = [1]
  let r = &a
  a.push(2)
  read(r)
}`,
			want: []string{"4: `a` is changed while `r` still borrows it [3: borrowed here]"},
		},
		{
			name: "a list can be changed in place once the borrow is done",
			body: `fn main() {
  mut a = [1]
  let r = &a
  read(r)
  a.push(2)
  a.set(0, 3)
}`,
		},
		{
			name: "a list cannot be changed in place while a loop walks it",
			body: `fn main() {
  mut a = [1]
  for x in a {
    a.push(x)
  }
}`,
			want: []string{"4: `a` is changed while the loop or match that is reading it still borrows it [3: borrowed here]"},
		},
		{
			name: "a map cannot be changed in place while it is borrowed",
			body: `fn main() {
  mut m: [Str: Int] = [:]
  let r = &m
  m.set("a", 1)
  r.size()
}`,
			want: []string{"4: `m` is changed while `r` still borrows it [3: borrowed here]"},
		},
		{
			name: "a closure that changes a list borrows it for writing",
			body: `fn main() {
  mut a = [1]
  let grow = fn() {
    a.push(2)
  }
  a.push(3)
  grow()
}`,
			want: []string{"6: `a` is changed while `grow` still borrows it for writing [3: borrowed for writing here]"},
		},
		{
			name: "a borrow made through a pointer stops changes through the pointer",
			body: `fn work(bag: &mut Bag) Int {
  let items = &bag.items
  bag.add(1)
  read(items)
}`,
			want: []string{"3: what `bag` points at is used for writing while `items` still borrows it [2: borrowed here]"},
		},
		{
			name: "a borrow made through a pointer stops an in-place change through the pointer",
			body: `fn work(bag: &mut Bag) Int {
  let items = &bag.items
  bag.items.push(1)
  read(items)
}`,
			want: []string{"3: what `bag` points at is changed while `items` still borrows it [2: borrowed here]"},
		},
		{
			name: "a pointer is usable again once the borrow made through it is done",
			body: `fn work(bag: &mut Bag) Int {
  let items = &bag.items
  let n = read(items)
  bag.add(n)
  bag.items.size()
}`,
		},
		{
			name: "two borrows for writing cannot be made through one pointer",
			body: `fn work(bag: &mut Bag) {
  let a = &mut bag.items
  let b = &mut bag.items
  grow(a)
  grow(b)
}`,
			want: []string{"3: what `bag` points at is borrowed for writing while `a` still borrows it for writing [2: borrowed for writing here]"},
		},
		{
			name: "a loop over what a pointer points at stops changes through the pointer",
			body: `fn work(bag: &mut Bag) {
  for n in bag.items {
    bag.items.push(n)
  }
}`,
			want: []string{"3: what `bag` points at is changed while the loop or match that is reading it still borrows it [2: borrowed here]"},
		},
		{
			name: "a copy of a pointer for writing stops uses of the pointer",
			body: `fn work(bag: &mut Bag) Int {
  let same = bag
  bag.add(1)
  same.total()
}`,
			want: []string{"3: what `bag` points at is used for writing while `same` still borrows it for writing [2: borrowed for writing here]"},
		},
		{
			name: "copies of a pointer for reading can be used together",
			body: `fn work(xs: &[Int]) Int {
  let same = xs
  read(xs) + read(same)
}`,
		},
		{
			name: "a pointer passed to a parameter that only reads is only read",
			body: `fn work(xs: &mut [Int]) Int {
  let same = &xs.*
  read(xs) + read(same)
}`,
		},
		{
			name: "a pointer bound again on each pass is a new pointer",
			body: `fn work(bags: [&mut Bag]) Int {
  mut last = Maybe::new<&mut Bag>()
  mut total = 0
  for bag in bags {
    total =+ bag.total()
    last = Maybe::new<&mut Bag>(bag)
  }
  total
}`,
		},
		{
			name: "a function that returns no borrow passes none back",
			body: `fn pick(f: fn() Int, xs: &[Int]) &[Int] {
  xs
}

fn work(xs: &[Int]) &[Int] {
  let local = [1]
  let count = fn() Int { local.size() }
  pick(count, xs)
}`,
		},
		{
			name: "a borrow cannot outlast the block that declared what it borrows",
			body: `fn main() {
  let first = [0]
  mut view = &first
  if read(view) == 1 {
    let inner = [1]
    view = &inner
  }
  read(view)
}`,
			want: []string{"4: `inner` is gone at the end of its block while `view` still borrows it [6: borrowed here]"},
		},
		{
			name: "a borrow that ends inside the block is fine",
			body: `fn main() {
  let first = [0]
  mut total = read(&first)
  for i in 3 {
    let inner = [i]
    let view = &inner
    total =+ read(view)
  }
}`,
		},
		{
			name: "a closure cannot outlast the block that declared what it changes",
			body: `fn main() {
  mut count = fn() Int { 0 }
  if each(count) == 0 {
    mut seen = [1]
    count = fn() Int {
      seen.push(1)
      seen.size()
    }
  }
  each(count)
}`,
			want: []string{"3: `seen` is gone at the end of its block while `count` still borrows it [5: borrowed for writing here]"},
		},
		{
			name: "a pointer kept from a loop outlasts the loop's own copy of it",
			body: `fn pick(bags: [&mut Bag]) Int {
  mut found = Maybe::new<&mut Bag>()
  for bag in bags {
    if bag.total() > 0 {
      found = Maybe::new<&mut Bag>(bag)
    }
  }
  match found {
    bag => bag.total(),
    _ => 0,
  }
}`,
		},
	}
	offset := strings.Count(borrowDecl, "\n")
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			program := lowerForTest(t, borrowDecl+tt.body)
			diagnostics := Check(program, Options{})
			var got []string
			for i := range diagnostics {
				// Errors in the shared declarations are not this case's.
				if int(diagnostics[i].Pos.Line) <= offset {
					continue
				}
				diagnostics[i].Pos.Line -= int32(offset)
				if diagnostics[i].Related.Line > 0 {
					diagnostics[i].Related.Line -= int32(offset)
				}
				got = append(got, moveLines(diagnostics[i:i+1])...)
			}
			if strings.Join(got, "\n") != strings.Join(tt.want, "\n") {
				t.Errorf("diagnostics:\n  %s\nwant:\n  %s", strings.Join(got, "\n  "), strings.Join(tt.want, "\n  "))
			}
		})
	}
}

// A struct whose field is declared as a borrow cannot be built at all
// without the collector, so the diagnostic names the field and says to
// change its declaration: a copy of the value would still be a borrow.
func TestStoredBorrowNamesTheField(t *testing.T) {
	tests := []struct {
		name        string
		source      string
		wantMessage string
		wantHelp    string
	}{
		{
			name: "a field declared as a borrow",
			source: `struct Lexer {
  tokens: &mut [Int],
  count: Int,
}

fn main() {
  mut tokens: [Int] = []
  let lexer = Lexer{tokens: &mut tokens, count: 0}
  lexer.count
}
`,
			wantMessage: "a borrow cannot be stored in field `tokens` of `Lexer`",
			wantHelp:    "`Lexer.tokens` holds a borrow: declare it `[Int]` so the struct owns the value",
		},
		{
			name: "a field declared as a slice",
			source: `struct View {
  s: Slice<Str>,
  n: Int,
}

fn main() {
  let xs = ["a", "b"]
  let v = View{s: xs.slice(start: 0).expect("b"), n: 1}
  v.n
}
`,
			wantMessage: "a borrow cannot be stored in field `s` of `View`",
			wantHelp:    "`View.s` holds a slice, which owns nothing: declare it `[Str]`, keep the list there, and slice it where it is used",
		},
		{
			name: "a field whose type holds a borrow",
			source: `struct State {
  margin: Str,
}

struct Interpolation {
  depth: Int,
  raw: (&mut State)?,
}

fn main() {
  let open = [Interpolation{depth: 0, raw: Maybe::new()}]
  open.size()
}
`,
			wantMessage: "a value that holds borrows cannot be stored in field `raw` of `Interpolation`",
			wantHelp:    "`Interpolation.raw` holds a borrow: declare it `State?` so the struct owns the value",
		},
		{
			name: "a borrow stored anywhere else",
			source: `struct Bag {
  items: [Int],
}

fn main() {
  let bag = Bag{items: [1]}
  let all = [&bag]
  all.size()
}
`,
			wantMessage: "a borrow cannot be stored in a collection",
			wantHelp:    "store a copy of the value, or an id that finds it in a table",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			program := lowerForTest(t, tt.source)
			diagnostics := Check(program, Options{})
			var got []string
			for _, d := range diagnostics {
				got = append(got, d.Message+" | "+d.Help)
			}
			want := tt.wantMessage + " | " + tt.wantHelp
			if len(got) == 0 || got[0] != want {
				t.Errorf("diagnostics:\n  %s\nwant first:\n  %s", strings.Join(got, "\n  "), want)
			}
		})
	}
}

// A pattern's name is the function's own copy of the part it names, kept in
// its frame even where what it matched is the caller's, so a borrow of it
// cannot be returned; the help says to return a copy, not the name itself,
// which would not have the borrow's type.
func TestReturnedBorrowOfAPatternName(t *testing.T) {
	program := lowerForTest(t, `struct Tok {
  text: Str,
}

fn tok_text(m: &Tok?, d: &Str) &Str {
  match m {
    t => &t.text,
    _ => d,
  }
}
`)
	diagnostics := Check(program, Options{})
	var got []string
	for _, d := range diagnostics {
		got = append(got, d.Message+" | "+d.Help)
	}
	want := "the function returns a borrow of `t`, which does not outlive it | `t` is the function's own copy of the part it names: return a copy of the value instead of a borrow"
	if len(got) == 0 || got[0] != want {
		t.Errorf("diagnostics:\n  %s\nwant first:\n  %s", strings.Join(got, "\n  "), want)
	}
}

// A name for an element that owns storage borrows its collection; the help
// for a change to the collection while the name is in use says to give the
// name a copy of the element.
func TestChangeUnderANameForAPartThatOwnsStorage(t *testing.T) {
	program := lowerForTest(t, `fn sink(own xs: [[Int]]) Int {
  xs.size()
}

fn main() {
  let xs = [[1], [2, 3]]
  let x = xs[1]
  sink(move xs)
  x.size()
}
`)
	diagnostics := Check(program, Options{})
	var got []string
	for _, d := range diagnostics {
		got = append(got, d.Message+" | "+d.Help)
	}
	want := "`xs` is moved while `x` still borrows it | finish using `x` first, or bind it to a copy of the part it names, with `.copy()`"
	if len(got) == 0 || got[0] != want {
		t.Errorf("diagnostics:\n  %s\nwant first:\n  %s", strings.Join(got, "\n  "), want)
	}
}
