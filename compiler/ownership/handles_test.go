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
