package runtime

import (
	"reflect"
	"testing"
	"unsafe"
)

type copyPoint struct {
	X, Y int
}

type copyPath struct {
	Name   string
	Points []copyPoint
	Tags   map[string][]int
	First  *copyPoint
	hidden []int
}

type copyTree struct {
	Label    string
	Children []copyTree
}

type copyNode struct {
	Value int
	Next  *copyNode
}

type copyUnion interface{ isCopyUnion() }

type copyBag struct{ Items []int }

func (copyBag) isCopyUnion() {}

func TestCopyEqualsItsSource(t *testing.T) {
	events := make(chan int, 1)
	tests := []struct {
		name  string
		value any
		copy  any
	}{
		{name: "integer", value: 7, copy: Copy(7)},
		{name: "string", value: "text", copy: Copy("text")},
		{name: "nil list", value: []int(nil), copy: Copy([]int(nil))},
		{name: "list", value: []int{1, 2}, copy: Copy([]int{1, 2})},
		{name: "nested list", value: [][]int{{1}, {2, 3}}, copy: Copy([][]int{{1}, {2, 3}})},
		{name: "fixed array", value: [2][]int{{1}, {2}}, copy: Copy([2][]int{{1}, {2}})},
		{name: "nil map", value: map[string]int(nil), copy: Copy(map[string]int(nil))},
		{name: "map", value: map[string][]int{"a": {1}}, copy: Copy(map[string][]int{"a": {1}})},
		{name: "struct", value: copyPoint{1, 2}, copy: Copy(copyPoint{1, 2})},
		{name: "some", value: Some([]int{1}), copy: Copy(Some([]int{1}))},
		{name: "none", value: (*[]int)(nil), copy: Copy((*[]int)(nil))},
		{name: "ok", value: Ok[[]int, string]([]int{1}), copy: Copy(Ok[[]int, string]([]int{1}))},
		{name: "err", value: Err[[]int, string]("no"), copy: Copy(Err[[]int, string]("no"))},
		{name: "tuple", value: struct {
			T0 int
			T1 []int
		}{1, []int{2}}, copy: Copy(struct {
			T0 int
			T1 []int
		}{1, []int{2}})},
		{name: "channel", value: events, copy: Copy(events)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if !reflect.DeepEqual(tt.value, tt.copy) {
				t.Fatalf("copy = %#v, want %#v", tt.copy, tt.value)
			}
		})
	}
}

func TestCopySharesNoStorage(t *testing.T) {
	t.Run("list", func(t *testing.T) {
		source := []int{1, 2}
		copied := Copy(source)
		source[0] = 9
		if copied[0] != 1 {
			t.Fatalf("copy changed with its source: %v", copied)
		}
	})

	t.Run("nested list", func(t *testing.T) {
		source := [][]int{{1}, {2}}
		copied := Copy(source)
		source[0][0] = 9
		if copied[0][0] != 1 {
			t.Fatalf("copy changed with its source: %v", copied)
		}
	})

	t.Run("map and its values", func(t *testing.T) {
		source := map[string][]int{"a": {1}}
		copied := Copy(source)
		source["a"][0] = 9
		source["b"] = []int{2}
		if copied["a"][0] != 1 || len(copied) != 1 {
			t.Fatalf("copy changed with its source: %v", copied)
		}
	})

	t.Run("struct fields, exported or not", func(t *testing.T) {
		source := copyPath{
			Name:   "p",
			Points: []copyPoint{{1, 2}},
			Tags:   map[string][]int{"t": {1}},
			First:  Some(copyPoint{3, 4}),
			hidden: []int{5},
		}
		copied := Copy(source)
		source.Points[0].X = 9
		source.Tags["t"][0] = 9
		source.hidden[0] = 9
		*source.First = copyPoint{9, 9}
		if copied.Points[0].X != 1 || copied.Tags["t"][0] != 1 || copied.hidden[0] != 5 || copied.First.X != 3 {
			t.Fatalf("copy changed with its source: %#v", copied)
		}
	})

	t.Run("struct that contains itself through a list", func(t *testing.T) {
		source := copyTree{Label: "root", Children: []copyTree{{Label: "leaf"}}}
		copied := Copy(source)
		source.Children[0].Label = "changed"
		if copied.Children[0].Label != "leaf" {
			t.Fatalf("copy changed with its source: %#v", copied)
		}
	})

	t.Run("struct that contains itself through a pointer", func(t *testing.T) {
		source := copyNode{Value: 1, Next: &copyNode{Value: 2}}
		copied := Copy(source)
		source.Next.Value = 9
		if copied.Next == source.Next || copied.Next.Value != 2 {
			t.Fatalf("copy changed with its source: %#v", copied.Next)
		}
	})

	t.Run("union member", func(t *testing.T) {
		var source copyUnion = copyBag{Items: []int{1}}
		copied := Copy(source)
		source.(copyBag).Items[0] = 9
		if copied.(copyBag).Items[0] != 1 {
			t.Fatalf("copy changed with its source: %#v", copied)
		}
	})

	t.Run("result value", func(t *testing.T) {
		source := Ok[[]int, string]([]int{1})
		copied := Copy(source)
		source.Value[0] = 9
		if copied.Value[0] != 1 {
			t.Fatalf("copy changed with its source: %#v", copied)
		}
	})

	t.Run("a channel stays the same channel", func(t *testing.T) {
		source := struct {
			Events chan int
			Seen   []int
		}{Events: make(chan int, 1), Seen: []int{1}}
		copied := Copy(source)
		if copied.Events != source.Events {
			t.Fatal("copy has a different channel")
		}
	})
}

// copyBanked stands for a union whose members share slot banks: it holds
// its list behind an unsafe.Pointer, which reflection cannot follow, and
// copies itself.
type copyBanked struct {
	ArdTag  uint32
	ArdPtrs [1]unsafe.Pointer
}

func bankedOf(items []int) copyBanked {
	return copyBanked{ArdTag: 1, ArdPtrs: [1]unsafe.Pointer{unsafe.Pointer(&items)}}
}

func (b copyBanked) items() []int { return *(*[]int)(b.ArdPtrs[0]) }

func (b copyBanked) ArdCopy() any { return bankedOf(Copy(b.items())) }

func TestCopyAsksAValueThatCopiesItself(t *testing.T) {
	source := []int{1, 2}
	banked := bankedOf(source)
	held := struct {
		Value copyBanked
		All   []copyBanked
	}{banked, []copyBanked{banked}}
	copied := Copy(banked)
	heldCopy := Copy(held)
	source[0] = 9
	if copied.items()[0] != 1 || heldCopy.Value.items()[0] != 1 || heldCopy.All[0].items()[0] != 1 {
		t.Fatalf("copy changed with its source: %v %v %v", copied.items(), heldCopy.Value.items(), heldCopy.All[0].items())
	}
}
