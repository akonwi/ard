package cimport

import (
	"errors"
	"fmt"
	"strconv"
)

// layouts lays out in Go each complete struct the declarations reach, as
// cgo does from the headers' debug information: C gives each field's
// offset and the struct's size, and the struct in Go holds the fields at
// those offsets, with padding fields named `_` where C leaves more room
// than Go would. A field Go cannot place where C does, misaligned as in a
// packed struct, is dropped, as is a zero-sized field at the end, such as
// a flexible array; padding takes their bytes. Size, Align and each
// field's Offset are then the struct's layout in Go, which the binding
// asserts is C's.
//
// A struct whose layout clang cannot give, or which holds a field Go
// cannot size, keeps a Size of 0: the binding asserts nothing of it.
func (c *clangRun) layouts(r *clangReader, decls *Decls) error {
	// Every struct reached, under the spelling it is asked for by. A
	// typedef's copy of a struct, which the reader makes to name it,
	// shares the struct's fields and is laid out with it.
	instances := map[string][]*Type{}
	seen := map[*Type]bool{}
	var walk func(t *Type)
	walk = func(t *Type) {
		if t == nil || seen[t] {
			return
		}
		seen[t] = true
		if t.Kind == Struct {
			if spelling := r.structSpelling(t); spelling != "" {
				instances[spelling] = append(instances[spelling], t)
			}
		}
		walk(t.Elem)
		for _, field := range t.Fields {
			walk(field.Type)
		}
	}
	for _, name := range sortedKeys(decls.Functions) {
		for _, p := range decls.Functions[name].Params {
			walk(p)
		}
		walk(decls.Functions[name].Result)
	}
	for _, name := range sortedKeys(decls.Types) {
		walk(decls.Types[name])
	}
	for _, name := range sortedKeys(decls.Variables) {
		walk(decls.Variables[name])
	}
	if len(instances) == 0 {
		return nil
	}
	spellings := sortedKeys(instances)
	// C's layout of each, by enumerators clang evaluates: the size, and
	// each named field's offset. A macro named like a field is put aside
	// while its offset is read, so that the field is read, not the macro.
	type query struct {
		spelling string
		field    int
	}
	queries := map[string]query{}
	unit, _, err := c.probe("layouts.c", spellings, func(spelling string) string {
		fields := instances[spelling][0].Fields
		key := fmt.Sprintf("__ard_l%d", len(queries))
		queries[key] = query{spelling, -1}
		text := fmt.Sprintf("enum { %s = sizeof(%s) };", key, spelling)
		for i, field := range fields {
			if field.Name == "" {
				continue
			}
			key := fmt.Sprintf("__ard_l%d", len(queries))
			queries[key] = query{spelling, i}
			text += fmt.Sprintf("\n#pragma push_macro(%[1]q)\n#undef %[1]s\nenum { %[2]s = __builtin_offsetof(%[3]s, %[1]s) };\n#pragma pop_macro(%[1]q)", field.Name, key, spelling)
		}
		return text
	})
	var compiler *CompilerError
	if errors.As(err, &compiler) {
		// clang rejects what no one struct's lines account for: the
		// structs keep no layout, and the binding asserts none.
		return nil
	}
	if err != nil {
		return err
	}
	type cLayout struct {
		size    int64
		offsets []int64
		known   []bool
	}
	cLayouts := map[string]*cLayout{}
	for _, n := range unit.Inner {
		for _, enumerator := range n.Inner {
			q, ok := queries[enumerator.Name]
			if !ok {
				continue
			}
			text, ok := evaluated(enumerator)
			if !ok {
				continue
			}
			value, err := strconv.ParseInt(text, 10, 64)
			if err != nil {
				continue
			}
			l := cLayouts[q.spelling]
			if l == nil {
				fields := len(instances[q.spelling][0].Fields)
				l = &cLayout{size: -1, offsets: make([]int64, fields), known: make([]bool, fields)}
				cLayouts[q.spelling] = l
			}
			if q.field < 0 {
				l.size = value
			} else {
				l.offsets[q.field], l.known[q.field] = value, true
			}
		}
	}

	ptr := int64(r.sizes.pointer / 8)
	type goLayout struct {
		fields      []Field
		size, align int64
		ok          bool
	}
	laidOut := map[string]*goLayout{}
	var layout func(spelling string) *goLayout
	// sizeAlign is the size and alignment in Go of a field of type t, as
	// cgo gives them: a number aligned to its size, up to a pointer's.
	var sizeAlign func(t *Type) (int64, int64, bool)
	sizeAlign = func(t *Type) (int64, int64, bool) {
		switch t.Kind {
		case Bool:
			return 1, 1, true
		case Int, Float:
			size := int64(t.Bits / 8)
			return size, max(1, min(size, ptr)), size > 0
		case Pointer, FuncPointer:
			return ptr, ptr, true
		case Array:
			size, align, ok := sizeAlign(t.Elem)
			return size * t.Len, align, ok
		case Struct:
			if l := layout(r.structSpelling(t)); l.ok {
				return l.size, l.align, true
			}
		}
		return 0, 0, false
	}
	layout = func(spelling string) *goLayout {
		if l, ok := laidOut[spelling]; ok {
			return l
		}
		// A struct cannot hold itself; until it is laid out, it is not.
		l := &goLayout{}
		laidOut[spelling] = l
		cl := cLayouts[spelling]
		if spelling == "" || cl == nil || cl.size < 0 {
			return l
		}
		var sizes []int64
		pad := func(at, n int64) {
			l.fields = append(l.fields, Field{Name: "_", Cgo: "_", Offset: at, Type: &Type{Kind: Array, Len: n, Elem: &Type{Kind: Int, Bits: 8}}})
			sizes = append(sizes, n)
		}
		off, align := int64(0), int64(1)
		for i, field := range instances[spelling][0].Fields {
			if !cl.known[i] {
				return l
			}
			size, fieldAlign, ok := sizeAlign(field.Type)
			if !ok {
				return l
			}
			at := cl.offsets[i]
			if at%fieldAlign != 0 {
				// Misaligned, as in a packed struct: cgo drops it.
				continue
			}
			from := off
			off = (off + fieldAlign - 1) / fieldAlign * fieldAlign
			if at > off {
				pad(from, at-from)
				off = at
			}
			if at < off {
				continue
			}
			field.Offset = off
			l.fields = append(l.fields, field)
			sizes = append(sizes, size)
			off += size
			align = max(align, fieldAlign)
		}
		if off < cl.size {
			pad(off, cl.size-off)
			off = cl.size
		}
		// Go pads a struct whose last field has no size, which C does
		// not, so cgo drops such a field.
		for off > 0 && len(sizes) > 0 && sizes[len(sizes)-1] == 0 {
			l.fields, sizes = l.fields[:len(l.fields)-1], sizes[:len(sizes)-1]
		}
		if off != cl.size {
			return l
		}
		l.size, l.align, l.ok = (off+align-1)/align*align, align, true
		return l
	}
	for _, spelling := range spellings {
		l := layout(spelling)
		if !l.ok {
			continue
		}
		for _, t := range instances[spelling] {
			t.Fields = append([]Field(nil), l.fields...)
			t.Size, t.Align = l.size, l.align
		}
	}
	return nil
}

// structSpelling is how C spells a complete struct the reader made: as it
// was reached, by its tag, or by the typedef or macro that names it.
func (r *clangReader) structSpelling(t *Type) string {
	if spelling, ok := r.structs[t]; ok {
		return spelling
	}
	if t.Tag != "" {
		return cSpelling(t.Tag)
	}
	return t.Name
}
