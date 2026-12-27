package checker

import (
	"strings"
	"testing"

	"github.com/akonwi/ard/compiler/parse"
)

// `json::encode` and `json::decode` take any type JSON has a form for, and
// say which part of a type has none.
func TestJSONForAnyValue(t *testing.T) {
	const types = `
enum Level {
  low,
  high,
}

struct Owner {
  name: Str,
  level: Level,
}

struct Story {
  title: Str,
  #json(name: "by")
  owner: Owner,
  tags: [Str],
  #json(omit: none)
  url: Str?,
  marks: [Str: Int32],
  #json(skip: true)
  cache: Str?,
}

struct Tree {
  label: Str,
  kids: [Tree],
}

struct Page<$T> {
  items: [$T],
}

struct Handler {
  name: Str,
  run: fn() Void,
}

struct Wrapper {
  handler: Handler,
}

struct Counts {
  by_id: [Int: Str],
}

struct Loaded {
  title: Str,
  #json(skip: true)
  loaded_at: Int,
}

type Either = Int | Str

struct Choice {
  pick: Either,
}
`
	tests := []struct {
		name string
		body string
		want string
	}{
		{name: "a struct", body: "fn main(s: Story) Str {\n  json::encode(s)\n}"},
		{name: "a struct read", body: "fn main(text: Str) Story!Error {\n  json::decode<Story>(text)\n}"},
		{name: "a number", body: "fn main() Str {\n  json::encode(3)\n}"},
		{name: "a list of structs", body: "fn main(s: [Owner]) Str {\n  json::encode(s)\n}"},
		{name: "a list of structs read", body: "fn main(text: Str) [Owner]!Error {\n  json::decode<[Owner]>(text)\n}"},
		{name: "a map from text", body: "fn main(m: [Str: Owner?]) Str {\n  json::encode(m)\n}"},
		{name: "an enum", body: "fn main() Str {\n  json::encode(Level::high)\n}"},
		{name: "a struct that holds itself", body: "fn main(text: Str) Str {\n  json::encode(json::decode<Tree>(text).expect(\"a tree\"))\n}"},
		{name: "a struct with a type argument", body: "fn main(text: Str) Str {\n  json::encode(json::decode<Page<Owner>>(text).expect(\"a page\"))\n}"},
		{name: "a value that is JSON already", body: "fn main(v: json::Value) Str {\n  json::encode(v)\n}"},
		{name: "the same type twice", body: "fn main(a: Owner, b: Owner) Str {\n  json::encode(a) + json::encode(b)\n}"},
		{name: "a field left out is not looked into", body: "struct Quiet {\n  name: Str,\n  #json(skip: true)\n  run: fn() Void,\n}\n\nfn main(q: Quiet) Str {\n  json::encode(q)\n}"},
		{name: "a function", body: "fn main(h: Handler) Str {\n  json::encode(h)\n}", want: "Handler cannot be written as JSON: JSON has no form for fn(), in the field `run` of Handler"},
		{name: "a function, two structs down", body: "fn main(w: [Wrapper]) Str {\n  json::encode(w)\n}", want: "[Wrapper] cannot be written as JSON: JSON has no form for fn(), in the field `run` of Handler, in the field `handler` of Wrapper"},
		{name: "a map from numbers", body: "fn main(c: Counts) Str {\n  json::encode(c)\n}", want: "JSON has only text for names, and [Int: Str] has keys that are Int, in the field `by_id` of Counts"},
		{name: "a union", body: "fn main(c: Choice) Str {\n  json::encode(c)\n}", want: "JSON has no way to tell apart the members of the union"},
		{name: "a result", body: "fn main(r: Int!Str) Str {\n  json::encode(r)\n}", want: "JSON has no form for Int!Str"},
		{name: "a field left out has nothing to be read into", body: "fn main(text: Str) Loaded!Error {\n  json::decode<Loaded>(text)\n}", want: "Loaded cannot be read from JSON: the field `loaded_at` of Loaded is left out of JSON"},
		{name: "a field left out is still not written", body: "fn main(l: Loaded) Str {\n  json::encode(l)\n}"},
		{name: "what to read has to be said", body: "fn main(text: Str) Story!Error {\n  json::decode(text)\n}", want: "json::decode"},
		{name: "what is read is text", body: "fn main() Story!Error {\n  json::decode<Story>(3)\n}", want: "Str"},
		{name: "one value at a time", body: "fn main(a: Owner) Str {\n  json::encode(a, a)\n}", want: "argument"},
		{name: "read from bytes", body: "fn main(bytes: [Byte]) Story!Error {\n  json::decode_bytes<Story>(move bytes)\n}"},
		{name: "bytes are given up to be read", body: "fn main(bytes: [Byte]) Story!Error {\n  json::decode_bytes<Story>(bytes)\n}", want: "without `move`"},
		{name: "bytes are not text", body: "fn main(text: Str) Story!Error {\n  json::decode_bytes<Story>(text)\n}", want: "expected list type"},
		{name: "written onto bytes", body: "fn main(s: Story) Int {\n  let out: &mut [Byte] = &mut []\n  json::encode_into(out, s)\n  json::encode_into(out, 3)\n  json::encode_into(out, [s])\n  out.size()\n}"},
		{name: "written onto bytes that can be changed", body: "fn main(s: Story, out: [Byte]) {\n  json::encode_into(out, s)\n}", want: "&mut [Byte]"},
		{name: "written onto bytes, a function", body: "fn main(h: Handler) {\n  let out: &mut [Byte] = &mut []\n  json::encode_into(out, h)\n}", want: "JSON has no form for fn()"},
		{name: "a value and where to write it", body: "fn main(s: Story) {\n  json::encode_into(s)\n}", want: "argument"},
		{name: "a type that does not exist", body: "fn main(text: Str) Str {\n  json::decode<Nope>(text).is_ok().to_str()\n}", want: "Nope"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := parse.Parse([]byte("use ard/json\n"+types+"\n"+tt.body+"\n"), "test.ard")
			if len(result.Errors) > 0 {
				t.Fatalf("parse errors: %v", result.Errors)
			}
			c := New("test.ard", result.Program, nil, CheckOptions{})
			c.Check()
			var errors []Diagnostic
			for _, d := range c.Diagnostics() {
				if d.Kind == Error {
					errors = append(errors, d)
				}
			}
			if tt.want == "" {
				if len(errors) != 0 {
					t.Fatalf("unexpected diagnostics: %v", errors)
				}
				return
			}
			found := false
			for _, d := range errors {
				found = found || strings.Contains(d.Message, tt.want) || strings.Contains(d.String(), tt.want)
			}
			if !found {
				t.Fatalf("diagnostics = %v, want one mentioning %q", errors, tt.want)
			}
		})
	}
}

