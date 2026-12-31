package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/akonwi/ard/compiler/checker"
)

// fiberReachDecl is what most programs of TestFiberReachWithEitherCollector
// share: a `mut` module binding, and the functions, methods, trait methods
// and closures that assign it.
const fiberReachDecl = `use ard/io
use ard/async

mut G = ["g {1}", "h {2}"]

struct S {
  f: fn(),
}

struct T {
  n: Int,
}

impl T {
  fn reset() {
    G = ["t {1}"]
  }
}

trait Resetter {
  fn go()
}

impl Resetter for T {
  fn go() {
    G = ["tr {1}"]
  }
}

fn churn() Int {
  let xs = ["x {3}", "y {4}", "w {5}", "v {6}"]
  xs.size()
}

fn helper() {
  G = ["helper {1}"]
}

fn launch(own f: fn()) {
  async::start(f)
}

fn maker() fn() {
  fn() {
    G = ["maker {1}"]
  }
}

fn reader() {
  for s in G {
    let n = churn()
    io::print(s)
  }
}

`

// fiberReachOther is the module x/other, with a `mut` module binding of
// its own.
const fiberReachOther = `use ard/io

mut OG = ["o {1}", "p {2}"]

fn reset() {
  OG = ["reset {1}"]
}

fn show() {
  for s in OG {
    io::print(s)
  }
}
`

// The C library the export cases call: it calls back from threads it
// starts.
const (
	fiberReachHeader = `#include <stdint.h>
typedef void (*cb_fn)(void *ctx, int32_t v);
void run_threads(cb_fn cb, void *ctx, int32_t n);
`
	fiberReachC = `#include <pthread.h>
#include "th.h"
struct arg { cb_fn cb; void *ctx; int32_t v; };
static void *go(void *p) { struct arg *a = p; for (int i = 0; i < 200; i++) a->cb(a->ctx, a->v * 1000 + i); return 0; }
void run_threads(cb_fn cb, void *ctx, int32_t n) {
  pthread_t t[8]; struct arg a[8];
  for (int i = 0; i < n && i < 8; i++) { a[i].cb = cb; a[i].ctx = ctx; a[i].v = i; pthread_create(&t[i], 0, go, &a[i]); }
  for (int i = 0; i < n && i < 8; i++) pthread_join(t[i], 0);
}
`
)

