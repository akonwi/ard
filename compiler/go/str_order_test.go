package gotarget

import "testing"

// strOrderProgram orders strings with <, <=, > and >=, byte by byte. It
// panics where a result is wrong, so it can be run as it is on any target.
const strOrderProgram = `
fn check(what: Str, got: Bool, want: Bool) {
  if got != want {
    panic("{what}: got {got}, want {want}")
  }
}

fn main() {
  check("less", "apple" < "banana", true)
  check("not less", "banana" < "apple", false)
  check("not less than itself", "apple" < "apple", false)
  check("at most itself", "apple" <= "apple", true)
  check("greater", "banana" > "apple", true)
  check("at least itself", "apple" >= "apple", true)
  check("a prefix comes first", "app" < "apple", true)
  check("nothing comes first", "" < "a", true)
  check("nothing is not less than nothing", "" < "", false)
  check("upper case before lower case", "Zebra" < "apple", true)
  check("by byte, not by length", "b" > "abc", true)
  check("beyond ASCII after ASCII", "z" < "é", true)
  check("by code point", "é" < "ê", true)
  check("in a chain", "a" < "b" < "c", true)
  check("in a chain that fails", "a" < "c" < "b", false)
  let a = "Ada"
  let b = "ada"
  check("ignoring case", a.to_lower() <= b.to_lower() and a.to_lower() >= b.to_lower(), true)

  let names = &mut ["pear", "Fig", "apple", "", "fig", "apples"]
  names.sort(fn(x: Str, y: Str) Bool { x < y })
  let sorted = Str::join(names.*, ",")
  if sorted != ",Fig,apple,apples,fig,pear" {
    panic("sorted: got [{sorted}]")
  }
}
`

func TestStrOrder(t *testing.T) {
	program := lowerSource(t, strOrderProgram)
	if err := RunProgram(program, []string{"ard", "run", "sample.ard"}); err != nil {
		t.Fatalf("RunProgram error = %v", err)
	}
}
