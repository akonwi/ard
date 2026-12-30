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

func TestGoTargetListTruncateBehavior(t *testing.T) {
	got := runGoTargetSourceStdout(t, `use go:fmt
use go:net/http

struct Holder {
  items: [Str],
}

fn target(label: Str, h: &mut Holder) &mut Holder {
  fmt::Println(label)
  h
}

fn main() {
  let items = &mut List::new<Int>(cap: 8)
  items.push(1)
  items.push(2)
  items.push(3)
  items.push(4)

  // larger than size is a no-op
  items.truncate(99)
  fmt::Println(items.size())

  // shrink to 2, keeping prefix
  items.truncate(to: 2)
  fmt::Println(items.size(), items.at(0).or(-1), items.at(1).or(-1))

  // negative clamps to 0
  items.truncate(-5)
  fmt::Println(items.size())

  // reuse after truncate
  items.push(42)
  fmt::Println(items.size(), items.at(0).or(-1))

  // struct field and call receiver (evaluates receiver before arg, once)
  let h = &mut Holder{items: ["a", "b", "c"]}
  target("holder", h).items.truncate(1)
  fmt::Println(h.items.size(), h.items.at(0).or("?"))

  // Go struct field
  mut r = &mut http::Request{}
  r.TransferEncoding.push("gzip")
  r.TransferEncoding.push("br")
  r.TransferEncoding.truncate(1)
  fmt::Println(r.TransferEncoding)

  // Void return composes in statement-position if
  if items.size() > 0 {
    items.truncate(0)
  }
  fmt::Println(items.size())
}
`)
	want := `4
2 1 2
0
1 42
holder
1 a
[gzip]
0
`
	if got != want {
		t.Fatalf("output mismatch\ngot:\n%s\nwant:\n%s", got, want)
	}
}

func TestGoTargetListTruncateClearsTailAndPreservesCapacity(t *testing.T) {
	source := generatedReadBeforeCallSource(t, `use go:fmt

fn main() {
  let items = &mut List::new<Str>(cap: 8)
  items.push("a")
  items.push("b")
  items.truncate(0)
  fmt::Println(items.size())
}
`)
	body := generatedFunctionBody(t, source, "Main")
	if !strings.Contains(body, "clear(") {
		t.Fatalf("expected truncate to clear dropped tail:\n%s", body)
	}
	if !strings.Contains(body, "make([]string, 0, 8)") {
		t.Fatalf("expected preallocated slice:\n%s", body)
	}
}

func TestGoTargetListTruncateParityWithInterp(t *testing.T) {
	runGoParityCases(t, []goParityCase{
		{
			name: "truncate clamps negative and large sizes",
			input: `
				fn main() [Int] {
					let xs = &mut [10, 20, 30, 40]
					xs.truncate(99)
					xs.truncate(to: 2)
					xs.push(50)
					xs.*
				}
			`,
		},
		{
			name: "truncate negative empties list",
			input: `
				fn main() Int {
					let xs = &mut [1, 2, 3]
					xs.truncate(-3)
					xs.size()
				}
			`,
		},
	})
}
