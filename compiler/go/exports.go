package gotarget

import (
	"fmt"
	"go/ast"
	"go/token"
	"path"
	"sort"
	"strings"

	"github.com/akonwi/ard/compiler/air"
	"github.com/akonwi/ard/compiler/checker"
	"github.com/akonwi/ard/compiler/cimport"
)

// Functions exported to C (ADR 0092) are reached through a package of the
// generated module, internal/ardexport. For each export it declares a Go
// function marked //export, with the export's C name, that calls a hook,
// a field of ArdHooks; the Ard module that declares the function sets the
// hook in an init function. The C names live alone in their package, so
// they cannot collide with the Go names Ard chooses, and the package does
// not import the modules, so a module may be package main.

const (
	exportPackageDir = "internal/ardexport"
	exportHooksVar   = "ArdHooks"
)

func exportHookField(name string) string { return "X_" + name }

// exportAddressFunc is the Go function of internal/ardexport that returns
// the C address of the export named name, and exportAddressC the C
// function it calls. Taking the address in C, from cgo's declarations of
// the exports, keeps the Go preamble to declarations, as cgo requires of
// a file with //export lines.
func exportAddressFunc(name string) string { return checker.ExportAddressPrefix + name }
func exportAddressC(name string) string    { return checker.ExportCPrefix + "address_" + name }

// lowerCFunctionAddress lowers the C address of an exported function, as a
// c::Pointer, for C to call it through (ADR 0092).
func (l *lowerer) lowerCFunctionAddress(expr air.Expr) (loweredExpr, error) {
	if expr.Target == nil || expr.Target.Kind != air.ExprFunctionRef {
		return loweredExpr{}, fmt.Errorf("C function address has no function")
	}
	payload := expr.Target.CallPayload()
	if payload == nil || !validFunctionID(l.program, payload.Function) {
		return loweredExpr{}, fmt.Errorf("C function address has an invalid function")
	}
	export := l.program.Functions[payload.Function].Export
	if export == nil {
		return loweredExpr{}, fmt.Errorf("the C address of %s, which is not exported", l.program.Functions[payload.Function].Name)
	}
	address := &ast.CallExpr{Fun: l.qualified("ardexport", l.exportImportPath(), exportAddressFunc(export.Name))}
	pointer := l.qualified("ardc", cimport.RuntimeModulePath, cimport.GoPrefix+"Pointer")
	return loweredExpr{expr: &ast.CallExpr{Fun: pointer, Args: []ast.Expr{address}}}, nil
}

func (l *lowerer) exportImportPath() string {
	return path.Join(l.generatedModulePath, exportPackageDir)
}

// exportGoType is the Go type of a C type an export takes or returns.
func exportGoType(cType string) (string, error) {
	if inner, ok := strings.CutSuffix(cType, " *"); ok {
		if inner == "void" {
			return "unsafe.Pointer", nil
		}
		elem, err := exportGoType(inner)
		if err != nil {
			return "", err
		}
		return "*" + elem, nil
	}
	switch cType {
	case "int8_t", "int16_t", "int32_t", "int64_t", "uint8_t", "uint16_t", "uint32_t", "uint64_t":
		return strings.TrimSuffix(cType, "_t"), nil
	case "size_t":
		return "uint", nil
	case "uintptr_t":
		return "uintptr", nil
	case "float":
		return "float32", nil
	case "double":
		return "float64", nil
	case "bool":
		return "bool", nil
	}
	return "", fmt.Errorf("unsupported C type %q in an export", cType)
}

// exportGoTypeExpr is exportGoType as a Go expression in the current module.
func (l *lowerer) exportGoTypeExpr(cType string) (ast.Expr, error) {
	goType, err := exportGoType(cType)
	if err != nil {
		return nil, err
	}
	stars := 0
	for strings.HasPrefix(goType, "*") {
		stars++
		goType = goType[1:]
	}
	var expr ast.Expr
	if goType == "unsafe.Pointer" {
		expr = l.qualified("unsafe", "unsafe", "Pointer")
	} else {
		expr = ast.NewIdent(goType)
	}
	for range stars {
		expr = &ast.StarExpr{X: expr}
	}
	return expr, nil
}

// isCRuntimeType reports whether typeID is the ard/c type named name, such
// as "C_Pointer".
func (l *lowerer) isCRuntimeType(typeID air.TypeID, name string) bool {
	info, ok := l.typeInfo(typeID)
	if !ok || info.Kind != air.TypeForeignType || info.ForeignNamespace != cimport.RuntimeModulePath || info.ForeignPointer {
		return false
	}
	return info.ForeignSymbol == name || strings.HasPrefix(info.ForeignSymbol, name+"[")
}

