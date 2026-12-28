package interp

import (
	"errors"
	"math/bits"
	"strings"
	"sync/atomic"
)

// ErrMemoryLimit is returned when a call exhausts its logical allocation budget.
var ErrMemoryLimit = errors.New("Ard memory limit exceeded")

// These prices are logical estimates, not measurements of the Go heap.
const (
	memoryValue          = 48
	memoryObject         = 64
	memoryMapEntry       = 128
	memoryFrame          = 64
	memoryTypeID         = 4
	initialStackSize     = 4096
	initialFrameCapacity = 256
)

type memoryBudget struct{ remaining atomic.Uint64 }

func newMemoryBudget(limit uint64) *memoryBudget {
	if limit == 0 {
		return nil
	}
	b := new(memoryBudget)
	b.remaining.Store(limit)
	return b
}

func (c *executionControl) allocate(bytes uint64) {
	if c == nil || c.memory == nil || bytes == 0 {
		return
	}
	remaining := &c.memory.remaining
	for {
		available := remaining.Load()
		if bytes > available {
			panic(ErrMemoryLimit)
		}
		if remaining.CompareAndSwap(available, available-bytes) {
			return
		}
	}
}

func (c *executionControl) allocateItems(n, bytes uint64) {
	if c == nil || c.memory == nil {
		return
	}
	hi, lo := bits.Mul64(n, bytes)
	if hi != 0 {
		panic(ErrMemoryLimit)
	}
	c.allocate(lo)
}

func recoverMemoryLimit(err *error) {
	if r := recover(); r != nil {
		if r != ErrMemoryLimit {
			panic(r)
		}
		*err = ErrMemoryLimit
	}
}

func (c *executionControl) allocValues(n int) []Value {
	if n >= 0 {
		c.allocateItems(uint64(n), memoryValue)
	}
	return make([]Value, n)
}

func (c *executionControl) allocValue() *Value {
	c.allocate(memoryValue)
	return new(Value)
}

func (c *executionControl) some(v Value) Value {
	c.allocate(memoryValue)
	return SomeVal(v)
}

func (c *executionControl) cloneValue(v Value) Value {
	if c != nil && c.memory != nil {
		c.chargeClone(v)
	}
	return CloneValue(v)
}

// deepCopy returns a copy of v that shares no storage with it: `v.copy()`.
// Unlike cloneValue it duplicates list and map storage, at every depth. The
// checker only allows it on values made of scalars, strings, lists, maps,
// structs, tuples, unions, Maybe, Result, and channels; anything without
// storage of its own is returned as it is.
func (c *executionControl) deepCopy(v Value) Value {
	if v.Obj == nil {
		return v
	}
	copyAll := func(values []Value) []Value {
		out := c.allocValues(len(values))
		for i, value := range values {
			out[i] = c.deepCopy(value)
		}
		return out
	}
	switch v.Kind {
	case ValList:
		c.allocate(memoryObject)
		list := v.Obj.(*ListVal)
		return Value{Kind: ValList, Obj: &ListVal{Elems: copyAll(list.Elems), Array: list.Array}}
	case ValMap:
		entries := v.Obj.(*MapVal).Entries
		c.allocate(memoryObject)
		c.allocateItems(uint64(len(entries)), memoryMapEntry)
		out := &MapVal{Entries: make(map[MapKey]Value, len(entries))}
		for key, value := range entries {
			out.Entries[key] = c.deepCopy(value)
		}
		return Value{Kind: ValMap, Obj: out}
	case ValStruct:
		src := v.Obj.(*StructVal)
		c.allocate(memoryObject)
		return Value{Kind: ValStruct, Num: v.Num, Obj: &StructVal{TypeID: src.TypeID, Fields: copyAll(src.Fields)}}
	case ValTuple:
		c.allocate(memoryObject)
		return Value{Kind: ValTuple, Obj: &TupleVal{Elems: copyAll(v.Obj.(*TupleVal).Elems)}}
	case ValMaybe, ValResult, ValUnion:
		// Each keeps its payload in a cell of its own.
		cell := c.allocValue()
		*cell = c.deepCopy(*v.Obj.(*Value))
		return Value{Kind: v.Kind, Num: v.Num, Obj: cell}
	}
	return v
}

