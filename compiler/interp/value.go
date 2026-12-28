package interp

import (
	"errors"
	"fmt"
	ardrt "github.com/akonwi/ard/compiler/runtime"
	"math"
	"strconv"
	"strings"

	"github.com/akonwi/ard/compiler/air"
)

// ValueKind identifies the runtime representation stored in a Value.
type ValueKind uint8

const (
	ValVoid ValueKind = iota
	ValInt
	ValFloat
	ValBool
	ValByte
	ValRune
	ValStr
	ValEnum
	ValStruct
	ValTuple
	ValList
	ValMap
	ValMaybe
	ValResult
	ValUnion
	ValTraitObj
	ValClosure
	ValRef
	ValError
	ValForeign
)

// Value is a compact tagged runtime value used on the VM stack and in locals.
// Primitive scalars (Int, Float, Bool, Byte, Rune, Str, Enum, Void) are stored
// inline without interface boxing.
type Value struct {
	Kind ValueKind
	Num  int64
	Str  string
	Obj  any
}

func VoidVal() Value           { return Value{Kind: ValVoid} }
func IntVal(v int64) Value     { return Value{Kind: ValInt, Num: v} }
func FloatVal(v float64) Value { return Value{Kind: ValFloat, Num: int64(math.Float64bits(v))} }
func BoolVal(v bool) Value {
	if v {
		return Value{Kind: ValBool, Num: 1}
	}
	return Value{Kind: ValBool}
}
func ByteVal(v byte) Value     { return Value{Kind: ValByte, Num: int64(v)} }
func RuneVal(v rune) Value     { return Value{Kind: ValRune, Num: int64(v)} }
func StrVal(v string) Value    { return Value{Kind: ValStr, Str: v} }
func EnumVal(disc int64) Value { return Value{Kind: ValEnum, Num: disc} }

var nilHostError = new(struct{})

func ErrorVal(msg string) Value { return Value{Kind: ValError, Str: msg} }
func ForeignVal(v any) Value    { return Value{Kind: ValForeign, Obj: v} }

func (v Value) Float() float64 { return math.Float64frombits(uint64(v.Num)) }
func (v Value) Bool() bool     { return v.Num != 0 }

func SomeVal(v Value) Value {
	boxed := new(Value)
	*boxed = v
	return Value{Kind: ValMaybe, Num: 1, Obj: boxed}
}

func NoneVal() Value {
	return Value{Kind: ValMaybe, Num: 0}
}

func OkVal(v Value) Value {
	boxed := new(Value)
	*boxed = v
	return Value{Kind: ValResult, Num: 1, Obj: boxed}
}

func ErrVal(v Value) Value {
	boxed := new(Value)
	*boxed = v
	return Value{Kind: ValResult, Num: 0, Obj: boxed}
}

func UnionVal(tag uint32, v Value) Value {
	boxed := new(Value)
	*boxed = v
	return Value{Kind: ValUnion, Num: int64(tag), Obj: boxed}
}

func RefVal(ptr *Value) Value {
	return Value{Kind: ValRef, Obj: ptr}
}

func (v Value) Deref() Value {
	if v.Kind == ValRef {
		return *v.Obj.(*Value)
	}
	return v
}

func (v Value) RefPtr() *Value {
	return v.Obj.(*Value)
}

// StructVal stores an Ard struct instance's field values by AIR field index.
type StructVal struct {
	TypeID air.TypeID
	Fields []Value
}

// TupleVal stores an Ard tuple's element values in order.
type TupleVal struct {
	Elems []Value
}

// ListVal stores a mutable slice of Ard values.
type ListVal struct {
	Elems []Value
	// Array marks a fixed-size array, which holds its elements as a struct
	// holds its fields: a copy of it is a copy of them. A list's copy shares
	// them.
	Array bool
}

// MapKey is a comparable key for scalar/enum Ard map keys with zero allocations.
type MapKey struct {
	Kind ValueKind
	Num  int64
	Str  string
}

func makeMapKey(v Value) MapKey {
	return MapKey{Kind: v.Kind, Num: v.Num, Str: v.Str}
}

func (k MapKey) toValue() Value {
	return Value{Kind: k.Kind, Num: k.Num, Str: k.Str}
}

// MapVal stores an Ard map.
type MapVal struct {
	Entries map[MapKey]Value
}

func NewMapVal(capHint int) Value {
	return Value{Kind: ValMap, Obj: &MapVal{Entries: make(map[MapKey]Value, capHint)}}
}

func NewListVal(elems []Value) Value {
	return Value{Kind: ValList, Obj: &ListVal{Elems: elems}}
}

// ClosureVal represents a function value or closure with captured values/slots.
type ClosureVal struct {
	FnID     air.FunctionID
	Captures []Value
	TypeArgs []air.TypeID
}

// TraitObjVal represents a dynamic trait object value (or trait reference).
type TraitObjVal struct {
	TraitID air.TraitID
	ImplID  air.ImplID
	Value   Value
	Ref     *Value // non-nil when created via ExprTraitRefProject
}

// CloneValue produces a deep copy of value-typed aggregates (structs, tuples)
// and shallow-copies list headers so Ard value semantics are preserved.
func CloneValue(v Value) Value {
	switch v.Kind {
	case ValStruct:
		if v.Obj == nil {
			return v
		}
		src := v.Obj.(*StructVal)
		cp := make([]Value, len(src.Fields))
		for i, f := range src.Fields {
			cp[i] = CloneValue(f)
		}
		return Value{Kind: ValStruct, Num: v.Num, Obj: &StructVal{TypeID: src.TypeID, Fields: cp}}
	case ValTuple:
		if v.Obj == nil {
			return v
		}
		src := v.Obj.(*TupleVal)
		cp := make([]Value, len(src.Elems))
		for i, e := range src.Elems {
			cp[i] = CloneValue(e)
		}
		return Value{Kind: ValTuple, Obj: &TupleVal{Elems: cp}}
	case ValList:
		if v.Obj == nil {
			return v
		}
		src := v.Obj.(*ListVal)
		if src.Array {
			cp := make([]Value, len(src.Elems))
			for i, e := range src.Elems {
				cp[i] = CloneValue(e)
			}
			return Value{Kind: ValList, Obj: &ListVal{Elems: cp, Array: true}}
		}
		return Value{Kind: ValList, Obj: &ListVal{Elems: src.Elems}}
	default:
		return v
	}
}