// exportHook is the declaration that sets the hook for fn's export. It is a
// package variable, declared before the module's globals, so the hook is
// set before any of the program's startup code can call C, as long as
// fn's body does not read a global whose initializer calls into C.
func (l *lowerer) exportHook(fn air.Function) (ast.Decl, error) {
	export := fn.Export
	if len(export.Params) != len(fn.Signature.Params) {
		return nil, fmt.Errorf("export %s: %d C parameters for %d parameters", export.Name, len(export.Params), len(fn.Signature.Params))
	}
	runtime := func(name string) ast.Expr {
		return l.qualified("ardc", cimport.RuntimeModulePath, name)
	}
	hookParams := &ast.FieldList{}
	var args []ast.Expr
	for i, param := range fn.Signature.Params {
		goType, err := l.exportGoTypeExpr(export.Params[i])
		if err != nil {
			return nil, err
		}
		name := ast.NewIdent(fmt.Sprintf("p%d", i))
		hookParams.List = append(hookParams.List, &ast.Field{Names: []*ast.Ident{name}, Type: goType})
		var arg ast.Expr = ast.NewIdent(name.Name)
		switch {
		case l.isCRuntimeType(param.Type, cimport.GoPrefix+"Pointer"):
			arg = &ast.CallExpr{Fun: runtime("Wrap"), Args: []ast.Expr{arg}}
		case l.isCRuntimeType(param.Type, cimport.GoPrefix+"Handle"):
			info, _ := l.typeInfo(param.Type)
			if len(info.GenericArgs) != 1 {
				return nil, fmt.Errorf("export %s: parameter %d is not an instantiated c::Handle", export.Name, i+1)
			}
			valueType, err := l.goType(info.GenericArgs[0])
			if err != nil {
				return nil, err
			}
			arg = &ast.CallExpr{Fun: &ast.IndexExpr{X: runtime("HandleOf"), Index: valueType}, Args: []ast.Expr{arg}}
		}
		args = append(args, arg)
	}
	var call ast.Expr = &ast.CallExpr{Fun: l.functionExpr(fn), Args: args}
	hookType := &ast.FuncType{Params: hookParams}
	var body ast.Stmt = &ast.ExprStmt{X: call}
	if export.Result != "void" {
		resultType, err := l.exportGoTypeExpr(export.Result)
		if err != nil {
			return nil, err
		}
		hookType.Results = &ast.FieldList{List: []*ast.Field{{Type: resultType}}}
		switch {
		case l.isCRuntimeType(fn.Signature.Return, cimport.GoPrefix+"Pointer"):
			call = &ast.CallExpr{Fun: runtime("Unwrap"), Args: []ast.Expr{call}}
		case l.isCRuntimeType(fn.Signature.Return, cimport.GoPrefix+"Handle"):
			call = &ast.CallExpr{Fun: runtime("HandlePointer"), Args: []ast.Expr{call}}
		}
		body = &ast.ReturnStmt{Results: []ast.Expr{call}}
	}
	hook := &ast.SelectorExpr{
		X:   l.qualified("ardexport", l.exportImportPath(), exportHooksVar),
		Sel: ast.NewIdent(exportHookField(export.Name)),
	}
	assign := &ast.AssignStmt{
		Lhs: []ast.Expr{hook},
		Tok: token.ASSIGN,
		Rhs: []ast.Expr{&ast.FuncLit{Type: hookType, Body: &ast.BlockStmt{List: []ast.Stmt{body}}}},
	}
	set := &ast.FuncLit{
		Type: &ast.FuncType{Params: &ast.FieldList{}, Results: &ast.FieldList{List: []*ast.Field{{Type: ast.NewIdent("bool")}}}},
		Body: &ast.BlockStmt{List: []ast.Stmt{assign, &ast.ReturnStmt{Results: []ast.Expr{ast.NewIdent("true")}}}},
	}
	return &ast.GenDecl{Tok: token.VAR, Specs: []ast.Spec{&ast.ValueSpec{
		Names:  []*ast.Ident{ast.NewIdent("_")},
		Values: []ast.Expr{&ast.CallExpr{Fun: set}},
	}}}, nil
}

// exportAddressSource is the C source of internal/ardexport that takes the
// addresses of exports.
func exportAddressSource(exports []air.Export) []byte {
	var b strings.Builder
	b.WriteString("// Code generated by ard. DO NOT EDIT.\n\n#include \"_cgo_export.h\"\n\n")
	for _, export := range sortedExports(exports) {
		fmt.Fprintf(&b, "void *%s(void) { return (void *)%s; }\n", exportAddressC(export.Name), export.Name)
	}
	return []byte(b.String())
}

func sortedExports(exports []air.Export) []air.Export {
	sorted := append([]air.Export(nil), exports...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Name < sorted[j].Name })
	return sorted
}

// exportCGoType is the cgo spelling of a C type an export takes or
// returns, so that cgo declares the export to C with the C types of
// ard_export.h rather than Go's (GoInt64 is long long, and a Go bool is an
// unsigned char).
func exportCGoType(cType string) string {
	if inner, ok := strings.CutSuffix(cType, " *"); ok {
		if inner == "void" {
			return "unsafe.Pointer"
		}
		return "*" + exportCGoType(inner)
	}
	return "C." + cType
}

