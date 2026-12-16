package interp

import (
	"bytes"
	"runtime"
	"strings"
	"testing"

	"github.com/akonwi/ard/compiler/air"
	"github.com/akonwi/ard/compiler/checker"
	"github.com/akonwi/ard/compiler/parse"
	"github.com/akonwi/ard/compiler/platform"
)

const sumLoopArd = `
fn sum_loop(n: Int) Int {
  mut i = 0
  mut acc = 0
  while i < n {
    acc = acc + (i * 3) % 7
    i = i + 1
  }
  acc
}
`

const fibArd = `
fn fib(n: Int) Int {
  match n <= 1 {
    true => n,
    false => fib(n - 2) + fib(n - 1),
  }
}
`

// mixedScriptArd is a ~320-line Ard program exercising structs, enums, type
// unions, traits & trait objects, pattern matching, closures (value + mutable
// slot captures), lists, maps, Result, Maybe, &mut references, and go:fmt /
// bindings from strings and strconv via HostPackageResolver.
const mixedScriptArd = `
use go:fmt
use go:strings
use go:strconv

enum Priority {
  Low,
  Normal,
  High,
  Urgent,
}

struct LineItem {
  sku: Str,
  qty: Int,
  unit_cents: Int,
}

impl LineItem {
  fn subtotal() Int {
    self.qty * self.unit_cents
  }

  fn label() Str {
    fmt::Sprintf("%s x%d ($%d.%02d)", self.sku, self.qty, self.subtotal() / 100, self.subtotal() % 100)
  }
}

struct Order {
  id: Int,
  customer: Str,
  priority: Priority,
  items: [LineItem],
  coupon: Str?,
  notes: [Str],
}

impl Order {
  fn raw_total() Int {
    mut sum = 0
    mut i = 0
    while i < self.items.size() {
      let item = self.items.at(i).expect("valid index")
      sum = sum + item.subtotal()
      i = i + 1
    }
    sum
  }

  fn mut add_item(item: LineItem) {
    self.items.push(item)
  }

  fn mut add_note(note: Str) {
    self.notes.push(strings::TrimSpace(note))
  }
}

struct DiscountEvent {
  code: Str,
  percent: Int,
}

struct ShippingEvent {
  carrier: Str,
  cents: Int,
}

struct TaxEvent {
  rate_bps: Int,
}

type Adjustment = DiscountEvent | ShippingEvent | TaxEvent

trait Describable {
  fn describe() Str
}

impl Describable for DiscountEvent {
  fn describe() Str {
    fmt::Sprintf("discount(%s,-%d%%)", self.code, self.percent)
  }
}

impl Describable for ShippingEvent {
  fn describe() Str {
    fmt::Sprintf("ship(%s,+%dc)", self.carrier, self.cents)
  }
}

impl Describable for TaxEvent {
  fn describe() Str {
    fmt::Sprintf("tax(%dbps)", self.rate_bps)
  }
}

fn priority_weight(p: Priority) Int {
  match p {
    Priority::Low => 1,
    Priority::Normal => 2,
    Priority::High => 5,
    Priority::Urgent => 10,
  }
}

fn priority_name(p: Priority) Str {
  match p {
    Priority::Low => "low",
    Priority::Normal => "normal",
    Priority::High => "high",
    Priority::Urgent => "urgent",
  }
}

fn parse_coupon_percent(code: Str) Int!Str {
  let clean = strings::ToUpper(strings::TrimSpace(code))
  if not strings::HasPrefix(clean, "SAVE") {
    Result::err("invalid coupon prefix")
  } else {
    let suffix = strings::TrimPrefix(clean, "SAVE")
    let parsed = strconv::Atoi(suffix)
    match parsed {
      ok(pct) => {
        match pct {
          1..50 => Result::ok(pct),
          _ => Result::err("coupon out of range"),
        }
      },
      err(_) => Result::err("non-numeric coupon"),
    }
  }
}

fn apply_adjustment(total: Int, adj: Adjustment) Int {
  match adj {
    DiscountEvent => {
      let cut = (total * it.percent) / 100
      total - cut
    },
    ShippingEvent => total + it.cents,
    TaxEvent => total + (total * it.rate_bps) / 10000,
  }
}

fn fold_ints(xs: [Int], init: Int, f: fn(Int, Int) Int) Int {
  mut acc = init
  mut i = 0
  while i < xs.size() {
    acc = f(acc, xs.at(i).expect("idx"))
    i = i + 1
  }
  acc
}

fn filter_items(xs: [LineItem], pred: fn(LineItem) Bool) [LineItem] {
  let out = &mut List::new<LineItem>()
  mut i = 0
  while i < xs.size() {
    let it = xs.at(i).expect("idx")
    if pred(it) {
      out.push(it)
    }
    i = i + 1
  }
  out.*
}

fn make_counter(start: Int) fn(Int) Int {
  mut current = start
  fn(delta: Int) Int {
    current = current + delta
    current
  }
}

fn parse_line_item(spec: Str) LineItem!Str {
  let parts = strings::Split(spec, ":")
  if parts.size() != 3 {
    Result::err("expected sku:qty:cents")
  } else {
    let sku = strings::TrimSpace(parts.at(0).expect("sku"))
    let qty = try strconv::Atoi(strings::TrimSpace(parts.at(1).expect("qty"))) -> _ {
      Result::err("bad qty")
    }
    let price = try strconv::Atoi(strings::TrimSpace(parts.at(2).expect("price"))) -> _ {
      Result::err("bad price")
    }
    if qty <= 0 or price < 0 {
      Result::err("invalid bounds")
    } else {
      Result::ok(LineItem{sku: sku, qty: qty, unit_cents: price})
    }
  }
}

fn compute_order_summary(raw_specs: [Str], coupon: Str?, priority: Priority) Str!Str {
  let order = &mut Order{
    id: 42,
    customer: "Ada Lovelace",
    priority: priority,
    items: [],
    coupon: coupon,
    notes: [],
  }

  mut i = 0
  while i < raw_specs.size() {
    let spec = raw_specs.at(i).expect("spec")
    let item = try parse_line_item(spec)
    order.add_item(item)
    i = i + 1
  }

  order.add_note("  fragile  ")
  order.add_note("  gift-wrap ")

  // Track SKU totals in a map
  let sku_totals = &mut Map::new<Int>()
  mut j = 0
  while j < order.items.size() {
    let it = order.items.at(j).expect("it")
    let prev = sku_totals.get(it.sku).or(0)
    sku_totals.set(it.sku, prev + it.subtotal())
    j = j + 1
  }

  // Build adjustments list (union values) and trait object list
  let adjustments = &mut List::new<Adjustment>()
  let descriptions = &mut List::new<Describable>()

  match order.coupon {
    code => {
      let pct = try parse_coupon_percent(code)
      let d = DiscountEvent{code: code, percent: pct}
      adjustments.push(d)
      descriptions.push(d)
    },
    _ => {},
  }

  let ship_cents = match order.priority {
    Priority::Urgent => 2500,
    Priority::High => 1200,
    Priority::Normal => 500,
    Priority::Low => 0,
  }
  let ship = ShippingEvent{carrier: "express", cents: ship_cents}
  adjustments.push(ship)
  descriptions.push(ship)

  let tax = TaxEvent{rate_bps: 825}
  adjustments.push(tax)
  descriptions.push(tax)

  // Apply adjustments sequentially
  mut final_total = order.raw_total()
  mut k = 0
  while k < adjustments.size() {
    final_total = apply_adjustment(final_total, adjustments.at(k).expect("adj"))
    k = k + 1
  }

  // Filter expensive items using a closure capturing a threshold
  let threshold = 1000
  let big_items = filter_items(order.items, fn(it: LineItem) Bool {
    it.subtotal() >= threshold
  })

  // Fold quantities with a closure
  let qtys = &mut List::new<Int>()
  mut q = 0
  while q < order.items.size() {
    qtys.push(order.items.at(q).expect("q").qty)
    q = q + 1
  }
  let total_qty = fold_ints(qtys.*, 0, fn(a: Int, b: Int) Int { a + b })

  // Mutable slot capture counter
  let next_seq = make_counter(100)
  let seq1 = next_seq(5)
  let seq2 = next_seq(7)

  // Describe trait objects
  let desc_parts = &mut List::new<Str>()
  mut d_idx = 0
  while d_idx < descriptions.size() {
    let d_obj = descriptions.at(d_idx).expect("desc")
    desc_parts.push(d_obj.describe())
    d_idx = d_idx + 1
  }

  // Sum map values via for-map loop
  mut map_sum = 0
  for sku, amt in sku_totals {
    if strings::Contains(sku, "-") {
      map_sum = map_sum + amt
    }
  }

  // Verify Result::map & Maybe::map
  let base_res: Int!Str = Result::ok(final_total)
  let mapped_ok = base_res.map(fn(v: Int) Int { v + priority_weight(order.priority) })
  let adjusted_score = mapped_ok.or(0)
  let coupon_len = order.coupon.map(fn(c: Str) Int { c.size() }).or(0)

  let summary = fmt::Sprintf(
    "order#%d(%s): qty=%d big=%d raw=%d final=%d score=%d map=%d clen=%d seq=%d,%d notes=%s adj=[%s]",
    order.id,
    priority_name(order.priority),
    total_qty,
    big_items.size(),
    order.raw_total(),
    final_total,
    adjusted_score,
    map_sum,
    coupon_len,
    seq1,
    seq2,
    strings::Join(order.notes, "+"),
    strings::Join(desc_parts.*, ";"),
  )
  Result::ok(summary)
}

fn run_mixed() Str {
  let specs = [
    "BOOK-01:2:1500",
    "PEN-02:5:250",
    "MUG-03:1:1200",
    "BOOK-01:1:1500",
    "PAD-04:3:400",
  ]
  let res = compute_order_summary(specs, Maybe::new("save15"), Priority::High)
  match res {
    ok(s) => s,
    err(e) => "ERR:" + e,
  }
}

fn main() {
  let out = run_mixed()
  let _ = fmt::Println(out)
}
`

