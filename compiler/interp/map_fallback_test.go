package interp

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
)

func BenchmarkMapFallback(b *testing.B) {
	const lookupLoop = `
fn lookup_loop(key: Str) Int {
  let counts = ["hit": 1]
  mut sum = 0
  for i in 1..1000 {
    sum = sum + counts.get(key).or(2)
  }
  sum
}`
	for _, tc := range []struct {
		name, key string
		want      int64
	}{{"Hits", "hit", 1000}, {"Misses", "miss", 2000}} {
		b.Run(tc.name, func(b *testing.B) {
			bc, err := CompileSource("lookup.ard", lookupLoop, nil)
			if err != nil {
				b.Fatal(err)
			}
			vm := NewVM(bc)
			key := StrVal(tc.key)
			b.ReportAllocs()
			for b.Loop() {
				v, err := vm.CallByName("lookup_loop", key)
				if err != nil || v.Num != tc.want {
					b.Fatalf("lookup = %v, %v", v, err)
				}
			}
		})
	}
	b.Run("WordFrequency", func(b *testing.B) {
		data, err := os.ReadFile("../samples/word_frequency.ard")
		if err != nil {
			b.Fatal(err)
		}
		_, declarations, ok := strings.Cut(string(data), "struct WordCount")
		if !ok {
			b.Fatal("missing word-count declarations")
		}
		declarations, _, ok = strings.Cut(declarations, "fn main()")
		if !ok {
			b.Fatal("missing sample entry")
		}
		bc, err := CompileSource("word_frequency_kernel.ard", "struct WordCount"+declarations, nil)
		if err != nil {
			b.Fatal(err)
		}
		words := make([]Value, 1000)
		for i := range words {
			words[i] = StrVal([]string{"one", "two", "three", "four"}[i%4])
		}
		vm := NewVM(bc)
		arg := NewListVal(words)
		b.ReportAllocs()
		for b.Loop() {
			v, err := vm.CallByName("count_words", arg)
			if err != nil || len(v.Obj.(*ListVal).Elems) != 4 {
				b.Fatalf("count_words = %v, %v", v, err)
			}
		}
	})
}

const mapFallbackArd = `
use go:host/probe

fn receiver() [Int: Int] {
  probe::Mark("receiver")
  [1: 0]
}

fn key(k: Int) Int {
  probe::Mark("key")
  k
}

fn fallback() Int {
  probe::Mark("fallback")
  9
}

fn ordered(k: Int) Int {
  receiver().get(key(k)).or(fallback())
}

fn trap() Int {
  panic("fallback trap")
}

fn trapping(k: Int) Int {
  defer probe::Mark("defer")
  receiver().get(key(k)).or(trap())
}

fn replace(m: &mut [Int: Int]) Int {
  m.set(1, 42)
  1
}

fn mutation() Int {
  let m = &mut [1: 0]
  m.get(replace(m)).or(fallback())
}

fn store_fallback(m: &mut [Int: Int]) Int {
  m.set(2, 17)
  9
}

fn mutating_fallback(k: Int) Int {
  let m = &mut [1: 0]
  let v = m.get(k).or(store_fallback(m))
  v * 100 + m.get(2).or(0)
}

fn nested(k: Int) Int {
  let m: [Int: Int?] = [1: Maybe::new<Int>()]
  m.get(k).or(Maybe::new(fallback() - 2)).or(9)
}

fn cancellable(k: Int) Int {
  defer probe::Mark("defer")
  let value = receiver().get(key(k)).or(fallback())
  for i in 1..1000 { probe::Mark("loop") }
  value
}
`

// Keep an exact baseline for budget checks: replacing just this instruction
// leaves PCs, fallback compilation, and the stack machine's charges intact.
func unfuseMapFallback(p *Program) *Program {
	legacy := *p
	code := *p.code
	legacy.code = &code
	code.Funcs = slices.Clone(code.Funcs)
	for i := range code.Funcs {
		code.Funcs[i].Code = slices.Clone(code.Funcs[i].Code)
		for j, inst := range code.Funcs[i].Code {
			if inst.Op == OpMapGetOr {
				code.Funcs[i].Code[j] = Inst{Op: OpMapGet}
			}
		}
	}
	return &legacy
}

