package interp

import (
	"strings"
	"unicode"
)

// strOps lists the newer operations on strings, each known to the compiled
// program by its place here.
var strOps = []string{
	"to_lower", "to_upper", "split", "repeat", "trim_prefix", "trim_suffix",
	"trim_start", "trim_end", "index_of", "last_index_of", "join",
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
