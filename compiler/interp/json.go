package interp

import (
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/akonwi/ard/compiler/air"
)

const (
	jsonMaxBytes  = 1 << 20
	jsonMaxDepth  = 64
	jsonStepBytes = 64
)

// jsonSchema is immutable after construction; values and scratch space are
// allocated separately for each operation. A shared subtype is not recursion.
type jsonSchema struct {
	kind   air.TypeKind
	id     air.TypeID
	elem   *jsonSchema
	fields []jsonSchemaField
	byName map[string]int
}

type jsonSchemaField struct {
	name           string
	typ            *jsonSchema
	skip, omitNone bool
}

func buildJSONSchema(program *air.Program, id air.TypeID) (*jsonSchema, error) {
	built := make(map[air.TypeID]*jsonSchema)
	var build func(air.TypeID, jsonPath) (*jsonSchema, error)
	build = func(id air.TypeID, path jsonPath) (*jsonSchema, error) {
		if program == nil || id <= air.NoType || int(id) > len(program.Types) {
			return nil, path.fail("invalid AIR type ID %d", id)
		}
		info := program.Types[id-1]
		if schema, ok := built[id]; ok {
			if schema == nil {
				return nil, path.fail("recursive JSON type %s", info.Name)
			}
			return schema, nil
		}
		built[id] = nil // In progress.
		s := &jsonSchema{kind: info.Kind, id: id}
		var err error
		switch info.Kind {
		case air.TypeInt, air.TypeFloat64, air.TypeBool, air.TypeStr, air.TypeByte, air.TypeRune:
		case air.TypeMaybe:
			s.elem, err = build(info.Elem, path)
		case air.TypeList:
			s.elem, err = build(info.Elem, path.at(0))
		case air.TypeMap:
			if info.Key <= air.NoType || int(info.Key) > len(program.Types) || program.Types[info.Key-1].Kind != air.TypeStr {
				return nil, path.fail("JSON maps require Str keys")
			}
			s.elem, err = build(info.Value, path.key("*"))
		case air.TypeStruct:
			if len(info.TypeParams) != 0 {
				return nil, path.fail("JSON requires a concrete record type, got %s", info.Name)
			}
			s.fields = make([]jsonSchemaField, len(info.Fields))
			s.byName = make(map[string]int, len(info.Fields))
			for i, f := range info.Fields {
				name := f.Name
				if f.JSON.HasName {
					name = f.JSON.Name
				}
				fieldPath := path.key(name)
				if f.Index != i {
					return nil, fieldPath.fail("invalid AIR field index %d", f.Index)
				}
				fieldType, err := build(f.Type, fieldPath)
				if err != nil {
					return nil, err
				}
				if f.JSON.OmitNone && fieldType.kind != air.TypeMaybe {
					return nil, fieldPath.fail("omit:none requires a Maybe field")
				}
				s.fields[i] = jsonSchemaField{name: name, typ: fieldType, skip: f.JSON.Skip, omitNone: f.JSON.OmitNone}
				if !f.JSON.Skip {
					if _, ok := s.byName[name]; ok {
						return nil, fieldPath.fail("duplicate JSON field name")
					}
					s.byName[name] = i
				}
			}
		default:
			return nil, path.fail("unsupported JSON type %s", info.Name)
		}
		if err != nil {
			return nil, err
		}
		built[id] = s
		return s, nil
	}
	return build(id, jsonPath{})
}

// Build the printable path only on error. A large object key followed by many
// children must not copy a large path for every child.
type jsonPath struct {
	parent *jsonPath
	name   string
	index  int // -1 marks a named member
}

func (p jsonPath) key(name string) jsonPath { return jsonPath{parent: &p, name: name, index: -1} }
func (p jsonPath) at(i int) jsonPath        { return jsonPath{parent: &p, index: i} }

func (p jsonPath) appendTo(b *strings.Builder) {
	if p.parent == nil {
		b.WriteByte('$')
		return
	}
	p.parent.appendTo(b)
	switch {
	case p.index >= 0:
		fmt.Fprintf(b, "[%d]", p.index)
	case jsonPathIdentifier(p.name):
		b.WriteByte('.')
		b.WriteString(p.name)
	default:
		quoted, _ := jsontext.AppendQuote(nil, p.name)
		b.WriteByte('[')
		b.Write(quoted)
		b.WriteByte(']')
	}
}

