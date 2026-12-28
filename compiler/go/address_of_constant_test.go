package gotarget

import "testing"

// A module-level number is read as the number it is, which has no address.
// A pointer to it is to the binding, as a pointer to any other is.
func TestGoTargetAddressOfModuleNumber(t *testing.T) {
	got := runGoTargetSourceStdout(t, `use go:fmt

let top = 5
let ratio = 1.5
let on = true

fn read(n: &Int) Int {
  n.* + 100
}

fn main() {
  let half = &ratio
  let lit = &on
  fmt::Println(read(&top), half.* / 2.0, lit.*, top + 1)
}
`)
	if want := "105 0.75 true 6\n"; got != want {
		t.Fatalf("stdout = %q, want %q", got, want)
	}
}
