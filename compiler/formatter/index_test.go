package formatter

import "testing"

func TestFormatIndexAccess(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{
			name:  "a read and a write",
			input: "fn f(xs: &mut [Int], i: Int) {\n  xs[ i ] = xs[i+1] * 2\n}\n",
			want:  "fn f(xs: &mut [Int], i: Int) {\n  xs[i] = xs[i + 1] * 2\n}\n",
		},
		{
			name:  "in a row and before a method",
			input: "fn f(grid: [[Int]]) Str {\n  grid[0][1].to_str()\n}\n",
			want:  "fn f(grid: [[Int]]) Str {\n  grid[0][1].to_str()\n}\n",
		},
		{
			name:  "an index that a module gives",
			input: "use ard/math\n\nfn f(xs: [Int]) Int {\n  xs[math::max(0, 1)]\n}\n",
			want:  "use ard/math\n\nfn f(xs: [Int]) Int {\n  xs[math::max(0, 1)]\n}\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			first, err := Format([]byte(tt.input), "test.ard")
			if err != nil {
				t.Fatalf("format: %v", err)
			}
			if string(first) != tt.want {
				t.Fatalf("got:\n%s\nwant:\n%s", first, tt.want)
			}
			second, err := Format(first, "test.ard")
			if err != nil {
				t.Fatalf("second format: %v", err)
			}
			if string(second) != string(first) {
				t.Fatalf("not idempotent:\n%s\nthen:\n%s", first, second)
			}
		})
	}
}
