package interp

import (
	"context"
	"fmt"
	"go/token"
	"path"
	"reflect"
	"sort"
	"strings"

	"github.com/akonwi/ard/compiler/checker"
)

// Package describes Go functions that scripts can import. Functions take
// scalar Go values and return no value, a scalar, (scalar, error),
// (scalar, bool), or error. Variadic and named Go types are not supported yet.
type Package struct{ Funcs map[string]any }

// RegisterPackage exposes bindings under an import path. Names must be
// exported Go identifiers. It rejects duplicate paths and invalid signatures.
func (e *Engine) RegisterPackage(importPath string, bindings Package) error {
	name := path.Base(importPath)
	if importPath == "" || path.Clean(importPath) != importPath || strings.HasPrefix(importPath, "/") || !token.IsIdentifier(name) || importPath == "unsafe" {
		return fmt.Errorf("invalid host package path %q", importPath)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if _, exists := e.resolver.packages[importPath]; exists {
		return fmt.Errorf("Go package %q is already registered", importPath)
	}
	pkg := &HostPackage{CheckerPkg: newCheckerGoPkg(importPath, name), Funcs: make(map[string]HostFunc, len(bindings.Funcs))}
	names := make([]string, 0, len(bindings.Funcs))
	for symbol := range bindings.Funcs {
		names = append(names, symbol)
	}
	sort.Strings(names)
	contextFuncs := make(map[string]contextHostFunc)
	for _, symbol := range names {
		def, fn, err := hostBinding(symbol, reflect.ValueOf(bindings.Funcs[symbol]))
		if err != nil {
			return fmt.Errorf("go:%s::%s: %w", importPath, symbol, err)
		}
		pkg.CheckerPkg.Functions[symbol] = def
		pkg.Funcs[symbol] = func(args []Value) Value { return fn(context.Background(), args) }
		if reflect.TypeOf(bindings.Funcs[symbol]).NumIn() > 0 && reflect.TypeOf(bindings.Funcs[symbol]).In(0) == contextType {
			contextFuncs[symbol] = fn
		}
	}
	e.resolver.packages[importPath] = pkg
	if len(contextFuncs) > 0 {
		e.resolver.contextFuncs[importPath] = contextFuncs
	}
	return nil
}

var contextType = reflect.TypeFor[context.Context]()

func hostBinding(name string, fn reflect.Value) (*checker.FunctionDef, contextHostFunc, error) {
	if !token.IsIdentifier(name) || !token.IsExported(name) {
		return nil, nil, fmt.Errorf("expected an exported Go identifier")
	}
	if fn.Kind() != reflect.Func || fn.IsNil() || fn.Type().IsVariadic() {
		return nil, nil, fmt.Errorf("expected a non-nil, non-variadic Go function")
	}
	typ := fn.Type()
	def := &checker.FunctionDef{Name: name, ReturnType: checker.Void, ForeignResultShape: checker.ForeignResultDirect}
	start := 0
	if typ.NumIn() > 0 && typ.In(0) == contextType {
		start = 1
	}
	for i := start; i < typ.NumIn(); i++ {
		t := scalarType(typ.In(i))
		if t == nil {
			return nil, nil, fmt.Errorf("unsupported parameter %d type %s", i-start+1, typ.In(i))
		}
		def.Parameters = append(def.Parameters, checker.Parameter{Name: fmt.Sprintf("arg%d", i-start+1), Type: t})
	}
	errType := reflect.TypeFor[error]()
	switch typ.NumOut() {
	case 0:
	case 1, 2:
		first := scalarType(typ.Out(0))
		switch {
		case typ.NumOut() == 1 && typ.Out(0) == errType:
			def.ReturnType = checker.MakeResult(checker.Void, checker.BuiltinError)
			def.ForeignResultShape = checker.ForeignResultErrorOnly
		case first != nil && typ.NumOut() == 1:
			def.ReturnType = first
		case first != nil && typ.Out(1) == errType:
			def.ReturnType = checker.MakeResult(first, checker.BuiltinError)
			def.ForeignResultShape = checker.ForeignResultValueError
		case first != nil && typ.Out(1) == reflect.TypeFor[bool]():
			def.ReturnType = checker.MakeMaybe(first)
			def.ForeignResultShape = checker.ForeignResultValueBool
		default:
			return nil, nil, fmt.Errorf("unsupported result signature %s", typ)
		}
	default:
		return nil, nil, fmt.Errorf("unsupported result signature %s", typ)
	}
	return def, func(ctx context.Context, args []Value) Value {
		in := make([]reflect.Value, len(args)+start)
		if start != 0 {
			in[0] = reflect.ValueOf(ctx)
		}
		for i, v := range args {
			in[i+start] = toHost(v, typ.In(i+start))
		}
		out := fn.Call(in)
		switch def.ForeignResultShape {
		case checker.ForeignResultErrorOnly:
			if !out[0].IsNil() {
				return ErrVal(hostError(out[0].Interface().(error)))
			}
			return OkVal(VoidVal())
		case checker.ForeignResultValueError:
			if !out[1].IsNil() {
				return ErrVal(hostError(out[1].Interface().(error)))
			}
			return OkVal(fromHost(out[0]))
		case checker.ForeignResultValueBool:
			if !out[1].Bool() {
				return NoneVal()
			}
			return SomeVal(fromHost(out[0]))
		}
		if len(out) == 0 {
			return VoidVal()
		}
		return fromHost(out[0])
	}, nil
}

func scalarType(t reflect.Type) checker.Type {
	switch t {
	case reflect.TypeFor[int]():
		return checker.Int
	case reflect.TypeFor[bool]():
		return checker.Bool
	case reflect.TypeFor[string]():
		return checker.Str
	case reflect.TypeFor[float64]():
		return checker.Float64
	case reflect.TypeFor[byte]():
		return checker.Byte
	case reflect.TypeFor[rune]():
		return checker.Rune
	}
	return nil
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

func toHost(v Value, typ reflect.Type) reflect.Value {
	raw, err := marshalHost(v, typ)
	if err != nil {
		panic(err)
	}
	return raw
}

func marshalHost(v Value, typ reflect.Type) (reflect.Value, error) {
	if typ == reflect.TypeFor[struct{}]() && v.Kind == ValVoid {
		return reflect.Zero(typ), nil
	}
	raw := reflect.ValueOf(v.ToGoAny())
	if !raw.IsValid() || raw.Type() != typ {
		return reflect.Value{}, fmt.Errorf("Ard value does not match Go %s", typ)
	}
	return raw, nil
}
