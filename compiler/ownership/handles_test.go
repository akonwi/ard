package ownership

import (
	"strings"
	"testing"
)

// A c::Handle owns its value without the collector (ADR 0137): c::handle
// takes the value, and value() lends it only for the statement that calls
// it, since C or another fiber may delete the handle where the checker
// cannot see.
func TestCheckHandleLends(t *testing.T) {
	const decl = `use ard/c

struct Box {
  names: [Str],
}

fn keep(own names: [Str]) Int {
  names.size()
}

fn read(names: [Str]) Int {
  names.size()
}
`
	offset := strings.Count(decl, "\n")
	tests := []struct {
		name string
		body string
		want []string
	}{
		{
			name: "used where it is lent",
			body: `fn main() {
  let h = c::handle<[Str]>(["a"])
  h.value().size()
  read(h.value())
  let n = h.value().size()
  h.delete()
}`,
		},
		{
			name: "a value that copies implicitly is copied",
			body: `fn main() {
  let h = c::handle<Str>("a")
  let s = h.value()
  h.delete()
}`,
		},
		{
			name: "a function is called where it is lent",
			body: `fn main() {
  let h = c::handle<fn(Int)>(fn(n: Int) {})
  h.value()(1)
  h.delete()
}`,
		},
		{
			name: "bound",
			body: `fn main() {
  let h = c::handle<[Str]>(["a"])
  let names = h.value()
}`,
			want: []string{"3: the value a `c::Handle` lends is lent only until the statement ends, so it cannot be bound to `names`"},
		},
		{
			name: "returned",
			body: `fn get(h: c::Handle<[Str]>) [Str] {
  h.value()
}`,
			want: []string{"2: the value a `c::Handle` lends is lent only until the statement ends, so it cannot be returned"},
		},
		{
			name: "stored in a field",
			body: `fn main() {
  let h = c::handle<[Str]>(["a"])
  let b = Box{names: h.value()}
}`,
			want: []string{"3: the value a `c::Handle` lends is lent only until the statement ends, so it cannot be stored in field `names` of a new `Box`"},
		},
		{
			name: "passed to a parameter that takes it",
			body: `fn main() {
  let h = c::handle<[Str]>(["a"])
  keep(h.value())
}`,
			want: []string{"3: the value a `c::Handle` lends is lent only until the statement ends, so it cannot be passed to `keep`"},
		},
		{
			name: "sent on a channel",
			body: `fn main() {
  let h = c::handle<[Str]>(["a"])
  let ch = Chan::new<[Str]>(1)
  ch.send(h.value())
}`,
			want: []string{"4: the value a `c::Handle` lends is lent only until the statement ends, so it cannot be sent on a channel"},
		},
		{
			name: "the value is moved into the handle",
			body: `fn main() {
  let names = ["a"]
  let h = c::handle<[Str]>(names)
  names.size()
}`,
			want: []string{"4: `names` is used after it was moved [3: moved here: passed to `c::handle`]"},
		},
		{
			name: "a closure is moved into the handle",
			body: `fn main() {
  let f = fn(n: Int) {}
  let h = c::handle<fn(Int)>(f)
  f(1)
}`,
			want: []string{"4: `f` is used after it was moved [3: moved here: passed to `c::handle`]"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			program := lowerForTest(t, decl+tt.body)
			diagnostics := Check(program, Options{})
			for i := range diagnostics {
				diagnostics[i].Pos.Line -= int32(offset)
				if diagnostics[i].Related.Line > 0 {
					diagnostics[i].Related.Line -= int32(offset)
				}
			}
			got := moveLines(diagnostics)
			if strings.Join(got, "\n") != strings.Join(tt.want, "\n") {
				t.Errorf("diagnostics:\n  %s\nwant:\n  %s", strings.Join(got, "\n  "), strings.Join(tt.want, "\n  "))
			}
		})
	}
}

// A closure given to `c::handle` owns what it captures, a `mut` binding it
// assigns included, so the function that made it cannot read or assign the
// binding afterwards. With the collector the two share it. The refusal
// says which closure has it and what to write instead.
func TestCheckHandleClosuresOwnTheirCaptures(t *testing.T) {
	const help = "the closure owns `count` and keeps what it assigns to it: keep a value this function and the closure both change in a `mut` module binding"
	tests := []struct {
		name, body string
		want, help string
	}{
		{"read after", `fn main() {
  mut count = 0
  let h = c::handle<fn()>(fn() {
    count = count + 1
  })
  h.value()()
  let n = count
  h.delete()
}`, "7: `count` is used after it was moved [3: moved here: captured by a closure given to `c::handle`]", help},
		{"assigned after", `fn main() {
  mut count = 0
  let h = c::handle<fn()>(fn() {
    count = count + 1
  })
  count = 5
  h.delete()
}`, "6: `count` is assigned after the closure given to `c::handle` took it [3: taken here]", "the closure keeps `count`: bind the new value to a new name with `let`, or keep a value this function and the closure both change in a `mut` module binding"},
		{"read after, by a closure that reads it", `fn main() {
  let names = ["a"]
  let h = c::handle<fn() Int>(fn() Int {
    names.size()
  })
  let n = names.size()
  h.delete()
}`, "6: `names` is used after it was moved [3: moved here: captured by a closure given to `c::handle`]", "write `names.copy()` where it is moved"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			found := Check(lowerForTest(t, "use ard/c\n\n"+tt.body), Options{})
			got := moveLines(shiftLines(found, 2))
			if len(got) == 0 || got[0] != tt.want {
				t.Fatalf("diagnostics:\n  %s\nwant first:\n  %s", strings.Join(got, "\n  "), tt.want)
			}
			if found[0].Help != tt.help {
				t.Errorf("help = %q, want %q", found[0].Help, tt.help)
			}
		})
	}
}