func nativeSumLoop(n int64) int64 {
	var i, acc int64
	for i < n {
		acc += (i * 3) % 7
		i++
	}
	return acc
}

func nativeFib(n int64) int64 {
	if n <= 1 {
		return n
	}
	return nativeFib(n-2) + nativeFib(n-1)
}

func newStage1Resolver(buf *bytes.Buffer) *HostPackageResolver {
	r := NewHostPackageResolver()
	if err := r.RegisterStdlib("fmt", "strings", "strconv"); err != nil {
		panic(err)
	}
	if buf != nil {
		r.SetStdout(buf)
	}
	return r
}

func TestStage1_LoopsAndRecursion(t *testing.T) {
	sumBC, err := CompileSource("sum.ard", sumLoopArd, nil)
	if err != nil {
		t.Fatal(err)
	}
	gotSum, err := NewVM(sumBC).CallByName("sum_loop", IntVal(1000))
	if err != nil {
		t.Fatal(err)
	}
	if want := nativeSumLoop(1000); gotSum.Num != want {
		t.Fatalf("sum_loop(1000) = %d, want %d", gotSum.Num, want)
	}

	fibBC, err := CompileSource("fib.ard", fibArd, nil)
	if err != nil {
		t.Fatal(err)
	}
	gotFib, err := NewVM(fibBC).CallByName("fib", IntVal(20))
	if err != nil {
		t.Fatal(err)
	}
	if want := nativeFib(20); gotFib.Num != want {
		t.Fatalf("fib(20) = %d, want %d", gotFib.Num, want)
	}
}

