package interp_test

import (
	"context"
	"testing"

	"github.com/akonwi/ard/compiler/interp"
)

func TestMath(t *testing.T) {
	tests := []struct {
		name string
		body string
		want int
	}{
		{name: "the larger and the smaller", body: "math::max(3, 7) * 10 + math::min(3, 7)", want: 73},
		{name: "without the sign", body: "math::abs(-4) * 10 + math::abs(4)", want: 44},
		{name: "a square root", body: "match math::sqrt(81.0) == 9.0 {\n    true => 1,\n    false => 0,\n  }", want: 1},
		{name: "a power", body: "match math::pow(2.0, 10.0) == 1024.0 {\n    true => 1,\n    false => 0,\n  }", want: 1},
		{name: "rounding", body: "match math::round(2.5) == 3.0 and math::floor(2.7) == 2.0 and math::ceil(2.2) == 3.0 and math::trunc(-2.9) == -2.0 {\n    true => 1,\n    false => 0,\n  }", want: 1},
		{name: "floats compared", body: "match math::max(1.5, 2.5) == 2.5 and math::min(1.5, 2.5) == 1.5 and math::abs(-2.0) == 2.0 {\n    true => 1,\n    false => 0,\n  }", want: 1},
		{name: "what is no number", body: "match math::is_nan(math::sqrt(-1.0)) and math::is_inf(math::inf) {\n    true => 1,\n    false => 0,\n  }", want: 1},
		{name: "a limit", body: "Int::max - 9223372036854775800", want: 7},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, err := interp.NewEngine().Compile("math.ard", "use ard/math\n\nfn run() Int {\n  "+tt.body+"\n}\n")
			if err != nil {
				t.Fatal(err)
			}
			got, err := p.Call0[int](context.Background(), "run")
			if err != nil {
				t.Fatal(err)
			}
			if got != tt.want {
				t.Fatalf("run() = %d, want %d", got, tt.want)
			}
		})
	}
}
