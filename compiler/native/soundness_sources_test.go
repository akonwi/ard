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

// subjectForm is a match subject whose value may come from more than one
// place. A name its pattern binds can be read; moving it is refused, as the
// match cannot tell which value it would give up.
type subjectForm struct {
	name, setup, subject, size string
}

func TestPatternsOverASubjectOfSeveralSources(t *testing.T) {
	forms := []subjectForm{
		{name: "an or on a Result with a binding default", setup: "  let r: ([Str]?)!Str = Result::err(\"e\")\n  let m2: [Str]? = Maybe::new([\"a {1}\", \"b\"])\n", subject: "r.or(m2)", size: "2"},
		{name: "an or on a Result with a wrapped binding default", setup: "  let r: ([Str]?)!Str = Result::err(\"e\")\n  let l2 = [\"a {1}\", \"b\"]\n", subject: "r.or(Maybe::new(l2))", size: "2"},
		{name: "an or on a Result with a new default", setup: "  let r: ([Str]?)!Str = Result::err(\"e\")\n", subject: "r.or(Maybe::new([\"q {1}\"]))", size: "1"},
		{name: "an or of a new value with a binding default", setup: "  let m2: [Str]? = Maybe::new([\"a {1}\", \"b\"])\n", subject: "badm().or(m2)", size: "2"},
		{name: "a conditional", setup: "  let a: [Str]? = Maybe::new([\"a {1}\", \"b\"])\n  let b: [Str]? = Maybe::new([\"c\"])\n", subject: "match a.is_some() {\n    true => a,\n    false => b,\n  }", size: "2"},
		{name: "a match as a value", setup: "  let a: [Str]? = Maybe::new([\"a {1}\", \"b\"])\n  let b: [Str]? = Maybe::new([\"c\"])\n  let n = 1\n", subject: "match n {\n    1 => a,\n    _ => b,\n  }", size: "2"},
		{name: "a block with a binding or a new value", setup: "  let a: [Str]? = Maybe::new([\"a {1}\", \"b\"])\n  let n = 1\n", subject: "{\n    match n > 0 {\n      true => a,\n      false => Maybe::new([\"z\"]),\n    }\n  }", size: "2"},
	}
	var read []soundCase
	var moved []refusedCase
	for _, f := range forms {
		read = append(read, soundCase{
			name:    f.name + ", read",
			program: sourcesDecl + "fn main() {\n" + f.setup + "  match (" + f.subject + ") {\n    s => io::print(\"{s.size()}\"),\n    _ => (),\n  }\n}\n",
			stdout:  f.size + "\n",
		})
		line := strings.Count(sourcesDecl+"fn main() {\n"+f.setup+"  match ("+f.subject+") {\n", "\n") + 1
		moved = append(moved, refusedCase{
			name:    f.name + ", moved",
			program: sourcesDecl + "fn main() {\n" + f.setup + "  match (" + f.subject + ") {\n    s => io::print(\"{sinkl(move s)}\"),\n    _ => (),\n  }\n}\n",
			line:    line,
			message: "`s` cannot be moved out of the value the match looks at",
			stdout:  f.size + "\n",
		})
	}
	// What has one binding for its only source moves that binding.
	read = append(read,
		soundCase{
			name: "an or with an empty default, moved",
			program: sourcesDecl + `fn main() {
  let r: ([Str]?)!Str = Result::ok(Maybe::new(["a {1}", "b"]))
  match r.or(Maybe::new()) {
    s => io::print("{sinkl(move s)}"),
    _ => (),
  }
}
`,
			stdout: "2\n",
		},
		soundCase{
			name: "a wrapped binding, moved",
			program: sourcesDecl + `fn main() {
  let l = ["a {1}", "b"]
  match Maybe::new(l) {
    s => io::print("{sinkl(move s)}"),
    _ => (),
  }
}
`,
			stdout: "2\n",
		},
		soundCase{
			name: "a conditional of one binding, moved",
			program: sourcesDecl + `fn main() {
  let a: [Str]? = Maybe::new(["a {1}", "b"])
  let n = 1
  match (match n > 0 {
    true => a,
    false => a,
  }) {
    s => io::print("{sinkl(move s)}"),
    _ => (),
  }
}
`,
			stdout: "2\n",
		},
	)
	runSoundCases(t, read)
	runRefusedCases(t, moved)
}
