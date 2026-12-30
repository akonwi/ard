package gotarget

import "testing"

// literalContextProgram uses literals where a type is expected of them. It
// panics where one comes out as the wrong value, so it can be run as it is
// on any target.
const literalContextProgram = `
fn takes(b: Byte) Byte {
  b
}

fn wide(n: Int32) Int32 {
  n
}

fn maybe(b: Byte?) Byte {
  b.or(7)
}

fn newline() Byte {
  '\n'
}

fn kind(b: Byte) Int {
  match b {
    '\n' => 1,
    '0'..'9' => 2,
    65..90 => 3,
    'a' => 4,
    _ => 5,
  }
}

fn sign(n: Int32) Int {
  match n {
    -100..-1 => -1,
    0 => 0,
    _ => 1,
  }
}

fn check(what: Str, got: Int, want: Int) {
  if got != want {
    panic("{what}: got {got}, want {want}")
  }
}

fn main() {
  check("a Byte argument", Int::from(takes(200)), 200)
  check("an Int32 argument", Int::from(wide(-29)), -29)
  check("an argument that may be left out", Int::from(maybe(3)), 3)
  check("the argument left out", Int::from(maybe()), 7)
  check("a character argument", Int::from(takes('[')), 91)
  check("a character result", Int::from(newline()), 10)

  let bytes: &mut [Byte] = &mut ['a', 'b']
  bytes.push('c')
  bytes.push(100)
  check("pushed", bytes.size(), 4)
  check("a character pushed", Int::from(bytes.at(2).or(0)), 99)
  check("a number pushed", Int::from(bytes.at(3).or(0)), 100)
  check("a fallback", Int::from(bytes.at(9).or('?')), 63)
  if bytes.at(0).or(0) != 'a' {
    panic("a character beside a Byte")
  }

  check("a line ending", kind('\n'), 1)
  check("a digit", kind('7'), 2)
  check("a capital", kind(70), 3)
  check("the letter a", kind('a'), 4)
  check("anything else", kind(200), 5)
  check("negative", sign(-5), -1)
  check("nothing", sign(0), 0)
  check("positive", sign(9), 1)
}
`

func TestLiteralsTakeTheExpectedType(t *testing.T) {
	program := lowerSource(t, literalContextProgram)
	if err := RunProgram(program, []string{"ard", "run", "sample.ard"}); err != nil {
		t.Fatalf("RunProgram error = %v", err)
	}
}