func jsonPathIdentifier(s string) bool {
	for i := range len(s) {
		c := s[i]
		if !(c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || i > 0 && c >= '0' && c <= '9') {
			return false
		}
	}
	return s != ""
}

func (p jsonPath) fail(format string, args ...any) error {
	var b strings.Builder
	p.appendTo(&b)
	b.WriteString(": ")
	fmt.Fprintf(&b, format, args...)
	return errors.New(b.String())
}

func jsonStep(control *executionControl) {
	if control != nil {
		control.step(0) // Panics with the VM's interruption sentinel; never recover here.
	}
}

func jsonByteSteps(n int) int { return (n + jsonStepBytes - 1) / jsonStepBytes }

func (s *jsonSchema) decode(control *executionControl, input string) (Value, error) {
	jsonStep(control)
	if len(input) > jsonMaxBytes {
		return Value{}, jsonPath{}.fail("JSON input exceeds 1 MiB")
	}
	// Charge all input, including trivia and invalid tokens, before scanning.
	for i := 0; control != nil && i < jsonByteSteps(len(input)); i++ {
		jsonStep(control)
	}
	control.allocate(memoryObject)
	control.allocateItems(uint64(len(input)), 2) // decoder input scratch and decoded token text
	d := jsonTypedDecoder{
		tokens:  jsontext.NewDecoder(strings.NewReader(input), jsontext.AllowDuplicateNames(true)),
		control: control,
	}
	path := jsonPath{}
	v, err := d.read(s, path, 0)
	if err != nil {
		return Value{}, err
	}
	switch _, err := d.tokens.ReadToken(); {
	case err == io.EOF:
		return v, nil
	case err == nil:
		return Value{}, path.fail("trailing JSON value")
	default:
		return Value{}, path.fail("invalid trailing JSON: %v", err)
	}
}

type jsonTypedDecoder struct {
	tokens    *jsontext.Decoder
	control   *executionControl
	zeroNodes int
}

func (d *jsonTypedDecoder) token(path jsonPath) (jsontext.Token, error) {
	t, err := d.tokens.ReadToken()
	if err != nil {
		return t, path.fail("invalid JSON: %v", err)
	}
	return t, nil
}

func (d *jsonTypedDecoder) read(s *jsonSchema, path jsonPath, depth int) (Value, error) {
	jsonStep(d.control)
	if s.kind == air.TypeMaybe {
		if d.tokens.PeekKind() == 'n' {
			_, err := d.token(path)
			return NoneVal(), err
		}
		v, err := d.read(s.elem, path, depth)
		if err != nil {
			return Value{}, err
		}
		return d.control.some(v), nil
	}
	t, err := d.token(path)
	if err != nil {
		return Value{}, err
	}
	switch s.kind {
	case air.TypeStr:
		if t.Kind() == '"' {
			return StrVal(t.String()), nil
		}
		return Value{}, path.fail("expected a JSON string")
	case air.TypeBool:
		if t.Kind() == 't' || t.Kind() == 'f' {
			return BoolVal(t.Bool()), nil
		}
		return Value{}, path.fail("expected a JSON boolean")
	case air.TypeFloat64:
		if t.Kind() != '0' {
			return Value{}, path.fail("expected a JSON number")
		}
		f, err := t.Float()
		if err != nil || math.IsInf(f, 0) {
			return Value{}, path.fail("JSON number is out of range for Float64")
		}
		return FloatVal(f), nil
	case air.TypeInt, air.TypeByte, air.TypeRune:
		if t.Kind() != '0' {
			return Value{}, path.fail("expected a JSON integer")
		}
		n, err := t.Int()
		if errors.Is(err, strconv.ErrRange) {
			return Value{}, path.fail("JSON integer is out of range")
		}
		if err != nil {
			return Value{}, path.fail("expected a JSON integer")
		}
		switch s.kind {
		case air.TypeByte:
			if n < 0 || n > math.MaxUint8 {
				return Value{}, path.fail("JSON integer is out of range for Byte")
			}
			return ByteVal(byte(n)), nil
		case air.TypeRune:
			if !jsonValidRune(n) {
				return Value{}, path.fail("expected a Unicode scalar integer for Rune")
			}
			return RuneVal(rune(n)), nil
		default:
			return IntVal(n), nil
		}
	case air.TypeList:
		if t.Kind() != '[' {
			return Value{}, path.fail("expected a JSON array")
		}
		if depth >= jsonMaxDepth {
			return Value{}, path.fail("JSON nesting exceeds depth %d", jsonMaxDepth)
		}
		var items []Value
		for d.tokens.PeekKind() != ']' {
			v, err := d.read(s.elem, path.at(len(items)), depth+1)
			if err != nil {
				return Value{}, err
			}
			items = d.control.pushList(items, v)
		}
		_, err := d.token(path)
		d.control.allocate(memoryObject)
		return NewListVal(items), err
	case air.TypeMap, air.TypeStruct:
		if t.Kind() != '{' {
			return Value{}, path.fail("expected a JSON object")
		}
		if depth >= jsonMaxDepth {
			return Value{}, path.fail("JSON nesting exceeds depth %d", jsonMaxDepth)
		}
		return d.object(s, path, depth+1)
	default:
		return Value{}, path.fail("invalid JSON schema")
	}
}

