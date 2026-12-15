package interp

import (
	"context"
	"strings"
	"testing"

	"github.com/akonwi/ard/compiler/air"
)

func TestJSONSchemaInternalRecords(t *testing.T) {
	p := &air.Program{Types: []air.TypeInfo{
		{Kind: air.TypeInt}, {Kind: air.TypeStr}, {Kind: air.TypeMaybe, Elem: 2},
		{Kind: air.TypeMap, Key: 2, Value: 1},
		{Kind: air.TypeStruct, Name: "Match", Fields: []air.FieldInfo{
			{Name: "Line", Index: 0, Type: 1, JSON: air.JSONFieldInfo{HasName: true, Name: "line_no"}},
			{Name: "Note", Index: 1, Type: 3, JSON: air.JSONFieldInfo{OmitNone: true}},
			{Name: "Scratch", Index: 2, Type: 4, JSON: air.JSONFieldInfo{Skip: true}},
		}},
		{Kind: air.TypeList, Elem: 5},
		{Kind: air.TypeStruct, Name: "Output", Fields: []air.FieldInfo{{Name: "matches", Index: 0, Type: 6}}},
	}}
	s, err := buildJSONSchema(p, 7)
	if err != nil {
		t.Fatal(err)
	}
	v, err := s.decode(nil, `{"matches":[{"line_no":12},{"line_no":24,"Note":null},{"line_no":32,"Note":""}]}`)
	if err != nil {
		t.Fatal(err)
	}
	records := v.Obj.(*StructVal).Fields[0].Obj.(*ListVal).Elems
	scratch := records[0].Obj.(*StructVal).Fields[2].Obj.(*MapVal)
	scratch.Entries[makeMapKey(StrVal("other"))] = IntVal(1)
	if len(records[1].Obj.(*StructVal).Fields[2].Obj.(*MapVal).Entries) != 0 {
		t.Fatal("skipped defaults share storage")
	}
	got, err := s.encode(nil, v)
	if err != nil || got != `{"matches":[{"line_no":12},{"line_no":24},{"line_no":32,"Note":""}]}` {
		t.Fatalf("got %q, %v", got, err)
	}
	for _, tc := range []struct{ input, path string }{
		{`{"matches":[{"line_no":1},{"line_no":2},{"line_no":"bad"}]}`, `$.matches[2].line_no`},
		{`{"matches":[{"line_no":1,"line_\u006eo":2}]}`, `$.matches[0].line_no`},
		{`{"matches":[{}]}`, `$.matches[0].line_no`},
		{`{"matches":[{"line_no":1,"Scratch":{}}]}`, `$.matches[0].Scratch`},
		{`{"matches":[{"line_no":1,"weird.key":0}]}`, `$.matches[0]["weird.key"]`},
		{`{"matches":[]} {}`, `$:`},
	} {
		t.Run(tc.input, func(t *testing.T) {
			if _, err := s.decode(nil, tc.input); err == nil || !strings.Contains(err.Error(), tc.path) {
				t.Fatalf("got %v, want error at %s", err, tc.path)
			}
		})
	}
}

func TestJSONSchemaInternalLimits(t *testing.T) {
	p := &air.Program{Types: []air.TypeInfo{{Kind: air.TypeStr}}}
	s, err := buildJSONSchema(p, 1)
	if err != nil {
		t.Fatal(err)
	}
	data := strings.Repeat("x", (1<<20)-2)
	if out, err := s.encode(nil, StrVal(data)); err != nil || len(out) != 1<<20 {
		t.Fatalf("encode at limit: %d %v", len(out), err)
	}
	if _, err := s.decode(nil, `"`+data+`"`); err != nil {
		t.Fatalf("decode at limit: %v", err)
	}
	if _, err := s.decode(nil, `"`+data+`x"`); err == nil {
		t.Fatal("decode over limit")
	}
	if _, err := s.encode(nil, StrVal(data+"x")); err == nil {
		t.Fatal("encode over limit")
	}
	if _, err := s.encode(nil, StrVal(strings.Repeat("\x00", 1<<18))); err == nil {
		t.Fatal("escaped output over limit")
	}
	for _, fn := range []func(*executionControl){func(c *executionControl) { _, _ = s.decode(c, `"`+data+`"`) }, func(c *executionControl) { _, _ = s.encode(c, StrVal(data)) }} {
		func() {
			defer func() {
				if got := recover(); got != ErrStepLimit {
					t.Errorf("panic %v, want step limit", got)
				}
			}()
			fn(newExecutionControl(context.Background(), 5))
		}()
	}
	nested := StrVal("x")
	for d := 1; d <= 65; d++ {
		p.Types = append(p.Types, air.TypeInfo{Kind: air.TypeList, Elem: air.TypeID(d)})
		nested = NewListVal([]Value{nested})
		if d < 64 {
			continue
		}
		schema, err := buildJSONSchema(p, air.TypeID(d+1))
		if err != nil {
			t.Fatal(err)
		}
		_, encErr := schema.encode(nil, nested)
		_, decErr := schema.decode(nil, strings.Repeat("[", d)+`"x"`+strings.Repeat("]", d))
		if (encErr == nil) != (d == 64) || (decErr == nil) != (d == 64) {
			t.Fatalf("depth %d: encode %v decode %v", d, encErr, decErr)
		}
	}
}

func TestJSONSchemaInternalMapAndScalars(t *testing.T) {
	p := &air.Program{Types: []air.TypeInfo{{Kind: air.TypeStr}, {Kind: air.TypeRune}, {Kind: air.TypeMap, Key: 1, Value: 2}, {Kind: air.TypeList, Elem: 4}, {Kind: air.TypeMap, Key: 2, Value: 1}}}
	s, err := buildJSONSchema(p, 3)
	if err != nil {
		t.Fatal(err)
	}
	v, err := s.decode(nil, `{"z":128512,"a":65}`)
	if err != nil {
		t.Fatal(err)
	}
	if out, err := s.encode(nil, v); err != nil || out != `{"a":65,"z":128512}` {
		t.Fatalf("got %q, %v", out, err)
	}
	for _, in := range []string{`{"a":55296}`, `{"a":4294967361}`, `{"a":65.0}`, `{"a":null}`, `{"a":65,"\u0061":66}`, `{"\uD800":65}`, "{\"\xff\":65}"} {
		if _, err := s.decode(nil, in); err == nil {
			t.Errorf("accepted %q", in)
		}
	}
	for _, id := range []air.TypeID{4, 5} {
		if _, err := buildJSONSchema(p, id); err == nil {
			t.Errorf("accepted type %d", id)
		}
	}
}
