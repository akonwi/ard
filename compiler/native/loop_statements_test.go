package native

import (
	"fmt"
	"strings"
	"testing"
)

// A `for` loop's header is the statement its walked value is lent or made
// for (air.WalkedUntil): a c::Handle's value() is lent until the loop is
// done, and a value made for the header that the loop reads in place is
// kept as long, however the loop is left: through its end, by `break`, or
// by a `try` that returns from the function (Ard has no `return`). At 647b17ec and f530ad7b the lend
// was given back as the header's binding was made, before the first pass,
// so a body that deleted the handle read freed memory.
func TestLoopHeadersLastForTheLoop(t *testing.T) {
	const decls = `struct S {
  xs: [Str],
}

fn mk() [Str] {
  ["m {1}", "n {2}"]
}

fn mkm() [Str: Str] {
  ["k {1}": "v {1}"]
}

fn mkany() Any {
  ["u {1}", "u2"]
}

fn churn() Int {
  let xs = ["x {3}", "y {4}", "w {5}", "v {6}"]
  xs.size()
}

fn del(h: c::Handle<[Str]>) {
  h.delete()
}

`
	// Each header, with what the program sets up for it, what a pass
	// prints, and how a pass deletes the handle it walks, if it does.
	type header struct{ name, setup, loop, show string }
	headers := []header{
		{"a handle's list", `let names = c::handle<[Str]>(["ada {1}", "bob {2}"])`, "for s in names.value()", "s"},
		{"a handle's map", `let hm = c::handle<[Str: Str]>(mkm())`, "for k, v in hm.value()", "k + v"},
		{"a field of a handle's struct", `let hs = c::handle<S>(S{xs: ["q {1}", "r {2}"]})`, "for s in hs.value().xs", "s"},
		{"a new list", "", "for s in mk()", "s"},
		{"an or with a new default", `let m: [Str]? = Maybe::new()`, "for s in m.or(mk())", "s"},
		{"a received list", "let ch = Chan::new<[Str]>(1)\n  ch.send([\"c {1}\", \"d {2}\"])", `for s in ch.recv().expect("r")`, "s"},
		{"what a named Any holds", "let any: Any = mkany()", `for s in unsafe::cast<[Str]>(any).expect("c")`, "s"},
		{"what an Any made for the loop holds", "", `for s in unsafe::cast<[Str]>(mkany()).expect("c")`, "s"},
		{"a new map", "", "for k, v in mkm()", "k + v"},
	}
	deletes := map[string][]struct{ name, code string }{
		"a handle's list": {
			{"directly", "names.delete()"},
			{"through a function", "del(names)"},
			{"through a closure", "let d = fn() {\n      names.delete()\n    }\n    d()"},
		},
		"a handle's map":               {{"directly", "hm.delete()"}},
		"a field of a handle's struct": {{"directly", "hs.delete()"}},
	}
	exits := []struct{ name, code string }{
		{"through", ""},
		{"by break", "break"},
		// fails is the prelude's: an error for a number over 0.
		{"by try", "let q = try fails(seen)"},
	}
	type tc struct{ name, program string }
	var cases []tc
	for _, h := range headers {
		routes := deletes[h.name]
		if routes == nil {
			routes = []struct{ name, code string }{{"", ""}}
		}
		for _, d := range routes {
			for _, x := range exits {
				body := "  mut seen = 0\n  " + h.setup + "\n  " + h.loop + " {\n"
				if d.code != "" {
					// Deleted on the first pass only.
					body += "    if seen == 0 {\n      " + strings.ReplaceAll(d.code, "\n    ", "\n      ") + "\n    }\n"
				}
				body += "    let n = churn()\n    io::print(" + h.show + ")\n    seen = seen + n\n"
				if x.code != "" {
					body += "    " + x.code + "\n"
				}
				body += "  }\n  Result::ok(\"{seen}\")\n"
				program := "use ard/c\nuse ard/unsafe\n" + soundnessPrelude + decls +
					"fn run() Str!Str {\n" + body + "}\n\nfn main() {\n  match run() {\n    ok(s) => io::print(s),\n    err(e) => io::print(\"err {e}\"),\n  }\n}\n"
				name := h.name
				if d.name != "" {
					name += ", deleted " + d.name
				}
				cases = append(cases, tc{fmt.Sprintf("%s, left %s", name, x.name), program})
			}
		}
	}
	for _, c := range cases {
		program := c.program
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			checkBuildsAndSound(t, program, 0)
		})
	}
}
