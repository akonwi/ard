package native

// Calls into the C of `use c:` imports, and `ard/c` (ADR 0136).
//
// The checker sees a C import as the Go package main's Go target calls C
// through (cimport.GenerateBinding), so a call here is an AIR foreign call
// to `C_<name>` in the import's Go package. The native target makes it a
// call to a function of the import's own C file (cshim.go), which takes the
// values as this target holds them and calls C's function as its header
// declares it. A C pointer is a pointer-sized integer here, as every type
// that is one in Ard (c::Pointer, and the typed pointers of ADR 0135, which
// the checker gives AIR as c::Pointer) is held: newTypeTable makes it a
// Uintptr.

import (
	"fmt"
	"go/constant"
	"go/types"
	"sort"
	"strings"

	"github.com/akonwi/ard/compiler/air"
	"github.com/akonwi/ard/compiler/cimport"
)

// isCPointer reports whether a foreign type is ard/c's c::Pointer.
func isCPointer(info *air.TypeInfo) bool {
	return info.Kind == air.TypeForeignType && info.ForeignNamespace == cimport.RuntimeModulePath && info.ForeignSymbol == cimport.GoPrefix+"Pointer"
}

// isCHandle reports whether a foreign type is ard/c's c::Handle<T>, which
// is held as the address that stands for its value (ADR 0137).
func isCHandle(info *air.TypeInfo) bool {
	return info.Kind == air.TypeForeignType && info.ForeignNamespace == cimport.RuntimeModulePath && info.ForeignSymbol == cimport.GoPrefix+"Handle"
}

// cTypeRefusal is why a program that holds a C type this target does not
// hold yet is refused, or "".
func cTypeRefusal(info *air.TypeInfo) string {
	return ""
}

// CUnit is the C file made for one C import: a function for each of the
// import's functions the program calls.
type CUnit struct {
	Import *CImport
	Funcs  []*CFunc
	// Structs are the import's structs the program holds, each after the
	// structs it holds, whose layouts the file checks.
	Structs []*cStruct
}

// CFunc is a function of a C import's own file that calls one C function,
// taking and returning values as this target holds them.
type CFunc struct {
	// Sym is the function's name, and CName that of the C function it
	// calls.
	Sym, CName string
	Params     []CArg
	// Result is nil for none, and Pointer marks a C pointer, which is
	// returned as an integer. A struct C returns is written to the
	// address the function takes last, as ResultStruct.
	Result        *Type
	ResultPointer bool
	ResultStruct  *cStruct
}

// CArgKind is how a value is passed to a C parameter.
type CArgKind int

const (
	// CArgValue passes a number or a Bool as it is.
	CArgValue CArgKind = iota
	// CArgText passes a Str as a NUL-terminated copy, freed after the call.
	CArgText
	// CArgPointer passes a c::Pointer, held as an integer.
	CArgPointer
	// CArgRef passes the address a `&mut` reference holds.
	CArgRef
	// CArgStruct passes a C struct, which the function takes the address
	// of and C takes by value.
	CArgStruct
	// CArgList passes a list as a C array of its elements, copied for the
	// call (ADR 0094).
	CArgList
	// CArgListRef passes the elements of the list a `&mut` reference
	// holds, which C reads and writes in place.
	CArgListRef
)

// CArg is one parameter of a CFunc.
type CArg struct {
	Kind CArgKind
	Type *Type
	// Cast is the C spelling of a function-pointer parameter's type, which
	// an integer is cast to; other pointers convert from void * unasked.
	Cast string
	// Struct is the struct a CArgStruct passes. Elem is what a pointer
	// parameter points at as the program holds it, for a list or a
	// reference, and Spelling the parameter's type as the header spells
	// it.
	Struct   *cStruct
	Elem     *Type
	Spelling string
}

