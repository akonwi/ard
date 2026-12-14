package gotarget

import "testing"

func TestUnnameableGoFunctionSignature(t *testing.T) {
	for _, tc := range []struct{ name, source string }{
		{"closure", `fn main() { let _ = fn() { ffi::Value } }`},
		{"contextual closure", `fn main() { let _ = ffi::Use(fn(v) { v }) }`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkUnnameableGoProgram(t, tc.source, "Go cannot name the unexported type `ffi::hidden` in an Ard function signature")
		})
	}
}

func TestUnnameableGoNamedReturn(t *testing.T) {
	checkUnnameableGoProgram(t, `fn value() ffi::hidden { ffi::Value }
fn main() {}`, "Unrecognized type: ffi::hidden")
}
