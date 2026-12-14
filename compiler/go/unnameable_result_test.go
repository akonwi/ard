package gotarget

import "testing"

func TestUnnameableGoResult(t *testing.T) {
	checkUnnameableGoProgram(t, `fn main() { let _ = try ffi::ResultMake() -> e { panic(e) } }`, "")
}

func TestUnnameableGoMaybe(t *testing.T) {
	checkUnnameableGoProgram(t, `fn main() { let _ = ffi::MaybeMake() }`, "")
}

func TestUnnameableGoAdaptedReturnControlFlow(t *testing.T) {
	checkUnnameableGoProgram(t, `
fn result_failure() Int {
  let _ = try ffi::ResultFail() -> e { 7 }
  panic("Result failure did not take the catch branch")
}
fn maybe_failure() Int {
  let _ = try ffi::MaybeFail() -> _ { 8 }
  panic("Maybe failure did not take the catch branch")
}
fn main() {
  let r = try ffi::ResultMake() -> e { panic(e) }
  let m = try ffi::MaybeMake() -> _ { panic("missing") }
  if r.N != 3 { panic("incorrect Result payload") }
  if m.N != 3 { panic("incorrect Maybe payload") }
  if result_failure() != 7 { panic("incorrect Result catch") }
  if maybe_failure() != 8 { panic("incorrect Maybe catch") }
}
`, "")
}
