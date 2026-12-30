package gotarget

import (
	"strings"
	"testing"
)

const listNewCapProgram = `use go:fmt

fn side(label: Str, v: Int) Int {
  fmt::Println(label)
  v
}

fn dynamic_cap(items: [Int], i: Int) Int {
  List::new<Int>(cap: items.at(i)).size()
}

fn main() {
  let empty = List::new<Int>()
  let sized = List::new<Int>(3)
  let capped = &mut List::new<Int>(cap: 16)
  capped.push(10)
  capped.push(20)
  let both = List::new<Int>(size: 2, cap: 8)
  let positional = List::new<Int>(2, 8)
  let none_cap: Int? = Maybe::new()
  let safe_none = List::new<Int>(size: 4, cap: none_cap)
  let ordered = List::new<Int>(cap: side("cap", 8), size: side("size", 2))
  fmt::Println(empty.size(), sized.size(), sized.at(0).or(-1))
  fmt::Println(capped.size(), capped.at(0).or(-1), capped.at(1).or(-1))
  fmt::Println(both.size(), positional.size(), safe_none.size(), ordered.size())
  fmt::Println(dynamic_cap([10], 0), dynamic_cap([10], 9))
}
`

func TestGoTargetListNewCapBehavior(t *testing.T) {
	got := runGoTargetSourceStdout(t, listNewCapProgram)
	want := `cap
size
0 3 0
2 10 20
2 2 4 2
0 0
`
	if got != want {
		t.Fatalf("output mismatch\ngot:\n%s\nwant:\n%s", got, want)
	}
}

func TestGoTargetListNewCapEmitsThreeArgMake(t *testing.T) {
	source := generatedReadBeforeCallSource(t, listNewCapProgram)
	if !strings.Contains(source, "make([]int, 0, 16)") {
		t.Fatalf("expected make([]int, 0, 16) for List::new(cap: 16):\n%s", source)
	}
	if !strings.Contains(source, "make([]int, 2, 8)") {
		t.Fatalf("expected make([]int, 2, 8) for List::new(size: 2, cap: 8):\n%s", source)
	}
	if !strings.Contains(source, "make([]int, 3)") {
		t.Fatalf("expected make([]int, 3) for List::new(3):\n%s", source)
	}
	dynBody := generatedFunctionBody(t, source, "DynamicCap")
	for _, forbidden := range []string{"ard.Some", "ard.None", "ard.MaybeFromGo"} {
		if strings.Contains(dynBody, forbidden) {
			t.Fatalf("DynamicCap unexpectedly emitted %s:\n%s", forbidden, dynBody)
		}
	}
}
