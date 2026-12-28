package checker_test

import "testing"

func TestGoGenericTypesTakeFunctionTypeArguments(t *testing.T) {
	run(t, []test{
		{
			name: "annotation and literal",
			input: `use go:sync/atomic
fn hold(p: atomic::Pointer<fn(Int32)>) {}

fn main() {
  let p = atomic::Pointer<fn(Int32) Bool>{}
}`,
		},
	})
}