// A module that never calls `json::encode` or `json::decode` has nothing
// written for it, and one that does has only what its calls reach.
func TestJSONWritesOnlyWhatIsReached(t *testing.T) {
	count := func(source string) int {
		result := parse.Parse([]byte(source), "test.ard")
		if len(result.Errors) > 0 {
			t.Fatalf("parse errors: %v", result.Errors)
		}
		c := New("test.ard", result.Program, nil, CheckOptions{})
		c.Check()
		if diagnostics := c.Diagnostics(); len(diagnostics) != 0 {
			t.Fatalf("unexpected diagnostics: %v", diagnostics)
		}
		generated := 0
		for _, statement := range c.Module().Program().Statements {
			if fn, ok := statement.Expr.(*FunctionDef); ok && IsGeneratedName(fn.Name) {
				generated++
			}
		}
		return generated
	}
	const types = "use ard/json\n\nstruct A {\n  n: Int,\n}\n\nstruct B {\n  a: A,\n}\n\nstruct C {\n  n: Int,\n}\n\n"
	if got := count(types + "fn main(b: B) Str {\n  \"none\"\n}\n"); got != 0 {
		t.Errorf("with no call, %d functions were written", got)
	}
	if got := count(types + "fn main(b: B) Str {\n  json::encode(b) + json::encode([b])\n}\n"); got != 3 {
		t.Errorf("for a struct of a struct, written alone and in a list, %d functions were written, want 3", got)
	}
	if got := count(types + "fn main(b: B, text: Str) Bool {\n  json::encode(b) == text or json::decode<B>(text).is_ok()\n}\n"); got != 4 {
		t.Errorf("written and read, %d functions were written, want 4", got)
	}
}
