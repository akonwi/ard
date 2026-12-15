package interp

import (
	"fmt"
	"go/token"
	"reflect"
	"sort"
	"strings"

	"github.com/akonwi/ard/compiler/air"
	"github.com/akonwi/ard/compiler/checker"
	"github.com/akonwi/ard/compiler/parse"
)

type hostSchema struct {
	pkg      *checker.GoPackage
	types    map[reflect.Type]checker.Type
	visiting map[reflect.Type]bool
	height   map[reflect.Type]int
}

func (s *hostSchema) project(typ reflect.Type, depth int) (out checker.Type, err error) {
	if s.visiting[typ] || depth == maxBoundaryDepth {
		return nil, fmt.Errorf("recursive or too-deep host schema at %s", typ)
	}
	if t := s.types[typ]; t != nil {
		if depth+s.height[typ] > maxBoundaryDepth {
			return nil, fmt.Errorf("too-deep host schema at %s", typ)
		}
		return t, nil
	}
	s.visiting[typ] = true
	height := 1
	defer func() {
		delete(s.visiting, typ)
		if err == nil {
			s.types[typ] = out
			s.height[typ] = height
		}
	}()
	child := func(t reflect.Type) (checker.Type, error) {
		projected, err := s.project(t, depth+1)
		if err == nil {
			height = max(height, 1+s.height[t])
		}
		return projected, err
	}
	switch goScalarKind(typ) {
	case air.TypeInt:
		return checker.Int, nil
	case air.TypeBool:
		return checker.Bool, nil
	case air.TypeStr:
		return checker.Str, nil
	case air.TypeFloat64:
		return checker.Float64, nil
	case air.TypeByte:
		return checker.Byte, nil
	case air.TypeRune:
		return checker.Rune, nil
	}
	switch {
	case typ == goErrorType:
		return checker.BuiltinError, nil
	case typ == reflect.TypeFor[struct{}]():
		return checker.Void, nil
	}
	if success, failure, ok := containerTypes(typ); ok {
		value, err := child(success)
		if err != nil {
			return nil, err
		}
		if failure == nil {
			return checker.MakeMaybe(value), nil
		}
		problem, err := child(failure)
		if err != nil {
			return nil, err
		}
		return checker.MakeResult(value, problem), nil
	}
	switch typ.Kind() {
	case reflect.Slice:
		value, err := child(typ.Elem())
		if err != nil {
			return nil, err
		}
		return checker.MakeList(value), nil
	case reflect.Map:
		switch goScalarKind(typ.Key()) {
		case air.TypeInt, air.TypeBool, air.TypeStr, air.TypeRune, air.TypeByte:
		default:
			return nil, fmt.Errorf("unsupported host map key %s", typ.Key())
		}
		key, err := child(typ.Key())
		if err != nil {
			return nil, err
		}
		value, err := child(typ.Elem())
		if err != nil {
			return nil, err
		}
		return checker.MakeMap(key, value), nil
	case reflect.Struct:
		if !token.IsExported(typ.Name()) || !isArdRecordIdentifier(typ.Name()) {
			return nil, fmt.Errorf("expected a named, exported record, got %s", typ)
		}
		if s.pkg.Types[typ.Name()] != nil {
			return nil, fmt.Errorf("conflicting record name %s", typ.Name())
		}
		fields, err := goRecordFields(typ)
		if err != nil {
			return nil, err
		}
		def := &checker.StructDef{Name: typ.Name(), ModulePath: "go:" + s.pkg.Path, Fields: make(map[string]checker.Type, len(fields))}
		names := make([]string, 0, len(fields))
		for name := range fields {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			if !isArdRecordIdentifier(name) {
				return nil, fmt.Errorf("Go %s: field name %q is not an Ard identifier", typ, name)
			}
			f, err := child(typ.Field(fields[name]).Type)
			if err != nil {
				return nil, fmt.Errorf("%s.%s: %w", typ, name, err)
			}
			def.Fields[name] = f
		}
		if s.pkg.Types[typ.Name()] != nil {
			return nil, fmt.Errorf("conflicting record name %s", typ.Name())
		}
		s.pkg.Types[typ.Name()] = def
		return def, nil
	}
	return nil, fmt.Errorf("unsupported Go boundary type %s", typ)
}

func isArdRecordIdentifier(s string) bool {
	if !token.IsIdentifier(s) || s == "_" {
		return false
	}
	// Check the frontend's identifier rules in the actual record field position.
	return len(parse.Parse([]byte("struct Record { "+s+": Int }"), "host.ard").Errors) == 0
}

func containerTypes(t reflect.Type) (success, failure reflect.Type, ok bool) {
	if t.Kind() != reflect.Struct || t.PkgPath() != reflect.TypeFor[Maybe[int]]().PkgPath() ||
		!(strings.HasPrefix(t.Name(), "Maybe[") || strings.HasPrefix(t.Name(), "Result[")) || !t.Implements(aggregateABIType) {
		return nil, nil, false
	}
	success, failure = reflect.Zero(t).Interface().(aggregateABI).abiTypes()
	return success, failure, true
}