func TestStage1_MixedScript320(t *testing.T) {
	lines := strings.Count(mixedScriptArd, "\n")
	if lines < 300 {
		t.Fatalf("expected ~320 line mixed script, got %d lines", lines)
	}

	var buf bytes.Buffer
	resolver := newStage1Resolver(&buf)
	bc, err := CompileSource("mixed.ard", mixedScriptArd, resolver)
	if err != nil {
		t.Fatalf("compile failed: %v", err)
	}
	if _, err := NewVM(bc).RunEntry(); err != nil {
		t.Fatalf("run failed: %v", err)
	}

	// Expected math:
	// BOOK-01: 2*1500 = 3000 (big)
	// PEN-02:  5*250  = 1250 (big)
	// MUG-03:  1*1200 = 1200 (big)
	// BOOK-01: 1*1500 = 1500 (big)
	// PAD-04:  3*400  = 1200 (big)
	// raw_total = 3000 + 1250 + 1200 + 1500 + 1200 = 8150
	// total_qty = 2 + 5 + 1 + 1 + 3 = 12
	// big_items = 5
	// discount 15%: 8150 - (8150*15)/100 = 8150 - 1222 = 6928
	// shipping High: 6928 + 1200 = 8128
	// tax 825 bps: 8128 + (8128*825)/10000 = 8128 + 670 = 8798
	// score = 8798 + 5 = 8803
	// map_sum = 8150 (all SKUs contain "-")
	// clen = 6 ("save15")
	// seq = 105, 112
	want := "order#42(high): qty=12 big=5 raw=8150 final=8798 score=8803 map=8150 clen=6 seq=105,112 notes=fragile+gift-wrap adj=[discount(save15,-15%);ship(express,+1200c);tax(825bps)]\n"
	if got := buf.String(); got != want {
		t.Fatalf("mixed script output mismatch:\n got: %q\nwant: %q", got, want)
	}
}

