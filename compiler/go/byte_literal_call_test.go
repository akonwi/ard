package gotarget

import (
	"testing"

	"github.com/akonwi/ard/compiler/checker"
	"github.com/akonwi/ard/compiler/parse"
)

func TestGoTargetByteLiteralInMethodAndFunctionCalls(t *testing.T) {
	got := runGoTargetSourceStdout(t, `use go:fmt
use go:strconv
use go:strings

fn echo_byte(b: Byte) Int {
  Int::from(b)
}

fn main() {
  let b = &mut strings::Builder{}
  b.WriteByte(65)
  b.WriteByte(66)
  let r, _, _ = strconv::UnquoteChar("x", 34).expect("unquote")
  fmt::Println(b.String(), echo_byte(67), r.to_str())
}
`)
	want := "AB 67 120\n"
	if got != want {
		t.Fatalf("stdout = %q, want %q", got, want)
	}
}

func TestByteLiteralOverflowInMethodCall(t *testing.T) {
	for _, tc := range []struct {
		name string
		arg  string
	}{
		{name: "above max", arg: "300"},
		{name: "negative", arg: "-1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := "use go:strings\n\nfn main() {\n  let b = &mut strings::Builder{}\n  b.WriteByte(" + tc.arg + ")\n}\n"
			parsed := parse.Parse([]byte(source), "main.ard")
			if len(parsed.Errors) > 0 {
				t.Fatalf("parse errors: %v", parsed.Errors)
			}
			c := checker.New("main.ard", parsed.Program, nil)
			c.Check()
			if !c.HasErrors() {
				t.Fatalf("expected overflow error for WriteByte(%s), got %#v", tc.arg, c.Diagnostics())
			}
			found := false
			for _, d := range c.Diagnostics() {
				if d.Code == checker.DiagnosticCodeNumericLiteralOverflow {
					found = true
				}
			}
			if !found {
				t.Fatalf("expected numeric_literal_overflow for WriteByte(%s), got %#v", tc.arg, c.Diagnostics())
			}
		})
	}
}
