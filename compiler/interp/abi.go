package interp

import (
	"fmt"
	"reflect"
	"strings"

	"github.com/akonwi/ard/compiler/air"
)

// Maybe represents an optional Ard value in a typed program call.
// The zero value is absent. Value is meaningful only when Some is true.
type Maybe[T any] struct {
	Value T
	Some  bool
}

// Result represents an Ard success or failure in a typed program call.
// Value is meaningful when Ok is true; otherwise Err is meaningful.
type Result[T, E any] struct {
	Value T
	Err   E
	Ok    bool
}

type aggregateABI interface {
	abiTypes() (success, failure reflect.Type)
}

func (Maybe[T]) abiTypes() (reflect.Type, reflect.Type) { return reflect.TypeFor[T](), nil }
func (Result[T, E]) abiTypes() (reflect.Type, reflect.Type) {
	return reflect.TypeFor[T](), reflect.TypeFor[E]()
}

var goErrorType = reflect.TypeFor[error]()
var aggregateABIType = reflect.TypeFor[aggregateABI]()

// boundaryCodec matches a checked AIR type to a Go representation before execution.
type boundaryCodec struct {
	typ                reflect.Type
	id                 air.TypeID
	kind               air.TypeKind
	elem, key, failure *boundaryCodec
	fields             []boundaryField
	height             int
}

type boundaryField struct {
	index int
	codec *boundaryCodec
}

const maxBoundaryDepth = 128

type recordKey struct{ module, name string }
type codecKey struct {
	id  air.TypeID
	typ reflect.Type
}

type codecBuilder struct {
	program *BytecodeProgram
	cache   map[codecKey]*boundaryCodec
}

func (p *BytecodeProgram) boundaryCodec(id air.TypeID, typ reflect.Type) (*boundaryCodec, error) {
	return (&codecBuilder{program: p, cache: make(map[codecKey]*boundaryCodec)}).build(id, typ, 0)
}

func (b *codecBuilder) build(id air.TypeID, typ reflect.Type, depth int) (*boundaryCodec, error) {
	program := b.program.AIR
	if depth == maxBoundaryDepth {
		return nil, fmt.Errorf("boundary schema is recursive or exceeds %d levels", maxBoundaryDepth)
	}
	if id <= air.NoType || int(id) > len(program.Types) {
		return nil, fmt.Errorf("invalid Ard boundary type ID %d", id)
	}
	key := codecKey{id, typ}
	if codec, ok := b.cache[key]; ok {
		if codec == nil {
			return nil, fmt.Errorf("recursive boundary schema at Go %s", typ)
		}
		if depth+codec.height > maxBoundaryDepth {
			return nil, fmt.Errorf("too-deep boundary schema at Go %s", typ)
		}
		return codec, nil
	}
	b.cache[key] = nil
	info := program.Types[id-1]
	c := &boundaryCodec{typ: typ, id: id, kind: info.Kind, height: 1}
	mismatch := func() (*boundaryCodec, error) { return nil, fmt.Errorf("Go %s does not match Ard %s", typ, info.Name) }
	child := func(id air.TypeID, goType reflect.Type, label string) (*boundaryCodec, error) {
		descendant, err := b.build(id, goType, depth+1)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", label, err)
		}
		c.height = max(c.height, 1+descendant.height)
		return descendant, nil
	}
	var err error
	switch info.Kind {
	case air.TypeMaybe, air.TypeResult:
		success, failure, ok := containerTypes(typ)
		if !ok {
			return mismatch()
		}
		if info.Kind == air.TypeMaybe && failure == nil {
			c.elem, err = child(info.Elem, success, "value")
		} else if info.Kind == air.TypeResult && failure != nil {
			if c.elem, err = child(info.Value, success, "ok"); err == nil {
				c.failure, err = child(info.Error, failure, "err")
			}
		} else {
			return mismatch()
		}
	case air.TypeList:
		if typ.Kind() != reflect.Slice {
			return mismatch()
		}
		c.elem, err = child(info.Elem, typ.Elem(), "element")
	case air.TypeMap:
		if typ.Kind() != reflect.Map {
			return mismatch()
		}
		if c.key, err = child(info.Key, typ.Key(), "key"); err == nil {
			c.elem, err = child(info.Value, typ.Elem(), "value")
		}
	case air.TypeStruct:
		if registered := b.program.recordTypes[recordKey{info.ModulePath, info.Name}]; registered != nil && registered != typ {
			return nil, fmt.Errorf("Ard %s requires registered Go %s, got %s", info.Name, registered, typ)
		}
		if typ.Kind() != reflect.Struct || typ.Implements(aggregateABIType) {
			return mismatch()
		}
		fields, err := goRecordFields(typ)
		if err != nil {
			return nil, err
		}
		if len(info.Fields) != len(fields) {
			return mismatch()
		}
		c.fields = make([]boundaryField, len(fields))
		for _, field := range info.Fields {
			name := field.Name
			if field.JSON.HasName {
				name = field.JSON.Name
			}
			i, ok := fields[name]
			if !ok {
				return nil, fmt.Errorf("Go %s has no field %q for Ard %s", typ, name, info.Name)
			}
			delete(fields, name)
			codec, err := child(field.Type, typ.Field(i).Type, name)
			if err != nil {
				return nil, err
			}
			c.fields[field.Index] = boundaryField{i, codec}
		}
	case air.TypeTraitObject:
		if !program.Traits[info.Trait].BuiltinError || typ != goErrorType {
			return mismatch()
		}
	case air.TypeVoid:
		if typ != reflect.TypeFor[struct{}]() {
			return mismatch()
		}
	default:
		if goScalarKind(typ) != info.Kind {
			return mismatch()
		}
	}
	if err != nil {
		return nil, err
	}
	b.cache[key] = c
	return c, nil
}