// cCall lowers a call to a function of a C import.
func (c *fnCtx) cCall(e *air.Expr, p *air.ForeignExprPayload) (Temp, error) {
	imp := c.l.cimports.Lookup(p.Namespace)
	name, _ := cimport.ArdName(p.Symbol)
	if imp == nil || imp.Decls == nil || imp.Decls.Functions[name] == nil {
		return NoTemp, fmt.Errorf("native: no C function %s in %s", name, p.Namespace)
	}
	decl := imp.Decls.Functions[name]
	fn, ok := imp.pkg.Scope().Lookup(p.Symbol).(*types.Func)
	if !ok {
		return NoTemp, fmt.Errorf("native: no Go binding for C function %s", name)
	}
	sig := fn.Type().(*types.Signature)
	if len(decl.Params) != len(e.Args) || sig.Params().Len() != len(e.Args) {
		return NoTemp, fmt.Errorf("native: C function %s takes %d arguments, not %d", name, len(decl.Params), len(e.Args))
	}
	ardName := imp.Name[strings.LastIndex(imp.Name, "/")+1:] + "::" + name
	cf := &CFunc{CName: name}
	args := make([]Temp, len(e.Args))
	for i := range e.Args {
		param := decl.Params[i]
		arg := CArg{Kind: CArgValue}
		// What the argument is, for a parameter the binding takes in more
		// than one form (a char * or a T *), is the call's type argument.
		form := e.Args[i].Type
		if tp, ok := sig.Params().At(i).Type().(*types.TypeParam); ok {
			if tp.Index() >= len(p.TypeArgs) {
				return NoTemp, fmt.Errorf("native: C function %s has no type argument for parameter %d", name, i+1)
			}
			form = p.TypeArgs[tp.Index()]
		}
		id, err := c.cty(form)
		if err != nil {
			return NoTemp, err
		}
		info, err := c.l.tt.info(id)
		if err != nil {
			return NoTemp, err
		}
		switch {
		case param.Kind == cimport.Struct:
			if !isCStruct(info) {
				return NoTemp, fmt.Errorf("native: C function %s takes a struct, not %s", ardName, info.Name)
			}
			if arg.Struct, err = c.l.cStructOf(info); err != nil {
				return NoTemp, err
			}
			arg.Kind = CArgStruct
		case param.Kind == cimport.Opaque:
			return NoTemp, fmt.Errorf("native: C does not complete the struct %s takes", ardName)
		case info.Kind == air.TypeStr:
			arg.Kind = CArgText
		case info.Kind == air.TypeList:
			arg.Kind = CArgList
			if arg.Elem, err = c.l.nt(info.Elem); err != nil {
				return NoTemp, err
			}
		case info.Kind == air.TypeReference:
			arg.Kind = CArgRef
			elem, err := c.l.tt.info(info.Elem)
			if err != nil {
				return NoTemp, err
			}
			pointee := info.Elem
			if elem.Kind == air.TypeList {
				arg.Kind = CArgListRef
				pointee = elem.Elem
			}
			if arg.Elem, err = c.l.nt(pointee); err != nil {
				return NoTemp, err
			}
		case param.Kind == cimport.Pointer || param.Kind == cimport.FuncPointer:
			arg.Kind = CArgPointer
			spelling := imp.Decls.Params[name][i]
			if param.Kind == cimport.FuncPointer || param.Elem != nil && param.Elem.Kind == cimport.FuncPointer || strings.Contains(spelling, "(*") {
				arg.Cast = spelling
			}
		}
		if arg.Elem != nil {
			arg.Spelling = imp.Decls.Params[name][i]
		}
		value, err := c.expr(&e.Args[i])
		if err != nil {
			return NoTemp, err
		}
		switch arg.Kind {
		case CArgStruct:
			if c.typeOf(value) != arg.Struct.t {
				return NoTemp, fmt.Errorf("native: C function %s: a struct held as %s", ardName, c.typeOf(value))
			}
			value = c.addrOf(c.copyOf(value))
		case CArgList:
			if i < len(p.ArgABI) && p.ArgABI[i] == air.ABIParamDescriptorValue && c.typeOf(value) == c.l.ptr {
				// The list is passed by reference to its descriptor.
				value = c.load(value, c.l.listT)
			}
			if c.typeOf(value) != c.l.listT {
				return NoTemp, fmt.Errorf("native: C function %s: a list held as %s", ardName, c.typeOf(value))
			}
		}
		arg.Type = c.typeOf(value)
		if (arg.Kind == CArgRef || arg.Kind == CArgListRef) && arg.Type != c.l.ptr {
			return NoTemp, fmt.Errorf("native: C function %s: a reference held as %s", ardName, arg.Type)
		}
		args[i] = value
		cf.Params = append(cf.Params, arg)
	}
	switch decl.Result.Kind {
	case cimport.Void:
	case cimport.Struct:
		info, err := c.info(e.Type)
		if err != nil {
			return NoTemp, err
		}
		if !isCStruct(info) {
			return NoTemp, fmt.Errorf("native: C function %s returns a struct, not %s", ardName, info.Name)
		}
		if cf.ResultStruct, err = c.l.cStructOf(info); err != nil {
			return NoTemp, err
		}
		result := c.zero(cf.ResultStruct.t)
		c.call(c.l.cFunc(imp, cf), nil, append(args, c.addrOf(result))...)
		return result, nil
	case cimport.Opaque, cimport.Array:
		return NoTemp, fmt.Errorf("native: C does not return %s by value", ardName)
	default:
		t, err := c.ty(e.Type)
		if err != nil {
			return NoTemp, err
		}
		cf.Result = t
		cf.ResultPointer = decl.Result.Kind == cimport.Pointer || decl.Result.Kind == cimport.FuncPointer
	}
	sym := c.l.cFunc(imp, cf)
	result := c.call(sym, cf.Result, args...)
	if cf.Result == nil {
		return c.zeroOf(e.Type)
	}
	return result, nil
}

