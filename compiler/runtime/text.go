package runtime

import (
	"math"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Numbers as text, and text as numbers: `T::parse`, `T::format`, and
// padding. Each engine gives the same answers; the native runtime's are in
// ard_rt.c.

type integer interface {
	Signed | Unsigned
}

type float interface {
	~float32 | ~float64
}

// ParseInt reads an integer written in a base from 2 to 36, or gives
// nothing: for text that is not one, a number that does not fit the type,
// or a base outside that range. A signed type takes a leading `+` or `-`.
// There is no prefix for the base and nothing else may surround the digits.
func ParseInt[T integer](text string, base int, bits int, signed bool) *T {
	if base < 2 || base > 36 || strings.ContainsRune(text, '_') {
		return nil
	}
	if signed {
		value, err := strconv.ParseInt(text, base, bits)
		if err != nil {
			return nil
		}
		return Some(T(value))
	}
	value, err := strconv.ParseUint(text, base, bits)
	if err != nil {
		return nil
	}
	return Some(T(value))
}

// ParseFloat reads a number written in decimal, with or without an
// exponent, or gives nothing for text that is not one or a number too large
// for the type.
func ParseFloat[T float](text string, bits int) *T {
	if text == "" || strings.ContainsAny(text, "_xXpP(") {
		// Go also reads hexadecimal floats and digits grouped with
		// underscores, which the other engines do not.
		return nil
	}
	value, err := strconv.ParseFloat(text, bits)
	if err != nil {
		return nil
	}
	return Some(T(value))
}

// FormatInt writes an integer in a base from 2 to 36, with the letters in
// lower case.
func FormatInt[T integer](value T, base int, signed bool) string {
	if base < 2 || base > 36 {
		panic("a number is written in a base from 2 to 36")
	}
	if signed {
		return strconv.FormatInt(int64(value), base)
	}
	return strconv.FormatUint(uint64(value), base)
}

// FloatText writes a float with the fewest digits that read back as the same
// number of its width. It is written out in full from a hundred-thousandth
// up to a thousand million million million, and with an exponent beyond
// those, where the digits would be mostly zeros.
func FloatText[T float](value T, bits int) string {
	wide := float64(value)
	switch {
	case math.IsNaN(wide):
		return "NaN"
	case math.IsInf(wide, 1):
		return "+Inf"
	case math.IsInf(wide, -1):
		return "-Inf"
	}
	if size := math.Abs(wide); size != 0 && (size < 1e-4 || size >= 1e21) {
		return strconv.FormatFloat(wide, 'e', -1, bits)
	}
	return strconv.FormatFloat(wide, 'f', -1, bits)
}

// FormatFloat writes a number with a set count of digits after the point.
func FormatFloat[T float](value T, digits int) string {
	if digits < 0 {
		panic("a number cannot be written with fewer than no digits after the point")
	}
	wide := float64(value)
	switch {
	case math.IsNaN(wide):
		return "NaN"
	case math.IsInf(wide, 1):
		return "+Inf"
	case math.IsInf(wide, -1):
		return "-Inf"
	}
	return strconv.FormatFloat(wide, 'f', digits, 64)
}

// Pad makes a string at least width characters long by putting fill before
// it, or after it. The fill is repeated, and cut short where it would go
// past the width. A string that is long enough already, and an empty fill,
// leave the string as it is.
func Pad(text string, width int, fill string, after bool) string {
	missing := width - utf8.RuneCountInString(text)
	if missing <= 0 || fill == "" {
		return text
	}
	var padding strings.Builder
	for missing > 0 {
		for _, r := range fill {
			if missing == 0 {
				break
			}
			padding.WriteRune(r)
			missing--
		}
	}
	if after {
		return text + padding.String()
	}
	return padding.String() + text
}
