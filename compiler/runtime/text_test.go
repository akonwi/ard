package runtime

import "testing"

// or is what a value that may be absent holds, or a fallback.
func or[T any](m *T, fallback T) T {
	if m != nil {
		return *m
	}
	return fallback
}

func TestParseInt(t *testing.T) {
	tests := []struct {
		text string
		base int
		want int64
		ok   bool
	}{
		{"42", 10, 42, true}, {"-42", 10, -42, true}, {"+7", 10, 7, true}, {"ff", 16, 255, true}, {"FF", 16, 255, true},
		{"101", 2, 5, true}, {"z", 36, 35, true}, {"", 10, 0, false}, {" 1", 10, 0, false}, {"1 ", 10, 0, false},
		{"0x1f", 16, 0, false}, {"1_000", 10, 0, false}, {"12", 2, 0, false}, {"9", 1, 0, false}, {"9", 37, 0, false},
		{"9223372036854775807", 10, 9223372036854775807, true}, {"9223372036854775808", 10, 0, false}, {"1.5", 10, 0, false},
	}
	for _, tt := range tests {
		got := ParseInt[int](tt.text, tt.base, 64, true)
		if (got != nil) != tt.ok || (tt.ok && int64(or(got, 0)) != tt.want) {
			t.Errorf("ParseInt(%q, %d) = %v, want %d (found: %v)", tt.text, tt.base, got, tt.want, tt.ok)
		}
	}
	if got := ParseInt[uint8]("255", 10, 8, false); or(got, 0) != 255 {
		t.Errorf("a Byte's largest value was not read: %v", got)
	}
	for _, text := range []string{"256", "-1", "+1"} {
		if got := ParseInt[uint8](text, 10, 8, false); got != nil {
			t.Errorf("ParseInt[uint8](%q) = %v, want nothing", text, got)
		}
	}
	if got := ParseInt[int8]("-128", 10, 8, true); or(got, 0) != -128 {
		t.Errorf("an Int8's smallest value was not read: %v", got)
	}
}

func TestParseFloat(t *testing.T) {
	for text, want := range map[string]float64{"1.5": 1.5, "-0.25": -0.25, "3": 3, "1e3": 1000, "2.5E-1": 0.25, ".5": 0.5} {
		if got := ParseFloat[float64](text, 64); got == nil || or(got, 0) != want {
			t.Errorf("ParseFloat(%q) = %v, want %v", text, got, want)
		}
	}
	for _, text := range []string{"", "abc", "1.5x", " 1.5", "1.5 ", "0x1p3", "1_0", "1e400", "nan(1)"} {
		if got := ParseFloat[float64](text, 64); got != nil {
			t.Errorf("ParseFloat(%q) = %v, want nothing", text, got)
		}
	}
	if got := ParseFloat[float32]("1e39", 32); got != nil {
		t.Errorf("a number too large for a Float32 was read: %v", got)
	}
}

func TestFormat(t *testing.T) {
	if got := FormatInt(255, 16, true); got != "ff" {
		t.Errorf("FormatInt(255, 16) = %q", got)
	}
	if got := FormatInt(-5, 2, true); got != "-101" {
		t.Errorf("FormatInt(-5, 2) = %q", got)
	}
	if got := FormatInt(uint64(18446744073709551615), 16, false); got != "ffffffffffffffff" {
		t.Errorf("FormatInt of the largest Uint64 = %q", got)
	}
	for value, want := range map[float64]string{0.75: "0.750", 2: "2.000", -1.0005: "-1.000", 1234.5678: "1234.568"} {
		if got := FormatFloat(value, 3); got != want {
			t.Errorf("FormatFloat(%v, 3) = %q, want %q", value, got, want)
		}
	}
	if got := FormatFloat(2.5, 0); got != "2" {
		t.Errorf("FormatFloat(2.5, 0) = %q", got)
	}
}

func TestPad(t *testing.T) {
	tests := []struct {
		text  string
		width int
		fill  string
		after bool
		want  string
	}{
		{"ff", 8, "0", false, "000000ff"}, {"name", 8, " ", true, "name    "}, {"long enough", 4, "0", false, "long enough"},
		{"a", 6, "xy", false, "xyxyxa"}, {"a", 6, "xy", true, "axyxyx"}, {"é", 3, "·", false, "··é"}, {"a", 5, "", false, "a"},
	}
	for _, tt := range tests {
		if got := Pad(tt.text, tt.width, tt.fill, tt.after); got != tt.want {
			t.Errorf("Pad(%q, %d, %q, %v) = %q, want %q", tt.text, tt.width, tt.fill, tt.after, got, tt.want)
		}
	}
}

func TestFloatText(t *testing.T) {
	for value, want := range map[float64]string{
		2.5: "2.5", 100: "100", 0.001: "0.001", -0.1: "-0.1", 1.0 / 3.0: "0.3333333333333333",
		1000000: "1000000", 123456789: "123456789", 12345678901234567890: "12345678901234567000",
		1e20: "100000000000000000000", 1e21: "1e+21", 1.5e21: "1.5e+21",
		0.0001: "0.0001", 0.00001: "1e-05", 0: "0",
	} {
		if got := FloatText(value, 64); got != want {
			t.Errorf("FloatText(%v) = %q, want %q", value, got, want)
		}
	}
	if got := FloatText(float32(0.1), 32); got != "0.1" {
		t.Errorf("a Float32 tenth is %q", got)
	}
}
