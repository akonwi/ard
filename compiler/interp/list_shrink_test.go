package interp_test

import (
	"context"
	"testing"

	"github.com/akonwi/ard/compiler/interp"
)

// pop and append do in the interpreter what they do when compiled.
func TestListsShrinkAndAppend(t *testing.T) {
	p, err := interp.NewEngine().Compile("lists.ard", `fn total(items: [Int]) Int {
  mut sum = 0
  for item in items {
    sum = sum + item
  }
  sum
}

fn run() Int {
  let items: &mut [Int] = &mut []
  items.push(1)
  items.push(2)
  items.push(3)
  mut seen = items.pop().or(-1) * 1000000
  seen = seen + items.size() * 100000
  items.truncate()
  seen = seen + items.pop().or(7) * 10000
  let more = [10, 20, 30, 40]
  seen = seen + items.append(more) * 1000
  items.append(more, 1, 3)
  items.append(more, -4, 1)
  items.append(more, 3, 1)
  items.append(items.*)
  items.reserve(100)
  let roomy: [Int] = List::new(cap: 4)
  seen + total(items.*) + roomy.size()
}`)
	if err != nil {
		t.Fatal(err)
	}
	got, err := p.Call0[int](context.Background(), "run")
	// 3 popped, 2 left, 7 for nothing to pop, 4 after the first append, and
	// twice the total of 10 20 30 40 20 30 10.
	if want := 3274320; err != nil || got != want {
		t.Fatalf("run = %d, %v; want %d", got, err, want)
	}
}
