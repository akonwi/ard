package interp_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/akonwi/ard/compiler/interp"
)

func TestEmbedTypedCall(t *testing.T) {
	e := interp.NewEngine(interp.WithStdlib("strconv"))
	if err := e.RegisterPackage("host/pricing", interp.Package{Funcs: map[string]any{"Discount": func(cents int) int { return cents / 10 }}}); err != nil {
		t.Fatal(err)
	}
	p, err := e.Compile("pricing.ard", `use go:host/pricing
use go:strconv
fn calculate_price(cents: Int) Str {
  strconv::Itoa(cents - pricing::Discount(cents))
}`)
	if err != nil {
		t.Fatal(err)
	}
	got, err := p.Call1[int, string](context.Background(), "calculate_price", 2500)
	if err != nil || got != "2250" {
		t.Fatalf("got %q, %v", got, err)
	}
	if _, err := p.Call1[string, string](context.Background(), "calculate_price", "2500"); err == nil {
		t.Fatal("wrong argument type accepted")
	}
	if _, err := p.Call1[int, int](context.Background(), "calculate_price", 2500); err == nil {
		t.Fatal("wrong result type accepted")
	}
	if _, err := e.Compile("pricing.ard", `use go:host/pricing
fn bad() Int { pricing::Discount("2500") }`); err == nil || !strings.Contains(err.Error(), "Int") {
		t.Fatalf("expected type error, got %v", err)
	}
}

func TestEmbedExecutionLimits(t *testing.T) {
	const source = `fn spin() {
  while true {}
}`
	p, err := interp.NewEngine(interp.WithStepLimit(100)).Compile("spin.ard", source)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Call0[struct{}](context.Background(), "spin"); !errors.Is(err, interp.ErrStepLimit) {
		t.Fatalf("step limit: %v", err)
	}
	cancelCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := p.Call0[struct{}](cancelCtx, "spin"); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel: %v", err)
	}
}

func TestEmbedHostResults(t *testing.T) {
	e := interp.NewEngine()
	err := e.RegisterPackage("host/values", interp.Package{Funcs: map[string]any{
		"Lookup": func(n int) (int, bool) { return n + 1, n > 0 },
		"LookupResult": func(n int) (int, error) {
			if n <= 0 {
				return 0, errors.New("not found")
			}
			return n + 2, nil
		},
	}})
	if err != nil {
		t.Fatal(err)
	}
	p, err := e.Compile("values.ard", `use go:host/values
fn lookup(n: Int) Int {
  values::Lookup(n).or(10) + values::LookupResult(n).or(20)
}`)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ input, want int }{{1, 5}, {0, 30}} {
		got, err := p.Call1[int, int](context.Background(), "lookup", tc.input)
		if err != nil || got != tc.want {
			t.Fatalf("lookup(%d) = %d, %v; want %d", tc.input, got, err, tc.want)
		}
	}
}

func TestEmbedCancellationInLoop(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	e := interp.NewEngine(interp.WithStepLimit(100_000))
	if err := e.RegisterPackage("host/control", interp.Package{Funcs: map[string]any{"Cancel": func() { cancel() }}}); err != nil {
		t.Fatal(err)
	}
	p, err := e.Compile("spin.ard", `use go:host/control
fn spin() {
  control::Cancel()
  while true {}
}`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Call0[struct{}](ctx, "spin"); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel: %v", err)
	}
}

func TestUnsupportedEmbeddingFeatures(t *testing.T) {
	for _, tc := range []struct{ name, source, want string }{
		{"unregistered", "use go:github.com/example/ext\nfn main() {}", "not registered"},
		{"unsafe", "fn main() { unsafe { () } }", "unsafe is not supported"},
		{"Go interface implementation", `use go:fmt
struct Label { name: Str }
impl fmt::Stringer for Label {
  fn string() Str { self.name }
}
fn main() {}`, "Ard structs implementing compiled Go interfaces are not supported"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := interp.NewEngine(interp.WithStdlib("fmt")).Compile("limits.ard", tc.source)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v; want %q", err, tc.want)
			}
		})
	}
}
