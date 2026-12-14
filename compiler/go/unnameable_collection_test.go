package gotarget

import "testing"

func TestUnnameableGoCollection(t *testing.T) {
	t.Run("struct field", func(t *testing.T) {
		checkUnnameableGoProgram(t, `fn main() {
    let box = ffi::Box{Inner: ffi::Value}
    if box.Inner.N != 3 { panic("wrong field") }
  }`, "")
	})
	t.Run("list element", func(t *testing.T) {
		checkUnnameableGoProgram(t, `fn main() { let _ = [ffi::Value] }`, "")
	})
	t.Run("tuple element", func(t *testing.T) {
		checkUnnameableGoProgram(t, `fn main() { let _ = (ffi::Value, 1) }`, "")
	})
}

func TestUnnameableGoCollectionSequencing(t *testing.T) {
	checkUnnameableGoProgram(t, `
fn change() Int!Str {
  ffi::Value.N =+ 1
  Result::ok(ffi::Value.N)
}

fn main() {
  let xs = [ffi::Value, (try ffi::Advance() -> e { panic(e) })]
  if ffi::Count(xs) != 2 { panic("wrong list type or length") }
  mut total = 0
  for x in xs { total = total * 10 + x.N }
  if total != 34 { panic("wrong list order") }

  let pair = (ffi::Value, try change() -> e { panic(e) }, Byte::from(9))
  let a, n, byte = pair
  if a.N != 4 or n != 5 or byte != Byte::from(9) { panic("wrong tuple values") }
}`, "")
}

func TestUnnameableGoEmptyListLiteral(t *testing.T) {
	checkUnnameableGoProgram(t, `fn main() { let _ = ffi::Count([]) }`,
		"Go cannot name the unexported type `ffi::hidden` in this list literal")
}

func TestUnnameableGoContextualListPanic(t *testing.T) {
	checkUnnameableGoProgram(t, `fn main() { let _ = ffi::Count([ffi::Value, panic("x")]) }`,
		"Go cannot name the unexported type `ffi::hidden` for a non-returning list element")
}

func TestUnnameableGoContextualNeverCollection(t *testing.T) {
	for _, tc := range []struct{ name, src, element string }{
		{"list expect", `fn main() { let _ = ffi::Count([ffi::Value, Result::err("x").expect("y")]) }`, "list"},
		{"list maybe expect", `fn main() { let _ = ffi::Count([ffi::Value, Maybe::new().expect("y")]) }`, "list"},
		{"tuple assignment", `fn main() {
  mut pair = (ffi::Value, ffi::Value)
  pair = (ffi::Value, panic("x"))
}`, "tuple"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkUnnameableGoProgram(t, tc.src,
				"Go cannot name the unexported type `ffi::hidden` for a non-returning "+tc.element+" element")
		})
	}
}