// cFunc registers the C function a call needs, made once for each C
// function and way of calling it, and returns its name.
func (l *lowerer) cFunc(imp *CImport, f *CFunc) string {
	key := imp.Path + "\x00" + f.key()
	if sym, ok := l.cFuncs[key]; ok {
		return sym
	}
	unit := l.cUnit(imp)
	f.Sym = l.symbol("ard_c", fmt.Sprint(len(l.cUnits)), f.CName)
	unit.Funcs = append(unit.Funcs, f)
	l.cFuncs[key] = f.Sym
	ext := Extern{Name: f.Sym}
	for _, p := range f.Params {
		ext.Sig.Params = append(ext.Sig.Params, p.Type)
	}
	if f.ResultStruct != nil {
		ext.Sig.Params = append(ext.Sig.Params, l.ptr)
	}
	ext.Sig.Ret = f.Result
	l.out.CExterns = append(l.out.CExterns, ext)
	return f.Sym
}

// cUnit is the C file made for imp.
func (l *lowerer) cUnit(imp *CImport) *CUnit {
	unit := l.cUnits[imp.Path]
	if unit == nil {
		unit = &CUnit{Import: imp}
		l.cUnits[imp.Path] = unit
	}
	return unit
}

// sortedNames are the keys of m, in order.
func sortedNames[V any](m map[string]V) []string {
	names := make([]string, 0, len(m))
	for name := range m {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func (f *CFunc) key() string {
	var b strings.Builder
	b.WriteString(f.CName)
	for _, p := range f.Params {
		fmt.Fprintf(&b, "|%d:%s:%s:%v", p.Kind, p.Type, p.Cast, p.Elem)
		if p.Struct != nil {
			b.WriteString(":" + p.Struct.t.Name)
		}
	}
	fmt.Fprintf(&b, "|%v:%v", f.Result, f.ResultPointer)
	if f.ResultStruct != nil {
		b.WriteString(":" + f.ResultStruct.t.Name)
	}
	return b.String()
}

// cUnitsOut are the C files the program's calls need, in path order.
func (l *lowerer) cUnitsOut() []*CUnit {
	paths := make([]string, 0, len(l.cUnits))
	for path := range l.cUnits {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	out := make([]*CUnit, len(paths))
	for i, path := range paths {
		out[i] = l.cUnits[path]
	}
	return out
}

// cConstant lowers a C import's constant: a macro or an enumerator.
func (c *fnCtx) cConstant(e *air.Expr, p *air.ForeignExprPayload) (Temp, error) {
	imp := c.l.cimports.Lookup(p.Namespace)
	name, _ := cimport.ArdName(p.Symbol)
	if imp == nil || imp.Decls == nil {
		return NoTemp, fmt.Errorf("native: no C import %s", p.Namespace)
	}
	value, ok := imp.Decls.Constants[name]
	if !ok {
		if imp.Decls.Functions[name] != nil {
			return NoTemp, fmt.Errorf("native: a C function is not held as a value on the native target yet: %s", name)
		}
		return NoTemp, fmt.Errorf("native: %s is not a C constant this target reads", name)
	}
	t, err := c.ty(e.Type)
	if err != nil {
		return NoTemp, err
	}
	switch value.Value.Kind() {
	case constant.String:
		return c.constStr(constant.StringVal(value.Value)), nil
	case constant.Float:
		f, _ := constant.Float64Val(value.Value)
		if t.IsFloat() {
			dst := c.temp(t)
			c.emit(Instr{Op: OpConstFloat, Dst: dst, Float: f})
			return dst, nil
		}
	case constant.Int:
		if t.IsFloat() {
			f, _ := constant.Float64Val(value.Value)
			dst := c.temp(t)
			c.emit(Instr{Op: OpConstFloat, Dst: dst, Float: f})
			return dst, nil
		}
		if n, ok := constant.Int64Val(value.Value); ok {
			return c.constInt(t, n), nil
		}
		if n, ok := constant.Uint64Val(value.Value); ok {
			return c.constInt(t, int64(n)), nil
		}
	}
	return NoTemp, fmt.Errorf("native: C constant %s is not a %s", name, t)
}

// ardC lowers a call to a function of ard/c.
func (c *fnCtx) ardC(e *air.Expr, p *air.ForeignExprPayload) (Temp, error) {
	name, _ := cimport.ArdName(p.Symbol)
	args, err := c.exprs(e.Args, nil)
	if err != nil {
		return NoTemp, err
	}
	switch name {
	case "null":
		return c.constInt(c.l.u64, 0), nil
	case "is_null":
		return c.cmp(CmpEq, args[0], c.constInt(c.l.u64, 0)), nil
	case "free":
		c.rt("ard_c_free", args[0])
		return c.zeroOf(e.Type)
	case "string":
		t, err := c.ty(e.Type)
		if err != nil {
			return NoTemp, err
		}
		length, hasLength := c.constInt(c.l.i64, 0), c.constInt(c.l.u8, 0)
		switch len(args) {
		case 1:
		case 2:
			length, hasLength = args[1], c.constInt(c.l.u8, 1)
		default:
			return NoTemp, fmt.Errorf("native: c::string takes a pointer and at most one length")
		}
		text := c.zero(c.l.strT)
		result := c.zero(t)
		err = c.ifThen(c.rt("ard_c_string", args[0], length, hasLength, c.addrOf(text)), func() error {
			return c.assign(result, c.some(t, text))
		})
		return result, err
	case "list":
		info, err := c.info(e.Type)
		if err != nil {
			return NoTemp, err
		}
		elemT, err := c.ty(info.Elem)
		if err != nil {
			return NoTemp, err
		}
		return c.rt("ard_c_list", args[0], args[1], c.sizeOf(elemT), c.leafOf(elemT)), nil
	case "handle":
		return c.newCHandle(e, p, args[0])
	}
	return NoTemp, fmt.Errorf("native: c::%s is not available on the native target", name)
}

// newCHandle makes a c::Handle for v, the value of arg (ADR 0137). The
// value is kept in a box of its own, which the runtime's table of handles
// keeps alive. A program that frees its values gives the box a copy, which
// the handle owns until it is deleted.
func (c *fnCtx) newCHandle(e *air.Expr, p *air.ForeignExprPayload, v Temp) (Temp, error) {
	valueID, valueT, err := c.handleValueType(e.Type)
	if err != nil {
		return NoTemp, err
	}
	if len(p.ArgABI) > 0 && p.ArgABI[0] == air.ABIParamDescriptorValue {
		// A list or a map is passed by reference to its descriptor, which
		// for a map is itself a pointer.
		if c.typeOf(v) != c.l.ptr {
			return NoTemp, fmt.Errorf("native: a c::Handle of %s made from a reference held as %s", valueT, c.typeOf(v))
		}
		v = c.load(v, valueT)
	}
	if c.typeOf(v) != valueT {
		return NoTemp, fmt.Errorf("native: a c::Handle of %s made from a value held as %s", valueT, c.typeOf(v))
	}
	if c.l.drops != nil {
		copied, err := c.deepCopy(valueID, v)
		if err != nil {
			return NoTemp, c.handleRefusal(valueID, err)
		}
		v = copied
	}
	return c.rt("ard_c_handle_new", c.box(v), c.constStr(c.handleTypeName(valueID))), nil
}

// handleTypeName names the type of a handle's value, which the runtime
// keeps with the value and checks where the handle is used: C does not
// know a handle's type, and may pass one of another.
func (c *fnCtx) handleTypeName(id air.TypeID) string {
	info, err := c.info(id)
	if err != nil {
		return "?"
	}
	return info.Name
}

// handleValueType is the type of the value a c::Handle type holds.
func (c *fnCtx) handleValueType(handle air.TypeID) (air.TypeID, *Type, error) {
	info, err := c.info(handle)
	if err != nil {
		return air.NoType, nil, err
	}
	if len(info.GenericArgs) != 1 {
		return air.NoType, nil, fmt.Errorf("native: a c::Handle without its value's type")
	}
	t, err := c.ty(info.GenericArgs[0])
	return info.GenericArgs[0], t, err
}

// handleRefusal explains a value a c::Handle cannot hold without the
// collector: one that cannot be copied, such as a function.
func (c *fnCtx) handleRefusal(id air.TypeID, err error) error {
	info, infoErr := c.l.tt.info(id)
	if infoErr != nil {
		return err
	}
	return fmt.Errorf("native: a c::Handle of %s needs the collector: a program that frees its values gives a handle a copy of its value, and %s values cannot be copied", info.Name, info.Name)
}

// cHandleMethod lowers a method of a c::Handle.
func (c *fnCtx) cHandleMethod(e *air.Expr) (Temp, error) {
	p, _ := e.Payload.(*air.ForeignExprPayload)
	if p == nil || e.Target == nil || p.Namespace != cimport.RuntimeModulePath || p.Receiver != cimport.GoPrefix+"Handle" {
		return NoTemp, fmt.Errorf("native: foreign methods are not available on the native target")
	}
	handle, err := c.expr(e.Target)
	if err != nil {
		return NoTemp, err
	}
	valueID, valueT, err := c.handleValueType(e.Target.Type)
	if err != nil {
		return NoTemp, err
	}
	typeName := c.constStr(c.handleTypeName(valueID))
	switch name, _ := cimport.ArdName(p.Symbol); name {
	case "value":
		if c.l.drops == nil {
			return c.load(c.rt("ard_c_handle_value", handle, typeName, c.constInt(c.l.u8, 0)), valueT), nil
		}
		// What a method outside the program returns is the caller's: a
		// copy, made before the handle can be deleted and its value freed.
		v := c.load(c.rt("ard_c_handle_value", handle, typeName, c.constInt(c.l.u8, 1)), valueT)
		copied, err := c.deepCopy(valueID, v)
		if err != nil {
			return NoTemp, c.handleRefusal(valueID, err)
		}
		c.rt("ard_c_handle_release")
		return copied, nil
	case "delete":
		box := c.rt("ard_c_handle_delete", handle, typeName)
		if c.l.drops != nil {
			if err := c.dropAt(valueID, box); err != nil {
				return NoTemp, err
			}
			c.rt("ard_free", box)
		}
		return c.zeroOf(e.Type)
	case "uintptr", "pointer":
		t, err := c.ty(e.Type)
		if err != nil {
			return NoTemp, err
		}
		return c.conv(handle, t), nil
	}
	return NoTemp, fmt.Errorf("native: c::Handle has no method %s on the native target", p.Symbol)
}
