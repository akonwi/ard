package gotarget

import (
	"strings"
	"testing"
)

const constantSwitchProgram = `use go:fmt

enum Color {
  red,
  green,
  blue,
}

fn rune_kind(r: Rune) Str {
  match r {
    '(' => "open",
    ')' => "close",
    '\n' => "newline",
    _ => "other",
  }
}

fn word(text: Str) Int {
  match text {
    "one" => 1,
    "two" => 2,
    "three" => 3,
    _ => 0,
  }
}

fn number(n: Int) Str {
  match n {
    0 => "zero",
    1 => "one",
    -1 => "minus one",
    _ => "many",
  }
}

fn color_name(c: Color) Str {
  match c {
    Color::red => "r",
    Color::green => "g",
    Color::blue => "b",
  }
}

// A range is not a constant, so this match stays a chain of tests.
fn grade(score: Int) Str {
  match score {
    100 => "perfect",
    90..99 => "a",
    0 => "none",
    _ => "other",
  }
}

fn main() {
  fmt::Println(rune_kind('('), rune_kind(')'), rune_kind('\n'), rune_kind('x'))
  fmt::Println(word("one"), word("two"), word("three"), word("four"))
  fmt::Println(number(0), number(1), number(-1), number(7))
  fmt::Println(color_name(Color::red), color_name(Color::green), color_name(Color::blue))
  fmt::Println(grade(100), grade(95), grade(0), grade(50))
  mut seen = ""
  for r in "ab;cd".runes() {
    match r {
      ';' => break,
      'a' => { seen = seen + "A" },
      'b' => { seen = seen + "B" },
      _ => { seen = seen + "?" },
    }
  }
  fmt::Println(seen)
}
`

// A match whose arms compare the subject with constants runs the arm for
// each value, including the catch-all and a break out of the enclosing loop.
func TestGoTargetMatchOnConstants(t *testing.T) {
	got := runGoTargetSourceStdout(t, constantSwitchProgram)
	want := `open close newline other
1 2 3 0
zero one minus one many
r g b
perfect a none other
AB
`
	if got != want {
		t.Fatalf("output mismatch\ngot:\n%s\nwant:\n%s", got, want)
	}
}

// A match on distinct constants lowers to a Go switch, which Go compiles to
// a binary search or a jump table, instead of one test per arm. A match
// with a range keeps its chain of tests.
func TestGoTargetMatchOnConstantsLowersToSwitch(t *testing.T) {
	source := generatedReadBeforeCallSource(t, constantSwitchProgram)
	for _, fn := range []string{"RuneKind", "Word", "Number", "ColorName"} {
		body := generatedFunctionBody(t, source, fn)
		if !strings.Contains(body, "switch") {
			t.Errorf("%s does not switch:\n%s", fn, body)
		}
	}
	if body := generatedFunctionBody(t, source, "Grade"); strings.Contains(body, "switch") {
		t.Errorf("Grade switches although it matches a range:\n%s", body)
	}
}

func generatedFunctionBody(t *testing.T, source string, name string) string {
	t.Helper()
	start := strings.Index(source, "func "+name+"(")
	if start < 0 {
		t.Fatalf("generated source has no func %s:\n%s", name, source)
	}
	end := strings.Index(source[start:], "\n}\n")
	if end < 0 {
		t.Fatalf("func %s does not end", name)
	}
	return source[start : start+end]
}