// assignValue preserves subfield addresses when replacing a struct in place.
func assignValue(dst *Value, src Value) {
	if dst.Kind == ValStruct && src.Kind == ValStruct {
		old, next := dst.Obj.(*StructVal), src.Obj.(*StructVal)
		if old.TypeID == next.TypeID {
			snapshot := CloneValue(src).Obj.(*StructVal)
			for i := range old.Fields {
				assignValue(&old.Fields[i], snapshot.Fields[i])
			}
			return
		}
	}
	*dst = CloneValue(src)
}

// ValuesEqual checks Ard value equality.
func ValuesEqual(a, b Value) bool {
	if a.Kind != b.Kind {
		return false
	}
	switch a.Kind {
	case ValVoid:
		return true
	case ValInt, ValBool, ValByte, ValRune, ValEnum:
		return a.Num == b.Num
	case ValFloat:
		return a.Float() == b.Float()
	case ValStr, ValError:
		return a.Str == b.Str
	case ValMaybe:
		if a.Num != b.Num {
			return false
		}
		if a.Num == 0 {
			return true
		}
		return ValuesEqual(*a.Obj.(*Value), *b.Obj.(*Value))
	case ValResult:
		if a.Num != b.Num {
			return false
		}
		return ValuesEqual(*a.Obj.(*Value), *b.Obj.(*Value))
	case ValUnion:
		if a.Num != b.Num {
			return false
		}
		return ValuesEqual(*a.Obj.(*Value), *b.Obj.(*Value))
	case ValStruct:
		sa, sb := a.Obj.(*StructVal), b.Obj.(*StructVal)
		if sa.TypeID != sb.TypeID || len(sa.Fields) != len(sb.Fields) {
			return false
		}
		for i := range sa.Fields {
			if !ValuesEqual(sa.Fields[i], sb.Fields[i]) {
				return false
			}
		}
		return true
	case ValTuple:
		ta, tb := a.Obj.(*TupleVal), b.Obj.(*TupleVal)
		if len(ta.Elems) != len(tb.Elems) {
			return false
		}
		for i := range ta.Elems {
			if !ValuesEqual(ta.Elems[i], tb.Elems[i]) {
				return false
			}
		}
		return true
	case ValList:
		la, lb := a.Obj.(*ListVal), b.Obj.(*ListVal)
		if len(la.Elems) != len(lb.Elems) {
			return false
		}
		for i := range la.Elems {
			if !ValuesEqual(la.Elems[i], lb.Elems[i]) {
				return false
			}
		}
		return true
	case ValForeign:
		return a.Obj == b.Obj
	default:
		return a.Obj == b.Obj && a.Num == b.Num && a.Str == b.Str
	}
}

// ValueToString renders an Ard value for string interpolation / ExprToStr.
func ValueToString(v Value) string {
	switch v.Kind {
	case ValVoid:
		return ""
	case ValInt:
		return strconv.FormatInt(v.Num, 10)
	case ValFloat:
		// The fewest digits that read back as the same number, as every
		// target writes a float.
		return ardrt.FloatText(v.Float(), 64)
	case ValBool:
		if v.Num != 0 {
			return "true"
		}
		return "false"
	case ValByte:
		return strconv.FormatUint(uint64(byte(v.Num)), 10)
	case ValRune:
		return string(rune(v.Num))
	case ValStr, ValError:
		return v.Str
	case ValEnum:
		return strconv.FormatInt(v.Num, 10)
	case ValRef:
		return ValueToString(*v.Obj.(*Value))
	case ValMaybe:
		if v.Num == 0 {
			return "none"
		}
		return ValueToString(*v.Obj.(*Value))
	case ValResult:
		return ValueToString(*v.Obj.(*Value))
	case ValUnion:
		return ValueToString(*v.Obj.(*Value))
	case ValList:
		l := v.Obj.(*ListVal)
		var sb strings.Builder
		sb.WriteByte('[')
		for i, e := range l.Elems {
			if i > 0 {
				sb.WriteString(", ")
			}
			sb.WriteString(ValueToString(e))
		}
		sb.WriteByte(']')
		return sb.String()
	case ValForeign:
		return fmt.Sprint(v.Obj)
	default:
		return fmt.Sprint(v.Obj)
	}
}

// ToGoAny converts an Ard Value into an ordinary Go any value (for fmt.Sprintf, etc.).
func (v Value) ToGoAny() any {
	switch v.Kind {
	case ValVoid:
		return nil
	case ValInt:
		return int(v.Num)
	case ValFloat:
		return v.Float()
	case ValBool:
		return v.Num != 0
	case ValByte:
		return byte(v.Num)
	case ValRune:
		return rune(v.Num)
	case ValStr:
		return v.Str
	case ValError:
		if v.Obj == nilHostError {
			return nil
		}
		if v.Obj != nil {
			return v.Obj
		}
		return errors.New(v.Str)
	case ValEnum:
		return int(v.Num)
	case ValRef:
		return (*v.Obj.(*Value)).ToGoAny()
	case ValForeign:
		return v.Obj
	default:
		return ValueToString(v)
	}
}
