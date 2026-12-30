package interp

import (
	"context"
	"testing"
)

// truncate with no size empties a list, as truncate(to: 0) does, and both
// bring a size in to the list.
func TestListTruncateWithoutASize(t *testing.T) {
	p, err := NewEngine().Compile("truncate.ard", `fn run() Int {
  let items: &mut [Int] = &mut [1, 2, 3, 4]
  items.truncate(to: 9)
  mut seen = items.size() * 1000
  items.truncate(to: -1)
  seen = seen + items.size() * 100
  items.push(5)
  items.push(6)
  items.truncate()
  seen = seen + items.size() * 10
  items.push(7)
  seen + items.at(0).or(-1)
}`)
	if err != nil {
		t.Fatal(err)
	}
	got, err := p.Call0[int](context.Background(), "run")
	if err != nil {
		t.Fatal(err)
	}
	if got != 4007 {
		t.Fatalf("run() = %d, want 4007", got)
	}
}

// A list that is truncated keeps its storage: filling it again to what it
// held before allocates nothing, so it stays inside a memory limit that one
// more list of that size would break.
func TestListTruncateKeepsCapacity(t *testing.T) {
	for _, call := range []string{"items.truncate()", "items.truncate(to: 0)", "items.truncate(to: -4)"} {
		t.Run(call, func(t *testing.T) {
			p, err := NewEngine(WithMemoryLimit(1<<20)).Compile("truncate.ard", `fn run(n: Int) Int {
  let items = &mut List::new<Int>(cap: n)
  mut round = 0
  while round < 10 {
    mut i = 0
    while i < n {
      items.push(i)
      i =+ 1
    }
    `+call+`
    round =+ 1
  }
  items.size()
}`)
			if err != nil {
				t.Fatal(err)
			}
			if got, err := p.Call1[int, int](t.Context(), "run", 12_000); err != nil || got != 0 {
				t.Fatalf("run(12000) = %d, %v", got, err)
			}
		})
	}
}
