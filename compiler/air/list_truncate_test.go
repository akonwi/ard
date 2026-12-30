package air

import "testing"

// truncate's size may be left out. Either way the expression takes it as an
// Int: the size given, or 0, so a target sees what it saw when the size had
// to be given.
func TestLowerListTruncateTakesAnIntSize(t *testing.T) {
	program := lowerSource(t, `
		fn given(xs: &mut [Int], n: Int) { xs.truncate(to: n) }
		fn left_out(xs: &mut [Int]) { xs.truncate() }
		fn maybe(xs: &mut [Int], n: Int?) { xs.truncate(to: n) }
	`)
	sizeOf := func(name string) Expr {
		t.Helper()
		for _, fn := range program.Functions {
			if fn.Name != name {
				continue
			}
			for _, stmt := range fn.Body.Stmts {
				if stmt.Expr != nil && stmt.Expr.Kind == ExprListTruncate {
					return stmt.Expr.Args[0]
				}
			}
			if fn.Body.Result != nil && fn.Body.Result.Kind == ExprListTruncate {
				return fn.Body.Result.Args[0]
			}
			t.Fatalf("%s has no truncate", name)
		}
		t.Fatalf("missing lowered function %q", name)
		return Expr{}
	}
	intType := func(e Expr) bool {
		return int(e.Type) > 0 && program.Types[e.Type-1].Kind == TypeInt
	}
	if size := sizeOf("given"); size.Kind != ExprLoadLocal || !intType(size) {
		t.Fatalf("given size = %#v, want the Int parameter itself", size)
	}
	if size := sizeOf("left_out"); size.Kind != ExprConstInt || !intType(size) {
		t.Fatalf("left out size = %#v, want the Int 0", size)
	} else if p, ok := size.Payload.(*TextExprPayload); !ok || p.Value != "0" {
		t.Fatalf("left out size = %#v, want 0", size.Payload)
	}
	if size := sizeOf("maybe"); size.Kind != ExprMaybeOr || !intType(size) {
		t.Fatalf("nullable size = %#v, want the size or 0", size)
	}
}
