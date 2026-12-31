package ownership

import (
	"strings"
	"testing"
)

// Every arm's channel and value of a `select` are evaluated, in the order
// they are written, before an arm is chosen, and a value to send is taken
// whichever arm is. At 2f96ab4f the moves walk took each arm's value in
// that arm's branch only, so a binding sent by one arm and read by another
// arm, or sent by two, was accepted and read what the send left: "default
// 0" without the collector, "default 2" with it.
func TestSelectEvaluatesEveryArmBeforeChoosing(t *testing.T) {
	const help = "give each arm that sends `s` a copy, `s.copy()`, or choose the channel in the `select` and send `s` once after it"
	tests := []struct {
		name, body string
		want       []string
	}{
		{"sent by two arms", `fn main() {
  let ch = Chan::new<[Int]>()
  let ch2 = Chan::new<[Int]>()
  let s = [1, 2]
  select {
    ch.send(s) => (),
    ch2.send(s) => (),
    _ => (),
  }
}`, []string{"5: `s` is used after it was moved [5: moved here: sent by an arm of a `select`, whichever arm is chosen]"}},
		{"sent by one arm, read by the default", `fn main() {
  let ch = Chan::new<[Int]>()
  let s = [1, 2]
  select {
    ch.send(s) => (),
    _ => s.size(),
  }
}`, []string{"6: `s` is used after it was moved [4: moved here: sent by an arm of a `select`, whichever arm is chosen]"}},
		{"sent by one arm, read by an arm written before it", `fn main() {
  let ch = Chan::new<[Int]>()
  let ch2 = Chan::new<Int>(1)
  let s = [1, 2]
  select {
    ch2.recv() => s.size(),
    ch.send(s) => 0,
  }
}`, []string{"6: `s` is used after it was moved [5: moved here: sent by an arm of a `select`, whichever arm is chosen]"}},
		{"sent by one arm, read by a receiving arm that binds a name", `fn main() {
  let ch = Chan::new<[Int]>()
  let ch2 = Chan::new<Int>(1)
  let s = [1, 2]
  select {
    ch.send(s) => 0,
    let v = ch2.recv() => v.or(0) + s.size(),
  }
}`, []string{"7: `s` is used after it was moved [5: moved here: sent by an arm of a `select`, whichever arm is chosen]"}},
		{"sent by an arm on every pass of a loop", `fn main() {
  let ch = Chan::new<[Int]>(4)
  let s = [1, 2]
  for i in 0..3 {
    select {
      ch.send(s) => (),
      _ => (),
    }
  }
}`, []string{"5: `s` was moved in an earlier pass through this loop [5: moved here: sent by an arm of a `select`, whichever arm is chosen]"}},
		{"a borrow of what an arm sends, used in an arm", `fn total(xs: &[Int]) Int {
  xs.size()
}

fn main() {
  let ch = Chan::new<[Int]>()
  let s = [1, 2]
  let r = &s
  select {
    ch.send(s) => 0,
    _ => total(r),
  }
}`, []string{"9: `s` is moved while `r` still borrows it [8: borrowed here]"}},
		{"a copy for each arm", `fn main() {
  let ch = Chan::new<[Int]>()
  let ch2 = Chan::new<[Int]>()
  let s = [1, 2]
  select {
    ch.send(s.copy()) => (),
    ch2.send(s.copy()) => (),
    _ => (),
  }
  s.size()
}`, nil},
		{"sent by one arm, read by none", `fn main() {
  let ch = Chan::new<[Int]>()
  let s = [1, 2]
  let t = [3]
  select {
    ch.send(s) => t.size(),
    _ => t.size() + 1,
  }
}`, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			found := Check(lowerForTest(t, tt.body), Options{})
			got := moveLines(found)
			if strings.Join(got, "\n") != strings.Join(tt.want, "\n") {
				t.Fatalf("diagnostics:\n  %s\nwant:\n  %s", strings.Join(got, "\n  "), strings.Join(tt.want, "\n  "))
			}
			if len(found) > 0 && strings.Contains(found[0].Message, "moved") && strings.Contains(found[0].RelatedNote, "select") && found[0].Help != help {
				t.Errorf("help = %q, want %q", found[0].Help, help)
			}
		})
	}
}
