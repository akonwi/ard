package native

import "testing"

// A move inside a statement, nested in a match arm here, is checked against
// the loans used after the statement. Without the check the list is freed
// by consume and then read through the pointer: the collector prints 5.
func TestMovesNestedInAStatementAreRefusedWhileBorrowed(t *testing.T) {
	runRefusedCases(t, []refusedCase{
		{
			name: "moved in a match arm into a call's own parameter",
			program: `fn consume(own xs: [Int]) Int {
  xs.size()
}

fn f(c: Bool) Int {
  let s = [1, 2]
  let r = &s
  let n = consume(match c {
    true => s,
    false => [3],
  })
  mut t = 0
  for x in r.* {
    t =+ x
  }
  t + n
}

fn main() {
  io::print("{f(true)}")
}
`,
			message: "`s` is moved while `r` still borrows it",
			line:    8,
			stdout:  "5\n",
		},
	})
}
