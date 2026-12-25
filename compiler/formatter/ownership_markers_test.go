package formatter

import "testing"

func TestFormatOwnershipMarkers(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{
			name:  "own parameter",
			input: "fn keep(own   xs: [Int], n: Int) {}\n",
			want:  "fn keep(own xs: [Int], n: Int) {}\n",
		},
		{
			name:  "own parameter of an anonymous function",
			input: "let keep = fn(own   xs: [Int]) {}\n",
			want:  "let keep = fn(own xs: [Int]) {}\n",
		},
		{
			name:  "own parameter of a trait method",
			input: "trait Sink {\n  fn put(own   xs: [Int])\n}\n",
			want:  "trait Sink {\n  fn put(own xs: [Int])\n}\n",
		},
		{
			name:  "own parameter of a function type",
			input: "type Keep = fn(own   [Int], Int) Int\n",
			want:  "type Keep = fn(own [Int], Int) Int\n",
		},
		{
			name:  "own parameter of a function-typed parameter",
			input: "fn each(xs: [Int], f: fn(own   [Int])) {}\n",
			want:  "fn each(xs: [Int], f: fn(own [Int])) {}\n",
		},
		{
			name:  "move argument",
			input: "fn main() {\n  keep(move   xs, n)\n}\n",
			want:  "fn main() {\n  keep(move xs, n)\n}\n",
		},
		{
			name:  "named move argument",
			input: "fn main() {\n  keep(items:   move xs)\n}\n",
			want:  "fn main() {\n  keep(items: move xs)\n}\n",
		},
		{
			name:  "move argument of a method call",
			input: "fn main() {\n  bag.keep(move   xs)\n}\n",
			want:  "fn main() {\n  bag.keep(move xs)\n}\n",
		},
		{
			name:  "bindings named own and move",
			input: "fn keep(own: Int, move: Int) {\n  keep(own, move)\n}\n",
			want:  "fn keep(own: Int, move: Int) {\n  keep(own, move)\n}\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Format([]byte(tt.input), "test.ard")
			if err != nil {
				t.Fatalf("format failed: %v", err)
			}
			if string(got) != tt.want {
				t.Fatalf("got:\n%s\nwant:\n%s", got, tt.want)
			}
		})
	}
}
