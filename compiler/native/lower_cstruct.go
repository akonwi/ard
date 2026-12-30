package native

// C structs on the native target (ADR 0136).
//
// The checker sees a C struct as the Go struct cimport.GenerateBinding
// declares for it, C_<name>, whose fields are C's in C's order. This target
// holds one as a struct of the same fields, in the same order: its mirror,
// which the program's C lays out as C lays out the struct, field by field.
// That is not so for a struct C lays out some other way, packed or
// over-aligned, so the C file made for the struct's import asserts that C
// lays out the struct as the program lays out the mirror: its size, its
// alignment, and each field's offset and size (cshim.go). A struct that
// differs fails the build, by name, rather than being read wrong.

import (
	"fmt"
	"go/types"
	"strings"

	"github.com/akonwi/ard/compiler/air"
	"github.com/akonwi/ard/compiler/cimport"
)

// cStruct is a C struct the program holds.
type cStruct struct {
	// t is the mirror, and cName C's spelling of the struct, such as `pt`
	// or `struct point`.
	t     *Type
	cName string
	// fields are the mirror's fields by their Go names, such as C_x, and
	// cFields C's names for them, "" for padding.
	fields  map[string]int
	cFields []string
	// size, align and offsets are the mirror's layout (cLayout).
	size, align int64
	offsets     []int64
}

// isCStruct reports whether a foreign type is a struct of a C import.
func isCStruct(info *air.TypeInfo) bool {
	return info.Kind == air.TypeForeignType && info.ForeignStruct && !info.ForeignPointer &&
		cimport.IsGoPath(info.ForeignNamespace) && info.ForeignNamespace != cimport.RuntimeModulePath
}

// cStructOf is the C struct a foreign type names.
func (l *lowerer) cStructOf(info *air.TypeInfo) (*cStruct, error) {
	imp := l.cimports.Lookup(info.ForeignNamespace)
	if imp == nil || imp.pkg == nil {
		return nil, fmt.Errorf("native: no C import %s", info.ForeignNamespace)
	}
	obj, ok := imp.pkg.Scope().Lookup(info.ForeignSymbol).(*types.TypeName)
	if !ok {
		return nil, fmt.Errorf("native: no C type %s in %s", info.ForeignSymbol, info.ForeignNamespace)
	}
	named, ok := types.Unalias(obj.Type()).(*types.Named)
	if !ok {
		return nil, fmt.Errorf("native: C type %s is not a struct", info.ForeignSymbol)
	}
	return l.cStructNamed(imp, named)
}

// cStructNamed is the C struct whose Go struct is named.
func (l *lowerer) cStructNamed(imp *CImport, named *types.Named) (*cStruct, error) {
	if s, ok := l.cStructs[named]; ok {
		if s == nil {
			return nil, fmt.Errorf("native: C struct %s contains itself", named.Obj().Name())
		}
		return s, nil
	}
	goStruct, ok := named.Underlying().(*types.Struct)
	if !ok {
		return nil, fmt.Errorf("native: C type %s is not a struct", named.Obj().Name())
	}
	decl := cStructDecl(imp.Decls, named.Obj().Name())
	ardName, _ := cimport.ArdName(named.Obj().Name())
	if decl == nil || decl.Name == "" {
		return nil, fmt.Errorf("native: no C declaration of the struct %s", ardName)
	}
	if goStruct.NumFields() == 0 {
		return nil, fmt.Errorf("native: C struct %s has no fields", decl.Name)
	}
	cNames := map[string]string{}
	for _, field := range decl.Fields {
		if field.Name != "_" {
			cNames[cimport.GoPrefix+field.Name] = field.Name
		}
	}
	l.cStructs[named] = nil
	s := &cStruct{cName: decl.Name, fields: map[string]int{}}
	fields := make([]Field, goStruct.NumFields())
	for i := range goStruct.NumFields() {
		field := goStruct.Field(i)
		t, err := l.cFieldType(imp, field.Type())
		if err != nil {
			delete(l.cStructs, named)
			return nil, fmt.Errorf("native: field %s of C's %s: %w", strings.TrimPrefix(field.Name(), cimport.GoPrefix), decl.Name, err)
		}
		cName := ""
		if field.Name() != "_" {
			if cName = cNames[field.Name()]; cName == "" {
				delete(l.cStructs, named)
				return nil, fmt.Errorf("native: no field %s in C's %s", strings.TrimPrefix(field.Name(), cimport.GoPrefix), decl.Name)
			}
			s.fields[field.Name()] = i
		}
		fields[i] = Field{Name: fmt.Sprintf("f%d_%s", i, cIdent(cName)), Type: t}
		s.cFields = append(s.cFields, cName)
	}
	s.t = l.declare(&Type{Kind: KindStruct, Name: l.symbol("ard_cs", decl.Name), Fields: fields})
	s.size, s.align = cLayout(s.t)
	s.offsets = cOffsets(s.t)
	l.cStructs[named] = s
	// The struct's import checks its layout, whether or not the program
	// calls the import's functions.
	unit := l.cUnit(imp)
	unit.Structs = append(unit.Structs, s)
	return s, nil
}

