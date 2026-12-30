package interp

import (
	"errors"
	"math"
	"strings"
	"testing"
)

func TestMemoryBudgetAccounting(t *testing.T) {
	var unlimited *executionControl
	unlimited.allocate(math.MaxUint64)
	unlimited.allocateItems(math.MaxUint64, 2)
	c := newExecutionControl(t.Context(), 0)
	c.allocateItems(math.MaxUint64, 2)
	c.memory = newMemoryBudget(10)
	c.allocateItems(2, 4)
	c.allocate(2)
	c.allocate(0)
	assertMemoryPanic(t, func() { c.allocate(1) })
	c.memory = newMemoryBudget(math.MaxUint64)
	assertMemoryPanic(t, func() { c.allocateItems(math.MaxUint64/2+1, 2) })
}

func assertMemoryPanic(t *testing.T, f func()) {
	t.Helper()
	defer func() {
		if got := recover(); got != ErrMemoryLimit {
			t.Fatalf("panic = %v; want %v", got, ErrMemoryLimit)
		}
	}()
	f()
}

func TestMemoryLimitVM(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"concat", `fn run(s: Str) Int { (s + s + s + s + s).size() }`},
		{"bytes", `fn run(s: Str) Int { s.bytes().size() }`},
		{"runes", `fn run(s: Str) Int { s.runes().size() }`},
		{"replace", `fn run(s: Str) Int { s.replace_all("a", "abcdef").size() }`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, err := NewEngine(WithMemoryLimit(1<<20)).Compile("memory.ard", tc.body)
			if err != nil {
				t.Fatal(err)
			}
			for range 2 {
				if _, err := p.Call1[string, int](t.Context(), "run", strings.Repeat("a", 200_000)); !errors.Is(err, ErrMemoryLimit) {
					t.Fatalf("large call: %v", err)
				}
				if n, err := p.Call1[string, int](t.Context(), "run", "a"); err != nil || n == 0 {
					t.Fatalf("fresh call: %d, %v", n, err)
				}
			}
		})
	}
}

func TestMemoryLimitBeforeAllocation(t *testing.T) {
	for _, tc := range []struct{ name, source string }{
		{"initial VM", `fn run() Int { 1 }`},
		{"channel", `fn run() Int { let ch = Chan::new<Int>(9223372036854775807)
  1 }`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			limit := uint64(1 << 20)
			if tc.name == "initial VM" {
				limit = 1
			}
			p, err := NewEngine(WithMemoryLimit(limit)).Compile("memory.ard", tc.source)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := p.Call0[int](t.Context(), "run"); !errors.Is(err, ErrMemoryLimit) {
				t.Fatalf("call = %v", err)
			}
		})
	}
}

func TestMemoryLimitSharedWithAsync(t *testing.T) {
	p, err := NewEngine(WithMemoryLimit(1<<20)).Compile("memory.ard", `use ard/async
fn run(n: Int) Int {
  let ch = Chan::new<Int>(n)
  async::start(fn() {
    let nested = Chan::new<Int>(n)
    ch.send(42)
  })
  ch.recv().expect("worker failed")
}`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Call1[int, int](t.Context(), "run", 12_000); !errors.Is(err, ErrMemoryLimit) {
		t.Fatalf("shared call = %v", err)
	}
	if got, err := p.Call1[int, int](t.Context(), "run", 1); err != nil || got != 42 {
		t.Fatalf("fresh call = %d, %v", got, err)
	}
}

func TestMemoryLimitContainerGrowth(t *testing.T) {
	for _, tc := range []struct{ name, source string }{
		{"list make", `fn run(n: Int) Int { List::new<Int>(n).size() }`},
		{"list make cap", `fn run(n: Int) Int {
    let items = &mut List::new<Int>(cap: n)
    mut i = 0
    while i < n {
      items.push(i)
      i =+ 1
    }
    items.size()
  }`},
		{"list push", `fn run(n: Int) Int {
    let items = &mut List::new<Int>()
    mut i = 0
    while i < n {
      items.push(i)
      i =+ 1
    }
    items.size()
  }`},
		{"map insert", `fn run(n: Int) Int {
    let items = &mut Map::new<Int>()
    mut i = 0
    while i < n {
      items.set("{i}", i)
      i =+ 1
    }
    items.size()
  }`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, err := NewEngine(WithMemoryLimit(1<<20)).Compile("memory.ard", tc.source)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := p.Call1[int, int](t.Context(), "run", 30_000); !errors.Is(err, ErrMemoryLimit) {
				t.Fatalf("large call: %v", err)
			}
			if n, err := p.Call1[int, int](t.Context(), "run", 3); err != nil || n != 3 {
				t.Fatalf("fresh call: %d, %v", n, err)
			}
		})
	}
}

func TestMemoryLimitStackGrowth(t *testing.T) {
	p, err := NewEngine(WithMemoryLimit(64<<10)).Compile("memory.ard", `fn run(n: Int) Int {
   if n == 0 { 0 } else { 1 + run(n - 1) }
 }`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Call1[int, int](t.Context(), "run", 10_000); !errors.Is(err, ErrMemoryLimit) {
		t.Fatalf("deep call: %v", err)
	}
	if n, err := p.Call1[int, int](t.Context(), "run", 3); err != nil || n != 3 {
		t.Fatalf("shallow call: %d, %v", n, err)
	}
}

func TestMemoryLimitPanicMessage(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"panic", `panic(MSG)`},
		{"maybe expect", `Maybe::new<Int>().expect(MSG)`},
		{"result expect", `let bad: Int!Str = Result::err("bad")
  bad.expect(MSG)`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := strings.ReplaceAll(tc.body, "MSG", `"`+strings.Repeat("a", 1<<20)+`"`)
			p, err := NewEngine(WithMemoryLimit(64<<10)).Compile("panic.ard", "fn run() {\n  "+body+"\n  ()\n}")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := p.Call0[struct{}](t.Context(), "run"); !errors.Is(err, ErrMemoryLimit) {
				t.Fatalf("expected memory limit, got %T (message length %d)", err, len(err.Error()))
			}
		})
	}
}
