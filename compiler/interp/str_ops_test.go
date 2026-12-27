package interp_test

import (
	"context"
	"testing"

	"github.com/akonwi/ard/compiler/interp"
)

func TestStrOps(t *testing.T) {
	tests := []struct {
		name string
		body string
		want string
	}{
		{name: "case", body: `"Hello Ω".to_lower() + "|" + "Hello ω".to_upper()`, want: "hello ω|HELLO Ω"},
		{name: "split and join", body: `Str::join(Str::split("a,b,,c", ","), "-")`, want: "a-b--c"},
		{name: "repeat", body: `"ab".repeat(3)`, want: "ababab"},
		{name: "a prefix and a suffix", body: `"/main.ard".trim_prefix("/").trim_suffix(".ard")`, want: "main"},
		{name: "space off each end", body: `"[" + "  a  ".trim_start() + "][" + "  a  ".trim_end() + "]"`, want: "[a  ][  a]"},
		{name: "a place found", body: "match \"key=value\".index_of(\"=\") {\n    at => \"found {at}\",\n    _ => \"none\",\n  }", want: "found 3"},
		{name: "a place not found", body: "match \"key\".last_index_of(\"=\") {\n    at => \"found {at}\",\n    _ => \"none\",\n  }", want: "none"},
		{name: "a number read", body: "match Int::parse(\"ff\", base: 16) {\n    n => \"{n}\",\n    _ => \"none\",\n  }", want: "255"},
		{name: "not a number", body: "match Int::parse(\"x\") {\n    n => \"{n}\",\n    _ => \"none\",\n  }", want: "none"},
		{name: "a number written", body: `Int::format(255, base: 16) + " " + Float64::format(0.75, digits: 3)`, want: "ff 0.750"},
		{name: "padded", body: `"ff".pad_start(6, "0") + "|" + "a".pad_end(3, ".")`, want: "0000ff|a.."},
		{name: "text written into bytes", body: "let out: &mut [Byte] = &mut []\n  out.write(\"ab\")\n  out.write(\"cd\")\n  \"{out.size()} {out.at(3).or(0)}\"", want: "4 100"},
		{name: "strings in order", body: `"{"apple" < "banana"} {"app" <= "apple"} {"b" > "abc"} {"é" >= "z"} {"a" < "a"}"`, want: "true true true true false"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, err := interp.NewEngine().Compile("str.ard", "fn run() Str {\n  "+tt.body+"\n}\n")
			if err != nil {
				t.Fatal(err)
			}
			got, err := p.Call0[string](context.Background(), "run")
			if err != nil {
				t.Fatal(err)
			}
			if got != tt.want {
				t.Fatalf("run() = %q, want %q", got, tt.want)
			}
		})
	}
}
