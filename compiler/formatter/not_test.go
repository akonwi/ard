package formatter

import "testing"

func TestFormatNotPrecedence(t *testing.T) {
	for _, tt := range []struct{ source, want string }{
		{"(not a) and b", "not a and b"},
		{"a or (not b) and c", "a or not b and c"},
		{"not (a or b)", "not (a or b)"},
		{"not (a and b) or c", "not (a and b) or c"},
		{"not (a == b) and c", "not a == b and c"},
		{"not (a < b < c)", "not a < b < c"},
		{"not (not a)", "not not a"},
		{"(not a) == (not b)", "(not a) == (not b)"},
		{"a < (not b) < c", "a < (not b) < c"},
		{"-(not a)", "-(not a)"},
		{"(not a).*", "(not a).*"},
		{"(not a).field", "(not a).field"},
		{"(not a)()", "(not a)()"},
		{"not (a..b)", "not (a..b)"},
		{"not (pkg::S{flag: true}).flag", "not (pkg::S{flag: true}).flag"},
		{"not (S{}).flag", "not (S{}).flag"},
	} {
		t.Run(tt.source, func(t *testing.T) {
			want := "let x = " + tt.want + "\n"
			formatted, err := Format([]byte("let x = "+tt.source+"\n"), "test.ard")
			if err != nil || string(formatted) != want {
				t.Fatalf("format = %q, %v; want %q", formatted, err, want)
			}
			again, err := Format(formatted, "test.ard")
			if err != nil || string(again) != want {
				t.Fatalf("second format = %q, %v; want %q", again, err, want)
			}
		})
	}
}

func TestFormatNotInConditionKeepsBorrowedLiteralGrouped(t *testing.T) {
	input := "fn check(ptr: &mut S) {\n  if not (&mut S{}) == ptr {}\n}\n"
	want := "fn check(ptr: &mut S) {\n  if not &mut (S{}) == ptr {}\n}\n"
	formatted, err := Format([]byte(input), "test.ard")
	if err != nil || string(formatted) != want {
		t.Fatalf("format = %q, %v; want %q", formatted, err, want)
	}
	again, err := Format(formatted, "test.ard")
	if err != nil || string(again) != want {
		t.Fatalf("second format = %q, %v; want %q", again, err, want)
	}
}
