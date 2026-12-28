package gotarget

import (
	"fmt"
	"go/ast"
	"go/token"
	"path"
	"sort"
	"strings"

	"github.com/akonwi/ard/compiler/air"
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

// exportInit is the init function that sets the hooks for fn's export.
func (l *lowerer) exportInit(fn air.Function) (ast.Decl, error) {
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
			call = &ast.CallExpr{Fun: runtime("Uintptr"), Args: []ast.Expr{call}}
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
	return &ast.FuncDecl{
		Name: ast.NewIdent("init"),
		Type: &ast.FuncType{Params: &ast.FieldList{}},
		Body: &ast.BlockStmt{List: []ast.Stmt{assign}},
	}, nil
}

// exportPackageSource is the Go source of internal/ardexport for exports.
func exportPackageSource(exports []air.Export) ([]byte, error) {
	sorted := append([]air.Export(nil), exports...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Name < sorted[j].Name })
	var hooks, funcs strings.Builder
	usesUnsafe := false
	for _, export := range sorted {
		var params, args []string
		for i, cType := range export.Params {
			goType, err := exportGoType(cType)
			if err != nil {
				return nil, err
			}
			usesUnsafe = usesUnsafe || strings.Contains(goType, "unsafe.")
			params = append(params, fmt.Sprintf("p%d %s", i, goType))
			args = append(args, fmt.Sprintf("p%d", i))
		}
		result := ""
		if export.Result != "void" {
			goType, err := exportGoType(export.Result)
			if err != nil {
				return nil, err
			}
			usesUnsafe = usesUnsafe || strings.Contains(goType, "unsafe.")
			result = " " + goType
		}
		signature := fmt.Sprintf("(%s)%s", strings.Join(params, ", "), result)
		fmt.Fprintf(&hooks, "\t%s func%s\n", exportHookField(export.Name), signature)
		call := fmt.Sprintf("%s.%s(%s)", exportHooksVar, exportHookField(export.Name), strings.Join(args, ", "))
		if result != "" {
			call = "return " + call
		}
		fmt.Fprintf(&funcs, "//export %s\nfunc %s%s {\n\t%s\n}\n\n", export.Name, export.Name, signature, call)
	}
	var b strings.Builder
	b.WriteString("// Code generated by ard. DO NOT EDIT.\n\n")
	b.WriteString("// Package ardexport holds the Ard functions the program exports to C.\n")
	b.WriteString("package ardexport\n\nimport \"C\"\n\n")
	if usesUnsafe {
		b.WriteString("import \"unsafe\"\n\n")
	}
	fmt.Fprintf(&b, "// %s are set by the modules that declare the exports.\nvar %s struct {\n%s}\n\n", exportHooksVar, exportHooksVar, hooks.String())
	b.WriteString(funcs.String())
	return []byte(b.String()), nil
}

// exportingModuleImports imports, for their init functions alone, the
// packages of the modules other than except that export functions to C or
// have #init functions (ADR 0093), so their hooks are set and their #init
// functions run even when no Ard code calls into them.
func (l *lowerer) exportingModuleImports(except air.ModuleID) ast.Decl {
	seen := map[air.ModuleID]bool{except: true}
	var paths []string
	for _, fn := range l.program.Functions {
		if fn.Export == nil && !fn.Init || seen[fn.Module] {
			continue
		}
		seen[fn.Module] = true
		paths = append(paths, l.moduleImportPath(fn.Module))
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
