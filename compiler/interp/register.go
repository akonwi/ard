package interp

import (
	"context"
	"fmt"
	"go/token"
	"path"
	"reflect"
	"sort"
	"strings"

	"github.com/akonwi/ard/compiler/air"
	"github.com/akonwi/ard/compiler/checker"
)

// Package describes Go functions that scripts can import. See RegisterPackage.
type Package struct{ Funcs map[string]any }

// RegisterPackage registers typed host functions and any named records in their
// signatures. Names must be exported identifiers. An optional leading
// context.Context is supplied by the VM and does not appear in Ard.
func (e *Engine) RegisterPackage(importPath string, bindings Package) error {
	return e.RegisterPackageWithTypes(importPath, bindings)
}

// RegisterPackageWithTypes also exposes the given named Go structs as Ard
// record types in the package, even when no function signature uses them.
func (e *Engine) RegisterPackageWithTypes(importPath string, bindings Package, records ...reflect.Type) error {
	name := path.Base(importPath)
	if importPath == "" || path.Clean(importPath) != importPath || strings.HasPrefix(importPath, "/") || !token.IsIdentifier(name) || importPath == "unsafe" {
		return fmt.Errorf("invalid host package path %q", importPath)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if _, exists := e.resolver.packages[importPath]; exists {
		return fmt.Errorf("Go package %q is already registered", importPath)
	}
	pkg := &HostPackage{CheckerPkg: newCheckerGoPkg(importPath, name)}
	schema := &hostSchema{pkg: pkg.CheckerPkg, types: make(map[reflect.Type]checker.Type), visiting: make(map[reflect.Type]bool), height: make(map[reflect.Type]int)}
	for _, record := range records {
		if record == nil || record.Kind() != reflect.Struct || !token.IsExported(record.Name()) || record.Implements(aggregateABIType) {
			return fmt.Errorf("go:%s: expected a named Go record, got %v", importPath, record)
		}
		if _, err := schema.project(record, 0); err != nil {
			return fmt.Errorf("go:%s: %w", importPath, err)
		}
	}
	funcs := make(map[string]registeredFunc, len(bindings.Funcs))
	names := make([]string, 0, len(bindings.Funcs))
	for symbol := range bindings.Funcs {
		names = append(names, symbol)
	}
	sort.Strings(names)
	for _, symbol := range names {
		fn, err := schema.binding(symbol, reflect.ValueOf(bindings.Funcs[symbol]))
		if err != nil {
			return fmt.Errorf("go:%s::%s: %w", importPath, symbol, err)
		}
		pkg.CheckerPkg.Functions[symbol] = fn.def
		funcs[symbol] = fn
	}
	e.resolver.packages[importPath] = pkg
	e.resolver.registered[importPath] = funcs
	for typ, projected := range schema.types {
		if record, ok := projected.(*checker.StructDef); ok {
			e.resolver.recordTypes[recordKey{record.ModulePath, record.Name}] = typ
		}
	}
	return nil
}

var contextType = reflect.TypeFor[context.Context]()

type registeredFunc struct {
	value   reflect.Value
	def     *checker.FunctionDef
	context bool
}

func (s *hostSchema) binding(name string, fn reflect.Value) (registeredFunc, error) {
	if !token.IsIdentifier(name) || !token.IsExported(name) {
		return registeredFunc{}, fmt.Errorf("expected an exported Go identifier")
	}
	if fn.Kind() != reflect.Func || fn.IsNil() || fn.Type().IsVariadic() {
		return registeredFunc{}, fmt.Errorf("expected a non-nil, non-variadic Go function")
	}
	typ := fn.Type()
	def := &checker.FunctionDef{Name: name, ReturnType: checker.Void, ForeignResultShape: checker.ForeignResultDirect}
	start := 0
	if typ.NumIn() > 0 && typ.In(0) == contextType {
		start = 1
	}
	for i := start; i < typ.NumIn(); i++ {
		t, err := s.project(typ.In(i), 0)
		if err != nil {
			return registeredFunc{}, fmt.Errorf("parameter %d: %w", i-start+1, err)
		}
		def.Parameters = append(def.Parameters, checker.Parameter{Name: fmt.Sprintf("arg%d", i-start+1), Type: t})
	}
	switch typ.NumOut() {
	case 0:
	case 1, 2:
		first, err := s.project(typ.Out(0), 0)
		if err != nil {
			return registeredFunc{}, fmt.Errorf("result: %w", err)
		}
		switch {
		case typ.NumOut() == 1 && typ.Out(0) == goErrorType:
			def.ReturnType = checker.MakeResult(checker.Void, checker.BuiltinError)
			def.ForeignResultShape = checker.ForeignResultErrorOnly
		case typ.NumOut() == 1:
			def.ReturnType = first
		case typ.Out(1) == goErrorType:
			def.ReturnType = checker.MakeResult(first, checker.BuiltinError)
			def.ForeignResultShape = checker.ForeignResultValueError
		case typ.Out(1) == reflect.TypeFor[bool]():
			def.ReturnType = checker.MakeMaybe(first)
			def.ForeignResultShape = checker.ForeignResultValueBool
		default:
			return registeredFunc{}, fmt.Errorf("unsupported result signature %s", typ)
		}
	default:
		return registeredFunc{}, fmt.Errorf("unsupported result signature %s", typ)
	}
	return registeredFunc{value: fn, def: def, context: start != 0}, nil
}

func (f registeredFunc) bind(program *BytecodeProgram, e *air.Expr) (contextHostFunc, error) {
	typ := f.value.Type()
	start := 0
	if f.context {
		start = 1
	}
	if len(e.Args) != typ.NumIn()-start {
		return nil, fmt.Errorf("unexpected Ard argument count")
	}
	args := make([]*boundaryCodec, len(e.Args))
	for i, arg := range e.Args {
		c, err := program.boundaryCodec(arg.Type, typ.In(i+start))
		if err != nil {
			return nil, fmt.Errorf("argument %d: %w", i+1, err)
		}
		args[i] = c
	}
	var result *boundaryCodec
	if typ.NumOut() > 0 && f.def.ForeignResultShape != checker.ForeignResultErrorOnly {
		id := e.Type
		switch f.def.ForeignResultShape {
		case checker.ForeignResultValueError:
			id = program.AIR.Types[id-1].Value
		case checker.ForeignResultValueBool:
			id = program.AIR.Types[id-1].Elem
		}
		var err error
		result, err = program.boundaryCodec(id, typ.Out(0))
		if err != nil {
			return nil, fmt.Errorf("result: %w", err)
		}
	}
	return func(control *executionControl, values []Value) Value {
		control.allocateItems(uint64(len(values)+start), 24)
		in := make([]reflect.Value, len(values)+start)
		if start != 0 {
			ctx := context.Background()
			if control != nil {
				ctx = control.ctx
			}
			in[0] = reflect.ValueOf(ctx)
		}
		for i, codec := range args {
			v, err := codec.toGo(values[i], control)
			if err != nil {
				panic(err)
			}
			in[i+start] = v
		}
		if control != nil {
			if err := control.ctx.Err(); err != nil {
				panic(err)
			}
		}
		out := f.value.Call(in)
		switch f.def.ForeignResultShape {
		case checker.ForeignResultErrorOnly:
			control.allocate(memoryValue)
			if !out[0].IsNil() {
				return ErrVal(hostError(out[0].Interface().(error)))
			}
			return OkVal(VoidVal())
		case checker.ForeignResultValueError:
			control.allocate(memoryValue)
			if !out[1].IsNil() {
				return ErrVal(hostError(out[1].Interface().(error)))
			}
			return OkVal(result.fromGo(out[0], control))
		case checker.ForeignResultValueBool:
			if !out[1].Bool() {
				return NoneVal()
			}
			control.allocate(memoryValue)
			return SomeVal(result.fromGo(out[0], control))
		}
		if result == nil {
			return VoidVal()
		}
		return result.fromGo(out[0], control)
	}, nil
}

func fromHost(v reflect.Value) Value {
	switch v.Kind() {
	case reflect.Int:
		return IntVal(v.Int())
	case reflect.Bool:
		return BoolVal(v.Bool())
	case reflect.String:
		return StrVal(v.String())
	case reflect.Float64:
		return FloatVal(v.Float())
	case reflect.Uint8:
		return ByteVal(byte(v.Uint()))
	case reflect.Int32:
		return RuneVal(rune(v.Int()))
	default:
		panic("unsupported host value")
	}
}