// cFieldType is the mirror's type for a field of Go type t, which is the
// type the program holds the field's value as.
func (l *lowerer) cFieldType(imp *CImport, t types.Type) (*Type, error) {
	t = types.Unalias(t)
	if named, ok := t.(*types.Named); ok {
		if pkg := named.Obj().Pkg(); pkg != nil && pkg.Path() == cimport.RuntimeModulePath {
			// c::Pointer, or a typed pointer, held as an integer.
			if _, ok := named.Underlying().(*types.Basic); ok {
				return l.u64, nil
			}
		}
		if _, ok := named.Underlying().(*types.Struct); ok {
			s, err := l.cStructNamed(imp, named)
			if err != nil {
				return nil, err
			}
			return s.t, nil
		}
	}
	switch u := t.Underlying().(type) {
	case *types.Basic:
		switch u.Kind() {
		case types.Bool, types.Uint8:
			return l.u8, nil
		case types.Int8:
			return l.i8, nil
		case types.Int16:
			return l.i16, nil
		case types.Uint16:
			return l.u16, nil
		case types.Int32:
			return l.i32, nil
		case types.Uint32:
			return l.u32, nil
		case types.Int64:
			return l.i64, nil
		case types.Uint, types.Uint64, types.Uintptr, types.UnsafePointer:
			return l.u64, nil
		case types.Float32:
			return l.f32, nil
		case types.Float64:
			return l.f64, nil
		}
	case *types.Array:
		elem, err := l.cFieldType(imp, u.Elem())
		if err != nil {
			return nil, err
		}
		return l.arrayType(elem, int(u.Len())), nil
	}
	return nil, fmt.Errorf("Ard does not hold %s in a C struct on the native target", t)
}

// arrayType is the array of n elements of elem.
func (l *lowerer) arrayType(elem *Type, n int) *Type {
	key := arrayKey{elem: elem, len: n}
	if t, ok := l.arrayTs[key]; ok {
		return t
	}
	t := l.declare(&Type{Kind: KindArray, Name: l.symbol("ard_array", elem.String(), fmt.Sprint(n)), Elem: elem, Len: n})
	l.arrayTs[key] = t
	return t
}

// cStructDecl is the struct in decls whose Go struct is named goName: the
// binding names the Go struct for a C struct t GoPrefix + t.Cgo.
func cStructDecl(decls *cimport.ClangDecls, goName string) *cimport.Type {
	if decls == nil || decls.Decls == nil {
		return nil
	}
	seen := map[*cimport.Type]bool{}
	var find func(t *cimport.Type) *cimport.Type
	find = func(t *cimport.Type) *cimport.Type {
		if t == nil || seen[t] {
			return nil
		}
		seen[t] = true
		if t.Kind == cimport.Struct && t.Cgo != "" && cimport.GoPrefix+t.Cgo == goName {
			return t
		}
		if found := find(t.Elem); found != nil {
			return found
		}
		for _, field := range t.Fields {
			if found := find(field.Type); found != nil {
				return found
			}
		}
		return nil
	}
	for _, name := range sortedNames(decls.Types) {
		if found := find(decls.Types[name]); found != nil {
			return found
		}
	}
	for _, name := range sortedNames(decls.Functions) {
		f := decls.Functions[name]
		for _, param := range f.Params {
			if found := find(param); found != nil {
				return found
			}
		}
		if found := find(f.Result); found != nil {
			return found
		}
	}
	return nil
}

// cFieldIndex is the index of the field a Go name such as C_x names in the
// C struct of the AIR type id, read through a reference.
func (c *fnCtx) cFieldIndex(id air.TypeID, symbol string) (*cStruct, int, error) {
	info, err := c.info(id)
	if err != nil {
		return nil, 0, err
	}
	if !isCStruct(info) {
		return nil, 0, fmt.Errorf("native: Go values are not available on the native target")
	}
	s, err := c.l.cStructOf(info)
	if err != nil {
		return nil, 0, err
	}
	index, ok := s.fields[symbol]
	if !ok {
		return nil, 0, fmt.Errorf("native: no field %s in C's %s", strings.TrimPrefix(symbol, cimport.GoPrefix), s.cName)
	}
	return s, index, nil
}

