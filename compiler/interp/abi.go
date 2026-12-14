package interp

import (
	"fmt"
	"reflect"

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

func (p *Program) checkAggregate(info air.TypeInfo, typ reflect.Type) error {
	if !typ.Implements(aggregateABIType) || typ.Kind() != reflect.Struct {
		return fmt.Errorf("Ard %s requires an interp.Maybe or interp.Result type, got %s", info.Name, typ)
	}
	success, failure := reflect.Zero(typ).Interface().(aggregateABI).abiTypes()
	if info.Kind == air.TypeMaybe && failure == nil {
		return p.checkBoundaryType(info.Elem, success)
	}
	if info.Kind == air.TypeResult && failure != nil {
		if err := p.checkBoundaryType(info.Value, success); err != nil {
			return err
		}
		return p.checkBoundaryType(info.Error, failure)
	}
	return fmt.Errorf("Ard %s cannot be marshalled as %s", info.Name, typ)
}

func fromBoundary(v reflect.Value) Value {
	switch {
	case v.Type() == goErrorType:
		if v.IsNil() {
			return Value{Kind: ValError}
		}
		return hostError(v.Interface().(error))
	case v.Type() == reflect.TypeFor[struct{}]():
		return VoidVal()
	case v.Type().Implements(aggregateABIType):
		if some := v.FieldByName("Some"); some.IsValid() {
			if some.Bool() {
				return SomeVal(fromBoundary(v.FieldByName("Value")))
			}
			return NoneVal()
		}
		if v.FieldByName("Ok").Bool() {
			return OkVal(fromBoundary(v.FieldByName("Value")))
		}
		return ErrVal(fromBoundary(v.FieldByName("Err")))
	default:
		return fromHost(v)
	}
}

func toBoundary(v Value, typ reflect.Type) (reflect.Value, error) {
	if typ == goErrorType && v.Kind == ValError {
		val := reflect.New(typ).Elem()
		if err := v.ToGoAny(); err != nil {
			val.Set(reflect.ValueOf(err))
		}
		return val, nil
	}
	if !typ.Implements(aggregateABIType) {
		return marshalHost(v, typ)
	}
	out := reflect.New(typ).Elem()
	var field reflect.Value
	switch v.Kind {
	case ValMaybe:
		if v.Num == 0 {
			return out, nil
		}
		out.FieldByName("Some").SetBool(true)
		field = out.FieldByName("Value")
	case ValResult:
		ok := v.Num != 0
		out.FieldByName("Ok").SetBool(ok)
		if ok {
			field = out.FieldByName("Value")
		} else {
			field = out.FieldByName("Err")
		}
	default:
		return reflect.Value{}, fmt.Errorf("Ard value does not match Go %s", typ)
	}
	payload, err := toBoundary(*v.Obj.(*Value), field.Type())
	if err != nil {
		return reflect.Value{}, err
	}
	field.Set(payload)
	return out, nil
}

func hostError(err error) Value { return Value{Kind: ValError, Str: err.Error(), Obj: err} }