func (d *jsonTypedDecoder) object(s *jsonSchema, path jsonPath, depth int) (Value, error) {
	var fields []Value
	var seen []bool
	var result Value
	var entries map[MapKey]Value
	if s.kind == air.TypeStruct {
		fields = d.control.allocValues(len(s.fields))
		d.control.allocateItems(uint64(len(s.fields)), 1)
		seen = make([]bool, len(s.fields))
		d.control.allocate(memoryObject)
		result = s.record(fields)
	} else {
		d.control.allocate(memoryObject)
		result = NewMapVal(0)
		entries = result.Obj.(*MapVal).Entries
	}
	for d.tokens.PeekKind() != '}' {
		jsonStep(d.control) // Object name.
		t, err := d.token(path)
		if err != nil {
			return Value{}, err
		}
		name := t.String()
		member := path.key(name)
		if entries != nil {
			key := makeMapKey(StrVal(name))
			if _, ok := entries[key]; ok {
				return Value{}, member.fail("duplicate JSON member")
			}
			v, err := d.read(s.elem, member, depth)
			if err != nil {
				return Value{}, err
			}
			d.control.allocate(memoryMapEntry)
			entries[key] = v
		} else {
			index, ok := s.byName[name]
			if !ok {
				return Value{}, member.fail("unknown JSON field")
			}
			if seen[index] {
				return Value{}, member.fail("duplicate JSON field")
			}
			v, err := d.read(s.fields[index].typ, member, depth)
			if err != nil {
				return Value{}, err
			}
			fields[index], seen[index] = v, true
		}
	}
	if _, err := d.token(path); err != nil {
		return Value{}, err
	}
	for i, f := range s.fields {
		if seen[i] {
			continue
		}
		member := path.key(f.name)
		if f.skip || f.typ.kind == air.TypeMaybe {
			v, err := d.zero(f.typ, member)
			if err != nil {
				return Value{}, err
			}
			fields[i] = v
		} else {
			return Value{}, member.fail("missing required JSON field")
		}
	}
	return result, nil
}

func (s *jsonSchema) record(fields []Value) Value {
	return Value{Kind: ValStruct, Num: int64(s.id), Obj: &StructVal{TypeID: s.id, Fields: fields}}
}

// Skipped fields use the same zero representations as the VM, plus a fresh
// empty map. Bound expansion even with an unlimited VM budget: a small wire
// object can expand into a very large tree of skipped records.
func (d *jsonTypedDecoder) zero(s *jsonSchema, path jsonPath) (Value, error) {
	jsonStep(d.control)
	d.zeroNodes++
	if d.zeroNodes > jsonMaxBytes {
		return Value{}, path.fail("too many JSON default values")
	}
	switch s.kind {
	case air.TypeStr:
		return StrVal(""), nil
	case air.TypeBool:
		return BoolVal(false), nil
	case air.TypeFloat64:
		return FloatVal(0), nil
	case air.TypeInt:
		return IntVal(0), nil
	case air.TypeByte:
		return ByteVal(0), nil
	case air.TypeRune:
		return RuneVal(0), nil
	case air.TypeMaybe:
		return NoneVal(), nil
	case air.TypeList:
		d.control.allocate(memoryObject)
		return NewListVal(nil), nil
	case air.TypeMap:
		d.control.allocate(memoryObject)
		return NewMapVal(0), nil
	case air.TypeStruct:
		d.control.allocate(memoryObject)
		fields := d.control.allocValues(len(s.fields))
		for i, field := range s.fields {
			v, err := d.zero(field.typ, path.key(field.name))
			if err != nil {
				return Value{}, err
			}
			fields[i] = v
		}
		return s.record(fields), nil
	default:
		return Value{}, path.fail("invalid JSON zero type")
	}
}

