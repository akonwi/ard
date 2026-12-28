package interp_test

import (
	"context"
	"strings"
	"testing"

	"github.com/akonwi/ard/compiler/interp"
)

// Adapted from the Go target's ADR 0046 test: defer observes the live slot,
// registers a fresh binding on each iteration, and runs on try propagation.
func TestDeferLIFOCaptureAndUnwind(t *testing.T) {
	var log strings.Builder
	e := interp.NewEngine()
	if err := e.RegisterPackage("host/events", interp.Package{Funcs: map[string]any{
		"Add":  func(s string) { log.WriteString(s) },
		"Fail": func() error { return context.Canceled },
	}}); err != nil {
		t.Fatal(err)
	}
	p, err := e.Compile("defer.ard", `use go:host/events
fn do_work() Void!Error {
  mut label = "first"
  defer events::Add(label)
  label = "late"
  defer { events::Add("-block") }
  for i in 0..2 {
    defer events::Add("-loop{i}")
  }
  try events::Fail()
  Result::ok(())
}
fn run() Bool { do_work().is_err() }
fn crash() {
  defer events::Add("cleanup")
  panic("boom")
}`)
	if err != nil {
		t.Fatal(err)
	}
	got, err := p.Call0[bool](context.Background(), "run")
	if err != nil || !got || log.String() != "-loop2-loop1-loop0-blocklate" {
		t.Fatalf("run: %v, %v; log %q", got, err, log.String())
	}
	log.Reset()
	if _, err := p.Call0[struct{}](context.Background(), "crash"); err == nil || !strings.Contains(err.Error(), "boom") || log.String() != "cleanup" {
		t.Fatalf("crash: %v; log %q", err, log.String())
	}
}

func TestAggregateAndAdapterOrder(t *testing.T) {
	var log strings.Builder
	e := interp.NewEngine()
	if err := e.RegisterPackage("host/events", interp.Package{Funcs: map[string]any{"Mark": func(s string) int { log.WriteString(s); return 1 }}}); err != nil {
		t.Fatal(err)
	}
	p, err := e.Compile("order.ard", `use go:host/events
struct Pair { left: Int, right: Int }
fn callback() fn(Int) Int {
  let _ = events::Mark("callback;")
  fn(x: Int) Int { x }
}
fn run() Int {
  let pair = Pair{right: events::Mark("right;"), left: events::Mark("left;")}
  let present = Maybe::new(pair.left)
  let missing: Int? = Maybe::new()
  present.or(events::Mark("skip;")) + missing.map(callback()).or(events::Mark("fallback;"))
}`)
	if err != nil {
		t.Fatal(err)
	}
	got, err := p.Call0[int](context.Background(), "run")
	if err != nil || got != 2 || log.String() != "right;left;callback;fallback;" {
		t.Fatalf("run: %d, %v; log %q", got, err, log.String())
	}
}

func TestReferenceSurvivesAggregateReplacement(t *testing.T) {
	p, err := interp.NewEngine().Compile("ref.ard", `struct Box { count: Int }
fn run() Int {
  let box = &mut Box{count: 1}
  let count = &mut box.count
  box.* = Box{count: 2}
  count.* = 3
  box.count
}`)
	if err != nil {
		t.Fatal(err)
	}
	got, err := p.Call0[int](context.Background(), "run")
	if err != nil || got != 3 {
		t.Fatalf("run: %d, %v", got, err)
	}
}

func TestGenericFunctionReference(t *testing.T) {
	p, err := interp.NewEngine().Compile("generic.ard", `fn identity(value: $T) $T { value }
fn run(value: Int) Int {
  let ref: fn(Int) Int = identity
  let same = identity("test")
  ref(value) + same.size()
}`)
	if err != nil {
		t.Fatal(err)
	}
	got, err := p.Call1[int, int](context.Background(), "run", 2)
	if err != nil || got != 6 {
		t.Fatalf("run: %d, %v", got, err)
	}
}

func TestTryCatchReturnsFromFunction(t *testing.T) {
	p, err := interp.NewEngine().Compile("try.ard", `fn bad() Int!Str { Result::err("bad") }
fn work() Int!Str {
  let value = try bad() -> reason { Result::err("caught " + reason) }
  Result::ok(value + 10)
}
fn run() Str {
  match work() {
    ok(_) => "wrong",
    err(e) => e,
  }
}`)
	if err != nil {
		t.Fatal(err)
	}
	got, err := p.Call0[string](context.Background(), "run")
	if err != nil || got != "caught bad" {
		t.Fatalf("run: %q, %v", got, err)
	}
}

func TestGenericZeroValues(t *testing.T) {
	p, err := interp.NewEngine().Compile("zeros.ard", `fn first(value: $T) $T {
  List::new<$T>(1).at(0).expect("first")
}
fn run() Str { first("nonzero") }`)
	if err != nil {
		t.Fatal(err)
	}
	got, err := p.Call0[string](context.Background(), "run")
	if err != nil || got != "" {
		t.Fatalf("run: %q, %v", got, err)
	}
}

func TestTypedMaybeResultABI(t *testing.T) {
	p, err := interp.NewEngine().Compile("abi.ard", `fn run(n: Int?) Int!Str {
  match n {
    value => Result::ok(value * 2),
    _ => Result::err("missing"),
  }
}`)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		in  interp.Maybe[int]
		out interp.Result[int, string]
	}{
		{interp.Maybe[int]{Value: 2, Some: true}, interp.Result[int, string]{Value: 4, Ok: true}},
		{interp.Maybe[int]{}, interp.Result[int, string]{Err: "missing"}},
	} {
		got, err := p.Call1[interp.Maybe[int], interp.Result[int, string]](context.Background(), "run", test.in)
		if err != nil || got != test.out {
			t.Fatalf("run: %+v, %v; want %+v", got, err, test.out)
		}
	}
}

// `ok()` and `err()` give the side a Result has as a Maybe, and `expect_err`
// its error, or a panic with the message when there is a value.
func TestResultSides(t *testing.T) {
	p, err := interp.NewEngine().Compile("sides.ard", `fn parse(n: Int) Int!Str {
  match n > 0 {
    true => Result::ok(n),
    false => Result::err("not positive: {n}"),
  }
}
fn run() Str {
  let good = parse(4)
  let bad = parse(0)
  "{good.ok().or(0)} {good.err().is_none()} {bad.ok().is_none()} {bad.err().or("none")} {bad.expect_err("an error")} {parse(-1).err().or("none")}"
}
fn crash() Str { parse(2).expect_err("wanted an error") }`)
	if err != nil {
		t.Fatal(err)
	}
	got, err := p.Call0[string](context.Background(), "run")
	want := "4 true true not positive: 0 not positive: 0 not positive: -1"
	if err != nil || got != want {
		t.Fatalf("run = %q, %v; want %q", got, err, want)
	}
	if _, err := p.Call0[string](context.Background(), "crash"); err == nil || !strings.Contains(err.Error(), "wanted an error") {
		t.Fatalf("crash: %v", err)
	}
}
