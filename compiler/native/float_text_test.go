package native

import (
	"fmt"
	"math"
	"math/rand"
	"strconv"
	"strings"
	"testing"

	ardrt "github.com/akonwi/ard/compiler/runtime"
)

// TestFloatTextMatchesGo writes thousands of floats on the native target
// and checks each against what the Go target writes for it: the fewest
// digits that read back as the same number. Short decimal numbers take a
// path of their own in the runtime, and the numbers here sit on both sides
// of where it gives way to the general one.
func TestFloatTextMatchesGo(t *testing.T) {
	random := rand.New(rand.NewSource(11))
	var values []float64
	add := func(v float64) {
		if !math.IsNaN(v) && !math.IsInf(v, 0) {
			values = append(values, v, -v)
		}
	}
	for _, v := range []float64{0, 1, 0.1, 0.5, 1.5, 2.5, 100, 1200, 1e15, 1e14, 123456789012345, 999999999999999, 1125899906842624, 1125899906842623,
		0.0001, 0.00009999, 0.3, 0.1 + 0.2, 1.0 / 3, 2.0 / 3, 5e-324, math.MaxFloat64, 4.35, 0.285, 1.005, 8.41, 9007199254740993, 1e21, 1e20, 123456.789e3} {
		add(v)
	}
	for i := 0; i < 1500; i++ {
		// A few decimal digits, as most numbers a program writes are.
		digits := random.Intn(16) + 1
		whole := random.Int63n(int64(math.Pow10(digits)))
		add(float64(whole) / math.Pow10(random.Intn(18)))
		// Any bits at all.
		add(math.Float64frombits(random.Uint64()))
		// Sums that are close to a short decimal and are not one.
		add(float64(random.Intn(1000))/10 + float64(random.Intn(1000))/1000)
	}
	var source strings.Builder
	source.WriteString("use ard/io\n\nfn main() {\n  let values: [Float64] = [\n")
	for _, v := range values {
		// Written out in full, which a literal has to be, and which reads
		// back as the same number.
		text := strconv.FormatFloat(v, 'f', -1, 64)
		if !strings.Contains(text, ".") {
			text += ".0"
		}
		if !strings.HasPrefix(text, "-") {
			fmt.Fprintf(&source, "    %s,\n", text)
		} else {
			fmt.Fprintf(&source, "    0.0 - %s,\n", text[1:])
		}
	}
	source.WriteString("  ]\n  for v in values {\n    io::print(\"{v}\")\n  }\n}\n")
	lines := strings.Split(strings.TrimSpace(runNative(t, source.String())), "\n")
	if len(lines) != len(values) {
		t.Fatalf("%d lines for %d values", len(lines), len(values))
	}
	wrong := 0
	for i, v := range values {
		want := ardrt.FloatText(v, 64)
		if v == 0 {
			// `0.0 - 0.0` is nothing, with no sign.
			want = "0"
		}
		if lines[i] != want {
			wrong++
			if wrong <= 10 {
				t.Errorf("%s written as %s, want %s", strconv.FormatFloat(v, 'e', 17, 64), lines[i], want)
			}
		}
	}
	if wrong > 10 {
		t.Errorf("%d of %d values written differently", wrong, len(values))
	}
}