func goRecordFields(typ reflect.Type) (map[string]int, error) {
	fields := make(map[string]int, typ.NumField())
	for i := 0; i < typ.NumField(); i++ {
		f := typ.Field(i)
		tag, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if !f.IsExported() || tag == "-" {
			continue
		}
		if f.Anonymous {
			return nil, fmt.Errorf("Go %s: embedded field %s is not supported", typ, f.Name)
		}
		if tag == "" {
			tag = f.Name
		}
		if _, exists := fields[tag]; exists {
			return nil, fmt.Errorf("Go %s: duplicate field name %q", typ, tag)
		}
		fields[tag] = i
	}
	return fields, nil
}

func goScalarKind(typ reflect.Type) air.TypeKind {
	switch typ.Kind() {
	case reflect.Int:
		return air.TypeInt
	case reflect.Bool:
		return air.TypeBool
	case reflect.String:
		return air.TypeStr
	case reflect.Float64:
		return air.TypeFloat64
	case reflect.Uint8:
		return air.TypeByte
	case reflect.Int32:
		return air.TypeRune
	default:
		return air.TypeKind(255)
	}
}

func (c *boundaryCodec) fromGo(v reflect.Value, control *executionControl) Value {
	switch c.kind {
	case air.TypeTraitObject:
		if v.IsNil() {
			return Value{Kind: ValError, Obj: nilHostError}
		}
		return hostError(v.Interface().(error))
	case air.TypeVoid:
		return VoidVal()
	case air.TypeMaybe:
		if !v.Field(1).Bool() {
			return NoneVal()
		}
		control.allocate(memoryValue)
		return SomeVal(c.elem.fromGo(v.Field(0), control))
	case air.TypeResult:
		control.allocate(memoryValue)
		if v.Field(2).Bool() {
			return OkVal(c.elem.fromGo(v.Field(0), control))
		}
		return ErrVal(c.failure.fromGo(v.Field(1), control))
	case air.TypeStruct:
		control.allocate(memoryObject)
		control.allocateItems(uint64(len(c.fields)), memoryValue)
		fields := make([]Value, len(c.fields))
		for i, f := range c.fields {
			fields[i] = f.codec.fromGo(v.Field(f.index), control)
		}
		return Value{Kind: ValStruct, Num: int64(c.id), Obj: &StructVal{TypeID: c.id, Fields: fields}}
	case air.TypeList:
		control.allocate(memoryObject)
		control.allocateItems(uint64(v.Len()), memoryValue)
		elems := make([]Value, v.Len())
		for i := range elems {
			elems[i] = c.elem.fromGo(v.Index(i), control)
		}
		return NewListVal(elems)
	case air.TypeMap:
		control.allocate(memoryObject)
		control.allocateItems(uint64(v.Len()), memoryMapEntry)
		out := NewMapVal(v.Len())
		entries := out.Obj.(*MapVal).Entries
		iter := v.MapRange()
		for iter.Next() {
			entries[makeMapKey(c.key.fromGo(iter.Key(), control))] = c.elem.fromGo(iter.Value(), control)
		}
		return out
	default:
		if c.kind == air.TypeStr {
			control.allocate(uint64(v.Len()))
		}
		return fromHost(v)
	}
}