func compileMapFallback(t *testing.T, mark func(string)) *Program {
	t.Helper()
	e := NewEngine()
	if err := e.RegisterPackage("host/probe", Package{Funcs: map[string]any{"Mark": mark}}); err != nil {
		t.Fatal(err)
	}
	p, err := e.Compile("map_fallback.ard", mapFallbackArd)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestMapFallbackSelectionAndSemantics(t *testing.T) {
	var trace []string
	p := compileMapFallback(t, func(event string) { trace = append(trace, event) })
	legacy := unfuseMapFallback(p)
	for _, tc := range []struct {
		name, fn  string
		key       int
		want      int
		wantTrace []string
		wantPanic bool
		fused     bool
	}{
		{"zero hit", "ordered", 1, 0, []string{"receiver", "key"}, false, true},
		{"miss", "ordered", 2, 9, []string{"receiver", "key", "fallback"}, false, true},
		{"skip trap", "trapping", 1, 0, []string{"receiver", "key", "defer"}, false, true},
		{"run trap", "trapping", 2, 0, []string{"receiver", "key", "defer"}, true, true},
		{"key mutates map", "mutation", 0, 42, nil, false, true},
		{"skip fallback mutation", "mutating_fallback", 1, 0, nil, false, true},
		{"run fallback mutation", "mutating_fallback", 2, 917, nil, false, true},
		{"nested present none", "nested", 1, 9, nil, false, false},
		{"nested missing", "nested", 2, 7, []string{"fallback"}, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fn := p.code.Funcs[p.code.FuncByName[tc.fn]]
			if fused := slices.ContainsFunc(fn.Code, func(i Inst) bool { return i.Op == OpMapGetOr }); fused != tc.fused {
				t.Fatalf("fused = %v, want %v", fused, tc.fused)
			}
			for _, program := range []*Program{p, legacy} {
				trace = nil
				var got int
				var err error
				if tc.fn == "mutation" {
					got, err = program.Call0[int](context.Background(), tc.fn)
				} else {
					got, err = program.Call1[int, int](context.Background(), tc.fn, tc.key)
				}
				var ardPanic *vmPanicError
				if tc.wantPanic {
					if !errors.As(err, &ardPanic) || ardPanic.msg != "fallback trap" {
						t.Fatalf("want fallback trap, got %v", err)
					}
				} else if got != tc.want || err != nil {
					t.Fatalf("got %d, %v; want %d", got, err, tc.want)
				}
				if !slices.Equal(trace, tc.wantTrace) {
					t.Fatalf("trace = %v, want %v", trace, tc.wantTrace)
				}
			}
		})
	}
}

func TestMapFallbackResourceParity(t *testing.T) {
	var trace []string
	var cancel context.CancelFunc
	p := compileMapFallback(t, func(event string) {
		trace = append(trace, event)
		if cancel != nil && event == "key" {
			cancel()
		}
	})
	legacy := unfuseMapFallback(p)
	compare := func(fn string, key int, steps, memory uint64, cancellable bool) error {
		t.Helper()
		call := func(program Program) (int, error, []string) {
			trace = nil
			program.limit, program.memoryLimit = steps, memory
			ctx := context.Background()
			if cancellable {
				ctx, cancel = context.WithCancel(ctx)
				defer func() { cancel(); cancel = nil }()
			}
			v, err := program.Call1[int, int](ctx, fn, key)
			return v, err, trace
		}
		want, wantErr, wantTrace := call(*legacy)
		got, gotErr, gotTrace := call(*p)
		if got != want || !sameMapFallbackError(gotErr, wantErr) || !slices.Equal(gotTrace, wantTrace) {
			t.Fatalf("%s(%d), steps=%d memory=%d: got %d, %v, %v; want %d, %v, %v", fn, key, steps, memory, got, gotErr, gotTrace, want, wantErr, wantTrace)
		}
		return gotErr
	}
	for _, key := range []int{1, 2} {
		if err := compare("ordered", key, 1, 0, false); !errors.Is(err, ErrStepLimit) {
			t.Fatalf("step limit: %v", err)
		}
		if err := compare("ordered", key, 96, 0, false); err != nil {
			t.Fatalf("step headroom: %v", err)
		}
		for steps := uint64(2); steps < 96; steps++ {
			compare("ordered", key, steps, 0, false)
		}

		low, high := uint64(1), uint64(128<<10)
		if err := compare("ordered", key, 0, low, false); !errors.Is(err, ErrMemoryLimit) {
			t.Fatalf("memory limit: %v", err)
		}
		if err := compare("ordered", key, 0, high, false); err != nil {
			t.Fatalf("memory headroom: %v", err)
		}
		for high-low > 1 {
			mid := low + (high-low)/2
			if err := compare("ordered", key, 0, mid, false); errors.Is(err, ErrMemoryLimit) {
				low = mid
			} else if err == nil {
				high = mid
			} else {
				t.Fatal(err)
			}
		}
		// Also check that a hit and miss preserve the exact cancellation prefix.
		if err := compare("cancellable", key, 0, 0, true); !errors.Is(err, context.Canceled) {
			t.Fatalf("cancellation: %v", err)
		}
	}
}

func sameMapFallbackError(a, b error) bool {
	if a == nil || b == nil {
		return a == b
	}
	for _, sentinel := range []error{ErrStepLimit, ErrMemoryLimit, context.Canceled} {
		if errors.Is(a, sentinel) != errors.Is(b, sentinel) {
			return false
		}
	}
	return a.Error() == b.Error()
}

// Done can allocate a cancellation channel or perform host instrumentation.
// Selecting a fast path must not introduce calls to it.
type mapFallbackContext struct {
	context.Context
	doneCalls int
}

func (c *mapFallbackContext) Done() <-chan struct{} {
	c.doneCalls++
	return c.Context.Done()
}

func TestMapFallbackDoesNotProbeContext(t *testing.T) {
	p := compileMapFallback(t, func(string) {})
	ctx := &mapFallbackContext{Context: context.Background()}
	if got, err := p.Call1[int, int](ctx, "ordered", 1); err != nil || got != 0 {
		t.Fatalf("got %d, %v; want 0", got, err)
	}
	if ctx.doneCalls != 0 {
		t.Fatalf("Done called %d times", ctx.doneCalls)
	}
}
