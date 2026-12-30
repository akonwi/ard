package gotarget

import "testing"

func TestGoTargetStatementIfAndMatchAllowDifferentCallReturnTypes(t *testing.T) {
	got := runGoTargetSourceStdout(t, `use go:fmt
use go:strings

fn main() {
  let b = &mut strings::Builder{}
  let items = &mut List::new<Str>()

  for i in 0..3 {
    if i == 0 {
      b.WriteByte(Byte::from(65))
    } else if i == 1 {
      items.push("one")
    } else {
      match i {
        2 => b.WriteByte(Byte::from(66)),
        _ => items.push("other"),
      }
    }
  }
  fmt::Println(b.String(), items.size(), items.at(0).or("?"))
}
`)
	want := "AB 2 one\n"
	if got != want {
		t.Fatalf("stdout = %q, want %q", got, want)
	}
}