func (c *boundaryCodec) toGo(v Value, control *executionControl) (reflect.Value, error) {
	control.allocate(uint64(c.typ.Size()))
	out := reflect.New(c.typ).Elem()
	if err := c.writeGo(out, v, control); err != nil {
		return reflect.Value{}, err
	}
	return out, nil
}

func (c *boundaryCodec) writeGo(out reflect.Value, v Value, control *executionControl) error {
	switch c.kind {
	case air.TypeTraitObject:
		if v.Kind != ValError {
			break
		}
		if err := v.ToGoAny(); err != nil {
			out.Set(reflect.ValueOf(err))
		}
		return nil
	case air.TypeVoid:
		if v.Kind == ValVoid {
			return nil
		}
	case air.TypeMaybe:
		if v.Kind != ValMaybe {
			break
		}
		if v.Num == 0 {
			return nil
		}
		out.Field(1).SetBool(true)
		return c.elem.writeGo(out.Field(0), *v.Obj.(*Value), control)
	case air.TypeResult:
		if v.Kind != ValResult {
			break
		}
		if v.Num == 0 {
			return c.failure.writeGo(out.Field(1), *v.Obj.(*Value), control)
		}
		out.Field(2).SetBool(true)
		return c.elem.writeGo(out.Field(0), *v.Obj.(*Value), control)
	case air.TypeStruct:
		s, ok := v.Obj.(*StructVal)
		if v.Kind != ValStruct || !ok || s.TypeID != c.id || len(c.fields) != len(s.Fields) {
			break
		}
		for i, f := range c.fields {
			if err := f.codec.writeGo(out.Field(f.index), s.Fields[i], control); err != nil {
				return err
			}
		}
		return nil
	case air.TypeList:
		if v.Kind != ValList {
			break
		}
		elems := v.Obj.(*ListVal).Elems
		control.allocate(memoryObject)
		control.allocateItems(uint64(len(elems)), uint64(c.typ.Elem().Size()))
		out.Set(reflect.MakeSlice(c.typ, len(elems), len(elems)))
		for i, elem := range elems {
			if err := c.elem.writeGo(out.Index(i), elem, control); err != nil {
				return err
			}
		}
		return nil
	case air.TypeMap:
		if v.Kind != ValMap {
			break
		}
		entries := v.Obj.(*MapVal).Entries
		control.allocate(memoryObject)
		control.allocateItems(uint64(len(entries)), memoryMapEntry)
		out.Set(reflect.MakeMapWithSize(c.typ, len(entries)))
		for k, elem := range entries {
			key, err := c.key.toGo(k.toValue(), control)
			if err != nil {
				return err
			}
			val, err := c.elem.toGo(elem, control)
			if err != nil {
				return err
			}
			out.SetMapIndex(key, val)
		}
		return nil
	default:
		raw := reflect.ValueOf(v.ToGoAny())
		if raw.IsValid() && raw.Kind() == c.typ.Kind() {
			out.Set(raw.Convert(c.typ))
			return nil
		}
	}
	return fmt.Errorf("Ard value does not match Go %s", c.typ)
}

func hostError(err error) Value { return Value{Kind: ValError, Str: err.Error(), Obj: err} }