// Match CloneValue's copy semantics: list backing arrays and reference cells
// remain shared, while struct and tuple payloads are copied recursively.
func (c *executionControl) chargeClone(v Value) {
	if v.Obj == nil {
		return
	}
	var members []Value
	switch v.Kind {
	case ValList:
		list := v.Obj.(*ListVal)
		if !list.Array {
			c.allocate(memoryObject)
			return
		}
		members = list.Elems
	case ValStruct:
		members = v.Obj.(*StructVal).Fields
	case ValTuple:
		members = v.Obj.(*TupleVal).Elems
	default:
		return
	}
	c.allocate(memoryObject)
	c.allocateItems(uint64(len(members)), memoryValue)
	for _, member := range members {
		c.chargeClone(member)
	}
}

func (c *executionControl) assignValue(dst *Value, src Value) {
	if c == nil || c.memory == nil {
		assignValue(dst, src)
		return
	}
	// Preserve the same subfield addresses as assignValue.
	if dst.Kind == ValStruct && src.Kind == ValStruct {
		old, next := dst.Obj.(*StructVal), src.Obj.(*StructVal)
		if old.TypeID == next.TypeID {
			snapshot := c.cloneValue(src).Obj.(*StructVal)
			for i := range old.Fields {
				c.assignValue(&old.Fields[i], snapshot.Fields[i])
			}
			return
		}
	}
	*dst = c.cloneValue(src)
}

func (c *executionControl) pushList(elems []Value, v Value) []Value {
	if c != nil && c.memory != nil && len(elems) == cap(elems) {
		// Charge a logical growth estimate, keeping append's capacity and
		// any sharing of its backing array the same as in unlimited mode.
		c.allocateItems(uint64(len(elems))+1, 2*memoryValue)
	}
	return append(elems, v)
}

func (c *executionControl) replaceString(s, old, replacement string, n int) string {
	if c != nil && c.memory != nil && old != replacement {
		matches := strings.Count(s, old)
		if n >= 0 {
			matches = min(matches, n)
		}
		if matches != 0 {
			// Every match removes len(old) bytes (zero for the empty pattern).
			c.allocate(uint64(len(s) - matches*len(old)))
			c.allocateItems(uint64(matches), uint64(len(replacement)))
		}
	}
	return strings.Replace(s, old, replacement, n)
}

func (c *executionControl) stringify(v Value) string {
	if c != nil && c.memory != nil {
		c.chargeString(v, false)
	}
	return ValueToString(v)
}

func (c *executionControl) chargeString(v Value, copied bool) {
	switch v.Kind {
	case ValVoid:
	case ValStr, ValError:
		if copied {
			c.allocate(uint64(len(v.Str)))
		}
	case ValFloat:
		// FormatFloat with 'f', -1 prints at most 327 bytes for a float64.
		c.allocate(328)
	case ValInt, ValEnum, ValByte, ValRune, ValBool:
		c.allocate(24)
	case ValRef, ValResult, ValUnion:
		c.chargeString(*v.Obj.(*Value), copied)
	case ValMaybe:
		if v.Num != 0 {
			c.chargeString(*v.Obj.(*Value), copied)
		}
	case ValList:
		elems := v.Obj.(*ListVal).Elems
		c.allocate(2)
		c.allocateItems(uint64(len(elems)), 2)
		for _, elem := range elems {
			c.chargeString(elem, true)
		}
	default:
		// fmt.Sprint can invoke arbitrary Go code on foreign values. Its actual
		// allocation is outside the VM's logical estimate.
		c.allocate(memoryObject)
	}
}

func (c *executionControl) pushFrame(frames []callFrame, f callFrame) []callFrame {
	if c != nil && c.memory != nil && len(frames) == cap(frames) {
		capacity := growthCapacity(len(frames))
		c.allocateItems(uint64(capacity), memoryFrame)
		grown := make([]callFrame, len(frames), capacity)
		copy(grown, frames)
		frames = grown
	}
	return append(frames, f)
}

func growthCapacity(n int) int {
	if n <= int(^uint(0)>>1)/2 {
		return max(1, n*2)
	}
	return n + 1
}

// Precharge the formatted panic message before unwinding: VM.run adds the
// execution prefix, and async callers may wrap the resulting error again.
func (c *executionControl) panicArd(message string) {
	c.allocate(memoryObject)
	c.allocateItems(uint64(len(message)), 4)
	panic(&vmPanicError{msg: message})
}