// Every route by which a started fiber reaches a `mut` module binding is
// warned about, whichever the collector setting: the same warnings, at the
// same places, with the collector and without it. A program with no fiber
// is not warned. With the collector, nothing else the ownership rules say
// is reported, and the program is loaded with no plan of what it frees.
// Without it, some of these break other rules (a fiber cannot capture a
// borrow, for one): those errors are not compared. A fiber that writes the
// binding through a borrow it captured (w12, w19) is warned about with the
// collector; without it the program is refused for capturing the borrow,
// and that error is all it gets.
func TestFiberReachWithEitherCollector(t *testing.T) {
	tests := []struct {
		name   string
		source string
		// warnings is how many warnings the program gets with either
		// setting.
		warnings int
		// borrowed is how many more it gets with the collector, of a use
		// of the binding through a borrow a fiber holds.
		borrowed int
		// other imports x/other.
		other bool
		// c imports the C library.
		c bool
	}{
		{name: "w00: no fiber at all", source: fiberReachDecl + `fn main() {
  reader()
}
`, warnings: 0},
		{name: "w01: the closure given to async::start", source: fiberReachDecl + `fn main() {
  async::start(fn() {
    G = ["direct {1}"]
  })
  reader()
}
`, warnings: 1},
		{name: "w02: a function the fiber calls", source: fiberReachDecl + `fn main() {
  async::start(fn() {
    helper()
  })
  reader()
}
`, warnings: 1},
		{name: "w03: a closure stored in a binding", source: fiberReachDecl + `fn main() {
  let f = fn() {
    G = ["stored {1}"]
  }
  let n = churn()
  async::start(f)
  reader()
}
`, warnings: 1},
		{name: "w04: a closure in a struct field", source: fiberReachDecl + `fn main() {
  let s = S{f: fn() {
    G = ["field {1}"]
  }}
  async::start(s.f)
  reader()
}
`, warnings: 2},
		{name: "w05: a method the fiber calls", source: fiberReachDecl + `fn main() {
  async::start(fn() {
    let t = T{n: 1}
    t.reset()
  })
  reader()
}
`, warnings: 1},
		{name: "w06: a closure a spawn helper starts", source: fiberReachDecl + `fn main() {
  launch(fn() {
    G = ["launch {1}"]
  })
  reader()
}
`, warnings: 1},
		{name: "w07: a closure in a list", source: fiberReachDecl + `fn main() {
  let fs = [fn() {
    G = ["list {1}"]
  }]
  async::start(fs[0])
  reader()
}
`, warnings: 2},
		{name: "w08: a closure a function returns", source: fiberReachDecl + `fn main() {
  async::start(maker())
  reader()
}
`, warnings: 1},
		{name: "w09: a closure assigned to a mut binding", source: fiberReachDecl + `fn main() {
  mut f = fn() {
    let n = 1
  }
  f = fn() {
    G = ["reassigned {1}"]
  }
  async::start(f)
  reader()
}
`, warnings: 1},
		{name: "w10: a closure in a Maybe", source: fiberReachDecl + `fn main() {
  let m = Maybe::new(fn() {
    G = ["maybe {1}"]
  })
  async::start(m.expect("f"))
  reader()
}
`, warnings: 2},
		{name: "w11: a trait method the fiber calls", source: fiberReachDecl + `fn main() {
  async::start(fn() {
    let r: Resetter = T{n: 1}
    r.go()
  })
  reader()
}
`, warnings: 1},
		{name: "w12: a borrow of the binding a fiber captures", source: fiberReachDecl + `fn main() {
  let p = &mut G
  async::start(fn() {
    p.* = ["ptr {1}"]
  })
  reader()
}
`, warnings: 0, borrowed: 1},
		{name: "w13: a returned closure the fiber calls", source: fiberReachDecl + `fn main() {
  async::start(fn() {
    let f = maker()
    f()
  })
  reader()
}
`, warnings: 1},
		{name: "w14: a named function given to async::start", source: fiberReachDecl + `fn main() {
  async::start(helper)
  reader()
}
`, warnings: 1},
		{name: "w15: a function value the fiber captures", source: fiberReachDecl + `fn main() {
  let f = helper
  async::start(fn() {
    f()
  })
  reader()
}
`, warnings: 1},
		{name: "w16: closures that call closures", source: fiberReachDecl + `fn main() {
  let g = fn() {
    helper()
  }
  let h = fn() {
    g()
  }
  async::start(h)
  reader()
}
`, warnings: 1},
		{name: "w17: a closure sent over a channel", source: fiberReachDecl + `fn main() {
  let ch = Chan::new<fn()>(1)
  ch.send(fn() {
    G = ["chan {1}"]
  })
  async::start(ch.recv().expect("r"))
  reader()
}
`, warnings: 2},
		{name: "w18: the fiber reads while main assigns", source: fiberReachDecl + `fn main() {
  async::start(fn() {
    reader()
  })
  G = ["main {1}"]
  reader()
}
`, warnings: 1},
		{name: "w19: a borrow of the binding a fiber captures and rebinds", source: fiberReachDecl + `fn main() {
  let p = &mut G
  async::start(fn() {
    let q = p
    q.* = ["ptr2 {1}"]
  })
  reader()
}
`, warnings: 0, borrowed: 1},
		{name: "w20: a borrow of the binding a fiber takes", source: fiberReachDecl + `fn main() {
  async::start(fn() {
    let p = &mut G
    p.push("push {1}")
  })
  reader()
}
`, warnings: 1},
		{name: "w25: another module's binding", source: `use ard/async
use x/other

fn main() {
  async::start(fn() {
    other::reset()
  })
  other::show()
}
`, warnings: 1, other: true},
		{name: "w26: a closure held by a module binding", source: fiberReachDecl + `let F = fn() {
  G = ["modfn {1}"]
}

fn main() {
  async::start(F)
  reader()
}
`, warnings: 1},
		{name: "w27: a closure held by a mut module binding", source: fiberReachDecl + `mut MF: fn() = fn() {
  let n = 1
}

fn main() {
  MF = fn() {
    G = ["mutfn {1}"]
  }
  async::start(fn() {
    MF()
  })
  reader()
}
`, warnings: 3},
		{name: "w28: a trait value the fiber captures", source: fiberReachDecl + `fn main() {
  let r: Resetter = T{n: 1}
  async::start(fn() {
    r.go()
  })
  reader()
}
`, warnings: 1},
		{name: "w30: a closure in a map", source: fiberReachDecl + `fn main() {
  let m = ["k": fn() {
    G = ["map {1}"]
  }]
  let f = m.get("k").expect("k")
  async::start(fn() {
    f()
  })
  reader()
}
`, warnings: 2},
		{name: "w33: a closure from an optional parameter", source: fiberReachDecl + `fn launchm(f: fn()?) {
  let g = f.or(fn() {
    let n = 1
  })
  async::start(fn() {
    g()
  })
}

fn main() {
  launchm(Maybe::new(fn() {
    G = ["maybe2 {1}"]
  }))
  reader()
}
`, warnings: 2},
		{name: "w34: a closure the fiber receives over a channel", source: fiberReachDecl + `fn main() {
  let ch = Chan::new<fn()>(1)
  async::start(fn() {
    let f = ch.recv().expect("r")
    f()
  })
  ch.send(fn() {
    G = ["chan2 {1}"]
  })
  reader()
}
`, warnings: 2},
		{name: "w36: a struct field the fiber calls", source: fiberReachDecl + `fn main() {
  let s = S{f: fn() {
    G = ["field2 {1}"]
  }}
  async::start(fn() {
    s.f()
  })
  reader()
}
`, warnings: 2},
		{name: "w37: a closure in a C handle", source: `use ard/io
use ard/async
use ard/c

mut G = ["g {1}", "h {2}"]

struct S {
  f: fn(),
}

struct T {
  n: Int,
}

impl T {
  fn reset() {
    G = ["t {1}"]
  }
}

trait Resetter {
  fn go()
}

impl Resetter for T {
  fn go() {
    G = ["tr {1}"]
  }
}

fn churn() Int {
  let xs = ["x {3}", "y {4}", "w {5}", "v {6}"]
  xs.size()
}

fn helper() {
  G = ["helper {1}"]
}

fn launch(own f: fn()) {
  async::start(f)
}

fn maker() fn() {
  fn() {
    G = ["maker {1}"]
  }
}

fn reader() {
  for s in G {
    let n = churn()
    io::print(s)
  }
}


fn main() {
  let h = c::handle<fn()>(fn() {
    G = ["handle {1}"]
  })
  async::start(fn() {
    h.value()()
  })
  reader()
}
`, warnings: 2},
		{name: "w38: a list of closures the fiber calls into", source: fiberReachDecl + `fn main() {
  let fs = [fn() {
    G = ["list2 {1}"]
  }]
  async::start(fn() {
    fs[0]()
  })
  reader()
}
`, warnings: 2},
		{name: "w39: a closure a match returns", source: fiberReachDecl + `fn pick(n: Int) fn() {
  match n > 1 {
    true => fn() {
      G = ["pick {1}"]
    },
    false => fn() {
      let k = 1
    },
  }
}

fn main() {
  let f = pick(churn())
  async::start(fn() {
    f()
  })
  reader()
}
`, warnings: 2},
		{name: "w40: a closure passed to a closure", source: fiberReachDecl + `fn apply(f: fn(fn()), g: fn()) {
  f(g)
}

fn main() {
  apply(fn(h: fn()) {
    async::start(fn() {
      h()
    })
  }, fn() {
    G = ["apply {1}"]
  })
  reader()
}
`, warnings: 2},
		{name: "w41: another module's function value", source: `use ard/async
use x/other

fn go(f: fn()) {
  f()
}

fn main() {
  let f = other::reset
  async::start(fn() {
    go(f)
  })
  other::show()
}
`, warnings: 1, other: true},
		{name: "w21: an export C calls from threads", source: `use ard/io
use ard/c
use c:ffi/th

mut G = ["g {1}", "h {2}"]

fn reset() {
  G = ["export {1}"]
}

#export
fn visit(context: c::Handle<Int>, value: Int32) {
  reset()
}

fn main() {
  let h = c::handle<Int>(1)
  th::run_threads(visit, h, 4)
  h.delete()
  for s in G {
    io::print(s)
  }
}
`, warnings: 1, c: true},
		{name: "w22: a closure in a handle an export calls", source: `use ard/io
use ard/c
use c:ffi/th

mut G = ["g {1}", "h {2}"]

#export
fn visit(context: c::Handle<fn(Int32)>, value: Int32) {
  context.value()(value)
}

fn main() {
  let h = c::handle<fn(Int32)>(fn(v: Int32) {
    G = ["hc {v}"]
  })
  th::run_threads(visit, h, 4)
  h.delete()
  for s in G {
    io::print(s)
  }
}
`, warnings: 1, c: true},
		{name: "w23: an ard/http handler", source: `use ard/io
use ard/http

mut G = ["g {1}", "h {2}"]

fn handle(request: http::Request, response: &mut http::Response) {
  G = ["http {1}"]
  response.write_text("ok")
}

fn main() {
  for s in G {
    io::print(s)
  }
  http::serve(":0", fn() {
    handle
  }).expect("port")
}
`, warnings: 1},
		{name: "w24: a mut module function value an export calls", source: `use ard/io
use ard/c
use c:ffi/th

mut G = ["g {1}", "h {2}"]
mut CB: fn(Int32) = fn(v: Int32) {
  let n = 1
}

#export
fn visit(context: c::Handle<Int>, value: Int32) {
  CB(value)
}

fn main() {
  CB = fn(v: Int32) {
    G = ["cb {v}"]
  }
  let h = c::handle<Int>(1)
  th::run_threads(visit, h, 4)
  h.delete()
  for s in G {
    io::print(s)
  }
}
`, warnings: 2, c: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.c {
				requireNativeC(t)
			}
			load := func(collector bool) (warnings []string, borrowed int, errors []string, loaded *nativeProgram) {
				t.Helper()
				root := t.TempDir()
				manifest := "name = \"x\"\nard = \">= 0.1.0\"\ntarget = \"native\"\n"
				if !collector {
					manifest += "\n[native]\ncollector = false\n"
				}
				writeTestFile(t, filepath.Join(root, "ard.toml"), []byte(manifest))
				writeTestFile(t, filepath.Join(root, "main.ard"), []byte(tt.source))
				if tt.other {
					writeTestFile(t, filepath.Join(root, "other.ard"), []byte(fiberReachOther))
				}
				if tt.c {
					if err := os.MkdirAll(filepath.Join(root, "ffi", "th"), 0o755); err != nil {
						t.Fatal(err)
					}
					writeTestFile(t, filepath.Join(root, "ffi", "th", "th.h"), []byte(fiberReachHeader))
					writeTestFile(t, filepath.Join(root, "ffi", "th", "th.c"), []byte(fiberReachC))
				}
				var reported bytes.Buffer
				loaded, err := loadNativeProgram(&reported, filepath.Join(root, "main.ard"), checker.BuildOptions{})
				inWarning := false
				for _, line := range strings.Split(reported.String(), "\n") {
					// The file a warning is in is named by its path in
					// this run's directory.
					line = strings.ReplaceAll(line, root, "<root>")
					switch {
					case strings.HasPrefix(line, "warning:") && strings.Contains(line, "through the borrow"):
						inWarning = false
						borrowed++
					case strings.HasPrefix(line, "warning:"):
						inWarning = true
						warnings = append(warnings, line)
					case strings.HasPrefix(line, "error"):
						inWarning = false
						errors = append(errors, line)
					case inWarning && (strings.HasPrefix(line, " --> ") || strings.Contains(line, "= help:")):
						warnings = append(warnings, line)
					}
				}
				if collector && err != nil {
					t.Fatalf("with the collector: %v\n%s", err, reported.String())
				}
				if !collector && err != nil && len(errors) == 0 {
					t.Fatalf("without the collector: %v\n%s", err, reported.String())
				}
				return warnings, borrowed, errors, loaded
			}
			with, borrowed, errors, loaded := load(true)
			if len(errors) > 0 || loaded.drops != nil || loaded.noCollector {
				t.Fatalf("with the collector: errors %v, a plan %v", errors, loaded.drops != nil)
			}
			if borrowed != tt.borrowed {
				t.Fatalf("with the collector: %d warnings of a borrow, want %d", borrowed, tt.borrowed)
			}
			without, borrowedWithout, errorsWithout, _ := load(false)
			if borrowedWithout != 0 {
				t.Fatalf("without the collector: %d warnings of a borrow, want none", borrowedWithout)
			}
			if tt.borrowed > 0 && !strings.Contains(strings.Join(errorsWithout, "\n"), "a fiber cannot capture it") {
				t.Fatalf("without the collector: errors %v, want the captured borrow refused", errorsWithout)
			}
			if strings.Join(with, "\n") != strings.Join(without, "\n") {
				t.Fatalf("with the collector:\n  %s\nwithout it:\n  %s", strings.Join(with, "\n  "), strings.Join(without, "\n  "))
			}
			got := 0
			for _, line := range with {
				if strings.HasPrefix(line, "warning:") {
					got++
				}
			}
			if got != tt.warnings {
				t.Fatalf("%d warnings, want %d:\n  %s", got, tt.warnings, strings.Join(with, "\n  "))
			}
		})
	}
}
