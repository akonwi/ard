package gotarget

import "testing"

func TestUnnameableGoMatchJoin(t *testing.T) {
	checkUnnameableGoProgram(t, `fn main() {
  let _ = match true {
    true => ffi::Value
    false => ffi::Value
  }
  let joined = match false {
    true => ffi::Value
    false => {
      let v = try ffi::ResultMake() -> e { panic(e) }
      v
    }
  }
  if joined.N != 3 { panic("wrong arm result") }
  let lazy = match true {
    true => ffi::Value
    false => {
      panic("unchosen arm ran")
    }
  }
  if lazy.N != 3 { panic("wrong arm result") }
}`, "")
}

func TestUnnameableGoMatchJoinWithoutTypeWitness(t *testing.T) {
	checkUnnameableGoProgram(t, `fn main() {
  let v = ffi::Value
  let _ = match true {
    true => v
    false => v
  }
}`, "Go cannot name the unexported type `ffi::hidden` in the result of a match")
}

func TestUnnameableGoConditionalMatchJoin(t *testing.T) {
	checkUnnameableGoProgram(t, `fn main() {
  let _ = match {
    true => ffi::Value
    _ => ffi::Value
  }
}`, "Go cannot name the unexported type `ffi::hidden` in the result of a match")
}

func TestUnnameableGoMatchWithNestedNever(t *testing.T) {
	checkUnnameableGoProgram(t, `fn main() {
  let value = match true {
    true => ffi::Value
    false => match false {
      true => panic("nested true")
      false => panic("nested false")
    }
  }
  if value.N != 3 { panic("wrong arm result") }
}`, "")
}

func TestUnnameableGoMatchWithGenericTypeWitness(t *testing.T) {
	checkUnnameableGoProgram(t, `fn main() {
  let value = match true {
    true => ffi::GenericVal()
    false => ffi::G1
  }
  if value.Inner.N != 3 { panic("wrong generic payload") }
}`, "")
}
