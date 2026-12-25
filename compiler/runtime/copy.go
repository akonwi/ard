package runtime

import (
	"reflect"
	"unsafe"
)

// Copy returns a deep copy of value: `value.copy()` in Ard. The copy shares
// no list, map, or boxed storage with value. The checker only accepts types
// built from scalars, strings, lists, maps, structs, tuples, unions, Maybe,
// Result, and channels, so those are the shapes handled here. A string is
// immutable and a channel is shared by design; both are copied as they are.
func Copy[T any](value T) T {
	out := reflect.New(reflect.TypeFor[T]()).Elem()
	out.Set(reflect.ValueOf(&value).Elem())
	copyInPlace(out)
	return out.Interface().(T)
}

// copier is a value that copies itself: a union whose members share slot
// banks, which hold pointers as unsafe.Pointer that reflection cannot follow.
type copier interface {
	ArdCopy() any
}

var copierType = reflect.TypeFor[copier]()

// copyInPlace replaces the storage that v refers to with a duplicate. v must
// be addressable.
func copyInPlace(v reflect.Value) {
	if v.Kind() == reflect.Struct && v.Type().Implements(copierType) {
		v.Set(reflect.ValueOf(v.Interface().(copier).ArdCopy()))
		return
	}
	switch v.Kind() {
	case reflect.Slice:
		if v.IsNil() {
			return
		}
		out := reflect.MakeSlice(v.Type(), v.Len(), v.Len())
		reflect.Copy(out, v)
		if holdsStorage(v.Type().Elem()) {
			for i := 0; i < out.Len(); i++ {
				copyInPlace(out.Index(i))
			}
		}
		v.Set(out)
	case reflect.Array:
		if holdsStorage(v.Type().Elem()) {
			for i := 0; i < v.Len(); i++ {
				copyInPlace(v.Index(i))
			}
		}
	case reflect.Map:
		if v.IsNil() {
			return
		}
		out := reflect.MakeMapWithSize(v.Type(), v.Len())
		iter := v.MapRange()
		for iter.Next() {
			out.SetMapIndex(copyOf(iter.Key()), copyOf(iter.Value()))
		}
		v.Set(out)
	case reflect.Pointer:
		// A Maybe is a pointer to its value, and a struct that contains
		// itself reaches the inner value through one.
		if v.IsNil() {
			return
		}
		out := reflect.New(v.Type().Elem())
		out.Elem().Set(v.Elem())
		copyInPlace(out.Elem())
		v.Set(out)
	case reflect.Interface:
		// A union value holds one of its member types.
		if v.IsNil() {
			return
		}
		v.Set(copyOf(v.Elem()))
	case reflect.Struct:
		for i := 0; i < v.NumField(); i++ {
			field := v.Field(i)
			if !holdsStorage(field.Type()) {
				continue
			}
			// Reflection refuses to set an unexported field, so it is
			// reached by address instead.
			copyInPlace(reflect.NewAt(field.Type(), unsafe.Pointer(field.UnsafeAddr())).Elem())
		}
	}
}

// copyOf returns a deep copy of v, which need not be addressable.
func copyOf(v reflect.Value) reflect.Value {
	if !holdsStorage(v.Type()) {
		return v
	}
	out := reflect.New(v.Type()).Elem()
	out.Set(v)
	copyInPlace(out)
	return out
}

// holdsStorage reports whether a value of the type can refer to storage that
// a deep copy has to duplicate.
func holdsStorage(t reflect.Type) bool {
	if t.Kind() == reflect.Struct && t.Implements(copierType) {
		return true
	}
	switch t.Kind() {
	case reflect.Slice, reflect.Map, reflect.Pointer, reflect.Interface:
		return true
	case reflect.Array:
		return holdsStorage(t.Elem())
	case reflect.Struct:
		for i := 0; i < t.NumField(); i++ {
			if holdsStorage(t.Field(i).Type) {
				return true
			}
		}
	}
	return false
}
