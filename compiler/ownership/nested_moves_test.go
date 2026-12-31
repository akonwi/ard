package ownership

import (
	"fmt"
	"strings"
	"testing"
)

// A move anywhere inside a statement, at any nesting of block, conditional,
// match, `or` default, call argument, closure-call argument,
// interpolation, struct or list literal, and whether or not it is the
// value of a block, is checked against the loans live after the statement
// the borrow check visits. Each program below moves `s` inside one such
// form while a loan of `s` is used after the statement: each is refused.
// The same program without that later use is not.
func TestMovesNestedInAStatementAreCheckedAgainstItsLoans(t *testing.T) {
	const decls = `struct Bag {
  items: [[Int]],
}

struct Wrap {
  n: Int,
}

fn consume(own xs: [[Int]]) Int {
  xs.size()
}

fn bag_size(b: Bag) Int {
  b.items.size()
}

fn idi(n: Int) Int {
  n
}

fn idl(own xs: [[Int]]) [[Int]] {
  xs
}

`
	// A sink takes `s`. Each makes an Int, but the last, which is `s`
	// itself as the value of the form around it.
	type sink struct {
		name string
		text string
		list bool
	}
	sinks := []sink{
		{name: "own parameter", text: "consume(move s)"},
		{name: "binding", text: "{\n    let k = s\n    k.size()\n  }"},
		{name: "struct literal", text: "bag_size(Bag{items: s})"},
		{name: "block value", text: "s", list: true},
	}
	// A form nests a value, X, of type T, with ALT another of that type.
	type form struct {
		name string
		text string
		// list says whether the form can hold a list value; int an Int.
		int, list bool
	}
	forms := []form{
		{name: "block", text: "{\n    let z = 0\n    X\n  }", int: true, list: true},
		{name: "if", text: "match {\n    c => X,\n    _ => ALT,\n  }", int: true, list: true},
		{name: "match", text: "match c {\n    true => X,\n    false => ALT,\n  }", int: true, list: true},
		{name: "or default", text: "MAYBE.or(X)", int: true, list: true},
		{name: "call argument", text: "CALL(MOVEX)", int: true, list: true},
		{name: "closure-call argument", text: "CLOSURE(MOVEX)", int: true, list: true},
		{name: "interpolation", text: "\"{ X }\"", int: true},
		{name: "struct literal", text: "Wrap{n: X}", int: true},
		{name: "list literal", text: "[X]", int: true, list: true},
	}
	// A loan of `s` made before the statement, and its use after it.
	type loan struct {
		name, before, after string
		// loop wraps the statement in a loop over `s`.
		loop bool
	}
	loans := []loan{
		{name: "pointer", before: "let r = &s", after: "total =+ r.size()"},
		{name: "slice", before: "let r = s.slice(start: 0).expect(\"s\")", after: "total =+ r.size()"},
		{name: "in-place name of a part", before: "let r = s[0]", after: "total =+ r.size()"},
		{name: "loop in progress", loop: true, after: "total =+ row.size()"},
		{name: "closure that captured a borrow", before: "let p = &s\n  let r = fn() Int { p.size() }", after: "total =+ r()"},
	}
	refused, accepted := 0, 0
	for _, f := range forms {
		for _, sk := range sinks {
			if sk.list && !f.list || !sk.list && !f.int {
				continue
			}
			// A list given to a parameter is given with `move`.
			move := ""
			alt, maybe, call, closure := "0", "mi", "idi", "gi"
			if sk.list {
				move, alt, maybe, call, closure = "move ", "[[3]]", "ml", "idl", "gl"
			}
			nested := strings.ReplaceAll(strings.ReplaceAll(f.text, "MOVE", move), "X", sk.text)
			nested = strings.NewReplacer("ALT", alt, "MAYBE", maybe, "CALL", call, "CLOSURE", closure).Replace(nested)
			for _, l := range loans {
				for _, used := range []bool{true, false} {
					after := ""
					if used {
						after = l.after
					}
					var body string
					if l.loop {
						body = fmt.Sprintf("  for row in s {\n  let v = %s\n  %s\n  break\n  }\n", nested, after)
					} else {
						body = fmt.Sprintf("  %s\n  let v = %s\n  %s\n", l.before, nested, after)
					}
					src := decls + `fn f(c: Bool, mi: Int?, own ml: [[Int]]?) Int {
  let gi = fn(n: Int) Int { n }
  let gl = fn(own xs: [[Int]]) [[Int]] { xs }
  let s = [[1], [2]]
  mut total = 0
` + body + "  total\n}\n"
					name := fmt.Sprintf("%s/%s/%s/used=%t", f.name, sk.name, l.name, used)
					t.Run(name, func(t *testing.T) {
						found := Errors(Check(lowerForTest(t, src), Options{}))
						var got []string
						for _, d := range found {
							got = append(got, d.Message)
						}
						if used {
							if len(found) == 0 || !strings.Contains(found[0].Message, "is moved while") {
								t.Fatalf("diagnostics %q, want `s` refused as moved while borrowed\n%s", got, src)
							}
							return
						}
						if len(found) != 0 {
							t.Fatalf("diagnostics %q, want none\n%s", got, src)
						}
					})
					if used {
						refused++
					} else {
						accepted++
					}
				}
			}
		}
	}
	if refused != 170 || accepted != 170 {
		t.Errorf("%d programs refused and %d accepted, want 170 of each", refused, accepted)
	}
}

// A move in the function's result, or in a catch block's, is made as the
// function returns, when only deferred work runs: a loan deferred work
// still uses is in the way, and one the rest of the function uses is not.
func TestMovesAsTheFunctionReturnsAreCheckedAgainstDeferredWork(t *testing.T) {
	const decls = `fn consume(own xs: [[Int]]) Int {
  xs.size()
}

fn fails(c: Bool) Int!Str {
  match c {
    true => Result::err("no"),
    false => Result::ok(1),
  }
}

`
	tests := []struct {
		name, body string
		want       string
	}{
		{
			name: "the result moves what deferred work borrows",
			body: `fn f() Int {
  let s = [[1], [2]]
  let r = &s
  defer {
    r.size()
  }
  match true {
    true => consume(move s),
    false => 0,
  }
}`,
			want: "`s` is moved while `r` still borrows it",
		},
		{
			name: "the result moves what nothing borrows any longer",
			body: `fn f() Int {
  let s = [[1], [2]]
  let r = &s
  let n = r.size()
  match true {
    true => consume(move s) + n,
    false => 0,
  }
}`,
		},
		{
			name: "a catch block moves what the rest of the function borrows",
			body: `fn f(c: Bool) Int {
  let s = [[1], [2]]
  let r = &s
  let n = try fails(c) -> _ {
    consume(move s)
  }
  r.size() + n
}`,
		},
		{
			name: "a catch block moves what deferred work borrows",
			body: `fn f(c: Bool) Int {
  let s = [[1], [2]]
  let r = &s
  defer {
    r.size()
  }
  let n = try fails(c) -> _ {
    consume(move s)
  }
  n
}`,
			want: "`s` is moved while `r` still borrows it",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			found := Errors(Check(lowerForTest(t, decls+tt.body+"\n"), Options{}))
			var got []string
			for _, d := range found {
				got = append(got, d.Message)
			}
			if tt.want == "" {
				if len(found) != 0 {
					t.Fatalf("diagnostics %q, want none", got)
				}
				return
			}
			if len(found) == 0 || found[0].Message != tt.want {
				t.Fatalf("diagnostics %q, want first %q", got, tt.want)
			}
		})
	}
}
