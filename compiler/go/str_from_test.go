package gotarget

import "testing"

// #283: Str::from([Byte]) and Str::from([Rune]) build a Str, mirroring Go's
// string([]byte) / string([]rune). The byte form is unchecked.
func TestGoTargetStrFrom(t *testing.T) {
	cases := []struct {
		name  string
		input string
		want  string
	}{
		{
			name: "from bytes round-trips",
			input: `fn main() Bool {
  Str::from("hé".bytes()) == "hé"
}`,
			want: "true",
		},
		{
			name: "from runes round-trips",
			input: `fn main() Bool {
  Str::from("hé".runes()) == "hé"
}`,
			want: "true",
		},
		{
			name: "empty bytes build an empty string",
			input: `fn main() Bool {
  let empty: [Byte] = []
  Str::from(empty) == ""
}`,
			want: "true",
		},
		{
			name: "from a slice of bytes, which is only that part",
			input: `fn main() Str {
  let bytes = "hello wörld".bytes()
  Str::from(bytes.slice(start: 6, end: 12).expect("bounds")) + "|" + Str::from(bytes.slice(start: 5, end: 5).expect("bounds")) + "|" + Str::from(bytes.slice(end: 5).expect("bounds"))
}`,
			want: `"wörld||hello"`,
		},
		{
			name: "text from a slice does not change with the list",
			input: `fn main() Str {
  let bytes = &mut "abc".bytes()
  let text = Str::from(bytes.slice(end: 2).expect("bounds"))
  bytes.set(0, 'z')
  text
}`,
			want: `"ab"`,
		},
		{
			name: "from a slice of runes",
			input: `fn main() Str {
  let runes = "añb".runes()
  Str::from(runes.slice(start: 1).expect("bounds"))
}`,
			want: `"ñb"`,
		},
		{
			name: "invalid utf-8 bytes are carried through unchecked",
			input: `fn main() Int {
  let partial: &mut [Byte] = &mut []
  partial.push("é".bytes().at(0).expect("first byte"))
  Str::from(partial.*).size()
}`,
			want: "1",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			program := lowerParitySource(t, tc.input)
			if got := runGoTargetParityJSON(t, program); got != tc.want {
				t.Fatalf("got %s, want %s", got, tc.want)
			}
		})
	}
}
