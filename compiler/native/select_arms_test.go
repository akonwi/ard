package native

import "testing"

// Every arm's channel and value of a `select` are evaluated before an arm
// is chosen, and a value to send is taken whichever arm is: one no arm
// sends is freed. At 2f96ab4f a binding sent by one arm and read by another
// was accepted, and read what the send left ("default 0" without the
// collector). Sending one value on whichever channel is ready takes a copy
// per arm.
func TestSelectSendsAreTakenBeforeAnArmIsChosen(t *testing.T) {
	runRefusedCases(t, []refusedCase{
		{
			name: "sent by two arms, read by the default",
			program: `fn main() {
  let ch = Chan::new<[Int]>()
  let ch2 = Chan::new<[Int]>()
  let s = [1, 2]
  select {
    ch.send(s) => (),
    ch2.send(s) => (),
    _ => io::print("default {s.size()}"),
  }
  io::print("done")
}
`,
			message: "`s` is used after it was moved",
			line:    5,
			stdout:  "default 2\ndone\n",
		},
		{
			name: "sent by one arm, read by a receiving arm",
			program: `fn main() {
  let ch = Chan::new<[Int]>()
  let ch2 = Chan::new<Int>(1)
  ch2.send(5)
  let s = [1, 2]
  select {
    ch.send(s) => io::print("sent"),
    let v = ch2.recv() => io::print("recv {v.or(0)} {s.size()}"),
  }
  io::print("done")
}
`,
			message: "`s` is used after it was moved",
			line:    8,
			stdout:  "recv 5 2\ndone\n",
		},
	})
	runSoundCases(t, []soundCase{
		{
			name: "a copy for each arm",
			program: `fn main() {
  let ch = Chan::new<[Int]>()
  let ch2 = Chan::new<[Int]>()
  let s = [1, 2]
  select {
    ch.send(s.copy()) => (),
    ch2.send(s.copy()) => (),
    _ => io::print("default {s.size()}"),
  }
  io::print("done {s.size()}")
}
`,
			stdout: "default 2\ndone 2\n",
		},
		{
			name: "sent by one arm, read by none",
			program: `fn main() {
  let ch = Chan::new<[Int]>()
  let s = [1, 2]
  select {
    ch.send(s) => io::print("sent"),
    _ => io::print("default"),
  }
  io::print("done")
}
`,
			stdout: "default\ndone\n",
		},
		{
			name: "a receiving arm that binds a name",
			program: `fn main() {
  let ch = Chan::new<[Int]>(1)
  ch.send([7, 8])
  let s = [1, 2]
  select {
    let v = ch.recv() => io::print("got {v.or([]).size()} {s.size()}"),
    _ => io::print("default {s.size()}"),
  }
  io::print("done {s.size()}")
}
`,
			stdout: "got 2 2\ndone 2\n",
		},
	})
}

// A `try` among a `select`'s operands may leave the function after a value
// to send was taken and the table of arms was made. At 2f96ab4f both were
// left allocated.
func TestSelectOperandsAreFreedWhenALaterOneLeaves(t *testing.T) {
	runSoundCases(t, []soundCase{
		{
			name: "a try in a later arm's value",
			program: `fn mk(c: Bool) [Int]!Str {
  match c {
    true => Result::err("no"),
    false => Result::ok([3]),
  }
}

fn run(c: Bool) Int!Str {
  let ch = Chan::new<[Int]>()
  let ch2 = Chan::new<[Int]>()
  let s = [1, 2]
  select {
    ch.send(s) => (),
    ch2.send(try mk(c)) => (),
    _ => (),
  }
  Result::ok(1)
}

fn main() {
  io::print("{run(true).is_ok()} {run(false).is_ok()}")
}
`,
			stdout: "false true\n",
		},
	})
}