var benchIntSink int64
var benchStrSink string

func BenchmarkSumLoop100k_NativeGo(b *testing.B) {
	for b.Loop() {
		benchIntSink = nativeSumLoop(100_000)
	}
}

func BenchmarkSumLoop100k_VM(b *testing.B) {
	bc, err := CompileSource("sum.ard", sumLoopArd, nil)
	if err != nil {
		b.Fatal(err)
	}
	vm := NewVM(bc)
	b.ResetTimer()
	for b.Loop() {
		v, err := vm.CallByName("sum_loop", IntVal(100_000))
		if err != nil {
			b.Fatal(err)
		}
		benchIntSink = v.Num
	}
}

func BenchmarkFib25_NativeGo(b *testing.B) {
	for b.Loop() {
		benchIntSink = nativeFib(25)
	}
}

func BenchmarkFib25_VM(b *testing.B) {
	bc, err := CompileSource("fib.ard", fibArd, nil)
	if err != nil {
		b.Fatal(err)
	}
	vm := NewVM(bc)
	b.ResetTimer()
	for b.Loop() {
		v, err := vm.CallByName("fib", IntVal(25))
		if err != nil {
			b.Fatal(err)
		}
		benchIntSink = v.Num
	}
}

func BenchmarkMixedScript320_CompileAndRun(b *testing.B) {
	var buf bytes.Buffer
	resolver := newStage1Resolver(&buf)
	b.ResetTimer()
	for b.Loop() {
		buf.Reset()
		bc, err := CompileSource("mixed.ard", mixedScriptArd, resolver)
		if err != nil {
			b.Fatal(err)
		}
		_, err = NewVM(bc).RunEntry()
		if err != nil {
			b.Fatal(err)
		}
		benchStrSink = buf.String()
	}
}

func BenchmarkMixedScript320_Breakdown(b *testing.B) {
	var buf bytes.Buffer
	resolver := newStage1Resolver(&buf)
	options := checker.CheckOptions{
		GoResolver:   resolver,
		DisableAsync: resolver.disableAsync,
		Platform:     platform.Platform{OS: runtime.GOOS, Arch: runtime.GOARCH},
	}

	b.Run("1_Parse", func(b *testing.B) {
		src := []byte(mixedScriptArd)
		for b.Loop() {
			res := parse.Parse(src, "mixed.ard")
			if len(res.Errors) > 0 {
				b.Fatal(res.Errors[0])
			}
		}
	})

	parsed := parse.Parse([]byte(mixedScriptArd), "mixed.ard")
	b.Run("2_Check", func(b *testing.B) {
		for b.Loop() {
			c := checker.New("mixed.ard", parsed.Program, nil, options)
			c.Check()
			if c.HasErrors() {
				b.Fatal(c.Diagnostics()[0])
			}
		}
	})

	chk := checker.New("mixed.ard", parsed.Program, nil, options)
	chk.Check()
	mod := chk.Module()
	b.Run("3_AIRLower", func(b *testing.B) {
		for b.Loop() {
			_, err := air.Lower(mod)
			if err != nil {
				b.Fatal(err)
			}
		}
	})

	airProg, _ := air.Lower(mod)
	b.Run("4_BytecodeCompile", func(b *testing.B) {
		for b.Loop() {
			_, err := CompileAIR(airProg, resolver)
			if err != nil {
				b.Fatal(err)
			}
		}
	})
}

func BenchmarkMixedScript320_RunOnly(b *testing.B) {
	var buf bytes.Buffer
	resolver := newStage1Resolver(&buf)
	bc, err := CompileSource("mixed.ard", mixedScriptArd, resolver)
	if err != nil {
		b.Fatal(err)
	}
	vm := NewVM(bc)
	b.ResetTimer()
	for b.Loop() {
		buf.Reset()
		_, err := vm.RunEntry()
		if err != nil {
			b.Fatal(err)
		}
		benchStrSink = buf.String()
	}
}

func TestUnregisteredGoPackage(t *testing.T) {
	_, err := CompileSource("unregistered.ard", "use go:net/http\nfn main() {}\n", nil)
	if err == nil || !strings.Contains(err.Error(), "not registered in the interpreted host") {
		t.Fatalf("expected unregistered import error, got %v", err)
	}
}
