package runtime

import (
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"strings"
	"testing"
)

func TestMaybeCanHoldRecursiveType(t *testing.T) {
	type Node struct {
		Value  int
		Parent *Node
	}

	root := Node{Value: 1, Parent: nil}
	child := Node{Value: 2, Parent: Some(root)}

	if child.Parent == nil {
		t.Fatal("parent = none, want some")
	}
	if got := child.Parent.Value; got != 1 {
		t.Fatalf("parent value = %d, want 1", got)
	}
}

func TestMaybeJSON(t *testing.T) {
	encodedNone, err := json.Marshal((*int)(nil))
	if err != nil {
		t.Fatalf("marshal none: %v", err)
	}
	if string(encodedNone) != "null" {
		t.Fatalf("marshal none = %s, want null", encodedNone)
	}

	encodedSome, err := json.Marshal(Some(42))
	if err != nil {
		t.Fatalf("marshal some: %v", err)
	}
	if string(encodedSome) != "42" {
		t.Fatalf("marshal some = %s, want 42", encodedSome)
	}

	var decoded *int
	if err := json.Unmarshal([]byte("42"), &decoded); err != nil {
		t.Fatalf("unmarshal some: %v", err)
	}
	if decoded == nil || *decoded != 42 {
		t.Fatalf("unmarshal some = %#v, want some(42)", decoded)
	}
	if err := json.Unmarshal([]byte("null"), &decoded); err != nil {
		t.Fatalf("unmarshal none: %v", err)
	}
	if decoded != nil {
		t.Fatalf("unmarshal null = some, want none")
	}
}

func TestMaybeSomeNilPointerIsDistinctFromNone(t *testing.T) {
	type Item struct{ Value int }

	var ptr *Item
	someNil := Some(ptr)
	if someNil == nil {
		t.Fatal("some(nil pointer) reported none")
	}
	if got := *someNil; got != nil {
		t.Fatalf("some(nil pointer) = %#v, want nil", got)
	}

	var none **Item
	if none != nil {
		t.Fatal("none reported some")
	}
}

type maybeJSONInner struct {
	Known int `json:"known"`
}

func TestMaybeJSONHonorsStrictDecoderOptions(t *testing.T) {
	type Wrapper struct {
		Inner *maybeJSONInner `json:"inner"`
	}

	var present Wrapper
	if err := jsonv2.Unmarshal([]byte(`{"inner":{"known":7}}`), &present, jsonv2.RejectUnknownMembers(true)); err != nil {
		t.Fatalf("unmarshal valid: %v", err)
	}
	if present.Inner == nil || present.Inner.Known != 7 {
		t.Fatalf("present.Inner = %#v, want some(7)", present.Inner)
	}

	var absent Wrapper
	if err := jsonv2.Unmarshal([]byte(`{"inner":null}`), &absent, jsonv2.RejectUnknownMembers(true)); err != nil {
		t.Fatalf("unmarshal null: %v", err)
	}
	if absent.Inner != nil {
		t.Fatalf("absent.Inner = %#v, want none", absent.Inner)
	}

	var bad Wrapper
	err := jsonv2.Unmarshal([]byte(`{"inner":{"known":7,"extra":1}}`), &bad, jsonv2.RejectUnknownMembers(true))
	if err == nil {
		t.Fatal("expected unknown field error, got nil")
	}
	if !strings.Contains(err.Error(), "extra") {
		t.Fatalf("error = %v, want unknown field name", err)
	}
}

func TestMaybeEqual(t *testing.T) {
	if !MaybeEqual((*int)(nil), (*int)(nil)) {
		t.Fatal("nil == nil should be true")
	}
	if MaybeEqual(Some(1), (*int)(nil)) {
		t.Fatal("some == nil should be false")
	}
	if !MaybeEqual(Some(1), Some(1)) {
		t.Fatal("some(1) == some(1) should be true")
	}
	if MaybeEqual(Some(1), Some(2)) {
		t.Fatal("some(1) == some(2) should be false")
	}
}

func TestValueOrZero(t *testing.T) {
	if got := ValueOrZero((*int)(nil)); got != 0 {
		t.Fatalf("ValueOrZero(nil) = %d, want 0", got)
	}
	if got := ValueOrZero(Some(42)); got != 42 {
		t.Fatalf("ValueOrZero(42) = %d, want 42", got)
	}
}

func TestFromPtrCopies(t *testing.T) {
	x := 1
	p := FromPtr(&x)
	x = 2
	if p == nil || *p != 1 {
		t.Fatalf("FromPtr aliased input: got %v, want 1", p)
	}
	if FromPtr((*int)(nil)) != nil {
		t.Fatal("FromPtr(nil) should be nil")
	}
}

func TestMaybeFromGo(t *testing.T) {
	if MaybeFromGo(1, false) != nil {
		t.Fatal("MaybeFromGo(1, false) should be nil")
	}
	if got := MaybeFromGo(9, true); got == nil || *got != 9 {
		t.Fatalf("MaybeFromGo(9, true) = %v, want 9", got)
	}
	_ = errors.New
}
