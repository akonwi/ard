package interp

import (
	"context"
	"strings"
	"testing"
)

const stackWorkload = `
fn identity(x: Int) Int { x }
fn depth(n: Int) Int {
  if n == 0 { 0 } else { 1 + depth(n - 1) }
}
`

func BenchmarkEmbeddedStack(b *testing.B) {
	p, err := NewEngine().Compile("stack.ard", stackWorkload)
	if err != nil {
		b.Fatal(err)
	}
	ctx := context.Background()
	for _, tc := range []struct {
		name, fn string
		input    int
	}{
		{"Small", "identity", 7},
		{"Recursion32", "depth", 32},
		{"Recursion2048", "depth", 2048},
	} {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				got, err := p.Call1[int, int](ctx, tc.fn, tc.input)
				if err != nil || got != tc.input {
					b.Fatalf("got %d, %v; want %d", got, err, tc.input)
				}
			}
		})
	}
}

func TestCompactEmbeddedStackEligibility(t *testing.T) {
	p, err := NewEngine().Compile("stack.ard", stackWorkload)
	if err != nil {
		t.Fatal(err)
	}
	if !p.code.canStartCompact(p.code.FuncByName["identity"]) {
		t.Fatal("leaf entry should start compact")
	}
	if p.code.canStartCompact(p.code.FuncByName["depth"]) {
		t.Fatal("recursive entry should retain default capacity")
	}
	v, err := p.Call1[int, int](context.Background(), "depth", 2048)
	if err != nil || v != 2048 {
		t.Fatalf("deep recursion = %v, %v; want 2048", v, err)
	}
}

func TestCompactEmbeddedStackGrowsForLeafOperands(t *testing.T) {
	const count = initialCompactStack + 64
	src := "fn wide() Int { [" + strings.Repeat("1, ", count-1) + "1].size() }"
	p, err := NewEngine().Compile("wide.ard", src)
	if err != nil {
		t.Fatal(err)
	}
	id := p.code.FuncByName["wide"]
	if !p.code.canStartCompact(id) {
		t.Fatal("leaf with many operands should still be compact-eligible")
	}
	ctx := context.Background()
	vm := newVMWithStack(p.code, newExecutionControl(ctx, 0), nil, true)
	if len(vm.stack) != initialCompactStack {
		t.Fatalf("initial stack = %d, want %d", len(vm.stack), initialCompactStack)
	}
	v, err := vm.CallByName("wide")
	if err != nil || v.Num != count || len(vm.stack) <= initialCompactStack {
		t.Fatalf("wide leaf = %v, %v, stack size %d; want %d with a grown stack", v, err, len(vm.stack), count)
	}
	got, err := p.Call0[int](ctx, "wide")
	if err != nil || got != count {
		t.Fatalf("typed wide leaf = %d, %v; want %d", got, err, count)
	}
}
