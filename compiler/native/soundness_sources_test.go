package native

import (
	"fmt"
	"strings"
	"testing"
)

// sourcesDecl declares what the programs about `or` share: calls that give
// a value and calls that give none, so that `or` hands out its default.
const sourcesDecl = `struct Holder {
  items: [Str],
}

fn none() [Str]? {
  Maybe::new()
}

fn some() [Str]? {
  Maybe::new(["s {1}"])
}

fn bad() Tok!Str {
  Result::err("no")
}

fn good() Tok!Str {
  Result::ok(make(7))
}

fn badm() ([Str]?)!Str {
  Result::err("no")
}

fn goodm() ([Str]?)!Str {
  Result::ok(Maybe::new(["s {1}"]))
}

`

// orDefault is a default an `or` falls back to that some binding holds.
type orDefault struct {
	name string
	// decl declares what the program needs besides sourcesDecl; it may
	// hold USE, which stands for the statements that use the `or`.
	decl string
	// main is the body of main; it may hold USE as well.
	main string
	// value is the default, written in terms of what decl and main bind,
	// and after reads it once the `or` is done with.
	value, after string
	// kept marks a default that may be taken: a binding the program can
	// give up.
	kept bool
}

// TestOrWithADefaultSomethingHolds builds programs whose `or` unwraps a new
// value or falls back to a default that a binding, a field, an element or
// a parameter holds. The value is the call's when there is one and the
// default's otherwise, so reading it in place frees neither, and keeping
// it takes the default.
func TestOrWithADefaultSomethingHolds(t *testing.T) {
	defaults := []orDefault{
		{name: "a binding", main: "  let d = [\"d {1}\", \"e\"]\nUSE", value: "d", after: "d.at(0).or(\"gone\")", kept: true},
		{name: "a block", main: "  let d = [\"d {1}\", \"e\"]\nUSE", value: "{ d }", after: "d.at(0).or(\"gone\")", kept: true},
		{name: "a field", main: "  let h = Holder{items: [\"d {1}\", \"e\"]}\nUSE", value: "h.items", after: "h.items.at(0).or(\"gone\")"},
		{name: "an element", main: "  let ds = [[\"d {1}\", \"e\"]]\nUSE", value: "ds[0]", after: "ds[0].at(0).or(\"gone\")"},
		{name: "a parameter", decl: "fn run(d: [Str]) {\nUSE}\n\n", main: "  let d = [\"d {1}\", \"e\"]\n  run(d)\n  io::print(d.at(0).or(\"gone\"))\n", value: "d", after: "d.at(0).or(\"gone\")"},
		{name: "an own parameter", decl: "fn run(own d: [Str]) {\nUSE}\n\n", main: "  run([\"d {1}\", \"e\"])\n", value: "d", after: "d.at(0).or(\"gone\")", kept: true},
		{name: "a field of self", decl: "impl Holder {\n  fn run() {\nUSE  }\n}\n\n", main: "  let h = Holder{items: [\"d {1}\", \"e\"]}\n  h.run()\n  io::print(h.items.at(0).or(\"gone\"))\n", value: "self.items", after: "self.items.at(0).or(\"gone\")"},
	}
	var cases []soundCase
	for _, d := range defaults {
		for _, from := range []struct{ call, size, first string }{{"none()", "2", "d 1"}, {"some()", "1", "s 1"}} {
			calls := "falls back"
			if from.call == "some()" {
				calls = "has a value"
			}
			// What the call returns, or the default, read in place.
			use := fmt.Sprintf("  io::print(\"{%s.or(%s).size()}\")\n  io::print(%s)\n", from.call, d.value, d.after)
			want := from.size + "\n" + "d 1\n"
			if d.name == "a parameter" || d.name == "a field of self" {
				want += "d 1\n"
			}
			cases = append(cases, soundCase{name: d.name + ", read, when the call " + calls, program: orProgram(d, use), stdout: want})
			if !d.kept {
				continue
			}
			// Kept by a binding, and by a loop.
			use = fmt.Sprintf("  let v = %s.or(%s)\n  io::print(\"{v.size()}\")\n  for x in %s.or([\"l {2}\"]) {\n    io::print(x)\n  }\n", from.call, d.value, from.call)
			want = from.size + "\n"
			if from.call == "none()" {
				want += "l 2\n"
			} else {
				want += "s 1\n"
			}
			cases = append(cases, soundCase{name: d.name + ", kept, when the call " + calls, program: orProgram(d, use), stdout: want})
			use = fmt.Sprintf("  for x in %s.or(%s) {\n    io::print(x)\n  }\n", from.call, d.value)
			want = from.first + "\n"
			if from.call == "none()" {
				want += "e\n"
			}
			cases = append(cases, soundCase{name: d.name + ", walked, when the call " + calls, program: orProgram(d, use), stdout: want})
		}
	}
	cases = append(cases,
		soundCase{
			name: "a struct, read, when the call falls back",
			program: sourcesDecl + `fn main() {
  let t = make(4)
  io::print(bad().or(t).text)
  io::print(t.text)
}
`,
			stdout: "t4\nt4\n",
		},
		soundCase{
			name: "a struct, read, when the call has a value",
			program: sourcesDecl + `fn main() {
  let t = make(4)
  io::print(good().or(t).text)
  io::print(t.text)
}
`,
			stdout: "t7\nt4\n",
		},
		soundCase{
			name: "a wrapper, read, when the call falls back",
			program: sourcesDecl + `fn main() {
  let d = ["d {1}", "e"]
  io::print("{badm().or(Maybe::new(d)).or([]).size()}")
  io::print(d.at(0).or("gone"))
}
`,
			stdout: "2\nd 1\n",
		},
		soundCase{
			name: "a wrapper, read, when the call has a value",
			program: sourcesDecl + `fn main() {
  let d = ["d {1}", "e"]
  io::print("{goodm().or(Maybe::new(d)).or([]).size()}")
  io::print(d.at(0).or("gone"))
}
`,
			stdout: "1\nd 1\n",
		},
		soundCase{
			name: "a wrapper, kept, when the call falls back",
			program: sourcesDecl + `fn main() {
  let d = ["d {1}", "e"]
  let v = badm().or(Maybe::new(d))
  match v {
    s => io::print("{sinkl(move s)}"),
    _ => (),
  }
}
`,
			stdout: "2\n",
		},
	)
	runSoundCases(t, cases)
}

func orProgram(d orDefault, use string) string {
	program := sourcesDecl + d.decl + "fn main() {\n" + d.main + "}\n"
	if d.decl != "" {
		indent := "  "
		if strings.HasPrefix(d.decl, "impl") {
			indent = "    "
		}
		use = strings.ReplaceAll(use, "\n  ", "\n"+indent)
		use = indent + strings.TrimPrefix(use, "  ")
	}
	return strings.Replace(program, "USE", use, 1)
}
