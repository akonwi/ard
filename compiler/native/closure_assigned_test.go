package native

import "testing"

// A binding a closure assigns (a capture by slot) may be given, whenever
// the closure runs, a value that borrows what the closure reaches. Each
// hazard below read freed memory at 647b17ec and at 9a00319c (the closure's
// assignment was not seen where the binding is read, nor judged in the
// closure); each is refused now. Each twin, which frees nothing the binding
// borrows, builds and prints what it does with the collector.
func TestBindingsAClosureAssigns(t *testing.T) {
	const decls = `fn first(p: &[Str]) &Str {
  &p[0]
}

fn pick(p: &[Str]) &Str {
  &p[1]
}

fn mk() [Str] {
  ["m {1}"]
}

fn mkl() [Str]? {
  Maybe::new(["a {1}", "b"])
}

fn churn() Int {
  let xs = ["x {3}", "y {4}", "w {5}", "v {6}"]
  xs.size()
}

fn callit(f: fn()) {
  f()
}

fn each(xs: &[Str], f: fn(&Str)) {
  for i in [0, 1] {
    f(&xs[i])
  }
}

fn eachLocal(f: fn(&Str)) {
  let mine = ["l {1}"]
  f(&mine[0])
}

mut GS: [Str] = ["s {1}"]

fn getg() &Str {
  &GS[0]
}

`
	const head = `let xs = ["c {1}", "d {2}"]
  mut ys = ["e {1}", "f {2}"]
  mut r = first(&xs)
`
	const change = "  ys = [\"q {9}\"]\n"
	const keep = "  let k = 2\n"
	const tail = "  let n = churn()\n  io::print(r.*)"
	const assigned = "`ys` is assigned while `r` still borrows it"
	type pair struct{ name, body, refusal string }
	// Each closure body is given twice: with `ys` assigned after it runs,
	// which must be refused, and without, which must build.
	pairs := []pair{
		{"a borrow of a capture", `  let g = fn() {
    r = first(&ys)
  }
  g()
`, assigned},
		{"a nested closure", `  let g = fn() {
    let h = fn() {
      r = first(&ys)
    }
    h()
  }
  g()
`, assigned},
		{"called out of a Maybe", `  let g = fn() {
    r = first(&ys)
  }
  let m = Maybe::new(g)
  m.expect("g")()
`, assigned},
		{"passed to a function that calls it", `  let g = fn() {
    r = first(&ys)
  }
  callit(g)
`, assigned},
		{"through another function", `  let g = fn() {
    r = pick(&ys)
  }
  g()
`, assigned},
		{"a match's value", `  let g = fn() {
    r = match churn() > 0 {
      true => first(&ys),
      false => r,
    }
  }
  g()
`, assigned},
		{"through a binding of the closure's own", `  let g = fn() {
    let o = first(&ys)
    r = o
  }
  g()
`, assigned},
		{"through a pattern", `  let g = fn() {
    let m = Maybe::new(first(&ys))
    match m {
      o => {
        r = o
      },
      _ => (),
    }
  }
  g()
`, assigned},
		{"through a pointer the closure captures", `  let p = &ys
  let g = fn() {
    r = first(p)
  }
  g()
`, assigned},
	}
	type tc struct{ name, body, want string }
	var cases []tc
	for _, p := range pairs {
		cases = append(cases,
			tc{p.name, head + p.body + change + tail, p.refusal},
			tc{p.name + ", twin", head + p.body + keep + tail, ""})
	}
	cases = append(cases,
		tc{"a slice", `let xs = ["c {1}", "d {2}"]
  mut ys = ["e {1}", "f {2}"]
  mut r = xs.slice().expect("s")
  let g = fn() {
    r = ys.slice().expect("t")
  }
  g()
  ys = ["q {9}"]
  let n = churn()
  io::print(r[0])`, assigned},
		tc{"a closure that borrows a capture", `let xs = ["c {1}", "d {2}"]
  mut ys = ["e {1}", "f {2}"]
  mut f = fn() Str { xs[0] }
  let g = fn() {
    f = fn() Str { ys[0] }
  }
  g()
  ys = ["q {9}"]
  let n = churn()
  io::print(f())`, "`ys` is assigned while `f` still borrows it"},
		tc{"a callback on a named Maybe", `let xs = ["c {1}", "d {2}"]
  mut ys = ["e {1}", "f {2}"]
  mut f = fn(l: [Str]) Slice<Str> { xs.slice().expect("s") }
  let g = fn() {
    f = fn(l: [Str]) Slice<Str> { ys.slice().expect("t") }
  }
  g()
  let m = mkl()
  let v = m.map(f)
  ys = ["q {9}"]
  let n = churn()
  io::print(v.expect("v")[0])`, "`ys` is assigned while `v` still borrows it"},
		tc{"a borrow of a closure's own binding", head + `  let g = fn() {
    let loc = ["l {1}"]
    r = first(&loc)
  }
  g()
` + tail, "`r` keeps a borrow of `loc` after the closure returns"},
		tc{"a borrow of a closure's parameter", head + `  let g = fn(p: [Str]) {
    r = first(&p)
  }
  g(["p {1}"])
` + tail, "`r` keeps a borrow of `p` after the closure returns"},
		tc{"a borrow of a temporary", head + `  let g = fn() {
    r = first(&mk())
  }
  g()
` + tail, "the call returns a borrow, and one of its arguments is a value that is gone after this statement"},
		tc{"a borrow of a mut module binding", head + `  let g = fn() {
    r = first(&GS)
  }
  g()
  GS = ["q {9}"]
` + tail, "`r` keeps a borrow of `GS` after the closure returns"},
		tc{"a borrow of a mut module binding through a call", head + `  let g = fn() {
    r = getg()
  }
  g()
  GS = ["q {9}"]
` + tail, "`r` keeps a borrow of `GS` after the closure returns"},
		// Conservative: the enclosing function sees no module binding
		// the closure borrows, so the closure is refused even when
		// nothing changes the binding.
		tc{"a borrow of a mut module binding nothing changes", head + `  let g = fn() {
    r = first(&GS)
  }
  g()
` + tail, "`r` keeps a borrow of `GS` after the closure returns"},
		// A closure given each element by a function that calls it cannot
		// know the element outlives its call: one given a borrow of a
		// binding of the caller's own, freed as it returns, reads freed
		// memory, so one given a borrow into `xs` is refused as well.
		tc{"a callback's parameter, a borrow into a list", `let xs = ["c {1}", "d {2}"]
  mut best = first(&xs)
  each(&xs, fn(s: &Str) {
    if s.* == "d 2" {
      best = s
    }
  })
  let n = churn()
  io::print(best.*)`, "`best` keeps a borrow of `s` after the closure returns"},
		tc{"a callback's parameter, a borrow of the caller's own binding", `let xs = ["c {1}", "d {2}"]
  mut best = first(&xs)
  eachLocal(fn(s: &Str) {
    best = s
  })
  let n = churn()
  io::print(best.*)`, "`best` keeps a borrow of `s` after the closure returns"},
		// A returned closure that assigns a binding of the frame it was
		// made in, and calls what it gave it.
		tc{"a returned closure that assigns and calls a captured function value", `let g = maker(["e {1}"])
  io::print(g())
  let n = churn()
  io::print(g())`, ""},
	)
	program := func(body string) string {
		src := soundnessPrelude + decls + "fn main() {\n  " + body + "\n}\n"
		return src + `
fn maker(own ys: [Str]) fn() Str {
  mut f = fn() Str { "z" }
  let g = fn() Str {
    let before = f()
    f = fn() Str { ys[0] }
    "{before} {f()}"
  }
  g
}
`
	}
	for _, c := range cases {
		src := program(c.body)
		want := c.want
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if want == "" {
				// GS's list and its string.
				checkBuildsAndSound(t, src, 2)
				return
			}
			checkBuildsUnlessRefusedFor(t, src, want)
		})
	}
}
