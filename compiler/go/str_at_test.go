package gotarget

import (
	"strings"
	"testing"
)

const strAtTestProgram = `use go:fmt

fn at_or(s: Str, i: Int) Str {
  s.at(i).or('?').to_str()
}

fn at_is_some(s: Str, i: Int) Bool {
  s.at(i).is_some()
}

fn at_is_none(s: Str, i: Int) Bool {
  s.at(i).is_none()
}

fn at_expect(s: Str, i: Int) Str {
  s.at(i).expect("missing").to_str()
}

fn at_return(s: Str, i: Int) Rune? {
  s.at(i)
}

fn at_try(s: Str, i: Int) Rune? {
  let r = try s.at(i)
  Maybe::new(r)
}

fn at_match(s: Str, i: Int) Str {
  match s.at(i) {
    r => r.to_str(),
    _ => "none",
  }
}

fn at_local(s: Str, i: Int) Str {
  let ch = s.at(i)
  ch.or('_').to_str()
}

fn at_boxed(s: Str, i: Int) [Rune?] {
  [s.at(i)]
}

fn main() {
  fmt::Println(at_or("hello", 1), at_or("hé", 1), at_or("a🚀b", 1), at_or("hi", -1), at_or("hi", 2))
  fmt::Println(at_is_some("hé", 1), at_is_some("hé", 2), at_is_none("hé", -1), at_is_none("hé", 0))
  fmt::Println(at_expect("hé", 1))
  fmt::Println(at_return("hé", 1).or('?').to_str(), at_return("hé", 5).is_none())
  fmt::Println(at_try("hé", 1).or('?').to_str(), at_try("hé", 5).is_none())
  fmt::Println(at_match("hé", 1), at_match("hé", 5))
  fmt::Println(at_local("hé", 1), at_local("hé", 5))
  fmt::Println(at_boxed("hé", 1).at(0).expect("outer").or('?').to_str(), at_boxed("hé", 5).at(0).expect("outer").is_none())
}
`

func TestGoTargetStrAtBehavior(t *testing.T) {
	got := runGoTargetSourceStdout(t, strAtTestProgram)
	want := `e é 🚀 ? ?
true false true false
é
é true
é true
é none
é _
é true
`
	if got != want {
		t.Fatalf("output mismatch\ngot:\n%s\nwant:\n%s", got, want)
	}
}

func TestGoTargetStrAtAvoidsRuneSliceAndWrapper(t *testing.T) {
	source := generatedReadBeforeCallSource(t, strAtTestProgram)
	if strings.Contains(source, "[]rune(") {
		t.Fatalf("generated Go still allocates []rune:\n%s", source)
	}
	unboxed := []string{
		"AtOr",
		"AtIsSome",
		"AtIsNone",
		"AtExpect",
		"AtReturn",
		"AtTry",
		"AtMatch",
		"AtLocal",
	}
	for _, fn := range unboxed {
		body := generatedFunctionBody(t, source, fn)
		for _, forbidden := range []string{"ard.Some", "ard.None", "ard.MaybeFromGo"} {
			if strings.Contains(body, forbidden) {
				t.Fatalf("%s unexpectedly emitted %s:\n%s", fn, forbidden, body)
			}
		}
		if !strings.Contains(body, "ard.StrAt(") {
			t.Fatalf("%s did not emit ard.StrAt:\n%s", fn, body)
		}
	}
}