// exportConversion converts value from one of an export's types to the
// other: the Go type of its hook and the cgo type of its C declaration.
func exportConversion(to string, value string) string {
	switch {
	case to == "unsafe.Pointer":
		return value
	case strings.HasPrefix(to, "*"):
		return fmt.Sprintf("(%s)(unsafe.Pointer(%s))", to, value)
	}
	return fmt.Sprintf("%s(%s)", to, value)
}

// exportPackageSource is the Go source of internal/ardexport for exports.
func exportPackageSource(exports []air.Export) ([]byte, error) {
	sorted := sortedExports(exports)
	var hooks, funcs, preamble strings.Builder
	preamble.WriteString("#include <stdbool.h>\n#include <stddef.h>\n#include <stdint.h>\n")
	for _, export := range sorted {
		fmt.Fprintf(&preamble, "void *%s(void);\n", exportAddressC(export.Name))
		fmt.Fprintf(&funcs, "// %s is the C address of %s.\nfunc %s() unsafe.Pointer {\n\treturn C.%s()\n}\n\n", exportAddressFunc(export.Name), export.Name, exportAddressFunc(export.Name), exportAddressC(export.Name))
	}
	for _, export := range sorted {
		var hookParams, params, args []string
		for i, cType := range export.Params {
			goType, err := exportGoType(cType)
			if err != nil {
				return nil, err
			}
			hookParams = append(hookParams, goType)
			params = append(params, fmt.Sprintf("p%d %s", i, exportCGoType(cType)))
			args = append(args, exportConversion(goType, fmt.Sprintf("p%d", i)))
		}
		hookResult, result := "", ""
		if export.Result != "void" {
			goType, err := exportGoType(export.Result)
			if err != nil {
				return nil, err
			}
			hookResult, result = " "+goType, " "+exportCGoType(export.Result)
		}
		fmt.Fprintf(&hooks, "\t%s func(%s)%s\n", exportHookField(export.Name), strings.Join(hookParams, ", "), hookResult)
		call := fmt.Sprintf("%s.%s(%s)", exportHooksVar, exportHookField(export.Name), strings.Join(args, ", "))
		if result != "" {
			call = "return " + exportConversion(strings.TrimSpace(result), call)
		}
		fmt.Fprintf(&funcs, "//export %s\nfunc %s(%s)%s {\n\t%s\n}\n\n", export.Name, export.Name, strings.Join(params, ", "), result, call)
	}
	var b strings.Builder
	b.WriteString("// Code generated by ard. DO NOT EDIT.\n\n")
	b.WriteString("// Package ardexport holds the Ard functions the program exports to C.\n")
	fmt.Fprintf(&b, "package ardexport\n\n/*\n%s*/\nimport \"C\"\n\nimport \"unsafe\"\n\n", preamble.String())
	fmt.Fprintf(&b, "// %s are set by the modules that declare the exports.\nvar %s struct {\n%s}\n\n", exportHooksVar, exportHooksVar, hooks.String())
	b.WriteString(funcs.String())
	return []byte(b.String()), nil
}

// effectImports imports, for their init functions alone, the packages of
// the modules module imports that export functions to C or have #init
// functions (ADR 0093), or import one that does. Their hooks are set and
// their #init functions run even when no Ard code calls into them, and
// before module's own, as Go initializes a package's imports first.
func (l *lowerer) effectImports(module air.ModuleID) ast.Decl {
	var paths []string
	seen := map[air.ModuleID]bool{}
	for _, imported := range l.program.Modules[module].Imports {
		if seen[imported] || !l.reachesEffects(imported, map[air.ModuleID]bool{}) {
			continue
		}
		seen[imported] = true
		paths = append(paths, l.moduleImportPath(imported))
	}
	if len(paths) == 0 {
		return nil
	}
	sort.Strings(paths)
	decl := &ast.GenDecl{Tok: token.IMPORT}
	for _, importPath := range paths {
		decl.Specs = append(decl.Specs, &ast.ImportSpec{
			Name: ast.NewIdent("_"),
			Path: &ast.BasicLit{Kind: token.STRING, Value: fmt.Sprintf("%q", importPath)},
		})
	}
	return decl
}

// reachesEffects reports whether module, or a module it imports, exports
// functions to C or has #init functions.
func (l *lowerer) reachesEffects(module air.ModuleID, visiting map[air.ModuleID]bool) bool {
	if result, ok := l.effectModules[module]; ok {
		return result
	}
	if visiting[module] {
		return false
	}
	visiting[module] = true
	result := false
	for _, fn := range l.program.Functions {
		if fn.Module == module && (fn.Export != nil || fn.Init) {
			result = true
			break
		}
	}
	for _, imported := range l.program.Modules[module].Imports {
		if result {
			break
		}
		result = l.reachesEffects(imported, visiting)
	}
	if l.effectModules == nil {
		l.effectModules = map[air.ModuleID]bool{}
	}
	l.effectModules[module] = result
	return result
}
