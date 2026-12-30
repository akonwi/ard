package runtime

// StrAt returns the index-th rune in s without allocating []rune(s).
// It matches []rune(s) semantics for all inputs, including invalid UTF-8.
func StrAt(s string, index int) (rune, bool) {
	if index < 0 || index >= len(s) {
		return 0, false
	}
	i := 0
	for _, r := range s {
		if i == index {
			return r, true
		}
		i++
	}
	return 0, false
}
