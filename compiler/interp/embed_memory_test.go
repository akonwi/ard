package interp_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/akonwi/ard/compiler/interp"
)

func TestEmbedMemoryChargesBoundaryAndJSON(t *testing.T) {
	e := interp.NewEngine(interp.WithMemoryLimit(256<<10), interp.WithStdlib("json"))
	calls := 0
	if err := e.RegisterPackage("host/tools", interp.Package{Funcs: map[string]any{
		"Record": func() { calls++ },
		"Large":  func() []int { return make([]int, 65536) },
	}}); err != nil {
		t.Fatal(err)
	}
	p, err := e.Compile("memory.ard", `use go:json
use go:host/tools
fn inbound(x: [Int]) Int {
  tools::Record()
  x.size()
}
fn outbound() Int { tools::Large().size() }
fn decode(x: Str) [Int]!Str { json::decode<[Int]>(x) }
fn encode(x: Str) Str { json::encode(x) }`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Call1[[]int, int](t.Context(), "inbound", make([]int, 65536)); !errors.Is(err, interp.ErrMemoryLimit) || calls != 0 {
		t.Fatalf("Go argument copy: %v, %d calls", err, calls)
	}
	if _, err := p.Call0[int](t.Context(), "outbound"); !errors.Is(err, interp.ErrMemoryLimit) {
		t.Fatalf("Go result copy: %v", err)
	}
	input := "[" + strings.Repeat("0,", 8000) + "0]"
	if _, err := p.Call1[string, interp.Result[[]int, string]](t.Context(), "decode", input); !errors.Is(err, interp.ErrMemoryLimit) {
		t.Fatalf("JSON decoded allocation: %v", err)
	}
	if _, err := p.Call1[string, string](t.Context(), "encode", strings.Repeat("a", 110000)); !errors.Is(err, interp.ErrMemoryLimit) {
		t.Fatalf("JSON encoded allocation: %v", err)
	}
	if n, err := p.Call1[[]int, int](t.Context(), "inbound", []int{4, 5}); err != nil || n != 2 || calls != 1 {
		t.Fatalf("fresh invocation: %d, %v, %d calls", n, err, calls)
	}
}