// makeCStruct lowers a C struct literal. A field it does not name is zero.
func (c *fnCtx) makeCStruct(e *air.Expr) (Temp, error) {
	p := e.Payload.(*air.ForeignExprPayload)
	values := make([]Temp, len(p.Fields))
	for i := range p.Fields {
		v, err := c.expr(&p.Fields[i].Value)
		if err != nil {
			return NoTemp, err
		}
		values[i] = v
	}
	var s *cStruct
	result := NoTemp
	for i, field := range p.Fields {
		found, index, err := c.cFieldIndex(e.Type, field.Name)
		if err != nil {
			return NoTemp, err
		}
		s = found
		if result == NoTemp {
			result = c.zero(s.t)
		}
		if s.t.Fields[index].Type != c.typeOf(values[i]) {
			return NoTemp, fmt.Errorf("native: invalid value for field %s of C's %s", s.cFields[index], s.cName)
		}
		c.setField(result, index, values[i])
	}
	if result == NoTemp {
		return c.zeroOf(e.Type)
	}
	return result, nil
}

// cField lowers a read of a C struct's field.
func (c *fnCtx) cField(e *air.Expr) (Temp, error) {
	symbol := e.Payload.(*air.ForeignExprPayload).Symbol
	elem, isRef, err := c.referent(e.Target.Type)
	if err != nil {
		return NoTemp, err
	}
	s, index, err := c.cFieldIndex(elem, symbol)
	if err != nil {
		return NoTemp, err
	}
	base, err := c.expr(e.Target)
	if err != nil {
		return NoTemp, err
	}
	if isRef && c.typeOf(base) == c.l.ptr {
		return c.load(c.fieldAddr(base, s.t, index), s.t.Fields[index].Type), nil
	}
	return c.getField(base, index), nil
}

// setCField lowers an assignment to a C struct's field, in place.
func (c *fnCtx) setCField(st *air.Stmt) error {
	elem, isRef, err := c.referent(st.Target.Type)
	if err != nil {
		return err
	}
	s, index, err := c.cFieldIndex(elem, st.ForeignSymbol)
	if err != nil {
		return err
	}
	var base Temp
	if isRef {
		if base, err = c.expr(st.Target); err != nil {
			return err
		}
	} else if base, err = c.addressOf(st.Target); err != nil {
		return err
	}
	value, err := c.expr(st.Value)
	if err != nil {
		return err
	}
	if s.t.Fields[index].Type != c.typeOf(value) {
		return fmt.Errorf("native: invalid value for field %s of C's %s", s.cFields[index], s.cName)
	}
	c.store(c.fieldAddr(base, s.t, index), value)
	return nil
}

// cFieldPlace is the address of a C struct's field, for a place such as
// `r.max.x` that is written in place.
func (c *fnCtx) cFieldPlace(e *air.Expr) (Temp, bool, error) {
	elem, isRef, err := c.referent(e.Target.Type)
	if err != nil {
		return NoTemp, false, err
	}
	s, index, err := c.cFieldIndex(elem, e.Payload.(*air.ForeignExprPayload).Symbol)
	if err != nil {
		return NoTemp, false, err
	}
	var base Temp
	if isRef {
		if base, err = c.expr(e.Target); err != nil {
			return NoTemp, false, err
		}
	} else {
		var ok bool
		if base, ok, err = c.place(e.Target); err != nil || !ok {
			return NoTemp, false, err
		}
	}
	return c.fieldAddr(base, s.t, index), true, nil
}

// cLayout is the size and alignment of a C struct's mirror, or of a part of
// one, as the program's C lays it out: each number at its own size, and a
// struct's fields in order, each at the next multiple of its alignment.
// That is C's layout on the 64-bit systems the native target builds for,
// which the C file made for an import asserts (writeCLayouts).
func cLayout(t *Type) (size, align int64) {
	switch t.Kind {
	case KindArray:
		size, align = cLayout(t.Elem)
		return size * int64(t.Len), align
	case KindStruct:
		align = 1
		for _, field := range t.Fields {
			fieldSize, fieldAlign := cLayout(field.Type)
			size = roundUp(size, fieldAlign) + fieldSize
			align = max(align, fieldAlign)
		}
		return roundUp(size, align), align
	case KindPtr:
		return 8, 8
	}
	n := int64(t.Bits() / 8)
	return n, n
}

// cOffsets are the offsets of a struct's fields, as cLayout lays it out.
func cOffsets(t *Type) []int64 {
	offsets := make([]int64, len(t.Fields))
	var at int64
	for i, field := range t.Fields {
		size, align := cLayout(field.Type)
		at = roundUp(at, align)
		offsets[i] = at
		at += size
	}
	return offsets
}

func roundUp(n, to int64) int64 { return (n + to - 1) / to * to }
