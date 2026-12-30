package gotarget

import "testing"

// A block's value is its last statement's: a body that ends in an
// assignment has none, whatever the statements before it produce. A
// closure without a declared result takes its body's value, so one that
// calls Go and then assigns returns nothing.
func TestGoTargetClosureEndingInAssignmentReturnsNothing(t *testing.T) {
	got := runGoTargetSourceStdout(t, `use go:fmt

mut count = 0

fn handle(code: Int) {
  fmt::Println("named {code.to_str()}")
  count = count + code
}

fn each(callback: fn(Int)) {
  callback(1)
  callback(2)
}

fn main() {
  mut seen = 0
  let handler = fn(code: Int) {
    fmt::Println("event {code.to_str()}")
    seen = seen + 1
  }
  handler(1)
  handler(2)
  each(handler)
  each(fn(code: Int) {
    fmt::Println("inline {code.to_str()}")
    seen = seen + 1
  })
  mut total = 0
  let ard_only = fn(code: Int) {
    code.to_str()
    total = total + code
  }
  ard_only(5)
  let declared = fn(code: Int) Void {
    fmt::Println("declared {code.to_str()}")
    seen = seen + 1
  }
  declared(3)
  handle(4)
  fmt::Println(seen, total, count)
}
`)
	want := "event 1\nevent 2\nevent 1\nevent 2\ninline 1\ninline 2\ndeclared 3\nnamed 4\n7 5 4\n"
	if got != want {
		t.Fatalf("stdout = %q, want %q", got, want)
	}
}

// A closure that ends in a Go call returns what the call returns: a value,
// a result for (T, error), or nothing.
func TestGoTargetClosureEndingInGoCallReturnsItsResult(t *testing.T) {
	got := runGoTargetSourceStdout(t, `use go:fmt
use go:runtime
use go:strconv
use go:strings

fn each(callback: fn(Str)) {
  callback("a")
}

fn main() {
  let up = fn(s: Str) { strings::ToUpper(s) }
  let parse = fn(s: Str) { strconv::Atoi(s) }
  let yield = fn() { runtime::Gosched() }
  let print = fn(s: Str) { fmt::Println("print {s}") }
  let upper: Str = up("x")
  let parsed = match parse("12") {
    ok(n) => n,
    err => -1,
  }
  let failed = match parse("no") {
    ok(n) => n,
    err => -1,
  }
  yield()
  each(print)
  each(up)
  fmt::Println(upper, parsed, failed, print("b").is_ok())
}
`)
	want := "print a\nprint b\nX 12 -1 true\n"
	if got != want {
		t.Fatalf("stdout = %q, want %q", got, want)
	}
}