func jsonValidRune(n int64) bool { return n >= 0 && n <= utf8.MaxRune && utf8.ValidRune(rune(n)) }

func (s *jsonSchema) encode(control *executionControl, v Value) (string, error) {
	jsonStep(control)
	e := jsonTypedEncoder{control: control}
	if err := e.writeValue(s, v, jsonPath{}, 0); err != nil {
		return "", err
	}
	control.allocate(uint64(len(e.out)))
	return string(e.out), nil
}

type jsonTypedEncoder struct {
	out     []byte
	control *executionControl
}

func (e *jsonTypedEncoder) write(path jsonPath, text string) error {
	used := len(e.out)
	if len(text) > jsonMaxBytes-used {
		return path.fail("JSON output exceeds 1 MiB")
	}
	for i := jsonByteSteps(used); e.control != nil && i < jsonByteSteps(used+len(text)); i++ {
		jsonStep(e.control)
	}
	e.control.allocate(uint64(len(text)))
	e.out = append(e.out, text...)
	return nil
}

// Flush safe runs in small chunks so strings are validated and charged without
// ever allocating a full temporary escaped string or delaying interruption.
func (e *jsonTypedEncoder) quote(path jsonPath, text string) error {
	if len(text) > jsonMaxBytes-len(e.out)-2 {
		return path.fail("JSON output exceeds 1 MiB")
	}
	if err := e.write(path, `"`); err != nil {
		return err
	}
	start := 0
	for i := 0; i < len(text); {
		c := text[i]
		n := 1
		var escape string
		switch c {
		case '"':
			escape = `\"`
		case '\\':
			escape = `\\`
		case '\b':
			escape = `\b`
		case '\f':
			escape = `\f`
		case '\n':
			escape = `\n`
		case '\r':
			escape = `\r`
		case '\t':
			escape = `\t`
		default:
			if c < 0x20 {
				const hex = "0123456789abcdef"
				escape = string([]byte{'\\', 'u', '0', '0', hex[c>>4], hex[c&15]})
			} else if c >= utf8.RuneSelf {
				_, n = utf8.DecodeRuneInString(text[i:])
				if n == 1 {
					return path.fail("invalid UTF-8 in JSON string")
				}
			}
		}
		if escape != "" {
			if err := e.write(path, text[start:i]); err != nil {
				return err
			}
			if err := e.write(path, escape); err != nil {
				return err
			}
			start = i + n
		} else if i+n-start >= jsonStepBytes {
			if err := e.write(path, text[start:i+n]); err != nil {
				return err
			}
			start = i + n
		}
		i += n
	}
	if err := e.write(path, text[start:]); err != nil {
		return err
	}
	return e.write(path, `"`)
}

