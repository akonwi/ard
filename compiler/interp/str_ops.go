package interp

import (
	"strings"
	"unicode"

	"github.com/akonwi/ard/compiler/air"
	ardrt "github.com/akonwi/ard/compiler/runtime"
)

// strOps lists the newer operations on strings, each known to the compiled
// program by its place here.
var strOps = []string{
	"to_lower", "to_upper", "split", "repeat", "trim_prefix", "trim_suffix",
	"trim_start", "trim_end", "index_of", "last_index_of", "join",
	"pad_start", "pad_end", "parse", "format",
}

var strOpIndex = func() map[string]int {
	index := make(map[string]int, len(strOps))
	for i, name := range strOps {
		index[name] = i
	}
	return index
}()

// strOp performs an operation whose result is a string.
func strOp(name, s string, arg Value) string {
	switch name {
	case "to_lower":
		return strings.ToLower(s)
	case "to_upper":
		return strings.ToUpper(s)
	case "repeat":
		if arg.Num < 0 {
			panic("a string cannot be repeated a negative number of times")
		}
		return strings.Repeat(s, int(arg.Num))
	case "trim_prefix":
		return strings.TrimPrefix(s, arg.Str)
	case "trim_suffix":
		return strings.TrimSuffix(s, arg.Str)
	case "trim_start":
		return strings.TrimLeftFunc(s, unicode.IsSpace)
	}
	return strings.TrimRightFunc(s, unicode.IsSpace)
}

// A number's shape, as an instruction carries it: how many bits, then
// whether it has a sign, then whether it is a float.
const (
	shapeSigned = 1 << 8
	shapeFloat  = 1 << 9
)

// numberShape describes a number type for an instruction that reads or
// writes one as text.
func (c *funcCompiler) numberShape(tid air.TypeID) int32 {
	ti, ok := c.typeInfo(tid)
	if !ok {
		return 64 | shapeSigned
	}
	switch ti.Kind {
	case air.TypeFloat64:
		return 64 | shapeFloat
	case air.TypeByte:
		return 8
	case air.TypeScalar:
		switch ti.Name {
		case "Float32":
			return 32 | shapeFloat
		case "Int8":
			return 8 | shapeSigned
		case "Int16":
			return 16 | shapeSigned
		case "Int32":
			return 32 | shapeSigned
		case "Uint8":
			return 8
		case "Uint16":
			return 16
		case "Uint32":
			return 32
		case "Uint", "Uint64", "Uintptr":
			return 64
		}
	}
	return 64 | shapeSigned
}

// parseNumber reads a number of the given shape from text.
func parseNumber(text string, base int, shape int32) (Value, bool) {
	bits := int(shape & 0xff)
	switch {
	case shape&shapeFloat != 0:
		found := ardrt.ParseFloat[float64](text, bits)
		return FloatVal(ardrt.ValueOrZero(found)), found != nil
	case shape&shapeSigned != 0:
		found := ardrt.ParseInt[int64](text, base, bits, true)
		return IntVal(ardrt.ValueOrZero(found)), found != nil
	}
	found := ardrt.ParseInt[uint64](text, base, bits, false)
	return IntVal(int64(ardrt.ValueOrZero(found))), found != nil
}

// formatNumber writes a number of the given shape in a base, or a float
// with a count of digits after the point.
func formatNumber(value Value, param int, shape int32) string {
	switch {
	case shape&shapeFloat != 0:
		return ardrt.FormatFloat(value.Float(), param)
	case shape&shapeSigned != 0:
		return ardrt.FormatInt(value.Num, param, true)
	}
	return ardrt.FormatInt(uint64(value.Num), param, false)
}

// padText pads a string as every target does.
func padText(text string, width int, fill string, after bool) string {
	return ardrt.Pad(text, width, fill, after)
}
