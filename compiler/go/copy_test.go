package gotarget

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestCopy runs the program the native target is tested with, so `.copy()`
// is held to the same results on both targets.
func TestCopy(t *testing.T) {
	cases := filepath.Join("..", "native", "testdata", "cases")
	source, err := os.ReadFile(filepath.Join(cases, "copies.ard"))
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile(filepath.Join(cases, "copies.out"))
	if err != nil {
		t.Fatal(err)
	}
	if got := runGoTargetSourceStdout(t, string(source)); got != string(want) {
		t.Fatalf("stdout mismatch\n got:\n%s\nwant:\n%s", got, want)
	}
}

// A union whose members share slot banks holds its lists where reflection
// cannot follow them, so it copies itself: a copy taken through it has
// storage of its own, as on the native target.
func TestCopyOfAUnionInSlotBanks(t *testing.T) {
	const program = `use go:fmt

struct A {
  items: [Int],
  tag: Str,
}

struct B {
  names: [Str],
  n: Int,
}

type V = A | B | Int

fn first(v: V) Int {
  match v {
    A(a) => a.items.at(0).or(-1),
    B(b) => b.names.at(0).or("").size(),
    Int(n) => n,
  }
}

fn main() {
  let v: V = A{items: [1, 2], tag: "a"}
  let w = v.copy()
  let pair = [v].copy()
  match v {
    A(inner) => {
      mut held = inner.items
      let r = &mut held
      r.set(0, 100)
    },
    _ => (),
  }
  fmt::Println(first(v), first(w), first(pair.at(0).or(3)))
}
`
	if source := generatedReadBeforeCallSource(t, program); !strings.Contains(source, "ArdPtrs") {
		t.Fatalf("expected V to be packed into slot banks:\n%s", source)
	}
	if got := runGoTargetSourceStdout(t, program); got != "100 1 1\n" {
		t.Fatalf("stdout = %q, want %q", got, "100 1 1\n")
	}
}