func (e *jsonTypedEncoder) writeValue(s *jsonSchema, v Value, path jsonPath, depth int) error {
	jsonStep(e.control)
	switch s.kind {
	case air.TypeMaybe:
		if v.Kind != ValMaybe {
			break
		}
		if v.Num == 0 {
			return e.write(path, "null")
		}
		inner, ok := v.Obj.(*Value)
		if !ok || inner == nil {
			break
		}
		if s.elem.kind == air.TypeMaybe && inner.Kind == ValMaybe && inner.Num == 0 {
			return path.fail("JSON cannot distinguish some(none) from none")
		}
		return e.writeValue(s.elem, *inner, path, depth)
	case air.TypeStr:
		if v.Kind == ValStr {
			return e.quote(path, v.Str)
		}
	case air.TypeBool:
		if v.Kind == ValBool {
			return e.write(path, strconv.FormatBool(v.Bool()))
		}
	case air.TypeFloat64:
		if v.Kind != ValFloat {
			break
		}
		f := v.Float()
		if math.IsInf(f, 0) || math.IsNaN(f) {
			return path.fail("cannot encode non-finite Float64 as JSON")
		}
		return e.write(path, strconv.FormatFloat(f, 'g', -1, 64))
	case air.TypeInt, air.TypeByte, air.TypeRune:
		if s.kind == air.TypeInt && v.Kind == ValInt ||
			s.kind == air.TypeByte && v.Kind == ValByte && v.Num >= 0 && v.Num <= math.MaxUint8 ||
			s.kind == air.TypeRune && v.Kind == ValRune && jsonValidRune(v.Num) {
			return e.write(path, strconv.FormatInt(v.Num, 10))
		}
	case air.TypeList, air.TypeMap, air.TypeStruct:
		if depth >= jsonMaxDepth {
			return path.fail("JSON nesting exceeds depth %d", jsonMaxDepth)
		}
		switch s.kind {
		case air.TypeList:
			items, ok := v.Obj.(*ListVal)
			if v.Kind == ValList && ok && items != nil {
				return e.list(s, items.Elems, path, depth+1)
			}
		case air.TypeMap:
			m, ok := v.Obj.(*MapVal)
			if v.Kind == ValMap && ok && m != nil {
				return e.mapValue(s, m.Entries, path, depth+1)
			}
		case air.TypeStruct:
			record, ok := v.Obj.(*StructVal)
			if v.Kind == ValStruct && ok && record != nil && record.TypeID == s.id && len(record.Fields) == len(s.fields) {
				return e.record(s, record.Fields, path, depth+1)
			}
		}
	}
	return path.fail("value does not match JSON schema")
}

func (e *jsonTypedEncoder) list(s *jsonSchema, items []Value, path jsonPath, depth int) error {
	if err := e.write(path, "["); err != nil {
		return err
	}
	for i, item := range items {
		if i > 0 {
			if err := e.write(path, ","); err != nil {
				return err
			}
		}
		if err := e.writeValue(s.elem, item, path.at(i), depth); err != nil {
			return err
		}
	}
	return e.write(path, "]")
}

func (e *jsonTypedEncoder) member(path jsonPath, name string, comma bool) error {
	if comma {
		if err := e.write(path, ","); err != nil {
			return err
		}
	}
	if err := e.quote(path, name); err != nil {
		return err
	}
	return e.write(path, ":")
}

func (e *jsonTypedEncoder) record(s *jsonSchema, fields []Value, path jsonPath, depth int) error {
	if err := e.write(path, "{"); err != nil {
		return err
	}
	comma := false
	for i, f := range s.fields {
		jsonStep(e.control)
		v := fields[i]
		if f.skip || f.omitNone && v.Kind == ValMaybe && v.Num == 0 {
			continue
		}
		p := path.key(f.name)
		if err := e.member(p, f.name, comma); err != nil {
			return err
		}
		if err := e.writeValue(f.typ, v, p, depth); err != nil {
			return err
		}
		comma = true
	}
	return e.write(path, "}")
}

func (e *jsonTypedEncoder) mapValue(s *jsonSchema, entries map[MapKey]Value, path jsonPath, depth int) error {
	// Each member needs at least two quotes, a colon, and one value byte.
	// Bound work and memory before allocating or sorting a large key set.
	left := jsonMaxBytes - len(e.out) - 2
	if left < 0 || len(entries) > left/4 {
		return path.fail("JSON output exceeds 1 MiB")
	}
	e.control.allocateItems(uint64(len(entries)), 16)
	keys := make([]string, 0, len(entries))
	for k := range entries {
		jsonStep(e.control)
		if k.Kind != ValStr || k.Num != 0 {
			return path.fail("JSON maps require Str keys")
		}
		if len(k.Str) > left-4 {
			return path.fail("JSON output exceeds 1 MiB")
		}
		left -= len(k.Str) + 4
		keys = append(keys, k.Str)
	}
	if e.control == nil {
		slices.Sort(keys)
	} else {
		slices.SortFunc(keys, func(a, b string) int {
			jsonStep(e.control)
			return strings.Compare(a, b)
		})
	}
	if err := e.write(path, "{"); err != nil {
		return err
	}
	for i, k := range keys {
		p := path.key(k)
		if err := e.member(p, k, i > 0); err != nil {
			return err
		}
		if err := e.writeValue(s.elem, entries[makeMapKey(StrVal(k))], p, depth); err != nil {
			return err
		}
	}
	return e.write(path, "}")
}
