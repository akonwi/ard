package air

import "testing"

func TestMaybeHoldsItself(t *testing.T) {
	// IDs are positions in this list, counted from one.
	const (
		intT TypeID = iota + 1
		node
		maybeNode
		listOfLeaf
		leaf
		maybeLeaf
		folder
		maybeEntry
		entry
		maybeFolder
		pair
		chain
		maybePair
		refToStep
		step
		maybeRef
	)
	types := []TypeInfo{
		{ID: intT, Kind: TypeInt},
		// struct Node { value: Int, next: Node? }
		{ID: node, Kind: TypeStruct, Fields: []FieldInfo{{Type: intT}, {Type: maybeNode}}},
		{ID: maybeNode, Kind: TypeMaybe, Elem: node},
		// struct Leaf { kids: [Leaf] }, and a Leaf? held by nothing
		{ID: listOfLeaf, Kind: TypeList, Elem: leaf},
		{ID: leaf, Kind: TypeStruct, Fields: []FieldInfo{{Type: listOfLeaf}}},
		{ID: maybeLeaf, Kind: TypeMaybe, Elem: leaf},
		// struct Folder { first: Entry? }, struct Entry { inside: Folder? }
		{ID: folder, Kind: TypeStruct, Fields: []FieldInfo{{Type: maybeEntry}}},
		{ID: maybeEntry, Kind: TypeMaybe, Elem: entry},
		{ID: entry, Kind: TypeStruct, Fields: []FieldInfo{{Type: maybeFolder}}},
		{ID: maybeFolder, Kind: TypeMaybe, Elem: folder},
		// struct Chain { rest: (Int, Chain)? }
		{ID: pair, Kind: TypeTuple, Elems: []TypeID{intT, chain}},
		{ID: chain, Kind: TypeStruct, Fields: []FieldInfo{{Type: maybePair}}},
		{ID: maybePair, Kind: TypeMaybe, Elem: pair},
		// struct Step { before: (&Step)? }
		{ID: refToStep, Kind: TypeReference, Elem: step},
		{ID: step, Kind: TypeStruct, Fields: []FieldInfo{{Type: maybeRef}}},
		{ID: maybeRef, Kind: TypeMaybe, Elem: refToStep},
	}
	info := func(id TypeID) *TypeInfo {
		if id <= 0 || int(id) > len(types) {
			return nil
		}
		return &types[id-1]
	}
	tests := []struct {
		name string
		elem TypeID
		want bool
	}{
		{"a number", intT, false},
		{"a struct with a field of its own nullable", node, true},
		{"a struct that holds itself in a list", leaf, false},
		{"one of two structs that hold each other", folder, true},
		{"the other", entry, true},
		{"a tuple inside the struct whose nullable holds it", pair, true},
		{"a pointer to the struct whose nullable holds it", refToStep, false},
		{"a type that is not known", 99, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := MaybeHoldsItself(info, tt.elem); got != tt.want {
				t.Errorf("MaybeHoldsItself = %v, want %v", got, tt.want)
			}
		})
	}
}
