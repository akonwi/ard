package native

import "testing"

func TestHoldsPointers(t *testing.T) {
	t.Parallel()
	i64 := &Type{Kind: KindI64}
	f64 := &Type{Kind: KindF64}
	u8 := &Type{Kind: KindU8}
	ptr := &Type{Kind: KindPtr}
	str := &Type{Kind: KindStruct, Name: "ard_str", Fields: []Field{{"ptr", ptr}, {"len", i64}}}
	point := &Type{Kind: KindStruct, Name: "point", Fields: []Field{{"x", f64}, {"y", f64}}}
	maybeInt := &Type{Kind: KindStruct, Name: "maybe_int", Fields: []Field{{"some", u8}, {"value", i64}}}

	tests := []struct {
		name string
		typ  *Type
		want bool
	}{
		{name: "integer", typ: i64, want: false},
		{name: "float", typ: f64, want: false},
		{name: "pointer", typ: ptr, want: true},
		{name: "struct of scalars", typ: point, want: false},
		{name: "struct with a pointer field", typ: str, want: true},
		{name: "struct nesting a scalar struct", typ: &Type{Kind: KindStruct, Name: "line", Fields: []Field{{"from", point}, {"to", point}}}, want: false},
		{name: "struct nesting a pointer struct", typ: &Type{Kind: KindStruct, Name: "named", Fields: []Field{{"at", point}, {"name", str}}}, want: true},
		{name: "optional scalar", typ: maybeInt, want: false},
		{name: "union of scalars", typ: &Type{Kind: KindUnion, Name: "number", Fields: []Field{{"i", i64}, {"f", f64}}}, want: false},
		{name: "union with a pointer variant", typ: &Type{Kind: KindUnion, Name: "value", Fields: []Field{{"i", i64}, {"s", str}}}, want: true},
		{name: "array of scalars", typ: &Type{Kind: KindArray, Name: "bytes4", Elem: u8, Len: 4}, want: false},
		{name: "array of pointers", typ: &Type{Kind: KindArray, Name: "ptrs4", Elem: ptr, Len: 4}, want: true},
		{name: "empty struct", typ: &Type{Kind: KindStruct, Name: "unit"}, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.typ.HoldsPointers(); got != tt.want {
				t.Fatalf("HoldsPointers() = %v, want %v", got, tt.want)
			}
		})
	}
}
