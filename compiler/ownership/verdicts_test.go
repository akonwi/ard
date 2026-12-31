package ownership

import "testing"

// The verdict table, for the holder kinds a loan alone decides (the copies
// of a pointer depend on the binding that holds them): each holder against
// each access.
func TestVerdictTable(t *testing.T) {
	accesses := []struct {
		name string
		how  access
	}{
		{"read", accessRead}, {"change", accessChange}, {"hand on", accessHandOn},
		{"through", accessThrough}, {"elements", accessElements},
	}
	const (
		u = unaffected
		c = copiesInstead
		r = refused
	)
	tests := []struct {
		name string
		key  loan
		kind holderKind
		want [5]verdict
	}{
		// `let e = s[0]` for a slice `s`: copied when the list changes in
		// any way, a push or an element replaced through another slice,
		// which may be the element `e` reads in place.
		{"a copying reader of an element of a slice", loan{copies: true, view: true}, kindCopyingReader, [5]verdict{u, c, c, c, c}},
		{"a copying reader of an element", loan{copies: true}, kindCopyingReader, [5]verdict{u, c, c, c, c}},
		{"a copying reader of an element of a slice of an element", loan{copies: true, view: true, element: true}, kindCopyingReader, [5]verdict{u, c, c, c, c}},
		{"a slice", loan{view: true}, kindView, [5]verdict{u, r, r, r, u}},
		{"a slice of an element", loan{view: true, element: true}, kindElementView, [5]verdict{u, r, r, r, r}},
		{"a borrow for writing", loan{mutable: true}, kindWriter, [5]verdict{r, r, r, r, r}},
		{"a borrow for writing of a slice", loan{mutable: true, view: true}, kindWriter, [5]verdict{r, r, r, r, r}},
		{"a reader", loan{}, kindReader, [5]verdict{u, r, r, r, r}},
	}
	b := &borrowCheck{}
	for _, tt := range tests {
		if got := b.kindOf(0, tt.key); got != tt.kind {
			t.Errorf("%s: kind %d, want %d", tt.name, got, tt.kind)
			continue
		}
		for i, a := range accesses {
			if got := verdictOf(tt.kind, a.how); got != tt.want[i] {
				t.Errorf("%s against %s: verdict %d, want %d", tt.name, a.name, got, tt.want[i])
			}
		}
	}
}
