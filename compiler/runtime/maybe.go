package runtime

// Some returns a pointer holding a copy of value, representing a present Maybe.
// Optional Ard values lower directly to *T in Go (nil is none), so recursive
// structs stay finite and encoding/json handles null and omitzero natively.
func Some[T any](value T) *T {
	return &value
}

// MaybeFromGo adapts a Go (value, bool) return without naming T at the call site.
func MaybeFromGo[T any](value T, ok bool) *T {
	if !ok {
		return nil
	}
	return &value
}

// FromPtr copies a pointer-backed optional value so callers do not alias it.
func FromPtr[T any](value *T) *T {
	if value == nil {
		return nil
	}
	copied := *value
	return &copied
}

// ValueOrZero returns *value when non-nil and the zero value of T otherwise.
func ValueOrZero[T any](value *T) (zero T) {
	if value == nil {
		return zero
	}
	return *value
}

// MaybeEqual compares two optional values by value rather than pointer identity.
func MaybeEqual[T comparable](left, right *T) bool {
	if left == nil || right == nil {
		return left == right
	}
	return *left == *right
}
