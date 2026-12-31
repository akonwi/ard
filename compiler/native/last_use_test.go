package native

import (
	"bytes"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// lastUsePrelude declares a struct that holds a string and nothing else
// that owns storage, so it is copied wherever it is taken, and a few
// functions the programs below use it with. make gives each value a text
// with bytes of its own.
const lastUsePrelude = `use ard/async
use ard/io

struct Tok {
  text: Str,
  n: Int,
}

struct Holder {
  tok: Tok,
}

struct Pair {
  a: Tok,
  b: Tok,
}

fn make(i: Int) Tok {
  Tok{text: "t{i}", n: i}
}

fn keep(own t: Tok) Holder {
  Holder{tok: t}
}

fn both(a: Tok, own b: Tok) Str {
  "{a.text}/{b.text}"
}

fn own_text(own t: Tok) Str {
  t.text
}

fn own_ok(own t: Tok) Bool {
  t.n > 0
}

fn lend_and(a: Tok, b: Bool) Str {
  "{a.text} {b}"
}

fn pass_ok(own t: Tok) Tok!Str {
  Result::ok(t)
}

fn fails(i: Int) Int!Str {
  if i < 0 {
    Result::ok(i)
  } else {
    Result::err("no")
  }
}

`

// lastUseCase is a program that takes a value that copies implicitly, a
// hundred times over, and the number of strings with bytes it copies doing
// so. Each program writes what it kept, so that a value given up too early
// shows up in what it writes, or as a fault under the debug build, which
// writes over what it frees.
type lastUseCase struct {
	name    string
	program string
	stdout  string
	copies  int
}

// lastUseMoves are the programs that take a value where its binding is
// used for the last time. Each moves the value and copies nothing.
var lastUseMoves = []lastUseCase{
	{
		// A binding returned from its function.
		name: "returned",
		program: `fn shape(i: Int) Tok {
  let t = make(i)
  t
}

fn main() {
  mut list: [Tok] = []
  for mut i = 0; i < 100; i =+ 1 {
    list.push(shape(i))
  }
  io::print("{list.size()} {list.at(99).or(make(0)).text}")
}
`,
		stdout: "100 t99\n",
		copies: 0,
	},
	{
		// A binding bound to another, which is returned.
		name: "rebound",
		program: `fn shape(i: Int) Tok {
  let a = make(i)
  let b = a
  b
}

fn main() {
  mut list: [Tok] = []
  for mut i = 0; i < 100; i =+ 1 {
    list.push(shape(i))
  }
  io::print("{list.size()} {list.at(99).or(make(0)).text}")
}
`,
		stdout: "100 t99\n",
		copies: 0,
	},
	{
		// A binding made in an arm of a conditional or a match, and the
		// arm's value.
		name: "arms",
		program: `fn in_if(i: Int) Tok {
  if i % 2 == 0 {
    let t = make(i)
    t
  } else {
    let u = make(i)
    u
  }
}

fn in_match(i: Int) Tok {
  match i % 2 {
    0 => {
      let t = make(i)
      t
    },
    _ => {
      let u = make(i)
      u
    },
  }
}

fn main() {
  mut list: [Tok] = []
  for mut i = 0; i < 50; i =+ 1 {
    list.push(in_if(i))
    list.push(in_match(i))
  }
  io::print("{list.size()} {list.at(99).or(make(0)).text}")
}
`,
		stdout: "100 t49\n",
		copies: 0,
	},
	{
		// A binding pushed on a list, set in a map, and put in a field of
		// a new struct, and a string put in one.
		name: "stored",
		program: `fn main() {
  mut list: [Tok] = []
  mut map: [Int: Tok] = [:]
  mut holders: [Holder] = []
  for mut i = 0; i < 25; i =+ 1 {
    let a = make(i)
    list.push(a)
    let b = make(i)
    map.set(i, b)
    let c = make(i)
    holders.push(Holder{tok: c})
    let text = "s{i}"
    list.push(Tok{text: text, n: i})
  }
  io::print("{list.size()} {map.size()} {holders.size()} {list.at(49).or(make(0)).text}")
}
`,
		stdout: "50 25 25 s24\n",
		copies: 0,
	},
	{
		// A binding stored in a field of another binding, which is then
		// pushed on a list.
		name: "fields",
		program: `fn main() {
  mut holders: [Holder] = []
  for mut i = 0; i < 50; i =+ 1 {
    let t = make(i)
    mut h = Holder{tok: make(0)}
    h.tok = t
    holders.push(h)
  }
  io::print("{holders.size()} {holders.at(49).or(Holder{tok: make(0)}).tok.text}")
}
`,
		stdout: "50 t49\n",
		copies: 0,
	},
	{
		// A binding given to an own parameter, which the function stores.
		name: "owned",
		program: `fn main() {
  mut holders: [Holder] = []
  for mut i = 0; i < 50; i =+ 1 {
    let t = make(i)
    holders.push(keep(move t))
  }
  io::print("{holders.size()} {holders.at(49).or(Holder{tok: make(0)}).tok.text}")
}
`,
		stdout: "50 t49\n",
		copies: 0,
	},
	{
		// A binding taken in a loop and bound again before the loop reads
		// it next.
		name: "carried",
		program: `fn main() {
  mut list: [Tok] = []
  mut current = make(0)
  for mut i = 1; i <= 100; i =+ 1 {
    list.push(current)
    current = make(i)
  }
  io::print("{list.size()} {list.at(99).or(make(0)).text} {current.text}")
}
`,
		stdout: "100 t99 t100\n",
		copies: 0,
	},
	{
		// Taken by one arm of a match on a call and read by the other:
		// only one arm runs.
		name: "taken by one arm and read by another",
		program: `fn pick(i: Int) Int {
  i % 2
}

fn main() {
  mut list: [Tok] = []
  for mut i = 0; i < 100; i =+ 1 {
    let t = make(i)
    match pick(i) {
      0 => list.push(t),
      _ => {
        if i == 99 {
          io::print(t.text)
        }
      },
    }
  }
  io::print("{list.size()} {list.at(49).or(make(0)).text}")
}
`,
		stdout: "t99\n50 t98\n",
		copies: 0,
	},
}

// lastUseCopies are the programs that take a value where its binding is
// not done with: each still copies, and what it writes shows the binding
// still holds its value afterwards.
var lastUseCopies = []lastUseCase{
	{
		// Read again after it was taken.
		name: "read after",
		program: `fn main() {
  mut list: [Tok] = []
  mut size = 0
  for mut i = 0; i < 100; i =+ 1 {
    let t = make(i)
    list.push(t)
    size =+ t.text.size()
  }
  io::print("{list.size()} {size}")
}
`,
		stdout: "100 290\n",
		copies: 100,
	},
	{
		// Read again on one path after it was taken.
		name: "read on a branch after",
		program: `fn main() {
  mut list: [Tok] = []
  for mut i = 0; i < 100; i =+ 1 {
    let t = make(i)
    list.push(t)
    if i == 99 {
      io::print(t.text)
    }
  }
  io::print("{list.size()}")
}
`,
		stdout: "t99\n100\n",
		copies: 100,
	},
	{
		// Taken in a loop that takes it again on the next pass.
		name: "taken by every pass of a loop",
		program: `fn main() {
  mut list: [Tok] = []
  let t = make(7)
  for mut i = 0; i < 100; i =+ 1 {
    list.push(t)
  }
  io::print("{list.size()} {list.at(99).or(make(0)).text} {t.text}")
}
`,
		stdout: "100 t7 t7\n",
		copies: 100,
	},
	{
		// Read through a pointer taken before it was taken.
		name: "read through a pointer",
		program: `fn main() {
  mut list: [Tok] = []
  for mut i = 0; i < 100; i =+ 1 {
    let t = make(i)
    let p = &t
    list.push(t)
    if i == 99 {
      io::print(p.text)
    }
  }
  io::print("{list.size()}")
}
`,
		stdout: "t99\n100\n",
		copies: 100,
	},
	{
		// Read by a closure called after it was taken.
		name: "read by a closure",
		program: `fn main() {
  mut list: [Tok] = []
  for mut i = 0; i < 100; i =+ 1 {
    let t = make(i)
    let read = fn() Str { t.text }
    list.push(t)
    if i == 99 {
      io::print(read())
    }
  }
  io::print("{list.size()}")
}
`,
		stdout: "t99\n100\n",
		copies: 101,
	},
	{
		// Read by deferred work, which runs as the function returns.
		name: "read by deferred work",
		program: `fn shape(i: Int) Tok {
  let t = make(i)
  defer {
    if i == 99 {
      io::print(t.text)
    }
  }
  let u = t
  u
}

fn main() {
  mut list: [Tok] = []
  for mut i = 0; i < 100; i =+ 1 {
    list.push(shape(i))
  }
  io::print("{list.size()}")
}
`,
		stdout: "t99\n100\n",
		copies: 200,
	},
	{
		// Read by a fiber started before it was taken.
		name: "read by a fiber",
		program: `fn main() {
  mut list: [Tok] = []
  let done = Chan::new<Str>()
  for mut i = 0; i < 100; i =+ 1 {
    let t = make(i)
    async::start(fn() {
      done.send(t.text)
    })
    list.push(t)
  }
  mut size = 0
  for mut i = 0; i < 100; i =+ 1 {
    size =+ done.recv().or("").size()
  }
  io::print("{list.size()} {size}")
}
`,
		stdout: "100 290\n",
		copies: 300,
	},
	{
		// Read where a try returns early, after it was taken.
		name: "read where try returns",
		program: `fn shape(i: Int) Tok!Str {
  let t = make(i)
  mut list: [Tok] = []
  list.push(t)
  let n = try fails(i) -> problem {
    Result::err("{problem} {t.text}")
  }
  Result::ok(make(n))
}

fn main() {
  mut size = 0
  for mut i = 0; i < 100; i =+ 1 {
    size =+ match shape(i) {
      ok(t) => t.n,
      err(message) => message.size(),
    }
  }
  io::print("{size}")
}
`,
		stdout: "590\n",
		copies: 100,
	},
	{
		// Taken twice by one statement.
		name: "taken twice at once",
		program: `fn main() {
  mut pairs: [Pair] = []
  for mut i = 0; i < 50; i =+ 1 {
    let t = make(i)
    pairs.push(Pair{a: t, b: t})
  }
  let last = pairs.at(49).or(Pair{a: make(0), b: make(0)})
  io::print("{pairs.size()} {last.a.text} {last.b.text}")
}
`,
		stdout: "50 t49 t49\n",
		copies: 102,
	},
	{
		// Read through a name a pattern bound to its value.
		name: "read through a pattern",
		program: `fn main() {
  mut kept: [Str?] = []
  mut size = 0
  for mut i = 0; i < 100; i =+ 1 {
    let m: Str? = Maybe::new("m{i}")
    match m {
      s => {
        kept.push(m)
        size =+ s.size()
      },
      _ => (),
    }
  }
  io::print("{kept.size()} {size}")
}
`,
		stdout: "100 290\n",
		copies: 100,
	},
	{
		// Read after `move` gave it to an own parameter: a value that
		// copies is copied there. The function moves its own parameter
		// into what it returns, so that copy is the only one.
		name: "read after move",
		program: `fn main() {
  mut holders: [Holder] = []
  mut size = 0
  for mut i = 0; i < 100; i =+ 1 {
    let t = make(i)
    holders.push(keep(move t))
    size =+ t.text.size()
  }
  io::print("{holders.size()} {size}")
}
`,
		stdout: "100 290\n",
		copies: 100,
	},
	{
		// Lent to a call, and taken by a block in a later argument of
		// the same call: the call reads what it was lent after the block.
		name: "lent and taken by a block in one call",
		program: `fn main() {
  let t = make(1)
  io::print(both(t, {
    t
  }))
}
`,
		stdout: "t1/t1\n",
		copies: 1,
	},
	{
		// The same, taken by an arm of a conditional in the block.
		name: "lent and taken by a conditional in one call",
		program: `fn main() {
  let t = make(1)
  let c = t.n > 0
  io::print(both(t, {
    if c {
      t
    } else {
      make(2)
    }
  }))
}
`,
		stdout: "t1/t1\n",
		copies: 1,
	},
	{
		// The same, taken by an arm of a match.
		name: "lent and taken by a match in one call",
		program: `fn main() {
  let t = make(1)
  io::print(both(t, match t.n {
    1 => t,
    _ => make(2),
  }))
}
`,
		stdout: "t1/t1\n",
		copies: 1,
	},
	{
		// Read by an interpolation, and taken in a later part of it.
		name: "read and taken in one interpolation",
		program: `fn main() {
  let t = make(1)
  io::print("{t.text}+{own_text({
    t
  })}")
}
`,
		stdout: "t1+t1\n",
		// `t` is copied; own_text takes its text out of the value it was
		// given, where the read is its last use.
		copies: 1,
	},
	{
		// Lent to a call, and taken by the right side of an `and` in a
		// later argument.
		name: "lent and taken past an and",
		program: `fn main() {
  let t = make(1)
  io::print(lend_and(t, true and own_ok({
    t
  })))
}
`,
		stdout: "t1 true\n",
		copies: 1,
	},
	{
		// Read on the left of an `or`, taken on its right, and read after.
		name: "taken on the right of an or",
		program: `fn main() {
  let t = make(1)
  let ok = t.n > 5 or own_ok({
    t
  })
  io::print("{ok} {t.text}")
}
`,
		stdout: "true t1\n",
		copies: 1,
	},
	{
		// Lent to a call, and taken by what a try in a later argument
		// unwraps.
		name: "lent and taken by a try in one call",
		program: `fn run() Str!Str {
  let t = make(1)
  Result::ok(both(t, try pass_ok({
    t
  })))
}

fn main() {
  io::print(run().or("failed"))
}
`,
		stdout: "t1/t1\n",
		copies: 1,
	},
	{
		// Taken twice by a struct and a list literal, the second time in
		// a block.
		name: "taken twice by a literal",
		program: `fn main() {
  let t = make(1)
  let p = Pair{a: t, b: {
    t
  }}
  let l = [t, {
    t
  }]
  io::print("{p.a.text} {p.b.text} {l.size()} {t.text}")
}
`,
		stdout: "t1 t1 2 t1\n",
		copies: 4,
	},
	{
		// Sent by an arm of a select that is not chosen, and read by the
		// default arm: every arm's value is made before one is chosen.
		name: "sent by a select arm and read by its default",
		program: `fn main() {
  let ch = Chan::new<Tok>()
  let x = make(12)
  select {
    ch.send({
      x
    }) => (),
    _ => io::print("value={x.text}"),
  }
}
`,
		stdout: "value=t12\n",
		copies: 1,
	},
	{
		// Sent by two arms of one select, of which the second is chosen:
		// only its channel has a fiber waiting to receive.
		name: "sent by two select arms",
		program: `fn main() {
  let a = Chan::new<Tok>()
  let b = Chan::new<Tok>()
  let x = make(12)
  async::start(fn() {
    io::print("got {b.recv().or(make(0)).text}")
  })
  select {
    a.send({
      x
    }) => (),
    b.send({
      x
    }) => (),
  }
  let done = Chan::new<Bool>()
  async::start(fn() {
    done.send(true)
  })
  done.recv()
}
`,
		stdout: "got t12\n",
		copies: 2,
	},
	{
		// Read through a name a pattern bound to a field of it, after it
		// was given to a function that frees it.
		name: "read through a pattern over a field",
		program: `struct Box {
  inner: Str?,
  n: Int,
}

fn sink(own b: Box) Int {
  b.n
}

fn main() {
  let b = Box{inner: Maybe::new("in{1}"), n: 1}
  match b.inner {
    s => {
      let n = sink(move b)
      io::print("{s} {n}")
    },
    _ => (),
  }
}
`,
		stdout: "in1 1\n",
		copies: 1,
	},
	{
		// Taken by a block that frees it, then read through an element of a fixed array.
		name: "read through an element of a fixed array",
		program: `fn main() {
  let arr: [Str; 2] = ["hello {1}", "world {2}"]
  let x = arr[0]
  {
    let u = arr
    io::print(u[1])
  }
  io::print(x)
}
`,
		stdout: "world 2\nhello 1\n",
		copies: 2,
	},
	{
		// Taken by a block that frees it, then read through an element of a fixed array in a field.
		name: "read through an element of a fixed array in a field",
		program: `struct Box {
  items: [Str; 2],
  n: Int,
}

struct Deep {
  box: Box,
  inner: Str?,
}

type Shape = Tok | Box

fn main() {
  let b = Box{items: ["hello {1}", "world {2}"], n: 3}
  let x = b.items[0]
  {
    let u = b
    io::print(u.items[1])
  }
  io::print(x)
}
`,
		stdout: "world 2\nhello 1\n",
		copies: 2,
	},
	{
		// Taken by a block that frees it, then read through a loop's item over a fixed array.
		name: "read through a loop's item over a fixed array",
		program: `fn main() {
  let arr: [Str; 2] = ["hello {1}", "world {2}"]
  for x in arr {
    {
      let u = arr
      io::print(u[1])
    }
    io::print(x)
    break
  }
}
`,
		stdout: "world 2\nhello 1\n",
		copies: 2,
	},
	{
		// Taken by a block that frees it, then read through a loop's item over a fixed array in a field.
		name: "read through a loop's item over a fixed array in a field",
		program: `struct Box {
  items: [Str; 2],
  n: Int,
}

struct Deep {
  box: Box,
  inner: Str?,
}

type Shape = Tok | Box

fn main() {
  let b = Box{items: ["hello {1}", "world {2}"], n: 3}
  for x in b.items {
    {
      let u = b
      io::print(u.items[1])
    }
    io::print(x)
    break
  }
}
`,
		stdout: "world 2\nhello 1\n",
		copies: 2,
	},
	{
		// Taken by a block that frees it, then read through an element of a nested fixed array.
		name: "read through an element of a nested fixed array",
		program: `fn main() {
  let grid: [[Str; 2]; 2] = [["a {1}", "b {2}"], ["c {3}", "d {4}"]]
  let x = grid[1][0]
  {
    let u = grid
    io::print(u[0][1])
  }
  io::print(x)
}
`,
		stdout: "b 2\nc 3\n",
		copies: 4,
	},
	{
		// Taken by a block that frees it, then read through an element two fields down and a pattern over a field.
		name: "read through an element two fields down and a pattern over a field",
		program: `struct Box {
  items: [Str; 2],
  n: Int,
}

struct Deep {
  box: Box,
  inner: Str?,
}

type Shape = Tok | Box

fn main() {
  let d = Deep{box: Box{items: ["hello {1}", "world {2}"], n: 3}, inner: Maybe::new("in {5}")}
  let x = d.box.items[1]
  match d.inner {
    s => {
      {
        let u = d
        io::print(u.box.items[0])
      }
      io::print("{x} {s}")
    },
    _ => (),
  }
}
`,
		stdout: "hello 1\nworld 2 in 5\n",
		copies: 3,
	},
	{
		// Taken by a block that frees it, then read through the parts of a tuple.
		name: "read through the parts of a tuple",
		program: `fn pair() (Str, Str) {
  ("hello {1}", "world {2}")
}

fn main() {
  let p = pair()
  let a, c = p
  {
    let u = p
    let e, _ = u
    io::print(e)
  }
  io::print("{a} {c}")
}
`,
		stdout: "hello 1\nhello 1 world 2\n",
		copies: 3,
	},
	{
		// Taken by a block that frees it, then read through a pattern over a Result.
		name: "read through a pattern over a Result",
		program: `fn main() {
  let r: Tok!Str = Result::ok(make(7))
  match r {
    ok(v) => {
      {
        let u = r
        io::print("{u.is_ok()}")
      }
      io::print(v.text)
    },
    err(e) => io::print(e),
  }
}
`,
		stdout: "true\nt7\n",
		copies: 1,
	},
	{
		// Taken by a block that frees it, then read through a pattern over a union.
		name: "read through a pattern over a union",
		program: `struct Box {
  items: [Str; 2],
  n: Int,
}

struct Deep {
  box: Box,
  inner: Str?,
}

type Shape = Tok | Box

fn main() {
  let s: Shape = make(8)
  match s {
    Tok(t) => {
      {
        let u = s
        match u {
          Tok(v) => io::print("{v.n}"),
          Box(_) => (),
        }
      }
      io::print(t.text)
    },
    Box(b) => io::print("{b.n}"),
  }
}
`,
		stdout: "8\nt8\n",
		copies: 1,
	},
	{
		// Taken by a block that frees it, then read through a pattern over a Maybe.
		name: "read through a pattern over a Maybe",
		program: `fn main() {
  let m: Tok? = Maybe::new(make(9))
  match m {
    t => {
      {
        let u = m
        io::print("{u.is_some()}")
      }
      io::print(t.text)
    },
    _ => (),
  }
}
`,
		stdout: "true\nt9\n",
		copies: 1,
	},
	{
		// Taken by a block that frees it, then read through a channel in a fixed array.
		name: "read through a channel in a fixed array",
		program: `fn main() {
  let chans: [Chan<Str>; 1] = [Chan::new<Str>()]
  let c = chans[0]
  {
    let u = chans
    io::print("dropped")
  }
  async::start(fn() {
    io::print(c.recv().or("none"))
  })
  c.send("sent {1}")
  let done = Chan::new<Bool>()
  async::start(fn() {
    done.send(true)
  })
  done.recv()
}
`,
		stdout: "dropped\nsent 1\n",
		copies: 0,
	},
	{
		// Taken by a block that frees it, then read through a pointer to an element of a fixed array.
		name: "read through a pointer to an element of a fixed array",
		program: `fn main() {
  let arr: [Str; 2] = ["hello {1}", "world {2}"]
  let p = &arr[0]
  {
    let u = arr
    io::print(u[1])
  }
  io::print(p.*)
}
`,
		stdout: "world 2\nhello 1\n",
		copies: 2,
	},
	{
		// Taken by a block that frees it, then read through a pattern over an element read with at.
		name: "read through a pattern over an element read with at",
		program: `fn main() {
  let arr: [Str; 2] = ["hello {1}", "world {2}"]
  match arr.at(0) {
    s => {
      {
        let u = arr
        io::print(u[1])
      }
      io::print(s)
    },
    _ => (),
  }
}
`,
		stdout: "world 2\nhello 1\n",
		copies: 2,
	},
}

// TestValuesThatCopyAtTheirLastUse counts the strings each program copies
// when it is built without the collector, for debugging and for release,
// and expects nothing left allocated when it exits.
func TestValuesThatCopyAtTheirLastUse(t *testing.T) {
	if _, err := exec.LookPath("cc"); err != nil {
		t.Skip("no C compiler available")
	}
	for _, group := range []struct {
		name  string
		cases []lastUseCase
	}{{"moves", lastUseMoves}, {"copies", lastUseCopies}} {
		for _, tt := range group.cases {
			for _, debug := range []bool{true, false} {
				mode := "release"
				if debug {
					mode = "debug"
				}
				t.Run(group.name+"/"+tt.name+"/"+mode, func(t *testing.T) {
					t.Parallel()
					counts := runCountingStrings(t, lastUsePrelude+tt.program, debug)
					if counts.stdout != tt.stdout {
						t.Fatalf("stdout = %q, want %q", counts.stdout, tt.stdout)
					}
					if counts.copiedBytes != tt.copies {
						t.Errorf("copied %d strings with bytes, want %d", counts.copiedBytes, tt.copies)
					}
					if counts.live != 0 {
						t.Errorf("%d objects live at exit, want none", counts.live)
					}
				})
			}
		}
	}
}

// stringCounts is what a program built to count strings reports as it
// exits, and what it wrote.
type stringCounts struct {
	live                int
	copied, copiedBytes int
	freed, freedBytes   int
	stdout              string
}

// runCountingStrings builds source with the collector off and a runtime
// that counts strings, runs it, and returns what it reported and wrote.
func runCountingStrings(t *testing.T, source string, debug bool) stringCounts {
	t.Helper()
	binary := filepath.Join(t.TempDir(), "program")
	buildWithoutCollector(t, source, BuildOptions{Output: binary, Debug: debug, countStrings: true})
	cmd := exec.Command(binary)
	cmd.Dir = filepath.Dir(binary)
	cmd.Env = virtualTime("ARD_GC_TRACE=1")
	var out, errs bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errs
	if err := cmd.Run(); err != nil {
		t.Fatalf("run: %v\nstdout:\n%s\nstderr:\n%s", err, out.String(), errs.String())
	}
	counts := stringCounts{stdout: out.String()}
	var collections int
	report := strings.SplitN(errs.String(), "\n", 2)
	if len(report) != 2 {
		t.Fatalf("stderr = %q, want the collector's report and the counts", errs.String())
	}
	if _, err := fmt.Sscanf(report[0], "ard: %d collections, %d objects live", &collections, &counts.live); err != nil {
		t.Fatalf("stderr = %q: %v", errs.String(), err)
	}
	if _, err := fmt.Sscanf(report[1], "ard: %d strings copied (%d with bytes), %d freed (%d with bytes)",
		&counts.copied, &counts.copiedBytes, &counts.freed, &counts.freedBytes); err != nil {
		t.Fatalf("stderr = %q: %v", errs.String(), err)
	}
	return counts
}

// TestEmptyStringsAreFreedWhereTheyAre drops a hundred values whose strings
// are empty, as the zeroes a binding is left with when its value moves are.
// None of them is handed to the runtime to free: an empty string owns no
// bytes. The strings with bytes still are.
func TestEmptyStringsAreFreedWhereTheyAre(t *testing.T) {
	if _, err := exec.LookPath("cc"); err != nil {
		t.Skip("no C compiler available")
	}
	const program = `fn blank(i: Int) Tok {
  Tok{text: "", n: i}
}

fn main() {
  mut total = 0
  for mut i = 0; i < 100; i =+ 1 {
    let a = blank(i)
    let b = make(i)
    total =+ a.n + b.text.size()
  }
  io::print("{total}")
}
`
	for _, debug := range []bool{true, false} {
		counts := runCountingStrings(t, lastUsePrelude+program, debug)
		if counts.stdout != "5240\n" {
			t.Fatalf("stdout = %q", counts.stdout)
		}
		if counts.freed != counts.freedBytes || counts.freedBytes < 100 {
			t.Errorf("freed %d strings, %d of them with bytes; want only those with bytes, at least 100", counts.freed, counts.freedBytes)
		}
	}
}
