package gotarget

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"

	"github.com/akonwi/ard/compiler/air"
	"github.com/akonwi/ard/compiler/checker"
)

type loweredExpr struct {
	stmts []ast.Stmt
	expr  ast.Expr
}

type importAliasKey struct {
	alias string
	path  string
}

type lowerer struct {
	// effectModules memoizes reachesEffects.
	effectModules map[air.ModuleID]bool
	// exports are the functions exported to C, as modules are lowered.
	exports                  []air.Export
	program                  *air.Program
	packageName              string
	tempCounter              int
	currentImports           map[string]string
	resolvedImportAliases    map[importAliasKey]string
	currentModule            air.ModuleID
	importErr                error
	reservedGoIdentifiers    map[string]bool
	topLevelReserved         map[string]bool
	localNameCache           map[localNameOwner]map[air.LocalID]string
	currentGlobalInitializer air.GlobalID
	goTypeCache              map[air.TypeID]ast.Expr
	identCache               map[string]*ast.Ident
	// goConstantCache memoizes mayBeGoConstant for shift operands, so a
	// chain of constant shifts is classified in linear time.
	goConstantCache     map[*air.Expr]bool
	declaredLocals      map[air.LocalID]bool
	readScope           operandReadScope
	runtimeImport       string
	runtimeHelpers      map[string]bool
	literalHelpers      inferredLiteralHelpers
	projectInfo         *checker.ProjectInfo
	generatedModulePath string
	inlineClosures      map[air.FunctionID]bool
	goMethodCollisions  map[string]bool
	maybeCallSink       *maybeCallSink
	resultCallSink      *resultCallSink
	unboxedLocals       map[air.LocalID]unboxedLocal
	// promotedReceivers holds the non-mut methods emitted with a pointer
	// receiver because their struct has a `fn mut` method (ADR 0086).
	promotedReceivers map[air.FunctionID]bool
	// memberGoNamesByType caches, per struct or union type, the Go field
	// names its members occupy, so method-name collision checks do not
	// recompute every member's identifier per method.
	memberGoNamesByType     map[air.TypeID]map[string]bool
	unionLayouts            map[air.TypeID]*unionLayout
	functionComparable      map[air.FunctionID]map[string]bool
	comparableWalkSeen      map[air.TypeID]uint8
	functionModules         map[air.FunctionID]air.ModuleID
	moduleByPath            map[string]air.ModuleID
	typeModulePaths         []string
	typeOwnerModules        []air.ModuleID
	typeHasOwner            []bool
	typesByModule           map[air.ModuleID][]*air.TypeInfo
	ownerlessTypes          []*air.TypeInfo
	declaredTypes           []bool
	declaredTypeCounts      map[air.ModuleID]int
	emitTypeOwnerModules    []air.ModuleID
	emitTypeHasOwner        []bool
	suppressMain            bool
	includeTests            bool
	emitLines               bool
	currentLines            *lineTable
	useModulePackages       bool
	forceValueResultReturns bool
	namePlan                *namePlan

	// When the entry root lives in a module named `main` (main.ard) that no
	// other module imports, that module is emitted as the root `package main`
	// with the root lowered to `func main()`, instead of an importable package
	// plus a separate synthetic main (ADR 0031).
	entryAsMainPackage  bool
	entryMainModuleID   air.ModuleID
	entryMainFunctionID air.FunctionID
}

func (l *lowerer) ident(name string) *ast.Ident {
	if ident, ok := l.identCache[name]; ok {
		return ident
	}
	if l.identCache == nil {
		l.identCache = map[string]*ast.Ident{}
	}
	ident := ast.NewIdent(name)
	l.identCache[name] = ident
	return ident
}

type loweredFile struct {
	file  *ast.File
	lines *lineTable
	// source, when set, is the file's Go source, for a file the target
	// writes as text rather than lowers, such as one with //export lines.
	source []byte
}

func (l *lowerer) moduleSourceFile(moduleID air.ModuleID) string {
	if int(moduleID) < 0 || int(moduleID) >= len(l.program.Modules) {
		return ""
	}
	sourceFile := l.program.Modules[moduleID].SourceFile
	if sourceFile == "" {
		return ""
	}
	if filepath.IsAbs(sourceFile) {
		return filepath.Clean(sourceFile)
	}
	if l.projectInfo != nil && l.projectInfo.RootPath != "" && !strings.HasPrefix(sourceFile, "ard/") {
		return filepath.Clean(filepath.Join(l.projectInfo.RootPath, sourceFile))
	}
	return sourceFile
}

func (l *lowerer) recordStmtLines(stmts []ast.Stmt, file string, pos air.SourcePos) {
	if l.currentLines == nil || file == "" || pos.Line <= 0 {
		return
	}
	target := lineTarget{file: file, line: int(pos.Line)}
	for _, stmt := range stmts {
		if stmt == nil {
			continue
		}
		if _, exists := l.currentLines.stmtLines[stmt]; !exists {
			l.currentLines.stmtLines[stmt] = target
		}
	}
}

func (l *lowerer) recordDeclLine(decl ast.Decl, file string, pos air.SourcePos) {
	if l.currentLines == nil || decl == nil || file == "" || pos.Line <= 0 {
		return
	}
	l.currentLines.declLines[decl] = lineTarget{file: file, line: int(pos.Line)}
}

func lowerProgram(program *air.Program, options Options) (map[string]*ast.File, error) {
	units, err := lowerProgramWithLines(program, options)
	if err != nil {
		return nil, err
	}
	files := make(map[string]*ast.File, len(units))
	for name, unit := range units {
		if !strings.HasSuffix(name, ".go") {
			continue
		}
		if unit.file == nil {
			file, err := parser.ParseFile(token.NewFileSet(), name, unit.source, parser.ParseComments)
			if err != nil {
				return nil, err
			}
			unit.file = file
		}
		files[name] = unit.file
	}
	return files, nil
}

func lowerProgramWithLines(program *air.Program, options Options) (map[string]loweredFile, error) {
	if program == nil {
		return nil, fmt.Errorf("AIR program is nil")
	}
	if err := air.Validate(program); err != nil {
		return nil, err
	}
	l := &lowerer{program: program, packageName: defaultPackageName(options.PackageName), runtimeHelpers: map[string]bool{}, projectInfo: options.ProjectInfo, generatedModulePath: generatedModulePath(options.ProjectInfo), suppressMain: options.SuppressMain, includeTests: options.IncludeTests, emitLines: !options.NoSourceMap, useModulePackages: true, currentGlobalInitializer: air.NoGlobal}
	l.indexModuleOwnership()
	l.inlineClosures = l.collectInlineClosureFunctions()
	l.functionComparable = l.collectFunctionComparableTypeParams()
	l.goMethodCollisions = l.collectGoMethodCollisions()
	l.promotedReceivers = l.collectPromotedReceivers()
	l.functionModules = l.collectFunctionEmitModules()
	l.namePlan = newNamePlan(l)
	l.topLevelReserved = l.namePlan.localReserved
	l.reservedGoIdentifiers = l.buildReservedGoIdentifiers()
	files := map[string]loweredFile{}
	rootID, hasRoot := findRootFunction(program)
	mainModuleID := l.mainModuleID(rootID, hasRoot)
	// A `main.ard` entry that nothing imports becomes the root `package main`
	// directly, rather than an importable package plus a synthetic main.
	l.entryMainFunctionID = air.NoFunction
	if !l.suppressMain && hasRoot {
		rootModuleID := program.Functions[rootID].Module
		if strings.TrimSuffix(filepath.Base(program.Modules[rootModuleID].Path), filepath.Ext(program.Modules[rootModuleID].Path)) == "main" &&
			l.isVoidType(program.Functions[rootID].Signature.Return) &&
			!moduleIsImported(program, rootModuleID) {
			l.entryAsMainPackage = true
			l.entryMainModuleID = rootModuleID
			l.entryMainFunctionID = rootID
		}
	}
	modules := make([]air.Module, 0, len(program.Modules))
	if hasRoot {
		rootModuleID := program.Functions[rootID].Module
		for _, module := range program.Modules {
			if module.ID != rootModuleID {
				modules = append(modules, module)
			}
		}
		for _, module := range program.Modules {
			if module.ID == rootModuleID {
				modules = append(modules, module)
				break
			}
		}
	} else {
		modules = append(modules, program.Modules...)
	}
	for _, module := range modules {
		outName := l.moduleOutputFileName(module, mainModuleID)
		unit, err := l.lowerModule(module, filepath.Base(outName))
		if err != nil {
			return nil, err
		}
		files[outName] = unit
	}
	if !l.suppressMain && !l.entryAsMainPackage {
		if hasRoot {
			mainFile, err := l.synthesizeEntryMain(rootID, mainModuleID)
			if err != nil {
				return nil, err
			}
			files["main.go"] = loweredFile{file: mainFile}
		} else {
			// A program with no entry root still emits an empty main so the
			// workspace builds.
			files["main.go"] = loweredFile{file: &ast.File{Name: ast.NewIdent("main"), Decls: []ast.Decl{
				&ast.FuncDecl{Name: ast.NewIdent("main"), Type: &ast.FuncType{Params: &ast.FieldList{}}, Body: &ast.BlockStmt{}},
			}}}
		}
	}
	if file := l.literalHelpers.file(); file != nil {
		files["internal/ard/inferred_literals.go"] = loweredFile{file: file}
	}
	if len(l.exports) > 0 {
		source, err := exportPackageSource(l.exports)
		if err != nil {
			return nil, err
		}
		files[exportPackageDir+"/ardexport.go"] = loweredFile{source: source}
		files[exportPackageDir+"/addresses.c"] = loweredFile{source: exportAddressSource(l.exports)}
	}
	return files, nil
}

// synthesizeEntryMain builds the synthetic `package main` that imports the entry
// module's package and calls its entry function. The entry module itself lowers
// as an ordinary package; `main` is never a transpiled Ard module (ADR 0031).
func (l *lowerer) synthesizeEntryMain(rootID air.FunctionID, entryModuleID air.ModuleID) (*ast.File, error) {
	fn := l.program.Functions[rootID]
	if len(fn.Signature.Params) != 0 {
		return nil, fmt.Errorf("entry function parameters are not supported yet")
	}
	alias := modulePackageName(l.program, entryModuleID)
	importPath := l.moduleImportPath(entryModuleID)
	call := &ast.CallExpr{Fun: &ast.SelectorExpr{X: l.ident(alias), Sel: l.ident(l.functionName(fn))}}
	var stmt ast.Stmt
	if l.isVoidType(fn.Signature.Return) {
		stmt = &ast.ExprStmt{X: call}
	} else {
		stmt = &ast.AssignStmt{Lhs: []ast.Expr{l.ident("_")}, Tok: token.ASSIGN, Rhs: []ast.Expr{call}}
	}
	importDecl := &ast.GenDecl{Tok: token.IMPORT, Specs: []ast.Spec{&ast.ImportSpec{
		Name: l.ident(alias),
		Path: &ast.BasicLit{Kind: token.STRING, Value: strconv.Quote(importPath)},
	}}}
	mainDecl := &ast.FuncDecl{Name: l.ident("main"), Type: &ast.FuncType{Params: &ast.FieldList{}}, Body: &ast.BlockStmt{List: []ast.Stmt{stmt}}}
	decls := []ast.Decl{importDecl, mainDecl}
	return &ast.File{Name: l.ident("main"), Decls: decls}, nil
}

func (l *lowerer) lowerModule(module air.Module, goFile string) (loweredFile, error) {
	previousModule := l.currentModule
	previousLines := l.currentLines
	l.currentModule = module.ID
	if l.emitLines {
		l.currentLines = newLineTable(goFile)
	} else {
		l.currentLines = nil
	}
	defer func() {
		l.currentModule = previousModule
		l.currentLines = previousLines
	}()
	l.currentImports = map[string]string{}
	l.resolvedImportAliases = map[importAliasKey]string{}
	// Import aliases are scoped to one generated Go package. Do not let aliases
	// selected for an earlier Ard module affect this module's naming.
	l.reservedGoIdentifiers = l.buildReservedGoIdentifiers()
	l.goTypeCache = map[air.TypeID]ast.Expr{}
	l.importErr = nil
	l.runtimeHelpers = map[string]bool{}
	decls := []ast.Decl{}
	rootID, hasRoot := findRootFunction(l.program)
	mainModuleID := l.mainModuleID(rootID, hasRoot)
	for _, typ := range l.typesForModule(module.ID, mainModuleID) {
		typeDecls, err := l.lowerTypeDecls(*typ)
		if err != nil {
			return loweredFile{}, fmt.Errorf("module %s type %s: %w", module.Path, typ.Name, err)
		}
		decls = append(decls, typeDecls...)
	}
	hooksAt := len(decls)
	var hooks, inits []ast.Decl
	globalIDs := append([]air.GlobalID(nil), module.Globals...)
	sort.Slice(globalIDs, func(i, j int) bool { return globalIDs[i] < globalIDs[j] })
	for _, globalID := range globalIDs {
		global := l.program.Globals[globalID]
		decl, err := l.lowerGlobal(global)
		if err != nil {
			return loweredFile{}, fmt.Errorf("module %s global %s: %w", module.Path, global.Name, err)
		}
		decls = append(decls, decl)
	}
	functionIDs := l.functionsForModule(module.ID)
	sort.Slice(functionIDs, func(i, j int) bool { return functionIDs[i] < functionIDs[j] })
	for _, functionID := range functionIDs {
		fn := l.program.Functions[functionID]
		if l.inlineClosures[functionID] {
			continue
		}
		if fn.IsTest && !l.includeTests {
			continue
		}
		decl, err := l.lowerFunction(fn)
		if err != nil {
			return loweredFile{}, fmt.Errorf("module %s function %s: %w", module.Path, fn.Name, err)
		}
		decls = append(decls, decl)
		if fn.Export != nil {
			hook, err := l.exportHook(fn)
			if err != nil {
				return loweredFile{}, fmt.Errorf("module %s function %s: %w", module.Path, fn.Name, err)
			}
			hooks = append(hooks, hook)
			l.exports = append(l.exports, *fn.Export)
		}
		if fn.Init {
			// Go runs a package's init functions in the order they are
			// declared, after its variables, so #init functions run in
			// source order, after the module's globals and export hooks
			// (ADR 0093).
			inits = append(inits, &ast.FuncDecl{
				Name: ast.NewIdent("init"),
				Type: &ast.FuncType{Params: &ast.FieldList{}},
				Body: &ast.BlockStmt{List: []ast.Stmt{&ast.ExprStmt{X: &ast.CallExpr{Fun: l.functionExpr(fn)}}}},
			})
		}
	}
	decls = append(decls[:hooksAt], append(hooks, decls[hooksAt:]...)...)
	decls = append(decls, inits...)
	mutableDecls, err := l.markedMutableTraitRefDecls()
	if err != nil {
		return loweredFile{}, err
	}
	decls = append(mutableDecls, decls...)
	decls = append(l.runtimePreludeDecls(), decls...)
	if l.importErr != nil {
		return loweredFile{}, l.importErr
	}
	if len(l.currentImports) > 0 {
		usedImports := l.usedImports(decls)
		if len(usedImports) > 0 {
			importDecl := &ast.GenDecl{Tok: token.IMPORT}
			aliases := make([]string, 0, len(usedImports))
			for alias := range usedImports {
				aliases = append(aliases, alias)
			}
			sort.Strings(aliases)
			for _, alias := range aliases {
				importDecl.Specs = append(importDecl.Specs, &ast.ImportSpec{
					Name: l.ident(alias),
					Path: &ast.BasicLit{Kind: token.STRING, Value: fmt.Sprintf("%q", usedImports[alias])},
				})
			}
			decls = append([]ast.Decl{importDecl}, decls...)
		}
	}
	if blank := l.effectImports(module.ID); blank != nil {
		decls = append([]ast.Decl{blank}, decls...)
	}
	return loweredFile{
		file:  &ast.File{Name: l.ident(l.modulePackageName(module.ID, mainModuleID)), Decls: decls},
		lines: l.currentLines,
	}, nil
}

func (l *lowerer) collectFunctionEmitModules() map[air.FunctionID]air.ModuleID {
	modules := map[air.FunctionID]air.ModuleID{}
	for _, fn := range l.program.Functions {
		modules[fn.ID] = fn.Module
	}
	for _, fn := range l.program.Functions {
		owners := map[air.ModuleID]bool{}
		for _, param := range fn.Signature.Params {
			l.collectExternalTypeOwnerModules(param.Type, fn.Module, owners)
		}
		l.collectExternalTypeOwnerModules(fn.Signature.Return, fn.Module, owners)
		for _, capture := range fn.Captures {
			l.collectExternalTypeOwnerModules(capture.Type, fn.Module, owners)
		}
		for _, local := range fn.Locals {
			l.collectExternalTypeOwnerModules(local.Type, fn.Module, owners)
		}
		candidateOwners := make([]air.ModuleID, 0, len(owners))
		for owner := range owners {
			if l.moduleImports(owner, fn.Module, map[air.ModuleID]bool{}) {
				candidateOwners = append(candidateOwners, owner)
			}
		}
		if len(candidateOwners) == 1 {
			modules[fn.ID] = candidateOwners[0]
		}
	}
	changed := true
	for changed {
		changed = false
		for _, fn := range l.program.Functions {
			emitModule := modules[fn.ID]
			if emitModule == fn.Module {
				continue
			}
			for _, ref := range functionRefsInBlock(fn.Body) {
				if !validFunctionID(l.program, ref) {
					continue
				}
				target := l.program.Functions[ref]
				if target.Module != fn.Module || modules[target.ID] == emitModule {
					continue
				}
				modules[target.ID] = emitModule
				changed = true
			}
		}
	}
	return modules
}

func (l *lowerer) moduleImports(moduleID air.ModuleID, target air.ModuleID, seen map[air.ModuleID]bool) bool {
	if moduleID == target {
		return true
	}
	if seen[moduleID] || moduleID < 0 || int(moduleID) >= len(l.program.Modules) {
		return false
	}
	seen[moduleID] = true
	for _, imported := range l.program.Modules[moduleID].Imports {
		if imported == target || l.moduleImports(imported, target, seen) {
			return true
		}
	}
	return false
}

func (l *lowerer) collectExternalTypeOwnerModules(typeID air.TypeID, self air.ModuleID, out map[air.ModuleID]bool) {
	if !validTypeID(l.program, typeID) {
		return
	}
	info := l.program.Types[typeID-1]
	switch info.Kind {
	case air.TypeList, air.TypeSlice, air.TypeMaybe:
		l.collectExternalTypeOwnerModules(info.Elem, self, out)
	case air.TypeMap:
		l.collectExternalTypeOwnerModules(info.Key, self, out)
		l.collectExternalTypeOwnerModules(info.Value, self, out)
	case air.TypeResult:
		l.collectExternalTypeOwnerModules(info.Value, self, out)
		l.collectExternalTypeOwnerModules(info.Error, self, out)
	case air.TypeTuple:
		for _, elem := range info.Elems {
			l.collectExternalTypeOwnerModules(elem, self, out)
		}
	case air.TypeFunction:
		for _, param := range info.Params {
			l.collectExternalTypeOwnerModules(param, self, out)
		}
		l.collectExternalTypeOwnerModules(info.Return, self, out)
	case air.TypeStruct, air.TypeEnum, air.TypeUnion:
		if owner, ok := l.ownerModuleForType(typeID); ok && owner != self {
			out[owner] = true
		}
	case air.TypeTraitObject:
		if owner, ok := l.ownerModuleForTrait(info.Trait); ok && owner != self {
			out[owner] = true
		}
	}
}

func functionRefsInBlock(block air.Block) []air.FunctionID {
	refs := []air.FunctionID{}
	walkBlockExprs(block, func(expr air.Expr) {
		switch expr.Kind {
		case air.ExprCall, air.ExprFunctionRef, air.ExprMakeClosure:
			if payload := expr.CallPayload(); payload != nil {
				refs = append(refs, payload.Function)
			}
		}
	})
	return refs
}

func (l *lowerer) functionsForModule(moduleID air.ModuleID) []air.FunctionID {
	out := []air.FunctionID{}
	for _, fn := range l.program.Functions {
		if l.functionModule(fn) == moduleID {
			out = append(out, fn.ID)
		}
	}
	return out
}

func (l *lowerer) functionModule(fn air.Function) air.ModuleID {
	if l.functionModules != nil {
		if module, ok := l.functionModules[fn.ID]; ok {
			return module
		}
	}
	return fn.Module
}

func (l *lowerer) mainModuleID(rootID air.FunctionID, hasRoot bool) air.ModuleID {
	if hasRoot {
		return l.program.Functions[rootID].Module
	}
	if len(l.program.Modules) > 0 {
		return l.program.Modules[len(l.program.Modules)-1].ID
	}
	return air.ModuleID(-1)
}

func (l *lowerer) modulePackageName(moduleID air.ModuleID, mainModuleID air.ModuleID) string {
	// A `main.ard` entry that nothing imports is emitted as the root `package
	// main` directly; otherwise `package main` is synthetic and never a
	// transpiled module (ADR 0031).
	if l.entryAsMainPackage && moduleID == l.entryMainModuleID {
		return "main"
	}
	return modulePackageName(l.program, moduleID)
}

func (l *lowerer) moduleOutputFileName(module air.Module, mainModuleID air.ModuleID) string {
	if l.entryAsMainPackage && module.ID == l.entryMainModuleID {
		return "main.go"
	}
	return filepath.Join(l.modulePackageDir(module.ID), modulePackageFileName(l.program, module.ID))
}

// moduleIsImported reports whether any other module imports the target module.
// A `package main` cannot be imported, so the entry module only collapses into
// the root main package when nothing imports it.
func moduleIsImported(program *air.Program, target air.ModuleID) bool {
	for _, m := range program.Modules {
		if m.ID == target {
			continue
		}
		for _, imp := range m.Imports {
			if imp == target {
				return true
			}
		}
	}
	return false
}

// goFunctionName is the emitted Go identifier for a function. The entry root of
// a collapsed `main.ard` package is `main`; everything else uses the normal
// naming rules.
func (l *lowerer) goFunctionName(fn air.Function) string {
	if l.entryAsMainPackage && fn.ID == l.entryMainFunctionID {
		return "main"
	}
	return l.functionName(fn)
}

func modulePackageFileName(program *air.Program, module air.ModuleID) string {
	return safeGoFileBaseName(modulePackageName(program, module)) + ".go"
}

// typesForModule returns pointers to avoid copying large TypeInfo values. Go
// lowering only appends to Program.Types; it never mutates existing entries, so
// pointers remain valid snapshots even if an append moves the backing array.
func (l *lowerer) typesForModule(moduleID air.ModuleID, mainModuleID air.ModuleID) []*air.TypeInfo {
	if l.typesByModule != nil {
		types := l.typesByModule[moduleID]
		if moduleID != mainModuleID || len(l.ownerlessTypes) == 0 {
			return types
		}
		// Declared types lead in module order. Undeclared owned and ownerless
		// types then retain Program.Types order, matching the uncached path.
		declaredCount := l.declaredTypeCounts[moduleID]
		withOwnerless := make([]*air.TypeInfo, 0, len(types)+len(l.ownerlessTypes))
		withOwnerless = append(withOwnerless, types[:declaredCount]...)
		for i := range l.program.Types {
			typ := &l.program.Types[i]
			if l.declaredTypes[typ.ID] {
				continue
			}
			if !l.emitTypeHasOwner[typ.ID] || l.emitTypeOwnerModules[typ.ID] == moduleID {
				withOwnerless = append(withOwnerless, typ)
			}
		}
		return withOwnerless
	}
	declaredInAnyModule := map[air.TypeID]bool{}
	for _, module := range l.program.Modules {
		for _, typeID := range module.Types {
			declaredInAnyModule[typeID] = true
		}
	}
	out := []*air.TypeInfo{}
	if int(moduleID) >= 0 && int(moduleID) < len(l.program.Modules) {
		for _, typeID := range l.program.Modules[moduleID].Types {
			if validTypeID(l.program, typeID) {
				out = append(out, &l.program.Types[typeID-1])
			}
		}
	}
	for i := range l.program.Types {
		typ := &l.program.Types[i]
		if declaredInAnyModule[typ.ID] {
			continue
		}
		if typ.Kind == air.TypeTraitObject {
			if owner, ok := l.ownerModuleForTrait(typ.Trait); ok {
				if owner == moduleID {
					out = append(out, typ)
				}
				continue
			}
		}
		if owner, ok := l.ownerModuleForType(typ.ID); ok {
			if owner == moduleID {
				out = append(out, typ)
			}
			continue
		}
		if moduleID == mainModuleID {
			out = append(out, typ)
		}
	}
	return out
}

func (l *lowerer) indexModuleOwnership() {
	l.moduleByPath = make(map[string]air.ModuleID, len(l.program.Modules))
	l.typeModulePaths = make([]string, len(l.program.Types)+1)
	l.typeOwnerModules = make([]air.ModuleID, len(l.program.Types)+1)
	l.typeHasOwner = make([]bool, len(l.program.Types)+1)
	for _, module := range l.program.Modules {
		if module.Path != "" {
			if _, exists := l.moduleByPath[module.Path]; !exists {
				l.moduleByPath[module.Path] = module.ID
			}
		}
	}
	for i := range l.program.Types {
		typ := &l.program.Types[i]
		if typ.ModulePath != "" {
			l.typeModulePaths[typ.ID] = typ.ModulePath
		}
	}
	for _, module := range l.program.Modules {
		for _, typeID := range module.Types {
			if validTypeID(l.program, typeID) && l.typeModulePaths[typeID] == "" {
				l.typeModulePaths[typeID] = module.Path
			}
		}
	}
	for typeID, modulePath := range l.typeModulePaths {
		if moduleID, ok := l.moduleByPath[modulePath]; ok {
			l.typeOwnerModules[typeID] = moduleID
			l.typeHasOwner[typeID] = true
		}
	}
	l.indexTypesByModule()
}

func (l *lowerer) indexTypesByModule() {
	l.typesByModule = make(map[air.ModuleID][]*air.TypeInfo, len(l.program.Modules))
	l.declaredTypes = make([]bool, len(l.program.Types)+1)
	l.declaredTypeCounts = make(map[air.ModuleID]int, len(l.program.Modules))
	l.emitTypeOwnerModules = make([]air.ModuleID, len(l.program.Types)+1)
	l.emitTypeHasOwner = make([]bool, len(l.program.Types)+1)
	for _, module := range l.program.Modules {
		for _, typeID := range module.Types {
			if validTypeID(l.program, typeID) {
				l.declaredTypes[typeID] = true
				l.declaredTypeCounts[module.ID]++
				l.typesByModule[module.ID] = append(l.typesByModule[module.ID], &l.program.Types[typeID-1])
			}
		}
	}
	for i := range l.program.Types {
		typ := &l.program.Types[i]
		if l.declaredTypes[typ.ID] {
			continue
		}
		if typ.Kind == air.TypeTraitObject {
			if moduleID, ok := l.ownerModuleForTrait(typ.Trait); ok {
				l.emitTypeOwnerModules[typ.ID] = moduleID
				l.emitTypeHasOwner[typ.ID] = true
				l.typesByModule[moduleID] = append(l.typesByModule[moduleID], typ)
				continue
			}
		}
		if moduleID, ok := l.ownerModuleForType(typ.ID); ok {
			l.emitTypeOwnerModules[typ.ID] = moduleID
			l.emitTypeHasOwner[typ.ID] = true
			l.typesByModule[moduleID] = append(l.typesByModule[moduleID], typ)
			continue
		}
		l.ownerlessTypes = append(l.ownerlessTypes, typ)
	}
}

func (l *lowerer) ownerModuleForTrait(traitID air.TraitID) (air.ModuleID, bool) {
	if !validTraitID(l.program, traitID) {
		return 0, false
	}
	return l.moduleForPath(l.program.Traits[traitID].ModulePath)
}

func (l *lowerer) ownerModuleForType(typeID air.TypeID) (air.ModuleID, bool) {
	if !validTypeID(l.program, typeID) {
		return 0, false
	}
	if l.typeHasOwner == nil {
		return l.moduleForPath(l.modulePathForType(typeID))
	}
	return l.typeOwnerModules[typeID], l.typeHasOwner[typeID]
}

func (l *lowerer) ownerModuleForImpl(impl air.Impl) (air.ModuleID, bool) {
	if owner, ok := l.ownerModuleForType(impl.ForType); ok {
		return owner, true
	}
	for _, methodID := range impl.Methods {
		if validFunctionID(l.program, methodID) {
			return l.functionModule(l.program.Functions[methodID]), true
		}
	}
	return 0, false
}

func (l *lowerer) moduleForPath(modulePath string) (air.ModuleID, bool) {
	if modulePath == "" {
		return 0, false
	}
	if l.moduleByPath != nil {
		module, ok := l.moduleByPath[modulePath]
		return module, ok
	}
	for _, module := range l.program.Modules {
		if module.Path == modulePath {
			return module.ID, true
		}
	}
	return 0, false
}

func (l *lowerer) usedImports(decls []ast.Decl) map[string]string {
	used := map[string]string{}
	for _, decl := range decls {
		ast.Inspect(decl, func(node ast.Node) bool {
			selector, ok := node.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			ident, ok := selector.X.(*ast.Ident)
			if !ok {
				return true
			}
			path, ok := l.currentImports[ident.Name]
			if !ok {
				return true
			}
			used[ident.Name] = path
			return true
		})
	}
	return used
}

func (l *lowerer) markRuntimeHelper(name string) {
	l.runtimeHelpers[name] = true
}

func (l *lowerer) registerImportsForGoType(expr ast.Expr, imports map[string]string) {
	ast.Inspect(expr, func(node ast.Node) bool {
		selector, ok := node.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		ident, ok := selector.X.(*ast.Ident)
		if !ok {
			return true
		}
		if path, ok := imports[ident.Name]; ok && path != "" {
			ident.Name = l.registerImport(ident.Name, path)
		}
		return true
	})
}

func isPredeclaredGoTypeName(name string) bool {
	switch name {
	case "any", "bool", "byte", "comparable", "complex64", "complex128", "error", "float32", "float64", "int", "int8", "int16", "int32", "int64", "rune", "string", "uint", "uint8", "uint16", "uint32", "uint64", "uintptr":
		return true
	default:
		return false
	}
}

func goStructFieldTag(field air.FieldInfo) *ast.BasicLit {
	tag := air.GoStructTagValue(field)
	literal := "`" + tag + "`"
	if strings.Contains(tag, "`") {
		literal = strconv.Quote(tag)
	}
	return &ast.BasicLit{Kind: token.STRING, Value: literal}
}

func (l *lowerer) runtimePreludeDecls() []ast.Decl {
	parts := []string{"package main\n"}
	if l.runtimeHelpers["list_to_any_slice"] {
		parts = append(parts, `
	func ardListToAnySlice[T any](values []T) []any {
		out := make([]any, len(values))
		for i, value := range values {
			out[i] = value
		}
		return out
	}
`)
	}
	src := strings.Join(parts, "\n")
	file, err := parser.ParseFile(token.NewFileSet(), "prelude.go", src, 0)
	if err != nil {
		panic(err)
	}
	return file.Decls
}

func (l *lowerer) lowerTypeDecls(typ air.TypeInfo) ([]ast.Decl, error) {
	// A concrete instantiation of a generic type is emitted at use sites as
	// `Def[args...]`; only the generic definition gets a type declaration.
	// TypeParam references never produce a declaration of their own.
	if typ.Generic != air.NoType || typ.Kind == air.TypeParam {
		return nil, nil
	}
	switch typ.Kind {
	case air.TypeStruct:
		fields := make([]*ast.Field, 0, len(typ.Fields))
		for _, field := range typ.Fields {
			fieldType, err := l.goType(field.Type)
			if err != nil {
				return nil, err
			}
			fields = append(fields, &ast.Field{
				Names: []*ast.Ident{l.ident(l.goFieldName(typ, field.Name))},
				Type:  fieldType,
				Tag:   goStructFieldTag(field),
			})
		}
		return []ast.Decl{&ast.GenDecl{Tok: token.TYPE, Specs: []ast.Spec{&ast.TypeSpec{Name: l.ident(l.typeName(typ)), TypeParams: l.goTypeParamList(typ), Type: &ast.StructType{Fields: &ast.FieldList{List: fields}}}}}}, nil
	case air.TypeUnion:
		return l.lowerUnionDecls(typ)
	case air.TypeTraitObject:
		if l.isBuiltinErrorType(typ.ID) {
			return nil, nil
		}
		return l.lowerTraitObjectDecls(typ)
	case air.TypeEnum:
		typeSpec := &ast.TypeSpec{Name: l.ident(l.typeName(typ)), Type: l.ident("int")}
		specs := []ast.Spec{typeSpec}
		for _, variant := range typ.Variants {
			value := ast.Expr(&ast.BasicLit{Kind: token.INT, Value: fmt.Sprintf("%d", variant.Discriminant)})
			specs = append(specs, &ast.ValueSpec{Names: []*ast.Ident{l.ident(l.enumVariantName(typ, variant))}, Type: l.ident(l.typeName(typ)), Values: []ast.Expr{value}})
		}
		decls := []ast.Decl{&ast.GenDecl{Tok: token.TYPE, Specs: specs[:1]}}
		if len(specs) > 1 {
			decls = append(decls, &ast.GenDecl{Tok: token.CONST, Specs: specs[1:]})
		}
		return decls, nil
	default:
		return nil, nil
	}
}

func (l *lowerer) markedMutableTraitRefDecls() ([]ast.Decl, error) {
	decls := []ast.Decl{}
	for _, impl := range l.program.Impls {
		owner, ok := l.ownerModuleForImpl(impl)
		if !ok || owner != l.currentModule || !validTraitID(l.program, impl.Trait) {
			continue
		}
		trait := l.program.Traits[impl.Trait]
		if l.usesNativeTraitInterface(l.traitObjectTypeID(trait.ID)) {
			continue
		}
		methods, err := l.traitDispatchMethodDecls(trait, impl)
		if err != nil {
			return nil, err
		}
		decls = append(decls, methods...)
	}
	return decls, nil
}

func (l *lowerer) traitDispatchMethodDecls(trait air.Trait, impl air.Impl) ([]ast.Decl, error) {
	if !validTypeID(l.program, impl.ForType) {
		return nil, fmt.Errorf("trait dispatch has invalid impl type %d", impl.ForType)
	}
	if !l.canEmitGoMethodOnType(impl.ForType) {
		return nil, fmt.Errorf("trait %s implementation for %s cannot be represented by native Go interface methods", trait.Name, l.program.Types[impl.ForType-1].Name)
	}
	concreteType, err := l.goType(impl.ForType)
	if err != nil {
		return nil, err
	}
	pointerReceiver := l.implRequiresPointerReceiver(impl.ID)
	receiverType := concreteType
	if pointerReceiver {
		receiverType = &ast.StarExpr{X: concreteType}
	}
	decls := make([]ast.Decl, 0, len(trait.Methods))
	for methodIndex, traitMethod := range trait.Methods {
		if methodIndex >= len(impl.Methods) || !validFunctionID(l.program, impl.Methods[methodIndex]) {
			return nil, fmt.Errorf("impl %d missing method %d for trait %s", impl.ID, methodIndex, trait.Name)
		}
		methodFn := l.program.Functions[impl.Methods[methodIndex]]
		if !l.goMethodReceiverProvidesConstraints(methodFn, impl.ForType) {
			return nil, fmt.Errorf("generic trait method %s.%s requires constraints not provided by receiver %s", trait.Name, traitMethod.Name, l.program.Types[impl.ForType-1].Name)
		}
		methodType, err := l.traitInterfaceMethodType(traitMethod)
		if err != nil {
			return nil, err
		}
		receiver := ast.Expr(l.ident("receiver"))
		if pointerReceiver && len(methodFn.Signature.Params) > 0 && !l.isReferenceType(methodFn.Signature.Params[0].Type) {
			receiver = &ast.StarExpr{X: receiver}
		}
		args := []ast.Expr{}
		if len(methodFn.Signature.Params) > 0 {
			args = append(args, receiver)
		}
		for index := range traitMethod.Signature.Params {
			args = append(args, l.ident(fmt.Sprintf("arg%d", index)))
		}
		for index, field := range methodType.Params.List {
			field.Names = []*ast.Ident{l.ident(fmt.Sprintf("arg%d", index))}
		}
		call := l.functionCallExpr(methodFn, args, nil)
		body := []ast.Stmt{}
		if l.isVoidType(traitMethod.Signature.Return) {
			body = append(body, &ast.ExprStmt{X: call})
		} else {
			body = append(body, &ast.ReturnStmt{Results: []ast.Expr{call}})
		}
		decls = append(decls, &ast.FuncDecl{
			Recv: &ast.FieldList{List: []*ast.Field{{Names: []*ast.Ident{l.ident("receiver")}, Type: receiverType}}},
			Name: l.ident(traitDispatchMethodName(trait.ID, methodIndex)),
			Type: methodType,
			Body: &ast.BlockStmt{List: body},
		})
	}
	return decls, nil
}

// unionMarshalJSONDecl generates a MarshalJSON method that encodes a union as
// its active member's value, unwrapped (ADR 0031).
func (l *lowerer) unionMarshalJSONDecl(typ air.TypeInfo) *ast.FuncDecl {
	recv := "u"
	cases := make([]ast.Stmt, 0, len(typ.Members))
	for _, member := range typ.Members {
		cases = append(cases, &ast.CaseClause{
			List: []ast.Expr{&ast.BasicLit{Kind: token.INT, Value: fmt.Sprintf("%d", member.Tag)}},
			Body: []ast.Stmt{&ast.ReturnStmt{Results: []ast.Expr{&ast.CallExpr{
				Fun:  l.qualified("json", "encoding/json/v2", "Marshal"),
				Args: []ast.Expr{l.unionMemberReadExpr(typ, member, l.ident(recv))},
			}}}},
		})
	}
	body := &ast.BlockStmt{List: []ast.Stmt{
		&ast.SwitchStmt{Tag: &ast.SelectorExpr{X: l.ident(recv), Sel: l.ident(l.unionTagFieldNameFor(typ))}, Body: &ast.BlockStmt{List: cases}},
		&ast.ReturnStmt{Results: []ast.Expr{l.ident("nil"), &ast.CallExpr{Fun: l.qualified("fmt", "fmt", "Errorf"), Args: []ast.Expr{&ast.BasicLit{Kind: token.STRING, Value: `"invalid union tag"`}}}}},
	}}
	return &ast.FuncDecl{
		Recv: &ast.FieldList{List: []*ast.Field{{Names: []*ast.Ident{l.ident(recv)}, Type: l.ident(l.typeName(typ))}}},
		Name: l.ident("MarshalJSON"),
		Type: &ast.FuncType{Params: &ast.FieldList{}, Results: &ast.FieldList{List: []*ast.Field{{Type: &ast.ArrayType{Elt: l.ident("byte")}}, {Type: l.ident("error")}}}},
		Body: body,
	}
}

func (l *lowerer) lowerTraitObjectDecls(typ air.TypeInfo) ([]ast.Decl, error) {
	if !validTraitID(l.program, typ.Trait) {
		return nil, fmt.Errorf("invalid trait id %d", typ.Trait)
	}
	trait := l.program.Traits[typ.Trait]
	decls := []ast.Decl{}
	interfaceDecl, ok, err := l.lowerTraitInterfaceDecl(trait)
	if err != nil {
		return nil, err
	}
	if ok {
		decls = append(decls, interfaceDecl)
	}
	return decls, nil
}

// traitHasReferenceTypeUse reports whether any first-class reference type in
// the program points at this trait (`mut Trait` locals, parameters, fields,
// returns, or containers intern such a type).
func (l *lowerer) traitHasReferenceTypeUse(traitID air.TraitID) bool {
	for _, typ := range l.program.Types {
		if typ.Kind == air.TypeReference && l.typeIDIsTrait(typ.Elem, traitID) {
			return true
		}
	}
	return false
}

func (l *lowerer) lowerTraitInterfaceDecl(trait air.Trait) (ast.Decl, bool, error) {
	natural := l.usesNativeTraitInterface(l.traitObjectTypeID(trait.ID))
	methods := make([]*ast.Field, 0, len(trait.Methods))
	for index, method := range trait.Methods {
		methodName := traitDispatchMethodName(trait.ID, index)
		if natural {
			methodName, _ = goMethodName(method.Name)
		}
		methodType, err := l.traitInterfaceMethodType(method)
		if err != nil {
			return nil, false, err
		}
		methods = append(methods, &ast.Field{Names: []*ast.Ident{l.ident(methodName)}, Type: methodType})
	}
	return &ast.GenDecl{Tok: token.TYPE, Specs: []ast.Spec{&ast.TypeSpec{Name: l.ident(l.traitInterfaceTypeName(trait)), Type: &ast.InterfaceType{Methods: &ast.FieldList{List: methods}}}}}, true, nil
}

func (l *lowerer) traitInterfaceAvailable(traitID air.TraitID) bool {
	if !validTraitID(l.program, traitID) {
		return false
	}
	seen := map[string]bool{}
	for _, method := range l.program.Traits[traitID].Methods {
		methodName, ok := goMethodName(method.Name)
		if !ok || seen[methodName] {
			return false
		}
		seen[methodName] = true
	}
	return true
}

func (l *lowerer) usesNativeTraitInterface(typeID air.TypeID) bool {
	// Trait and mut Trait retain distinct AIR source types but share one Go
	// interface representation (ADR 0061). This predicate selects natural Go
	// method names versus collision-proof interface dispatch methods.
	if !l.isTraitObjectType(typeID) {
		return false
	}
	traitID := l.program.Types[typeID-1].Trait
	if validTraitID(l.program, traitID) && l.program.Traits[traitID].GoInterfaceFallback {
		return false
	}
	if !l.traitInterfaceAvailable(traitID) {
		return false
	}
	for _, impl := range l.program.Impls {
		if impl.Trait != traitID {
			continue
		}
		for _, methodID := range impl.Methods {
			if !validFunctionID(l.program, methodID) {
				return false
			}
			methodFn := l.program.Functions[methodID]
			if len(methodFn.Signature.Params) == 0 {
				return false
			}
			if _, ok := l.directGoMethodName(methodFn); !ok {
				return false
			}
		}
	}
	return true
}

func (l *lowerer) traitHasMutableTraitUse(traitID air.TraitID) bool {
	for _, fn := range l.program.Functions {
		for _, param := range fn.Signature.Params {
			if l.referenceTypeIsTrait(param.Type, traitID) {
				return true
			}
		}
	}
	for _, typ := range l.program.Types {
		for _, field := range typ.Fields {
			if l.referenceTypeIsTrait(field.Type, traitID) {
				return true
			}
		}
		for _, paramTypeID := range typ.Params {
			if l.referenceTypeIsTrait(paramTypeID, traitID) {
				return true
			}
		}
		for _, elemTypeID := range typ.Elems {
			if l.referenceTypeIsTrait(elemTypeID, traitID) {
				return true
			}
		}
	}
	return false
}

func (l *lowerer) referenceTypeIsTrait(typeID air.TypeID, traitID air.TraitID) bool {
	if !l.isReferenceType(typeID) {
		return false
	}
	return l.typeIDIsTrait(l.program.Types[typeID-1].Elem, traitID)
}

func (l *lowerer) typeIDIsTrait(typeID air.TypeID, traitID air.TraitID) bool {
	return validTypeID(l.program, typeID) && l.program.Types[typeID-1].Kind == air.TypeTraitObject && l.program.Types[typeID-1].Trait == traitID
}

func (l *lowerer) traitInterfaceMethodType(method air.TraitMethod) (*ast.FuncType, error) {
	params := make([]*ast.Field, 0, len(method.Signature.Params))
	for _, param := range method.Signature.Params {
		paramType, err := l.goParamType(param)
		if err != nil {
			return nil, err
		}
		params = append(params, &ast.Field{Type: paramType})
	}
	fnType := &ast.FuncType{Params: &ast.FieldList{List: params}}
	results, err := l.goSignatureReturnFields(method.Signature, method.Signature.Return)
	if err != nil {
		return nil, err
	}
	if len(results) > 0 {
		fnType.Results = &ast.FieldList{List: results}
	}
	return fnType, nil
}

func (l *lowerer) traitObjectTypeID(traitID air.TraitID) air.TypeID {
	for _, info := range l.program.Types {
		if info.Kind == air.TypeTraitObject && info.Trait == traitID {
			return info.ID
		}
	}
	return air.NoType
}

func (l *lowerer) traitInterfaceTypeName(trait air.Trait) string {
	if l.namePlan != nil {
		if name, ok := l.namePlan.traitNames[trait.ID]; ok {
			return name
		}
	}
	if name, ok := l.naturalTraitInterfaceTypeName(trait); ok {
		return name
	}
	return qualifiedTraitInterfaceTypeName(trait)
}

func (l *lowerer) naturalTraitInterfaceTypeName(trait air.Trait) (string, bool) {
	if trait.Name == "" {
		return "", false
	}
	name := naturalGoIdentifier(trait.Name, !trait.Private)
	if name == "" || name == "_" || isReservedTopLevelName(name) || topLevelNaturalNameCollides(l.program, topLevelNameTrait, int(trait.ID), name) {
		return "", false
	}
	return name, true
}

func (l *lowerer) traitInterfaceTypeExpr(trait air.Trait) ast.Expr {
	return l.traitOwnedTypeExpr(trait, l.traitInterfaceTypeName(trait))
}

func (l *lowerer) traitOwnedTypeExpr(trait air.Trait, name string) ast.Expr {
	if !l.useModulePackages {
		return l.ident(name)
	}
	owner, ok := l.ownerModuleForTrait(trait.ID)
	if !ok || owner == l.currentModule {
		return l.ident(name)
	}
	return l.moduleQualified(owner, name)
}

// goTypeParamList renders the Go type-parameter list `[T any, ...]` for a
// generic definition, or nil for a non-generic type.
func (l *lowerer) goTypeParamList(typ air.TypeInfo) *ast.FieldList {
	if len(typ.TypeParams) == 0 {
		return nil
	}
	fields := make([]air.Param, len(typ.Fields))
	for i, f := range typ.Fields {
		fields[i] = air.Param{Type: f.Type}
	}
	comparable := l.comparableTypeParams(air.Signature{Params: fields}, nil, nil, nil)
	return l.typeParamFieldList(typ.TypeParams, comparable)
}

func (l *lowerer) namedTypeExpr(info air.TypeInfo) ast.Expr {
	// A generic type parameter lowers to its Go identifier inside the generic
	// definition's scope (ADR 0031).
	if info.Kind == air.TypeParam {
		return l.ident(info.Name)
	}
	// A generic instantiation lowers to `Def[args...]`.
	if info.Generic != air.NoType && validTypeID(l.program, info.Generic) {
		defInfo := l.program.Types[info.Generic-1]
		base := l.namedTypeExpr(defInfo)
		args := make([]ast.Expr, len(info.GenericArgs))
		for i, argID := range info.GenericArgs {
			args[i] = mustTypeExpr(l, argID)
		}
		if len(args) == 1 {
			return &ast.IndexExpr{X: base, Index: args[0]}
		}
		return &ast.IndexListExpr{X: base, Indices: args}
	}
	name := l.typeName(info)
	if !l.useModulePackages {
		return l.ident(name)
	}
	owner, ok := l.ownerModuleForType(info.ID)
	if !ok || owner == l.currentModule {
		return l.ident(name)
	}
	return l.moduleQualified(owner, name)
}

func (l *lowerer) compositeTypeExpr(info air.TypeInfo) ast.Expr {
	return l.namedTypeExpr(info)
}

func (l *lowerer) enumVariantExpr(typ air.TypeInfo, variant air.VariantInfo) ast.Expr {
	name := l.enumVariantName(typ, variant)
	if !l.useModulePackages {
		return l.ident(name)
	}
	owner, ok := l.ownerModuleForType(typ.ID)
	if !ok || owner == l.currentModule {
		return l.ident(name)
	}
	return l.moduleQualified(owner, name)
}

func (l *lowerer) functionExpr(fn air.Function) ast.Expr {
	name := l.goFunctionName(fn)
	module := l.functionModule(fn)
	if !l.useModulePackages || module == l.currentModule {
		return l.ident(name)
	}
	return l.moduleQualified(module, name)
}

func (l *lowerer) globalExpr(global air.Global) ast.Expr {
	name := l.globalName(global)
	if !l.useModulePackages || global.Module == l.currentModule {
		return l.ident(name)
	}
	return l.moduleQualified(global.Module, name)
}

func (l *lowerer) modulePackageDir(module air.ModuleID) string {
	projectName := ""
	if l.projectInfo != nil {
		projectName = l.projectInfo.ProjectName
	}
	return modulePackageDirWithProject(l.program, module, projectName)
}

func (l *lowerer) moduleQualified(module air.ModuleID, name string) ast.Expr {
	return l.qualified(l.moduleImportAlias(module), l.moduleImportPath(module), name)
}

func (l *lowerer) moduleImportPath(module air.ModuleID) string {
	projectName := ""
	if l.projectInfo != nil {
		projectName = l.projectInfo.ProjectName
	}
	return moduleImportPathForProject(l.program, module, l.generatedModulePath, projectName)
}

func (l *lowerer) moduleImportAlias(module air.ModuleID) string {
	base := modulePackageName(l.program, module)
	importPath := l.moduleImportPath(module)
	if l.currentImports == nil {
		return base
	}
	if existing, ok := l.currentImports[base]; !ok || existing == importPath {
		return base
	}
	for i := 2; ; i++ {
		alias := fmt.Sprintf("%s%d", base, i)
		if existing, ok := l.currentImports[alias]; !ok || existing == importPath {
			return alias
		}
	}
}

func qualifiedTraitInterfaceTypeName(trait air.Trait) string {
	return fmt.Sprintf("ardTrait_%s_%d", sanitizeName(trait.Name), trait.ID)
}

func traitDispatchMethodName(trait air.TraitID, methodIndex int) string {
	return fmt.Sprintf("ArdTraitMethod_%d_%d", trait, methodIndex)
}

func globalInitializerFunction(global air.Global) air.Function {
	value := global.Initializer.Value
	return air.Function{
		ID:        air.NoFunction,
		Module:    global.Module,
		Name:      "<global:" + global.Name + ">",
		Signature: air.Signature{Return: global.Type},
		Locals:    global.Initializer.Locals,
		Body:      air.Block{Result: &value},
	}
}

func (l *lowerer) lowerGlobal(global air.Global) (ast.Decl, error) {
	// Generated temporaries and declared locals are lexical to one initializer.
	// Restarting here prevents unrelated globals from affecting one another.
	previousTempCounter := l.tempCounter
	previousDeclaredLocals := l.declaredLocals
	previousUnboxedLocals := l.unboxedLocals
	previousGlobalInitializer := l.currentGlobalInitializer
	l.tempCounter = 0
	l.declaredLocals = map[air.LocalID]bool{}
	l.unboxedLocals = nil
	l.currentGlobalInitializer = global.ID
	initializer := globalInitializerFunction(global)
	defer l.enterOperandReadScope(initializer)()
	defer func() {
		l.tempCounter = previousTempCounter
		l.declaredLocals = previousDeclaredLocals
		l.unboxedLocals = previousUnboxedLocals
		l.currentGlobalInitializer = previousGlobalInitializer
	}()

	globalType, err := l.goType(global.Type)
	if err != nil {
		return nil, err
	}
	value, err := l.lowerExprWithExpectedType(initializer, global.Initializer.Value, global.Type)
	if err != nil {
		return nil, err
	}
	valueExpr := value.expr
	sourceFile := l.moduleSourceFile(global.Module)
	if l.isVoidType(global.Type) || isVoidExpr(valueExpr) {
		if len(value.stmts) != 0 || !isVoidExpr(valueExpr) {
			body := append([]ast.Stmt{}, value.stmts...)
			body = l.appendVoidValueEval(body, valueExpr)
			body = append(body, &ast.ReturnStmt{Results: []ast.Expr{l.voidValueExpr()}})
			l.recordStmtLines(body, sourceFile, global.Pos)
			valueExpr = &ast.CallExpr{Fun: &ast.FuncLit{
				Type: &ast.FuncType{Results: &ast.FieldList{List: []*ast.Field{{Type: globalType}}}},
				Body: &ast.BlockStmt{List: body},
			}}
		} else {
			valueExpr = l.voidValueExpr()
		}
	} else if len(value.stmts) != 0 {
		// Wrap statement-producing initializers (match, try, etc.) in an
		// immediately-invoked function so they remain valid Go package
		// variable initializers.
		body := append([]ast.Stmt{}, value.stmts...)
		body = append(body, &ast.ReturnStmt{Results: []ast.Expr{valueExpr}})
		l.recordStmtLines(body, sourceFile, global.Pos)
		valueExpr = &ast.CallExpr{Fun: &ast.FuncLit{
			Type: &ast.FuncType{Results: &ast.FieldList{List: []*ast.Field{{Type: globalType}}}},
			Body: &ast.BlockStmt{List: body},
		}}
	}
	decl := &ast.GenDecl{Tok: token.VAR, Specs: []ast.Spec{&ast.ValueSpec{
		Names:  []*ast.Ident{l.ident(l.globalName(global))},
		Type:   globalType,
		Values: []ast.Expr{valueExpr},
	}}}
	l.recordDeclLine(decl, sourceFile, global.Pos)
	return decl, nil
}

func (l *lowerer) lowerFunction(fn air.Function) (ast.Decl, error) {
	// Generated temporaries are function-local. Restarting here keeps one
	// function's output independent of functions lowered before it.
	previousTempCounter := l.tempCounter
	l.tempCounter = 0
	defer func() { l.tempCounter = previousTempCounter }()

	l.declaredLocals = map[air.LocalID]bool{}
	previousUnboxedLocals := l.unboxedLocals
	l.unboxedLocals = l.analyzeUnboxedLocals(fn)
	defer func() { l.unboxedLocals = previousUnboxedLocals }()
	defer l.enterOperandReadScope(fn)()
	methodName, directMethod := l.directGoMethodName(fn)
	if fn.RequiredGoMethodName != "" && !directMethod {
		return nil, fmt.Errorf("required Go interface method %s.%s cannot be emitted as a receiver method", fn.Name, fn.RequiredGoMethodName)
	}
	params := []*ast.Field{}
	for _, capture := range fn.Captures {
		captureType, err := l.goType(capture.Type)
		if err != nil {
			return nil, err
		}
		if capture.Mode == air.CaptureSlot {
			captureType = &ast.StarExpr{X: captureType}
		}
		params = append(params, &ast.Field{
			Names: []*ast.Ident{l.ident(l.localName(fn, capture.Local))},
			Type:  captureType,
		})
		l.declaredLocals[capture.Local] = true
	}
	paramStart := 0
	var receiver *ast.FieldList
	if directMethod {
		receiverType, err := l.goMethodReceiverType(fn, nil)
		if err != nil {
			return nil, err
		}
		receiver = &ast.FieldList{List: []*ast.Field{{
			Names: []*ast.Ident{l.ident(l.localName(fn, 0))},
			Type:  receiverType,
		}}}
		paramStart = 1
	}
	for i := paramStart; i < len(fn.Signature.Params); i++ {
		paramType, err := l.goFunctionParamType(fn, fn.Signature.Params[i])
		if err != nil {
			return nil, err
		}
		params = append(params, &ast.Field{
			Names: []*ast.Ident{l.ident(l.localName(fn, air.LocalID(i)))},
			Type:  paramType,
		})
	}
	for _, local := range fn.Locals {
		if int(local.ID) < len(fn.Signature.Params) {
			l.declaredLocals[local.ID] = true
		}
	}
	returnTypeID := fn.Signature.Return
	body, err := l.lowerBlock(fn, fn.Body, returnTypeID)
	if err != nil {
		return nil, err
	}
	funcType := &ast.FuncType{Params: &ast.FieldList{List: params}}
	if !directMethod {
		funcType.TypeParams = l.goFuncTypeParamList(fn)
	}
	results, err := l.goSignatureReturnFields(fn.Signature, returnTypeID)
	if err != nil {
		return nil, err
	}
	if len(results) > 0 {
		funcType.Results = &ast.FieldList{List: results}
	}
	name := l.goFunctionName(fn)
	if directMethod {
		name = methodName
	}
	decl := &ast.FuncDecl{
		Recv: receiver,
		Name: l.ident(name),
		Type: funcType,
		Body: body,
	}
	l.recordDeclLine(decl, l.moduleSourceFile(fn.Module), fn.Pos)
	return decl, nil
}

// goFuncTypeParamList renders `[T any, ...]` for a generic function definition,
// or nil for a non-generic function.
// indexWithTypeArgs renders `fun[arg]` or `fun[arg, ...]` for a generic call.
// indexWithTypeParamNames renders `fun[T, ...]` using the in-scope type
// parameter identifiers, used when instantiating a lifted closure inside its
// enclosing generic definition.
func (l *lowerer) indexWithTypeParamNames(fun ast.Expr, names []string) ast.Expr {
	if len(names) == 1 {
		return &ast.IndexExpr{X: fun, Index: l.ident(names[0])}
	}
	indices := make([]ast.Expr, len(names))
	for i, n := range names {
		indices[i] = l.ident(n)
	}
	return &ast.IndexListExpr{X: fun, Indices: indices}
}

func (l *lowerer) indexWithTypeArgs(fun ast.Expr, typeArgs []air.TypeID) ast.Expr {
	if len(typeArgs) == 1 {
		return &ast.IndexExpr{X: fun, Index: mustTypeExpr(l, typeArgs[0])}
	}
	indices := make([]ast.Expr, len(typeArgs))
	for i, ta := range typeArgs {
		indices[i] = mustTypeExpr(l, ta)
	}
	return &ast.IndexListExpr{X: fun, Indices: indices}
}

func (l *lowerer) goFuncTypeParamList(fn air.Function) *ast.FieldList {
	if len(fn.TypeParams) == 0 {
		return nil
	}
	comparable := l.functionComparableTypeParams(fn)
	return l.typeParamFieldList(fn.TypeParams, comparable)
}

// typeParamFieldList renders `[T any, K comparable, ...]`, constraining a
// parameter to `comparable` when it is used as a Go map key (Go requires map
// keys to be comparable).
func (l *lowerer) typeParamFieldList(typeParams []string, comparable map[string]bool) *ast.FieldList {
	fields := make([]*ast.Field, len(typeParams))
	for i, p := range typeParams {
		constraint := "any"
		if comparable[p] {
			constraint = "comparable"
		}
		fields[i] = &ast.Field{Names: []*ast.Ident{l.ident(p)}, Type: l.ident(constraint)}
	}
	return &ast.FieldList{List: fields}
}

// comparableTypeParams returns the set of type parameter names that appear as a
// map key within the given signature and locals, and therefore require the
// `comparable` constraint.
func (l *lowerer) comparableTypeParams(signature air.Signature, locals []air.Local, body *air.Block, comparableRoots []air.TypeID) map[string]bool {
	result := map[string]bool{}
	// Queries run serially and recurse only through walk. Reuse the scratch
	// set, but never share the result maps retained by callers.
	if l.comparableWalkSeen == nil {
		l.comparableWalkSeen = make(map[air.TypeID]uint8)
	}
	seen := l.comparableWalkSeen
	defer clear(seen)
	var walk func(id air.TypeID, requireComparable bool)
	walk = func(id air.TypeID, requireComparable bool) {
		if id == air.NoType {
			return
		}
		flag := uint8(1)
		if requireComparable {
			flag = 2
		}
		if seen[id]&flag != 0 {
			return
		}
		seen[id] |= flag
		info, ok := l.typeInfo(id)
		if !ok {
			return
		}
		if info.Kind == air.TypeParam {
			if requireComparable {
				result[info.Name] = true
			}
			return
		}
		if info.Kind == air.TypeMap {
			walk(info.Key, true)
			walk(info.Value, false)
			return
		}

		structural := requireComparable && (info.Kind == air.TypeStruct || info.Kind == air.TypeFixedArray)
		walk(info.Elem, structural)
		walk(info.Key, false)
		walk(info.Value, false)
		walk(info.Return, false)
		walk(info.Error, false)
		for _, p := range info.Params {
			walk(p, false)
		}
		for _, e := range info.Elems {
			walk(e, false)
		}
		for _, f := range info.Fields {
			walk(f.Type, structural)
		}
		for _, m := range info.Members {
			walk(m.Type, false)
		}
		for i, ga := range info.GenericArgs {
			requiresComparable := i < len(info.GenericComparable) && info.GenericComparable[i]
			walk(ga, requiresComparable)
		}
	}
	for _, p := range signature.Params {
		walk(p.Type, false)
	}
	walk(signature.Return, false)
	for _, loc := range locals {
		walk(loc.Type, false)
	}
	if body != nil {
		walkBlockExprs(*body, func(expr air.Expr) {
			walk(expr.Type, false)
			if expr.Kind == air.ExprEq || expr.Kind == air.ExprNotEq {
				if payload := expr.BinaryPayload(); payload != nil {
					if payload.Left != nil {
						walk(payload.Left.Type, true)
					}
					if payload.Right != nil {
						walk(payload.Right.Type, true)
					}
				}
			}
		})
	}
	for _, root := range comparableRoots {
		walk(root, true)
	}
	return result
}

func (l *lowerer) functionComparableTypeParams(fn air.Function) map[string]bool {
	if comparable, ok := l.functionComparable[fn.ID]; ok {
		return comparable
	}
	return l.comparableTypeParams(fn.Signature, fn.Locals, &fn.Body, nil)
}

func (l *lowerer) collectFunctionComparableTypeParams() map[air.FunctionID]map[string]bool {
	result := make(map[air.FunctionID]map[string]bool, len(l.program.Functions))
	for _, fn := range l.program.Functions {
		result[fn.ID] = l.comparableTypeParams(fn.Signature, fn.Locals, &fn.Body, nil)
	}
	for changed := true; changed; {
		changed = false
		for _, fn := range l.program.Functions {
			walkBlockExprs(fn.Body, func(expr air.Expr) {
				if expr.Kind != air.ExprCall && expr.Kind != air.ExprFunctionRef && expr.Kind != air.ExprMakeClosure {
					return
				}
				payload := expr.CallPayload()
				if payload == nil || !validFunctionID(l.program, payload.Function) {
					return
				}
				callee := l.program.Functions[payload.Function]
				calleeComparable := result[callee.ID]
				if expr.Kind == air.ExprMakeClosure {
					// Lifted closures inherit the enclosing generic parameter names and
					// are instantiated with those names at creation time.
					for _, typeParam := range callee.TypeParams {
						if calleeComparable[typeParam] && !result[fn.ID][typeParam] {
							result[fn.ID][typeParam] = true
							changed = true
						}
					}
					return
				}
				comparableArgs := []air.TypeID{}
				for i, typeParam := range callee.TypeParams {
					if !calleeComparable[typeParam] || i >= len(payload.TypeArgs) {
						continue
					}
					comparableArgs = append(comparableArgs, payload.TypeArgs[i])
				}
				mapped := l.comparableTypeParams(air.Signature{}, nil, nil, comparableArgs)
				for typeParam := range mapped {
					if !result[fn.ID][typeParam] {
						result[fn.ID][typeParam] = true
						changed = true
					}
				}
			})
		}
	}
	return result
}

func (l *lowerer) directGoMethodName(fn air.Function) (string, bool) {
	key, methodName, ok := l.goMethodKey(fn)
	collisionBlocksMethod := l.goMethodCollisions[key] && fn.RequiredGoMethodName == ""
	if !ok || collisionBlocksMethod || len(fn.Captures) != 0 {
		return "", false
	}
	receiverTypeID := fn.Receiver
	if receiverTypeID == air.NoType && len(fn.Signature.Params) > 0 {
		receiverTypeID = fn.Signature.Params[0].Type
	}
	// Go receiver declarations may bind a generic definition's type
	// parameters, but cannot attach methods to a concrete instantiation such as
	// Box[int]. Keep the standalone fallback for that uncommon shape.
	if validTypeID(l.program, receiverTypeID) {
		receiver := l.program.Types[receiverTypeID-1]
		if receiver.Generic != air.NoType && len(fn.TypeParams) == 0 {
			return "", false
		}
	}
	if !l.goMethodReceiverProvidesConstraints(fn, receiverTypeID) {
		return "", false
	}
	return methodName, true
}

func (l *lowerer) goMethodReceiverProvidesConstraints(fn air.Function, receiverTypeID air.TypeID) bool {
	required := l.functionComparableTypeParams(fn)
	if len(required) == 0 {
		return true
	}
	if !validTypeID(l.program, receiverTypeID) {
		return false
	}
	receiver := l.program.Types[receiverTypeID-1]
	if receiver.Generic != air.NoType && validTypeID(l.program, receiver.Generic) {
		receiver = l.program.Types[receiver.Generic-1]
	}
	fields := make([]air.Param, len(receiver.Fields))
	for i, field := range receiver.Fields {
		fields[i] = air.Param{Type: field.Type}
	}
	available := l.comparableTypeParams(air.Signature{Params: fields}, nil, nil, nil)
	for typeParam := range required {
		if !available[typeParam] {
			return false
		}
	}
	return true
}

// receiverBaseType returns the struct type a method's receiver names, using
// the generic definition for an instantiated generic struct.
func (l *lowerer) receiverBaseType(fn air.Function) air.TypeID {
	receiverTypeID := fn.Receiver
	if receiverTypeID == air.NoType && len(fn.Signature.Params) > 0 {
		receiverTypeID = fn.Signature.Params[0].Type
		if l.isReferenceType(receiverTypeID) {
			receiverTypeID = l.program.Types[receiverTypeID-1].Elem
		}
	}
	if !validTypeID(l.program, receiverTypeID) {
		return air.NoType
	}
	if generic := l.program.Types[receiverTypeID-1].Generic; generic != air.NoType && validTypeID(l.program, generic) {
		return generic
	}
	return receiverTypeID
}

// collectPromotedReceivers finds the non-mut methods that get a pointer
// receiver (ADR 0086). A struct with at least one mutating (`fn mut`) method
// uses pointer receivers for all of its Go methods, following Go's rule that a
// type's methods should not mix receiver kinds. A non-mut call through a
// shared `&mut T` then passes the pointer instead of copying the whole struct,
// which would read every field and race with writes to fields the method
// never touches (issue #622).
//
// A method implementing an imported Go interface keeps its value receiver, so
// a value of the type still satisfies that interface wherever Go checks it
// dynamically, such as fmt finding String() on a value passed as `any`.
// A method emitted as a standalone function keeps its declared parameter.
func (l *lowerer) collectPromotedReceivers() map[air.FunctionID]bool {
	pointerTypes := map[air.TypeID]bool{}
	for _, fn := range l.program.Functions {
		if fn.Kind != air.FunctionMethod || len(fn.Signature.Params) == 0 || !l.isReferenceType(fn.Signature.Params[0].Type) {
			continue
		}
		base := l.receiverBaseType(fn)
		if base != air.NoType && l.program.Types[base-1].Kind == air.TypeStruct {
			pointerTypes[base] = true
		}
	}
	promoted := map[air.FunctionID]bool{}
	if len(pointerTypes) == 0 {
		return promoted
	}
	for _, fn := range l.program.Functions {
		if fn.Kind != air.FunctionMethod || fn.RequiredGoMethodName != "" || len(fn.Signature.Params) == 0 || l.isReferenceType(fn.Signature.Params[0].Type) {
			continue
		}
		if !pointerTypes[l.receiverBaseType(fn)] {
			continue
		}
		if _, direct := l.directGoMethodName(fn); direct {
			promoted[fn.ID] = true
		}
	}
	return promoted
}

// hasPromotedPointerReceiver reports whether fn is a non-mut method emitted
// as a Go method with a pointer receiver even though its Ard receiver is a
// value (see collectPromotedReceivers). Its body reads `self` through the
// pointer, and value uses of `self` dereference it.
func (l *lowerer) hasPromotedPointerReceiver(fn air.Function) bool {
	return fn.Kind == air.FunctionMethod && l.promotedReceivers[fn.ID]
}

func (l *lowerer) goMethodReceiverType(fn air.Function, typeArgs []air.TypeID) (ast.Expr, error) {
	if len(fn.Signature.Params) == 0 {
		return nil, fmt.Errorf("method %s has no receiver parameter", fn.Name)
	}
	receiverTypeID := fn.Receiver
	if receiverTypeID == air.NoType {
		receiverTypeID = fn.Signature.Params[0].Type
	}
	receiverType, err := l.goType(receiverTypeID)
	if len(typeArgs) > 0 && validTypeID(l.program, receiverTypeID) {
		receiver := l.program.Types[receiverTypeID-1]
		baseTypeID := receiverTypeID
		if receiver.Generic != air.NoType {
			baseTypeID = receiver.Generic
		}
		receiverType, err = l.goType(baseTypeID)
		if err == nil {
			receiverType = l.indexWithTypeArgs(receiverType, typeArgs)
		}
	}
	if err != nil {
		return nil, err
	}
	if l.isReferenceType(fn.Signature.Params[0].Type) || l.hasPromotedPointerReceiver(fn) {
		receiverType = &ast.StarExpr{X: receiverType}
	}
	return receiverType, nil
}

func (l *lowerer) functionCallExpr(fn air.Function, args []ast.Expr, typeArgs []air.TypeID) *ast.CallExpr {
	if methodName, ok := l.directGoMethodName(fn); ok && len(args) > 0 {
		receiver := args[0]
		if star, ok := receiver.(*ast.StarExpr); ok && l.hasPromotedPointerReceiver(fn) {
			// `p.M()` passes the pointer that `(*p).M()` would address.
			receiver = star.X
		}
		return &ast.CallExpr{
			Fun:  &ast.SelectorExpr{X: receiver, Sel: l.ident(methodName)},
			Args: args[1:],
		}
	}
	fun := l.functionExpr(fn)
	if len(typeArgs) > 0 {
		fun = l.indexWithTypeArgs(fun, typeArgs)
	}
	return &ast.CallExpr{Fun: fun, Args: args}
}

func (l *lowerer) functionReferenceExpr(fn air.Function, typeArgs []air.TypeID) (ast.Expr, error) {
	methodName, ok := l.directGoMethodName(fn)
	if !ok {
		value := l.functionExpr(fn)
		if len(typeArgs) > 0 {
			value = l.indexWithTypeArgs(value, typeArgs)
		}
		return value, nil
	}
	if l.hasPromotedPointerReceiver(fn) {
		// The method expression would have type func(*T), not the func(T)
		// the reference's Ard type describes.
		return nil, fmt.Errorf("method %s cannot be referenced as a value: its Go method has a pointer receiver", fn.Name)
	}
	receiverType, err := l.goMethodReceiverType(fn, typeArgs)
	if err != nil {
		return nil, err
	}
	return &ast.SelectorExpr{X: receiverType, Sel: l.ident(methodName)}, nil
}

func (l *lowerer) collectGoMethodCollisions() map[string]bool {
	counts := map[string]int{}
	for _, fn := range l.program.Functions {
		key, _, ok := l.goMethodKey(fn)
		if ok {
			counts[key]++
		}
	}
	collisions := map[string]bool{}
	for key, count := range counts {
		if count > 1 {
			collisions[key] = true
		}
	}
	return collisions
}

func (l *lowerer) goMethodKey(fn air.Function) (string, string, bool) {
	if strings.TrimSpace(fn.MethodName) == "" || len(fn.Signature.Params) == 0 {
		return "", "", false
	}
	receiverTypeID := fn.Receiver
	if receiverTypeID == air.NoType {
		receiverTypeID = fn.Signature.Params[0].Type
	}
	if !l.canEmitGoMethodOnType(receiverTypeID) {
		return "", "", false
	}
	methodName := fn.RequiredGoMethodName
	ok := methodName != "" && token.IsIdentifier(methodName)
	if methodName == "" {
		methodName, ok = goMethodName(fn.MethodName)
	}
	if !ok || l.goMethodNameUnavailableOnType(receiverTypeID, methodName) {
		return "", "", false
	}
	return fmt.Sprintf("%d:%s", receiverTypeID, methodName), methodName, true
}

func (l *lowerer) canEmitGoMethodOnType(typeID air.TypeID) bool {
	if !validTypeID(l.program, typeID) {
		return false
	}
	info := l.program.Types[typeID-1]
	switch info.Kind {
	case air.TypeStruct, air.TypeEnum, air.TypeUnion:
		return true
	default:
		return false
	}
}

func (l *lowerer) goMethodNameUnavailableOnType(typeID air.TypeID, methodName string) bool {
	if !validTypeID(l.program, typeID) {
		return false
	}
	info := l.program.Types[typeID-1]
	switch info.Kind {
	case air.TypeStruct:
		if generatedStructReceiverMethodName(methodName) {
			return true
		}
		return l.memberGoNames(typeID, info)[methodName]
	case air.TypeUnion:
		return l.memberGoNames(typeID, info)[methodName]
	}
	return false
}

// memberGoNames returns the set of Go field names occupied by a struct's
// fields, or by a union's tag and member fields.
func (l *lowerer) memberGoNames(typeID air.TypeID, info air.TypeInfo) map[string]bool {
	if names, ok := l.memberGoNamesByType[typeID]; ok {
		return names
	}
	names := map[string]bool{}
	switch info.Kind {
	case air.TypeStruct:
		for _, field := range info.Fields {
			names[l.goFieldName(info, field.Name)] = true
		}
	case air.TypeUnion:
		for _, name := range l.unionMemberGoNames(info) {
			names[name] = true
		}
	}
	if l.memberGoNamesByType == nil {
		l.memberGoNamesByType = map[air.TypeID]map[string]bool{}
	}
	l.memberGoNamesByType[typeID] = names
	return names
}

func generatedStructReceiverMethodName(name string) bool {
	switch name {
	case "MarshalJSONTo", "UnmarshalJSONFrom":
		return true
	default:
		return false
	}
}

func goMethodName(raw string) (string, bool) {
	if len(goIdentifierParts(raw)) == 0 {
		return "", false
	}
	name := naturalGoIdentifier(raw, true)
	if name == "" || name == "_" || !token.IsIdentifier(name) {
		return "", false
	}
	return name, true
}

// lowerDiscardedExpr lowers an expression whose value is discarded. When the
// expression is a call returning a Go-ABI Result or Maybe, it emits the raw
// call directly as an expression statement instead of packing and discarding
// an ard.Result or ard.Maybe wrapper.
func (l *lowerer) lowerDiscardedExpr(fn air.Function, expr air.Expr) ([]ast.Stmt, error) {
	switch expr.Kind {
	case air.ExprCall, air.ExprCallClosure, air.ExprCallTrait, air.ExprForeignCall, air.ExprForeignMethodCall:
		if validTypeID(l.program, expr.Type) {
			switch l.program.Types[expr.Type-1].Kind {
			case air.TypeMaybe:
				sink, boxed, err := l.tryLowerMaybeCall(fn, expr, true)
				if err != nil {
					return nil, err
				}
				if sink.ok {
					return append(append([]ast.Stmt{}, sink.stmts...), &ast.ExprStmt{X: sink.call}), nil
				}
				return l.discardLoweredExpr(expr.Type, boxed), nil
			case air.TypeResult:
				sink, boxed, err := l.tryLowerResultCall(fn, expr, true)
				if err != nil {
					return nil, err
				}
				if sink.ok {
					return append(append([]ast.Stmt{}, sink.stmts...), &ast.ExprStmt{X: sink.call}), nil
				}
				return l.discardLoweredExpr(expr.Type, boxed), nil
			}
		}
	}
	lowered, err := l.lowerExpr(fn, expr)
	if err != nil {
		return nil, err
	}
	return l.discardLoweredExpr(expr.Type, lowered), nil
}

func (l *lowerer) discardLoweredExpr(typeID air.TypeID, lowered loweredExpr) []ast.Stmt {
	out := append([]ast.Stmt{}, lowered.stmts...)
	if l.isVoidType(typeID) || isVoidExpr(lowered.expr) {
		return l.appendVoidValueEval(out, lowered.expr)
	}
	return append(out, &ast.AssignStmt{Lhs: []ast.Expr{l.ident("_")}, Tok: token.ASSIGN, Rhs: []ast.Expr{lowered.expr}})
}

func (l *lowerer) lowerBlock(fn air.Function, block air.Block, returnType air.TypeID) (*ast.BlockStmt, error) {
	sourceFile := l.moduleSourceFile(fn.Module)
	stmts := []ast.Stmt{}
	for _, stmt := range block.Stmts {
		lowered, err := l.lowerStmt(fn, stmt)
		if err != nil {
			return nil, err
		}
		l.recordStmtLines(lowered, sourceFile, stmt.Pos)
		stmts = append(stmts, lowered...)
	}
	if block.Result != nil {
		resultStart := len(stmts)
		if l.usesABIResultReturn(returnType) {
			returnStmts, err := l.lowerABIReturn(fn, *block.Result, returnType)
			if err != nil {
				return nil, err
			}
			stmts = append(stmts, returnStmts...)
		} else if returnType == air.NoType || l.isVoidType(returnType) {
			discarded, err := l.lowerDiscardedExpr(fn, *block.Result)
			if err != nil {
				return nil, err
			}
			stmts = append(stmts, discarded...)
		} else {
			result, err := l.lowerExprWithExpectedType(fn, *block.Result, returnType)
			if err != nil {
				return nil, err
			}
			stmts = append(stmts, result.stmts...)
			stmts = append(stmts, &ast.ReturnStmt{Results: []ast.Expr{result.expr}})
		}
		l.recordStmtLines(stmts[resultStart:], sourceFile, block.ResultPos)
	}
	return &ast.BlockStmt{List: stmts}, nil
}

func (l *lowerer) lowerABIReturn(fn air.Function, expr air.Expr, returnType air.TypeID) ([]ast.Stmt, error) {
	if !validTypeID(l.program, returnType) {
		return nil, fmt.Errorf("invalid ABI return type %d", returnType)
	}
	info := l.program.Types[returnType-1]
	if expr.Type == returnType && expr.Kind == air.ExprCall && l.callReturnsABIShape(expr, returnType) {
		call, err := l.lowerRawCall(fn, expr)
		if err == nil {
			stmts := append([]ast.Stmt{}, call.stmts...)
			stmts = append(stmts, &ast.ReturnStmt{Results: l.unpackABIResultExprs(returnType, call.expr)})
			return stmts, nil
		}
	}
	switch info.Kind {
	case air.TypeTuple:
		stmts, results, err := l.lowerABISuccessValue(fn, expr, returnType)
		if err != nil {
			return nil, err
		}
		return append(stmts, &ast.ReturnStmt{Results: results}), nil
	case air.TypeResult:
		return l.lowerResultABIReturn(fn, expr, returnType)
	case air.TypeMaybe:
		return l.lowerMaybeABIReturn(fn, expr, returnType)
	}
	value, err := l.lowerExprWithExpectedType(fn, expr, returnType)
	if err != nil {
		return nil, err
	}
	stmts := append([]ast.Stmt{}, value.stmts...)
	returnStmts, err := l.returnPackedABIValue(returnType, value.expr)
	if err != nil {
		return nil, err
	}
	stmts = append(stmts, returnStmts...)
	return stmts, nil
}

func (l *lowerer) unpackABIResultExprs(typeID air.TypeID, expr ast.Expr) []ast.Expr {
	if !validTypeID(l.program, typeID) {
		return []ast.Expr{expr}
	}
	info := l.program.Types[typeID-1]
	if info.Kind == air.TypeResult && l.resultUsesGoErrorABI(typeID) {
		if l.isVoidType(info.Value) {
			return []ast.Expr{expr}
		}
		return []ast.Expr{expr}
	}
	return []ast.Expr{expr}
}

func selectorExpr(target ast.Expr, field string) ast.Expr {
	if _, ok := target.(*ast.CompositeLit); ok {
		target = &ast.ParenExpr{X: target}
	}
	return &ast.SelectorExpr{X: target, Sel: ast.NewIdent(field)}
}

func (l *lowerer) goErrorValueExpr(errorType air.TypeID, expr ast.Expr) ast.Expr {
	if l.isBuiltinErrorType(errorType) {
		return expr
	}
	return &ast.CallExpr{Fun: l.qualified("errors", "errors", "New"), Args: []ast.Expr{expr}}
}

func (l *lowerer) returnPackedABIValue(typeID air.TypeID, expr ast.Expr) ([]ast.Stmt, error) {
	info := l.program.Types[typeID-1]
	switch info.Kind {
	case air.TypeTuple:
		// Each element is read from the packed value, so it is evaluated once.
		stmts, value := l.bindTemp(nil, expr)
		return append(stmts, &ast.ReturnStmt{Results: l.abiSpreadValue(typeID, value)}), nil
	case air.TypeResult:
		if _, spread := l.abiSpreadTuple(info.Value); spread {
			var stmts []ast.Stmt
			stmts, expr = l.bindTemp(nil, expr)
			zeros, err := l.abiZeroValues(info.Value)
			if err != nil {
				return nil, err
			}
			errExpr := l.goErrorValueExpr(info.Error, selectorExpr(expr, "Err"))
			return append(stmts,
				&ast.IfStmt{Cond: &ast.UnaryExpr{Op: token.NOT, X: selectorExpr(expr, "Ok")}, Body: &ast.BlockStmt{List: []ast.Stmt{&ast.ReturnStmt{Results: append(zeros, errExpr)}}}},
				&ast.ReturnStmt{Results: append(l.abiSpreadValue(info.Value, selectorExpr(expr, "Value")), l.ident("nil"))},
			), nil
		}
		errSel := selectorExpr(expr, "Err")
		errExpr := l.goErrorValueExpr(info.Error, errSel)
		if l.isVoidType(info.Value) {
			return []ast.Stmt{
				&ast.IfStmt{Cond: &ast.UnaryExpr{Op: token.NOT, X: selectorExpr(expr, "Ok")}, Body: &ast.BlockStmt{List: []ast.Stmt{&ast.ReturnStmt{Results: []ast.Expr{errExpr}}}}},
				&ast.ReturnStmt{Results: []ast.Expr{l.ident("nil")}},
			}, nil
		}
		zero, err := l.zeroValueExpr(info.Value)
		if err != nil {
			return nil, err
		}
		return []ast.Stmt{
			&ast.IfStmt{Cond: &ast.UnaryExpr{Op: token.NOT, X: selectorExpr(expr, "Ok")}, Body: &ast.BlockStmt{List: []ast.Stmt{&ast.ReturnStmt{Results: []ast.Expr{zero, errExpr}}}}},
			&ast.ReturnStmt{Results: []ast.Expr{selectorExpr(expr, "Value"), l.ident("nil")}},
		}, nil
	case air.TypeMaybe:
		var stmts []ast.Stmt
		stmts, expr = l.bindTemp(nil, expr)
		if l.isVoidType(info.Elem) {
			return append(stmts, &ast.ReturnStmt{Results: []ast.Expr{l.maybeIsSomeExpr(expr)}}), nil
		}
		zero, err := l.maybeABIZeroValue(info)
		if err != nil {
			return nil, err
		}
		return append(stmts,
			&ast.IfStmt{Cond: l.maybeIsNoneExpr(expr), Body: &ast.BlockStmt{List: []ast.Stmt{&ast.ReturnStmt{Results: []ast.Expr{zero, l.ident("false")}}}}},
			&ast.ReturnStmt{Results: []ast.Expr{l.maybeValueExpr(expr), l.ident("true")}},
		), nil
	default:
		return []ast.Stmt{&ast.ReturnStmt{Results: []ast.Expr{expr}}}, nil
	}
}

func (l *lowerer) maybeABIZeroValue(info air.TypeInfo) (ast.Expr, error) {
	return l.zeroValueExpr(info.Elem)
}

func (l *lowerer) functionTypeInfo(typeID air.TypeID) (air.TypeInfo, bool) {
	if !validTypeID(l.program, typeID) {
		return air.TypeInfo{}, false
	}
	info := l.program.Types[typeID-1]
	if info.Kind != air.TypeFunction {
		return air.TypeInfo{}, false
	}
	return info, true
}

func (l *lowerer) packABICallResult(exprType, returnType air.TypeID, stmts []ast.Stmt, call *ast.CallExpr) (loweredExpr, error) {
	if !validTypeID(l.program, returnType) {
		return loweredExpr{stmts: stmts, expr: call}, nil
	}
	info := l.program.Types[returnType-1]
	switch info.Kind {
	case air.TypeTuple:
		return l.lowerGoTupleCall(exprType, stmts, call)
	case air.TypeResult:
		if l.isVoidType(info.Value) {
			return l.lowerGoErrorOnlyResultCall(air.Expr{Type: exprType}, stmts, call)
		}
		if _, spread := l.abiSpreadTuple(info.Value); spread {
			return l.lowerGoTupleErrorResultCall(exprType, stmts, call)
		}
		return l.lowerGoValueErrorResultCall(air.Expr{Type: exprType}, stmts, call, info)
	case air.TypeMaybe:
		if l.isVoidType(info.Elem) {
			maybeTemp := l.nextTemp()
			okTemp := l.nextTemp()
			decls, err := l.declareTemp(exprType, maybeTemp)
			if err != nil {
				return loweredExpr{}, err
			}
			stmts = append(stmts, decls...)
			stmts = append(stmts, &ast.AssignStmt{Lhs: []ast.Expr{l.ident(okTemp)}, Tok: token.DEFINE, Rhs: []ast.Expr{call}})
			someExpr, err := l.maybeSomeExpr(exprType, l.voidValueExpr())
			if err != nil {
				return loweredExpr{}, err
			}
			noneExpr, err := l.maybeNoneExpr(exprType)
			if err != nil {
				return loweredExpr{}, err
			}
			stmts = append(stmts, &ast.IfStmt{Cond: l.ident(okTemp), Body: &ast.BlockStmt{List: []ast.Stmt{&ast.AssignStmt{Lhs: []ast.Expr{l.ident(maybeTemp)}, Tok: token.ASSIGN, Rhs: []ast.Expr{someExpr}}}}, Else: &ast.BlockStmt{List: []ast.Stmt{&ast.AssignStmt{Lhs: []ast.Expr{l.ident(maybeTemp)}, Tok: token.ASSIGN, Rhs: []ast.Expr{noneExpr}}}}})
			return loweredExpr{stmts: stmts, expr: l.ident(maybeTemp)}, nil
		}
		return l.lowerGoValueBoolMaybeCall(air.Expr{Type: exprType}, stmts, call)
	default:
		return loweredExpr{stmts: stmts, expr: call}, nil
	}
}

func concreteCallParams(expr air.Expr, target air.Function) []air.Param {
	params := target.Signature.Params
	payload := expr.CallPayload()
	if payload == nil || len(payload.TypeArgs) == 0 {
		return params
	}
	params = append([]air.Param(nil), params...)
	for i := range params {
		if i < len(expr.Args) && expr.Args[i].Type != air.NoType {
			params[i].Type = expr.Args[i].Type
		}
	}
	return params
}

// lowerDeclaredCallArgs lowers the arguments of a call to an Ard function and
// adapts each function-valued argument to the Go signature its declared
// parameter type has.
func (l *lowerer) lowerDeclaredCallArgs(fn air.Function, expr air.Expr, target air.Function) ([]ast.Expr, []ast.Stmt, []ast.Stmt, error) {
	var buf operandBuffer
	ops := buf.operands(len(expr.Args))
	writeback, err := l.lowerCallArgOperands(ops, fn, expr.Args, concreteCallParams(expr, target), target.Signature.Params)
	if err != nil {
		return nil, nil, nil, err
	}
	if len(ops) > 0 && ops[0].source != nil && l.hasPromotedPointerReceiver(target) && goAddressable(ops[0].expr) {
		// The method reads its receiver through a pointer when it runs, like a
		// `fn mut` method, so the receiver is ordered as the storage it names
		// rather than read into a copy before later arguments (ADR 0078).
		ops[0].place = true
		if receiver := &expr.Args[0]; receiver.Kind == air.ExprDeref && receiver.Target != nil {
			ops[0].source = receiver.Target
		}
	}
	stmts, err := l.sequenceOperandsInOrder(ops, expr.ArgOrder())
	if err != nil {
		return nil, nil, nil, err
	}
	return operandExprs(ops), stmts, writeback, nil
}

// lowerGetField lowers a field read. The declared type it returns is set for
// a field of a generic struct whose Go layout differs from its concrete type's
// (see lowerInDeclaredLayout).
func (l *lowerer) lowerGetField(fn air.Function, expr air.Expr) (loweredExpr, air.TypeID, error) {
	if expr.Target == nil {
		return loweredExpr{}, air.NoType, fmt.Errorf("get field missing target")
	}
	payload := expr.FieldPayload()
	if payload == nil {
		return loweredExpr{}, air.NoType, fmt.Errorf("get field is missing its payload")
	}
	target, err := l.lowerExpr(fn, *expr.Target)
	if err != nil {
		return loweredExpr{}, air.NoType, err
	}
	if !validTypeID(l.program, expr.Target.Type) {
		return loweredExpr{}, air.NoType, fmt.Errorf("invalid target type id %d", expr.Target.Type)
	}
	targetType := l.program.Types[expr.Target.Type-1]
	if targetType.Kind == air.TypeReference {
		if !validTypeID(l.program, targetType.Elem) {
			return loweredExpr{}, air.NoType, fmt.Errorf("invalid reference elem type id %d", targetType.Elem)
		}
		targetType = l.program.Types[targetType.Elem-1]
	}
	if targetType.Kind != air.TypeStruct || payload.Field < 0 || payload.Field >= len(targetType.Fields) {
		return loweredExpr{}, air.NoType, fmt.Errorf("invalid field index %d", payload.Field)
	}
	field := targetType.Fields[payload.Field]
	base := target.expr
	if star, ok := base.(*ast.StarExpr); ok && expr.Target.Kind == air.ExprLoadLocal {
		if local := expr.Target.LocalPayload(); local != nil && l.isPromotedReceiverLocal(fn, local.Local) {
			// Read the one field through the receiver pointer: `self.f`.
			base = star.X
		}
	}
	fieldExpr := &ast.SelectorExpr{X: base, Sel: l.ident(l.goFieldName(targetType, field.Name))}
	return loweredExpr{stmts: target.stmts, expr: fieldExpr}, l.declaredFieldLayout(targetType, field), nil
}

// lowerCall lowers a call to an Ard function. The declared type it returns is
// set when the callee's declared return gives the result a Go layout that
// differs from the call's concrete type's (see lowerInDeclaredLayout).
func (l *lowerer) lowerCall(fn air.Function, expr air.Expr) (loweredExpr, air.TypeID, error) {
	sink := l.takeMaybeCallSink()
	resSink := l.takeResultCallSink()
	payload := expr.CallPayload()
	if payload == nil || !validFunctionID(l.program, payload.Function) {
		return loweredExpr{}, air.NoType, fmt.Errorf("call has invalid function payload")
	}
	target := l.program.Functions[payload.Function]
	args, stmts, writeback, err := l.lowerDeclaredCallArgs(fn, expr, target)
	if err != nil {
		return loweredExpr{}, air.NoType, err
	}
	args, stmts = l.addressablePromotedReceiver(target, args, stmts)
	call := l.functionCallExpr(target, args, payload.TypeArgs)
	if declared := target.Signature.Return; expr.Type != declared && l.layoutDiffers(expr.Type, declared) {
		lowered, err := l.packLayoutCall(stmts, call, writeback, expr.Type, declared)
		return lowered, declared, err
	}
	if l.abiReturnShapeAvailable(target.Signature.Return) && len(writeback) == 0 {
		if captured, ok := sink.tryCapture(l, expr.Type, target.Signature.Return, stmts, call); ok {
			return captured, air.NoType, nil
		}
		if captured, ok := resSink.tryCapture(l, expr.Type, target.Signature.Return, stmts, call); ok {
			return captured, air.NoType, nil
		}
		lowered, err := l.packABICallResult(expr.Type, target.Signature.Return, stmts, call)
		return lowered, air.NoType, err
	}
	lowered, err := l.finishCallWithWriteback(expr.Type, stmts, call, writeback)
	return lowered, air.NoType, err
}

// addressablePromotedReceiver makes the receiver of a call to a value method
// with a promoted pointer receiver addressable, as Go requires. A receiver that
// is not a Go variable, field, or dereference (a call result or composite
// literal, for example) is copied into a temporary first, which matches the
// copy a value receiver would make.
func (l *lowerer) addressablePromotedReceiver(target air.Function, args []ast.Expr, stmts []ast.Stmt) ([]ast.Expr, []ast.Stmt) {
	if len(args) == 0 || !l.hasPromotedPointerReceiver(target) || goAddressable(args[0]) {
		return args, stmts
	}
	temp := l.nextTemp()
	stmts = append(stmts, &ast.AssignStmt{Lhs: []ast.Expr{l.ident(temp)}, Tok: token.DEFINE, Rhs: []ast.Expr{args[0]}})
	args = append([]ast.Expr{l.ident(temp)}, args[1:]...)
	return args, stmts
}

// goAddressable reports whether a lowered Go expression is known to be
// addressable or a pointer dereference, so a pointer-receiver method can be
// called on it without copying. Anything uncertain reports false.
func goAddressable(expr ast.Expr) bool {
	switch e := expr.(type) {
	case *ast.Ident:
		return e.Name != "nil" && e.Name != "_"
	case *ast.StarExpr:
		return true
	case *ast.ParenExpr:
		return goAddressable(e.X)
	case *ast.SelectorExpr:
		// A field of an addressable struct, or a field reached through a
		// pointer, is addressable. A package-qualified variable is too.
		return goAddressable(e.X)
	default:
		return false
	}
}

func (l *lowerer) lowerRawCall(fn air.Function, expr air.Expr) (loweredExpr, error) {
	payload := expr.CallPayload()
	if expr.Kind != air.ExprCall || payload == nil || !validFunctionID(l.program, payload.Function) {
		return loweredExpr{}, fmt.Errorf("not a valid call")
	}
	target := l.program.Functions[payload.Function]
	args, stmts, writeback, err := l.lowerDeclaredCallArgs(fn, expr, target)
	if err != nil {
		return loweredExpr{}, err
	}
	args, stmts = l.addressablePromotedReceiver(target, args, stmts)
	call := l.functionCallExpr(target, args, payload.TypeArgs)
	if len(writeback) > 0 {
		return loweredExpr{}, fmt.Errorf("raw ABI call with writeback args is not supported")
	}
	return loweredExpr{stmts: stmts, expr: call}, nil
}

func (l *lowerer) lowerBlockValueReturn(fn air.Function, block air.Block, returnType air.TypeID) (*ast.BlockStmt, error) {
	sourceFile := l.moduleSourceFile(fn.Module)
	stmts := []ast.Stmt{}
	for _, stmt := range block.Stmts {
		lowered, err := l.lowerStmt(fn, stmt)
		if err != nil {
			return nil, err
		}
		l.recordStmtLines(lowered, sourceFile, stmt.Pos)
		stmts = append(stmts, lowered...)
	}
	if block.Result != nil {
		resultStart := len(stmts)
		if returnType == air.NoType || l.isVoidType(returnType) {
			discarded, err := l.lowerDiscardedExpr(fn, *block.Result)
			if err != nil {
				return nil, err
			}
			stmts = append(stmts, discarded...)
		} else {
			result, err := l.lowerExprWithExpectedType(fn, *block.Result, returnType)
			if err != nil {
				return nil, err
			}
			stmts = append(stmts, result.stmts...)
			stmts = append(stmts, &ast.ReturnStmt{Results: []ast.Expr{result.expr}})
		}
		l.recordStmtLines(stmts[resultStart:], sourceFile, block.ResultPos)
	}
	return &ast.BlockStmt{List: stmts}, nil
}

func (l *lowerer) lowerStmt(fn air.Function, stmt air.Stmt) ([]ast.Stmt, error) {
	switch stmt.Kind {
	case air.StmtLet:
		if stmt.Value == nil {
			return nil, fmt.Errorf("let statement missing value")
		}
		if ul, ok := l.unboxedLocals[stmt.Local]; ok {
			return l.lowerUnboxedLocalWrite(fn, stmt.Local, ul, *stmt.Value, true)
		}
		localType := fn.Locals[stmt.Local].Type
		name := l.localName(fn, stmt.Local)
		out := []ast.Stmt{}
		if stmt.Predeclare && !l.declaredLocals[stmt.Local] {
			goType, err := l.goType(localType)
			if err != nil {
				return nil, err
			}
			out = append(out, &ast.DeclStmt{Decl: &ast.GenDecl{
				Tok: token.VAR,
				Specs: []ast.Spec{&ast.ValueSpec{
					Names: []*ast.Ident{l.ident(name)},
					Type:  goType,
				}},
			}})
			l.declaredLocals[stmt.Local] = true
		}
		value, err := l.lowerExprWithExpectedType(fn, *stmt.Value, localType)
		if err != nil {
			return nil, err
		}
		foreignPayload := stmt.Value.ForeignPayload()
		if stmt.Value.Kind == air.ExprForeignCall && foreignPayload != nil && foreignPayload.Pointer && !l.localIsReference(fn, stmt.Local) {
			// A value-typed binding of a pointer-returning Go call snapshots the
			// referenced storage instead of aliasing it.
			value.expr = &ast.StarExpr{X: value.expr}
		}
		out = append(out, value.stmts...)
		tok := token.DEFINE
		if l.declaredLocals[stmt.Local] {
			tok = token.ASSIGN
		} else {
			l.declaredLocals[stmt.Local] = true
		}
		if l.isVoidType(localType) || isVoidExpr(value.expr) {
			out = l.appendVoidValueEval(out, value.expr)
			out = append(out, &ast.AssignStmt{
				Lhs: []ast.Expr{l.ident(name)},
				Tok: tok,
				Rhs: []ast.Expr{l.voidValueExpr()},
			})
			out = append(out, &ast.AssignStmt{Lhs: []ast.Expr{l.ident("_")}, Tok: token.ASSIGN, Rhs: []ast.Expr{l.ident(name)}})
			return out, nil
		}
		out = append(out, &ast.AssignStmt{
			Lhs: []ast.Expr{l.ident(name)},
			Tok: tok,
			Rhs: []ast.Expr{value.expr},
		})
		out = append(out, &ast.AssignStmt{Lhs: []ast.Expr{l.ident("_")}, Tok: token.ASSIGN, Rhs: []ast.Expr{l.ident(name)}})
		return out, nil
	case air.StmtAssign:
		if stmt.Value == nil {
			return nil, fmt.Errorf("assign statement missing value")
		}
		if ul, ok := l.unboxedLocals[stmt.Local]; ok {
			return l.lowerUnboxedLocalWrite(fn, stmt.Local, ul, *stmt.Value, false)
		}
		localType := fn.Locals[stmt.Local].Type
		var value loweredExpr
		var err error
		if l.localIsPointerParam(fn, stmt.Local) && l.isTraitObjectType(localType) {
			value, err = l.lowerExpr(fn, *stmt.Value)
		} else {
			value, err = l.lowerExprWithExpectedType(fn, *stmt.Value, localType)
		}
		if err != nil {
			return nil, err
		}
		out := append([]ast.Stmt{}, value.stmts...)
		if l.isVoidType(localType) || isVoidExpr(value.expr) {
			out = l.appendVoidValueEval(out, value.expr)
			name := l.localName(fn, stmt.Local)
			tok := token.ASSIGN
			if !l.declaredLocals[stmt.Local] {
				tok = token.DEFINE
				l.declaredLocals[stmt.Local] = true
			}
			out = append(out, &ast.AssignStmt{Lhs: []ast.Expr{l.ident(name)}, Tok: tok, Rhs: []ast.Expr{l.voidValueExpr()}})
			out = append(out, &ast.AssignStmt{Lhs: []ast.Expr{l.ident("_")}, Tok: token.ASSIGN, Rhs: []ast.Expr{l.ident(name)}})
			return out, nil
		}
		out = append(out, &ast.AssignStmt{
			Lhs: []ast.Expr{l.localAssignExpr(fn, stmt.Local)},
			Tok: token.ASSIGN,
			Rhs: []ast.Expr{value.expr},
		})
		return out, nil
	case air.StmtAssignGlobal:
		if stmt.Value == nil {
			return nil, fmt.Errorf("global assignment missing value")
		}
		if stmt.Global < 0 || int(stmt.Global) >= len(l.program.Globals) {
			return nil, fmt.Errorf("assignment to unknown global %d", stmt.Global)
		}
		global := l.program.Globals[stmt.Global]
		value, err := l.lowerExprWithExpectedType(fn, *stmt.Value, global.Type)
		if err != nil {
			return nil, err
		}
		out := append([]ast.Stmt{}, value.stmts...)
		valueExpr := value.expr
		if l.isVoidType(global.Type) || isVoidExpr(valueExpr) {
			out = l.appendVoidValueEval(out, valueExpr)
			valueExpr = l.voidValueExpr()
		}
		out = append(out, &ast.AssignStmt{
			Lhs: []ast.Expr{l.globalExpr(global)},
			Tok: token.ASSIGN,
			Rhs: []ast.Expr{valueExpr},
		})
		return out, nil
	case air.StmtSetForeignValue:
		if stmt.Value == nil {
			return nil, fmt.Errorf("foreign value set statement missing value")
		}
		if stmt.ForeignTarget != "go" {
			return nil, fmt.Errorf("unsupported foreign value set target %q", stmt.ForeignTarget)
		}
		if stmt.ForeignNamespace == "" || stmt.ForeignSymbol == "" {
			return nil, fmt.Errorf("invalid go foreign value set %q::%q", stmt.ForeignNamespace, stmt.ForeignSymbol)
		}
		value, err := l.lowerExprWithExpectedType(fn, *stmt.Value, stmt.Type)
		if err != nil {
			return nil, err
		}
		qualifier := stmt.ForeignQualifier
		if qualifier == "" {
			qualifier = stmt.ForeignNamespace
			if slash := strings.LastIndex(qualifier, "/"); slash >= 0 {
				qualifier = qualifier[slash+1:]
			}
		}
		out := append([]ast.Stmt{}, value.stmts...)
		out = append(out, &ast.AssignStmt{
			Lhs: []ast.Expr{l.qualified(qualifier, stmt.ForeignNamespace, stmt.ForeignSymbol)},
			Tok: token.ASSIGN,
			Rhs: []ast.Expr{value.expr},
		})
		return out, nil
	case air.StmtSetForeignField:
		if stmt.Target == nil {
			return nil, fmt.Errorf("foreign field set statement missing target")
		}
		if stmt.Value == nil {
			return nil, fmt.Errorf("foreign field set statement missing value")
		}
		if stmt.ForeignTarget != "go" {
			return nil, fmt.Errorf("unsupported foreign field set target %q", stmt.ForeignTarget)
		}
		target, err := l.lowerExpr(fn, *stmt.Target)
		if err != nil {
			return nil, err
		}
		value, err := l.lowerExprWithExpectedType(fn, *stmt.Value, stmt.Type)
		if err != nil {
			return nil, err
		}
		field := loweredExpr{stmts: target.stmts, expr: &ast.SelectorExpr{X: target.expr, Sel: l.ident(stmt.ForeignSymbol)}}
		ops := [2]operand{placeOperand(field, stmt.Target), valueOperand(value, stmt.Type)}
		out, err := l.sequenceOperands(ops[:])
		if err != nil {
			return nil, err
		}
		out = append(out, &ast.AssignStmt{
			Lhs: []ast.Expr{ops[0].expr},
			Tok: token.ASSIGN,
			Rhs: []ast.Expr{ops[1].expr},
		})
		return out, nil
	case air.StmtSetPointee:
		if stmt.Target == nil || stmt.Value == nil {
			return nil, fmt.Errorf("pointee set statement missing target or value")
		}
		if stmt.Target.Kind == air.ExprLoadLocal {
			if p := stmt.Target.LocalPayload(); p != nil {
				if ul, ok := l.unboxedLocals[p.Local]; ok && ul.isRef {
					return l.lowerUnboxedLocalWrite(fn, p.Local, ul, *stmt.Value, false)
				}
			}
		}
		target, err := l.lowerExpr(fn, *stmt.Target)
		if err != nil {
			return nil, err
		}
		value, err := l.lowerExprWithExpectedType(fn, *stmt.Value, stmt.Type)
		if err != nil {
			return nil, err
		}
		if l.isVoidType(stmt.Type) || isVoidExpr(value.expr) {
			value = l.materializeVoidValue(value)
		}
		ops := [2]operand{sourcedOperand(target, stmt.Target.Type, stmt.Target), valueOperand(value, stmt.Type)}
		out, err := l.sequenceOperands(ops[:])
		if err != nil {
			return nil, err
		}
		out = append(out, &ast.AssignStmt{
			Lhs: []ast.Expr{&ast.StarExpr{X: ops[0].expr}},
			Tok: token.ASSIGN,
			Rhs: []ast.Expr{ops[1].expr},
		})
		return out, nil
	case air.StmtSetField:
		if stmt.Target == nil {
			return nil, fmt.Errorf("field set statement missing target")
		}
		if stmt.Value == nil {
			return nil, fmt.Errorf("field set statement missing value")
		}
		target, err := l.lowerExpr(fn, *stmt.Target)
		if err != nil {
			return nil, err
		}
		if !validTypeID(l.program, stmt.Target.Type) {
			return nil, fmt.Errorf("invalid field set target type %d", stmt.Target.Type)
		}
		targetType := l.program.Types[stmt.Target.Type-1]
		if targetType.Kind == air.TypeReference {
			if !validTypeID(l.program, targetType.Elem) {
				return nil, fmt.Errorf("field set target has invalid referent %d", targetType.Elem)
			}
			targetType = l.program.Types[targetType.Elem-1]
		}
		if targetType.Kind != air.TypeStruct {
			return nil, fmt.Errorf("field set target must be struct, got kind %d", targetType.Kind)
		}
		if stmt.Field < 0 || stmt.Field >= len(targetType.Fields) {
			return nil, fmt.Errorf("invalid field set index %d", stmt.Field)
		}
		field := targetType.Fields[stmt.Field]
		value, err := l.lowerExprWithExpectedType(fn, *stmt.Value, field.Type)
		if err != nil {
			return nil, err
		}
		fieldTarget := loweredExpr{stmts: target.stmts, expr: &ast.SelectorExpr{X: target.expr, Sel: l.ident(l.goFieldName(targetType, field.Name))}}
		if l.isVoidType(field.Type) || isVoidExpr(value.expr) {
			value = l.materializeVoidValue(value)
		}
		valueType := field.Type
		if declared := l.declaredFieldLayout(targetType, field); declared != air.NoType {
			value.stmts, value.expr, err = l.adaptLayout(value.stmts, value.expr, field.Type, declared, true)
			if err != nil {
				return nil, err
			}
			valueType = air.NoType
		}
		ops := [2]operand{placeOperand(fieldTarget, stmt.Target), valueOperand(value, valueType)}
		out, err := l.sequenceOperands(ops[:])
		if err != nil {
			return nil, err
		}
		out = append(out, &ast.AssignStmt{
			Lhs: []ast.Expr{ops[0].expr},
			Tok: token.ASSIGN,
			Rhs: []ast.Expr{ops[1].expr},
		})
		return out, nil
	case air.StmtExpr:
		if stmt.Expr == nil {
			return nil, fmt.Errorf("expr statement missing expression")
		}
		return l.lowerDiscardedExpr(fn, *stmt.Expr)
	case air.StmtWhile:
		if stmt.Condition == nil {
			return nil, fmt.Errorf("while statement missing condition")
		}
		condition, err := l.lowerExpr(fn, *stmt.Condition)
		if err != nil {
			return nil, err
		}
		body, err := l.lowerBlock(fn, stmt.Body, air.NoType)
		if err != nil {
			return nil, err
		}
		if len(condition.stmts) == 0 {
			return []ast.Stmt{l.labelLoopBreaks(&ast.ForStmt{Cond: condition.expr, Body: body}, body)}, nil
		}
		// The lowered condition has setup statements that must run before each
		// evaluation. Emit an unconditional loop that runs the setup, exits when
		// the condition is false, then runs the original body.
		loopBody := &ast.BlockStmt{List: make([]ast.Stmt, 0, len(condition.stmts)+1+len(body.List))}
		loopBody.List = append(loopBody.List, condition.stmts...)
		loopBody.List = append(loopBody.List, &ast.IfStmt{
			Cond: &ast.UnaryExpr{Op: token.NOT, X: condition.expr},
			Body: &ast.BlockStmt{List: []ast.Stmt{&ast.BranchStmt{Tok: token.BREAK}}},
		})
		loopBody.List = append(loopBody.List, body.List...)
		return []ast.Stmt{l.labelLoopBreaks(&ast.ForStmt{Body: loopBody}, loopBody)}, nil
	case air.StmtForMap:
		if stmt.Target == nil {
			return nil, fmt.Errorf("map for statement missing target")
		}
		target, err := l.lowerExpr(fn, *stmt.Target)
		if err != nil {
			return nil, err
		}
		keyName := l.localName(fn, stmt.Local)
		valueName := l.localName(fn, stmt.ValueLocal)
		l.declaredLocals[stmt.Local] = true
		l.declaredLocals[stmt.ValueLocal] = true
		body, err := l.lowerBlock(fn, stmt.Body, air.NoType)
		if err != nil {
			return nil, err
		}
		body.List = append([]ast.Stmt{
			&ast.AssignStmt{Lhs: []ast.Expr{l.ident("_")}, Tok: token.ASSIGN, Rhs: []ast.Expr{l.ident(keyName)}},
			&ast.AssignStmt{Lhs: []ast.Expr{l.ident("_")}, Tok: token.ASSIGN, Rhs: []ast.Expr{l.ident(valueName)}},
		}, body.List...)
		rangeStmt := &ast.RangeStmt{Key: l.ident(keyName), Value: l.ident(valueName), Tok: token.DEFINE, X: target.expr, Body: body}
		out := append([]ast.Stmt{}, target.stmts...)
		out = append(out, l.labelLoopBreaks(rangeStmt, body))
		return out, nil
	case air.StmtBreak:
		return []ast.Stmt{&ast.BranchStmt{Tok: token.BREAK}}, nil
	case air.StmtDefer:
		bodyBlock := stmt.Body
		if stmt.Expr != nil {
			bodyBlock = air.Block{Stmts: []air.Stmt{{Kind: air.StmtExpr, Expr: stmt.Expr}}}
		}
		body, err := l.lowerBlock(fn, bodyBlock, air.NoType)
		if err != nil {
			return nil, err
		}
		return []ast.Stmt{&ast.DeferStmt{Call: &ast.CallExpr{Fun: &ast.FuncLit{Type: &ast.FuncType{Params: &ast.FieldList{}}, Body: body}}}}, nil
	default:
		return nil, fmt.Errorf("unsupported statement kind %d", stmt.Kind)
	}
}

// labelLoopBreaks rewrites Ard `break` statements that lower lexically inside
// an emitted Go switch, type switch, or select so they exit the enclosing
// loop instead of that construct. In Go a bare `break` binds to the nearest
// switch/select/for, but Ard's `break` always means the nearest loop, so the
// loop gains a label and the intercepted breaks become `break <label>`.
// Nested loops and function literals are not descended into: breaks there
// bind to their own construct.
func (l *lowerer) labelLoopBreaks(loop ast.Stmt, body *ast.BlockStmt) ast.Stmt {
	label := fmt.Sprintf("_loop_%d", l.tempCounter)
	labeled := false
	var rewrite func(node ast.Node, intercepted bool)
	rewrite = func(node ast.Node, intercepted bool) {
		switch node := node.(type) {
		case nil:
			return
		case *ast.BranchStmt:
			if node.Tok == token.BREAK && node.Label == nil && intercepted {
				node.Label = l.ident(label)
				labeled = true
			}
		case *ast.ForStmt, *ast.RangeStmt, *ast.FuncLit:
			// A nested loop owns its own breaks; a function literal is a
			// different frame entirely.
			return
		case *ast.SwitchStmt:
			rewrite(node.Body, true)
		case *ast.TypeSwitchStmt:
			rewrite(node.Body, true)
		case *ast.SelectStmt:
			rewrite(node.Body, true)
		case *ast.BlockStmt:
			for _, stmt := range node.List {
				rewrite(stmt, intercepted)
			}
		case *ast.CaseClause:
			for _, stmt := range node.Body {
				rewrite(stmt, intercepted)
			}
		case *ast.CommClause:
			for _, stmt := range node.Body {
				rewrite(stmt, intercepted)
			}
		case *ast.IfStmt:
			rewrite(node.Body, intercepted)
			rewrite(node.Else, intercepted)
		case *ast.LabeledStmt:
			rewrite(node.Stmt, intercepted)
		}
	}
	rewrite(body, false)
	if !labeled {
		return loop
	}
	l.tempCounter++
	return &ast.LabeledStmt{Label: l.ident(label), Stmt: loop}
}

func (l *lowerer) lowerExpr(fn air.Function, expr air.Expr) (loweredExpr, error) {
	switch expr.Kind {
	case air.ExprConstVoid:
		return loweredExpr{expr: l.voidValueExpr()}, nil
	case air.ExprConstInt:
		if payload := expr.TextPayload(); payload != nil {
			return l.lowerNumericConstant(expr.Type, token.INT, payload.Value)
		}
		return loweredExpr{}, fmt.Errorf("int constant is missing its payload")
	case air.ExprConstFloat:
		if payload := expr.TextPayload(); payload != nil {
			return l.lowerNumericConstant(expr.Type, token.FLOAT, payload.Value)
		}
		return loweredExpr{}, fmt.Errorf("float constant is missing its payload")
	case air.ExprConstBool:
		payload := expr.BoolPayload()
		if payload == nil {
			return loweredExpr{}, fmt.Errorf("bool constant is missing its payload")
		}
		if payload.Value {
			return loweredExpr{expr: l.ident("true")}, nil
		}
		return loweredExpr{expr: l.ident("false")}, nil
	case air.ExprConstStr:
		if payload := expr.TextPayload(); payload != nil {
			return loweredExpr{expr: &ast.BasicLit{Kind: token.STRING, Value: fmt.Sprintf("%q", payload.Value)}}, nil
		}
		return loweredExpr{}, fmt.Errorf("string constant is missing its payload")
	case air.ExprEmbeddedText, air.ExprEmbeddedBytes:
		payload := expr.EmbeddedBlobPayload()
		if payload == nil || payload.Blob < 0 || int(payload.Blob) >= len(l.program.EmbeddedBlobs) {
			return loweredExpr{}, fmt.Errorf("embedded expression references invalid blob")
		}
		blob := l.program.EmbeddedBlobs[payload.Blob]
		prefix := "Text"
		if expr.Kind == air.ExprEmbeddedBytes {
			prefix = "Bytes"
		}
		accessor := l.qualified("ardembed", path.Join(l.generatedModulePath, "internal", "ardembed"), prefix+blob.Digest)
		return loweredExpr{expr: &ast.CallExpr{Fun: accessor}}, nil
	case air.ExprMakeEmbeddedFS:
		payload := expr.EmbeddedSetPayload()
		if payload == nil || payload.Set < 0 || int(payload.Set) >= len(l.program.EmbeddedSets) {
			return loweredExpr{}, fmt.Errorf("embedded filesystem expression references invalid set")
		}
		set := l.program.EmbeddedSets[payload.Set]
		accessor := l.qualified("ardembed", path.Join(l.generatedModulePath, "internal", "ardembed"), "FS"+set.Digest)
		return loweredExpr{expr: &ast.CallExpr{Fun: accessor}}, nil
	case air.ExprEmbeddedFSReadFile, air.ExprEmbeddedFSReadText, air.ExprEmbeddedFSReadDir, air.ExprEmbeddedFSStat, air.ExprEmbeddedFSSub:
		return l.lowerEmbeddedFSOperation(fn, expr)
	case air.ExprPanic:
		if expr.Target == nil {
			return loweredExpr{}, fmt.Errorf("panic missing target")
		}
		target, err := l.lowerExpr(fn, *expr.Target)
		if err != nil {
			return loweredExpr{}, err
		}
		stmts := append([]ast.Stmt{}, target.stmts...)
		stmts = append(stmts, &ast.ExprStmt{X: &ast.CallExpr{Fun: l.ident("panic"), Args: []ast.Expr{target.expr}}})
		// The value after a panic is unreachable, but it is still bound like
		// any other value (possibly with :=), so it must carry its own type.
		zero, err := l.selfTypedZeroValueExpr(expr.Type)
		if err != nil {
			return loweredExpr{}, err
		}
		return loweredExpr{stmts: stmts, expr: zero}, nil
	case air.ExprLoadLocal:
		if payload := expr.LocalPayload(); payload != nil {
			return loweredExpr{expr: l.localValueExpr(fn, payload.Local)}, nil
		}
		return loweredExpr{}, fmt.Errorf("local load is missing its payload")
	case air.ExprLoadGlobal:
		payload := expr.GlobalPayload()
		if payload == nil || payload.Global < 0 || int(payload.Global) >= len(l.program.Globals) {
			return loweredExpr{}, fmt.Errorf("global load has invalid payload")
		}
		return loweredExpr{expr: l.globalExpr(l.program.Globals[payload.Global])}, nil
	case air.ExprFunctionRef:
		payload := expr.CallPayload()
		if payload == nil || !validFunctionID(l.program, payload.Function) {
			return loweredExpr{}, fmt.Errorf("function reference has invalid payload")
		}
		value, err := l.functionReferenceExpr(l.program.Functions[payload.Function], payload.TypeArgs)
		if err != nil {
			return loweredExpr{}, err
		}
		return loweredExpr{expr: value}, nil
	case air.ExprUnionWrap:
		return l.lowerUnionWrap(fn, expr)
	case air.ExprMatch:
		return l.lowerMatch(fn, expr)
	case air.ExprCFunctionAddress:
		return l.lowerCFunctionAddress(expr)
	case air.ExprScalarConvert:
		if expr.Target == nil {
			return loweredExpr{}, fmt.Errorf("scalar convert missing target")
		}
		target, err := l.lowerExpr(fn, *expr.Target)
		if err != nil {
			return loweredExpr{}, err
		}
		convertType, err := l.goType(expr.Type)
		if err != nil {
			return loweredExpr{}, err
		}
		return loweredExpr{stmts: target.stmts, expr: &ast.CallExpr{Fun: convertType, Args: []ast.Expr{target.expr}}}, nil
	case air.ExprScalarTryConvert:
		return l.lowerScalarTryConvert(fn, expr)
	case air.ExprScalarFitConvert:
		return l.lowerScalarFitConvert(fn, expr)
	case air.ExprTraitRefProject:
		return l.lowerTraitReferenceProjection(fn, expr)
	case air.ExprTraitUpcast:
		if expr.Target == nil {
			return loweredExpr{}, fmt.Errorf("trait upcast missing target")
		}
		traitType, err := l.goType(expr.Type)
		if err != nil {
			return loweredExpr{}, err
		}
		if l.isReferenceType(expr.Target.Type) {
			target, err := l.lowerExpr(fn, *expr.Target)
			if err != nil {
				return loweredExpr{}, err
			}
			return loweredExpr{stmts: target.stmts, expr: &ast.CallExpr{Fun: traitType, Args: []ast.Expr{target.expr}}}, nil
		}
		payload := expr.TraitPayload()
		if payload == nil {
			return loweredExpr{}, fmt.Errorf("trait upcast is missing its payload")
		}
		if l.implRequiresPointerReceiver(payload.Impl) {
			// The Go method set lives on the pointer, so the interface holds a
			// pointer to a fresh copy. A value source is never aliased: only a
			// pointer source keeps its identity (ADR 0073).
			target, err := l.lowerExpr(fn, *expr.Target)
			if err != nil {
				return loweredExpr{}, err
			}
			temp := l.nextTemp()
			stmts := append([]ast.Stmt{}, target.stmts...)
			stmts = append(stmts, &ast.AssignStmt{Lhs: []ast.Expr{l.ident(temp)}, Tok: token.DEFINE, Rhs: []ast.Expr{target.expr}})
			return loweredExpr{stmts: stmts, expr: &ast.CallExpr{Fun: traitType, Args: []ast.Expr{&ast.UnaryExpr{Op: token.AND, X: l.ident(temp)}}}}, nil
		}
		target, err := l.lowerExpr(fn, *expr.Target)
		if err != nil {
			return loweredExpr{}, err
		}
		return loweredExpr{stmts: target.stmts, expr: &ast.CallExpr{Fun: traitType, Args: []ast.Expr{target.expr}}}, nil
	case air.ExprCallTrait:
		return l.lowerTraitCall(fn, expr)
	case air.ExprCopy:
		if expr.Target == nil {
			return loweredExpr{}, fmt.Errorf("copy missing target")
		}
		target, err := l.lowerExpr(fn, *expr.Target)
		if err != nil {
			return loweredExpr{}, err
		}
		resultType, err := l.goType(expr.Type)
		if err != nil {
			return loweredExpr{}, err
		}
		// The type argument is explicit so that a union member copied as its
		// union stays a value of the union type.
		copyFn := &ast.IndexExpr{X: l.runtimeQualified("Copy"), Index: resultType}
		return loweredExpr{stmts: target.stmts, expr: &ast.CallExpr{Fun: copyFn, Args: []ast.Expr{target.expr}}}, nil
	case air.ExprToStr:
		if expr.Target == nil {
			return loweredExpr{}, fmt.Errorf("to_str missing target")
		}
		target, err := l.lowerExpr(fn, *expr.Target)
		if err != nil {
			return loweredExpr{}, err
		}
		return loweredExpr{stmts: target.stmts, expr: l.toStringExpr(expr.Target.Type, target.expr)}, nil
	case air.ExprToInt:
		if expr.Target == nil {
			return loweredExpr{}, fmt.Errorf("to_int missing target")
		}
		target, err := l.lowerExpr(fn, *expr.Target)
		if err != nil {
			return loweredExpr{}, err
		}
		return loweredExpr{stmts: target.stmts, expr: &ast.CallExpr{Fun: l.ident("int"), Args: []ast.Expr{target.expr}}}, nil
	case air.ExprToF64:
		if expr.Target == nil {
			return loweredExpr{}, fmt.Errorf("to_f64 missing target")
		}
		target, err := l.lowerExpr(fn, *expr.Target)
		if err != nil {
			return loweredExpr{}, err
		}
		return loweredExpr{stmts: target.stmts, expr: &ast.CallExpr{Fun: l.ident("float64"), Args: []ast.Expr{target.expr}}}, nil
	case air.ExprMutRef:
		return l.lowerMutRef(fn, expr)
	case air.ExprDeref:
		if expr.Target == nil {
			return loweredExpr{}, fmt.Errorf("deref missing operand")
		}
		target, err := l.lowerExpr(fn, *expr.Target)
		if err != nil {
			return loweredExpr{}, err
		}
		if l.isReferenceType(expr.Target.Type) && l.isTraitObjectType(l.program.Types[expr.Target.Type-1].Elem) {
			// `Trait` and `mut Trait` share one Go interface (ADR 0061).
			// Observing a `mut Trait` value as a `Trait` keeps its current
			// dynamic object (ADR 0073).
			return target, nil
		}
		return loweredExpr{stmts: target.stmts, expr: &ast.StarExpr{X: target.expr}}, nil
	case air.ExprMakeClosure:
		return l.lowerMakeClosure(fn, expr)
	case air.ExprCallClosure:
		return l.lowerCallClosure(fn, expr)
	case air.ExprMakeError:
		if expr.Target == nil {
			return loweredExpr{}, fmt.Errorf("error constructor missing message")
		}
		message, err := l.lowerExpr(fn, *expr.Target)
		if err != nil {
			return loweredExpr{}, err
		}
		return loweredExpr{stmts: message.stmts, expr: &ast.CallExpr{Fun: l.qualified("errors", "errors", "New"), Args: []ast.Expr{message.expr}}}, nil
	case air.ExprMakeMaybeSome:
		if expr.Target == nil {
			return loweredExpr{}, fmt.Errorf("maybe some missing target")
		}
		expected := air.NoType
		if validTypeID(l.program, expr.Type) {
			if info := l.program.Types[expr.Type-1]; info.Kind == air.TypeMaybe {
				expected = info.Elem
			}
		}
		var target loweredExpr
		var err error
		if expected != air.NoType {
			target, err = l.lowerExprWithExpectedType(fn, *expr.Target, expected)
		} else {
			target, err = l.lowerExpr(fn, *expr.Target)
		}
		if err != nil {
			return loweredExpr{}, err
		}
		valueExpr := target.expr
		if l.isVoidType(expr.Target.Type) || isVoidExpr(valueExpr) {
			target = l.materializeVoidValue(target)
			valueExpr = target.expr
		}
		someExpr, err := l.maybeSomeExpr(expr.Type, valueExpr)
		if err != nil {
			return loweredExpr{}, err
		}
		return loweredExpr{stmts: target.stmts, expr: someExpr}, nil
	case air.ExprMakeMaybeNone:
		noneExpr, err := l.maybeNoneExpr(expr.Type)
		if err != nil {
			return loweredExpr{}, err
		}
		return loweredExpr{expr: noneExpr}, nil
	case air.ExprMakeResultOk:
		if expr.Target == nil {
			return loweredExpr{}, fmt.Errorf("result ok missing target")
		}
		expected := air.NoType
		if validTypeID(l.program, expr.Type) {
			if info := l.program.Types[expr.Type-1]; info.Kind == air.TypeResult {
				expected = info.Value
			}
		}
		var target loweredExpr
		var err error
		if expected != air.NoType {
			target, err = l.lowerExprWithExpectedType(fn, *expr.Target, expected)
		} else {
			target, err = l.lowerExpr(fn, *expr.Target)
		}
		if err != nil {
			return loweredExpr{}, err
		}
		typ, err := l.goType(expr.Type)
		if err != nil {
			return loweredExpr{}, err
		}
		valueExpr := target.expr
		if l.isVoidType(expr.Target.Type) || isVoidExpr(valueExpr) {
			target = l.materializeVoidValue(target)
			valueExpr = target.expr
		}
		return loweredExpr{stmts: target.stmts, expr: &ast.CompositeLit{Type: typ, Elts: []ast.Expr{
			&ast.KeyValueExpr{Key: l.ident("Value"), Value: valueExpr},
			&ast.KeyValueExpr{Key: l.ident("Ok"), Value: l.ident("true")},
		}}}, nil
	case air.ExprMakeResultErr:
		if expr.Target == nil {
			return loweredExpr{}, fmt.Errorf("result err missing target")
		}
		expected := air.NoType
		if validTypeID(l.program, expr.Type) {
			if info := l.program.Types[expr.Type-1]; info.Kind == air.TypeResult {
				expected = info.Error
			}
		}
		var target loweredExpr
		var err error
		if expected != air.NoType {
			target, err = l.lowerExprWithExpectedType(fn, *expr.Target, expected)
		} else {
			target, err = l.lowerExpr(fn, *expr.Target)
		}
		if err != nil {
			return loweredExpr{}, err
		}
		typ, err := l.goType(expr.Type)
		if err != nil {
			return loweredExpr{}, err
		}
		errExpr := target.expr
		if l.resultErrorIsVoid(expr.Type) || isVoidExpr(errExpr) {
			target = l.materializeVoidValue(target)
			errExpr = target.expr
		}
		return loweredExpr{stmts: target.stmts, expr: &ast.CompositeLit{Type: typ, Elts: []ast.Expr{
			&ast.KeyValueExpr{Key: l.ident("Err"), Value: errExpr},
		}}}, nil
	case air.ExprMatchMaybe:
		return l.lowerMatchMaybe(fn, expr)
	case air.ExprTryMaybe:
		return l.lowerTryMaybe(fn, expr)
	case air.ExprMaybeExpect:
		return l.lowerMaybeExpect(fn, expr)
	case air.ExprMaybeIsNone:
		return l.lowerMaybeIsNone(fn, expr)
	case air.ExprMaybeIsSome:
		return l.lowerMaybeIsSome(fn, expr)
	case air.ExprMaybeOr:
		return l.lowerMaybeOr(fn, expr)
	case air.ExprMaybeMap:
		return l.lowerMaybeMap(fn, expr)
	case air.ExprMaybeAndThen:
		return l.lowerMaybeAndThen(fn, expr)
	case air.ExprMaybeSet:
		return l.lowerMaybeSet(fn, expr)
	case air.ExprMaybeClear:
		return l.lowerMaybeClear(fn, expr)
	case air.ExprResultExpect:
		return l.lowerResultExpect(fn, expr)
	case air.ExprResultOr:
		return l.lowerResultOr(fn, expr)
	case air.ExprResultExpectErr:
		return l.lowerResultExpectErr(fn, expr)
	case air.ExprResultMap:
		return l.lowerResultMap(fn, expr)
	case air.ExprResultMapErr:
		return l.lowerResultMapErr(fn, expr)
	case air.ExprResultAndThen:
		return l.lowerResultAndThen(fn, expr)
	case air.ExprResultIsOk:
		return l.lowerResultIsOk(fn, expr)
	case air.ExprResultIsErr:
		return l.lowerResultIsErr(fn, expr)
	case air.ExprTryResult:
		return l.lowerTryResult(fn, expr)
	case air.ExprMakeList:
		return l.lowerMakeList(fn, expr)
	case air.ExprMakeListSized:
		return l.lowerMakeListSized(fn, expr)
	case air.ExprMakeFixedArray:
		return l.lowerMakeList(fn, expr)
	case air.ExprAsyncStart:
		return l.lowerAsyncStart(fn, expr)
	case air.ExprMakeChannel:
		return l.lowerMakeChannel(fn, expr)
	case air.ExprChannelSend:
		return l.lowerChannelSend(fn, expr)
	case air.ExprChannelRecv:
		return l.lowerChannelRecv(fn, expr)
	case air.ExprChannelClose:
		return l.lowerChannelClose(fn, expr)
	case air.ExprChannelNarrow:
		return l.lowerChannelNarrow(fn, expr)
	case air.ExprSelect:
		return l.lowerSelect(fn, expr)
	case air.ExprStrContains:
		if expr.Target == nil || len(expr.Args) != 1 {
			return loweredExpr{}, fmt.Errorf("str contains expects target and substring")
		}
		target, err := l.lowerExpr(fn, *expr.Target)
		if err != nil {
			return loweredExpr{}, err
		}
		substr, err := l.lowerExpr(fn, expr.Args[0])
		if err != nil {
			return loweredExpr{}, err
		}
		stmts, err := l.sequenceOperandPair(&target, expr.Target, &substr, expr.Args[0].Type)
		if err != nil {
			return loweredExpr{}, err
		}
		return loweredExpr{stmts: stmts, expr: &ast.CallExpr{Fun: l.qualified("strings", "strings", "Contains"), Args: []ast.Expr{target.expr, substr.expr}}}, nil
	case air.ExprStrReplace:
		if expr.Target == nil || len(expr.Args) != 2 {
			return loweredExpr{}, fmt.Errorf("str replace expects target, from, to")
		}
		target, err := l.lowerExpr(fn, *expr.Target)
		if err != nil {
			return loweredExpr{}, err
		}
		from, err := l.lowerExpr(fn, expr.Args[0])
		if err != nil {
			return loweredExpr{}, err
		}
		to, err := l.lowerExpr(fn, expr.Args[1])
		if err != nil {
			return loweredExpr{}, err
		}
		stmts, err := l.sequenceTargetArgs(expr, &target, &from, &to)
		if err != nil {
			return loweredExpr{}, err
		}
		return loweredExpr{stmts: stmts, expr: &ast.CallExpr{Fun: l.qualified("strings", "strings", "Replace"), Args: []ast.Expr{target.expr, from.expr, to.expr, &ast.BasicLit{Kind: token.INT, Value: "1"}}}}, nil
	case air.ExprStrReplaceAll:
		if expr.Target == nil || len(expr.Args) != 2 {
			return loweredExpr{}, fmt.Errorf("str replace_all expects target, from, to")
		}
		target, err := l.lowerExpr(fn, *expr.Target)
		if err != nil {
			return loweredExpr{}, err
		}
		from, err := l.lowerExpr(fn, expr.Args[0])
		if err != nil {
			return loweredExpr{}, err
		}
		to, err := l.lowerExpr(fn, expr.Args[1])
		if err != nil {
			return loweredExpr{}, err
		}
		stmts, err := l.sequenceTargetArgs(expr, &target, &from, &to)
		if err != nil {
			return loweredExpr{}, err
		}
		return loweredExpr{stmts: stmts, expr: &ast.CallExpr{Fun: l.qualified("strings", "strings", "ReplaceAll"), Args: []ast.Expr{target.expr, from.expr, to.expr}}}, nil
	case air.ExprStrStartsWith:
		if expr.Target == nil || len(expr.Args) != 1 {
			return loweredExpr{}, fmt.Errorf("str starts_with expects target and prefix")
		}
		target, err := l.lowerExpr(fn, *expr.Target)
		if err != nil {
			return loweredExpr{}, err
		}
		prefix, err := l.lowerExpr(fn, expr.Args[0])
		if err != nil {
			return loweredExpr{}, err
		}
		stmts, err := l.sequenceOperandPair(&target, expr.Target, &prefix, expr.Args[0].Type)
		if err != nil {
			return loweredExpr{}, err
		}
		return loweredExpr{stmts: stmts, expr: &ast.CallExpr{Fun: l.qualified("strings", "strings", "HasPrefix"), Args: []ast.Expr{target.expr, prefix.expr}}}, nil
	case air.ExprStrEndsWith:
		if expr.Target == nil || len(expr.Args) != 1 {
			return loweredExpr{}, fmt.Errorf("str ends_with expects target and suffix")
		}
		target, err := l.lowerExpr(fn, *expr.Target)
		if err != nil {
			return loweredExpr{}, err
		}
		suffix, err := l.lowerExpr(fn, expr.Args[0])
		if err != nil {
			return loweredExpr{}, err
		}
		stmts, err := l.sequenceOperandPair(&target, expr.Target, &suffix, expr.Args[0].Type)
		if err != nil {
			return loweredExpr{}, err
		}
		return loweredExpr{stmts: stmts, expr: &ast.CallExpr{Fun: l.qualified("strings", "strings", "HasSuffix"), Args: []ast.Expr{target.expr, suffix.expr}}}, nil
	case air.ExprToAny:
		if expr.Target == nil {
			return loweredExpr{}, fmt.Errorf("to any missing target")
		}
		target, err := l.lowerExpr(fn, *expr.Target)
		if err != nil {
			return loweredExpr{}, err
		}
		return loweredExpr{stmts: target.stmts, expr: &ast.CallExpr{Fun: l.ident("any"), Args: []ast.Expr{target.expr}}}, nil
	case air.ExprStrTrim:
		if expr.Target == nil {
			return loweredExpr{}, fmt.Errorf("str trim missing target")
		}
		target, err := l.lowerExpr(fn, *expr.Target)
		if err != nil {
			return loweredExpr{}, err
		}
		return loweredExpr{stmts: target.stmts, expr: &ast.CallExpr{Fun: l.qualified("strings", "strings", "TrimSpace"), Args: []ast.Expr{target.expr}}}, nil
	case air.ExprStrIsEmpty:
		if expr.Target == nil {
			return loweredExpr{}, fmt.Errorf("str is_empty missing target")
		}
		target, err := l.lowerExpr(fn, *expr.Target)
		if err != nil {
			return loweredExpr{}, err
		}
		return loweredExpr{stmts: target.stmts, expr: &ast.BinaryExpr{X: &ast.CallExpr{Fun: l.ident("len"), Args: []ast.Expr{target.expr}}, Op: token.EQL, Y: &ast.BasicLit{Kind: token.INT, Value: "0"}}}, nil
	case air.ExprStrBytes:
		if expr.Target == nil {
			return loweredExpr{}, fmt.Errorf("str bytes missing target")
		}
		target, err := l.lowerExpr(fn, *expr.Target)
		if err != nil {
			return loweredExpr{}, err
		}
		return loweredExpr{stmts: target.stmts, expr: &ast.CallExpr{Fun: &ast.ArrayType{Elt: l.ident("byte")}, Args: []ast.Expr{target.expr}}}, nil
	case air.ExprStrRunes:
		if expr.Target == nil {
			return loweredExpr{}, fmt.Errorf("str runes missing target")
		}
		target, err := l.lowerExpr(fn, *expr.Target)
		if err != nil {
			return loweredExpr{}, err
		}
		return loweredExpr{stmts: target.stmts, expr: &ast.CallExpr{Fun: &ast.ArrayType{Elt: l.ident("rune")}, Args: []ast.Expr{target.expr}}}, nil
	case air.ExprStrSize:
		if expr.Target == nil {
			return loweredExpr{}, fmt.Errorf("str size missing target")
		}
		target, err := l.lowerExpr(fn, *expr.Target)
		if err != nil {
			return loweredExpr{}, err
		}
		return loweredExpr{stmts: target.stmts, expr: &ast.CallExpr{Fun: l.ident("len"), Args: []ast.Expr{target.expr}}}, nil
	case air.ExprStrAt:
		stmts, call, elemTypeID, err := l.lowerStrAtCall(fn, expr)
		if err != nil {
			return loweredExpr{}, err
		}
		if elemTypeID != air.NoType {
			if validTypeID(l.program, elemTypeID) && l.program.Types[elemTypeID-1].Kind == air.TypeStr {
				rTemp := l.nextTemp()
				okTemp := l.nextTemp()
				elemType := mustTypeExpr(l, elemTypeID)
				noneCall := &ast.CallExpr{Fun: &ast.ParenExpr{X: &ast.StarExpr{X: elemType}}, Args: []ast.Expr{l.ident("nil")}}
				someCall := &ast.CallExpr{Fun: &ast.IndexExpr{X: l.runtimeQualified("Some"), Index: elemType}, Args: []ast.Expr{&ast.CallExpr{Fun: l.ident("string"), Args: []ast.Expr{l.ident(rTemp)}}}}
				resultTemp := l.nextTemp()
				decls, err := l.declareTemp(expr.Type, resultTemp)
				if err != nil {
					return loweredExpr{}, err
				}
				stmts = append(stmts, decls...)
				stmts = append(stmts,
					&ast.AssignStmt{Lhs: []ast.Expr{l.ident(rTemp), l.ident(okTemp)}, Tok: token.DEFINE, Rhs: []ast.Expr{call}},
					&ast.IfStmt{
						Cond: l.ident(okTemp),
						Body: &ast.BlockStmt{List: []ast.Stmt{&ast.AssignStmt{Lhs: []ast.Expr{l.ident(resultTemp)}, Tok: token.ASSIGN, Rhs: []ast.Expr{someCall}}}},
						Else: &ast.BlockStmt{List: []ast.Stmt{&ast.AssignStmt{Lhs: []ast.Expr{l.ident(resultTemp)}, Tok: token.ASSIGN, Rhs: []ast.Expr{noneCall}}}},
					},
				)
				return loweredExpr{stmts: stmts, expr: l.ident(resultTemp)}, nil
			}
			return loweredExpr{stmts: stmts, expr: &ast.CallExpr{Fun: l.runtimeQualified("MaybeFromGo"), Args: []ast.Expr{call}}}, nil
		}
		target, err := l.lowerExpr(fn, *expr.Target)
		if err != nil {
			return loweredExpr{}, err
		}
		index, err := l.lowerExpr(fn, expr.Args[0])
		if err != nil {
			return loweredExpr{}, err
		}
		seqStmts, err := l.sequenceOperandPair(&target, expr.Target, &index, expr.Args[0].Type)
		if err != nil {
			return loweredExpr{}, err
		}
		byteExpr := &ast.IndexExpr{X: target.expr, Index: index.expr}
		return loweredExpr{stmts: seqStmts, expr: &ast.CallExpr{Fun: l.ident("string"), Args: []ast.Expr{byteExpr}}}, nil
	case air.ExprStrSlice:
		return l.lowerCheckedSlice(fn, expr, false)
	case air.ExprListSize:
		if expr.Target == nil {
			return loweredExpr{}, fmt.Errorf("list size missing target")
		}
		target, err := l.lowerExpr(fn, *expr.Target)
		if err != nil {
			return loweredExpr{}, err
		}
		return loweredExpr{stmts: target.stmts, expr: &ast.CallExpr{Fun: l.ident("len"), Args: []ast.Expr{l.valueThroughReference(expr.Target.Type, target.expr)}}}, nil
	case air.ExprListAt:
		if expr.Target == nil {
			return loweredExpr{}, fmt.Errorf("list at missing target")
		}
		target, err := l.lowerExpr(fn, *expr.Target)
		if err != nil {
			return loweredExpr{}, err
		}
		if len(expr.Args) != 1 {
			return loweredExpr{}, fmt.Errorf("list at expects one arg")
		}
		index, err := l.lowerExpr(fn, expr.Args[0])
		if err != nil {
			return loweredExpr{}, err
		}
		stmts, err := l.sequenceOperandPair(&target, expr.Target, &index, expr.Args[0].Type)
		if err != nil {
			return loweredExpr{}, err
		}
		return loweredExpr{stmts: stmts, expr: &ast.IndexExpr{X: l.valueThroughReference(expr.Target.Type, target.expr), Index: index.expr}}, nil
	case air.ExprListAtChecked:
		// User-facing list.at: a bounds-checked access producing Maybe(elem).
		if !validTypeID(l.program, expr.Type) || l.program.Types[expr.Type-1].Kind != air.TypeMaybe {
			return loweredExpr{}, fmt.Errorf("checked list at lowered with non-Maybe type %d", expr.Type)
		}
		stmts, inBounds, elem, err := l.lowerListAtBounds(fn, expr)
		if err != nil {
			return loweredExpr{}, err
		}
		resultTemp := l.nextTemp()
		decls, err := l.declareTemp(expr.Type, resultTemp)
		if err != nil {
			return loweredExpr{}, err
		}
		stmts = append(stmts, decls...)
		elemTypeID := l.program.Types[expr.Type-1].Elem
		elemType, err := l.goType(elemTypeID)
		if err != nil {
			return loweredExpr{}, err
		}
		noneCall := &ast.CallExpr{Fun: &ast.ParenExpr{X: &ast.StarExpr{X: elemType}}, Args: []ast.Expr{l.ident("nil")}}
		someCall := &ast.CallExpr{Fun: &ast.IndexExpr{X: l.runtimeQualified("Some"), Index: elemType}, Args: []ast.Expr{elem}}
		stmts = append(stmts, &ast.IfStmt{
			Cond: inBounds,
			Body: &ast.BlockStmt{List: []ast.Stmt{&ast.AssignStmt{Lhs: []ast.Expr{l.ident(resultTemp)}, Tok: token.ASSIGN, Rhs: []ast.Expr{someCall}}}},
			Else: &ast.BlockStmt{List: []ast.Stmt{&ast.AssignStmt{Lhs: []ast.Expr{l.ident(resultTemp)}, Tok: token.ASSIGN, Rhs: []ast.Expr{noneCall}}}},
		})
		return loweredExpr{stmts: stmts, expr: l.ident(resultTemp)}, nil
	case air.ExprListSlice:
		return l.lowerCheckedSlice(fn, expr, true)
	case air.ExprListIsEmpty:
		if expr.Target == nil {
			return loweredExpr{}, fmt.Errorf("slice is_empty missing target")
		}
		target, err := l.lowerExpr(fn, *expr.Target)
		if err != nil {
			return loweredExpr{}, err
		}
		return loweredExpr{stmts: target.stmts, expr: &ast.BinaryExpr{X: &ast.CallExpr{Fun: l.ident("len"), Args: []ast.Expr{l.valueThroughReference(expr.Target.Type, target.expr)}}, Op: token.EQL, Y: &ast.BasicLit{Kind: token.INT, Value: "0"}}}, nil
	case air.ExprListToList:
		return l.lowerSliceToList(fn, expr)
	case air.ExprListPush:
		return l.lowerListPush(fn, expr)
	case air.ExprListPrepend:
		return l.lowerListPrepend(fn, expr)
	case air.ExprListSet:
		return l.lowerListSet(fn, expr)
	case air.ExprListStore:
		return l.lowerListStore(fn, expr)
	case air.ExprListSwap:
		return l.lowerListSwap(fn, expr)
	case air.ExprListTruncate:
		return l.lowerListTruncate(fn, expr)
	case air.ExprListPop:
		return l.lowerListPop(fn, expr)
	case air.ExprListAppend:
		return l.lowerListAppend(fn, expr)
	case air.ExprListReserve:
		return l.lowerListReserve(fn, expr)
	case air.ExprListSort:
		return l.lowerListSort(fn, expr)
	case air.ExprMakeMap:
		return l.lowerMakeMap(fn, expr)
	case air.ExprMapSize:
		if expr.Target == nil {
			return loweredExpr{}, fmt.Errorf("map size missing target")
		}
		target, err := l.lowerExpr(fn, *expr.Target)
		if err != nil {
			return loweredExpr{}, err
		}
		return loweredExpr{stmts: target.stmts, expr: &ast.CallExpr{Fun: l.ident("len"), Args: []ast.Expr{l.valueThroughReference(expr.Target.Type, target.expr)}}}, nil
	case air.ExprMapHas:
		return l.lowerMapHas(fn, expr)
	case air.ExprMapGet:
		return l.lowerMapGet(fn, expr)
	case air.ExprMapSet:
		return l.lowerMapSet(fn, expr)
	case air.ExprMapDelete:
		return l.lowerMapDelete(fn, expr)
	case air.ExprMapKeys:
		return l.lowerMapKeys(fn, expr)
	case air.ExprMapKeyAt:
		return l.lowerMapKeyAt(fn, expr)
	case air.ExprMapValueAt:
		return l.lowerMapValueAt(fn, expr)
	case air.ExprEnumVariant:
		payload := expr.EnumPayload()
		if payload == nil {
			return loweredExpr{}, fmt.Errorf("enum variant is missing its payload")
		}
		if !validTypeID(l.program, expr.Type) {
			return loweredExpr{}, fmt.Errorf("invalid enum type id %d", expr.Type)
		}
		typ := l.program.Types[expr.Type-1]
		if typ.Kind != air.TypeEnum || payload.Variant < 0 || payload.Variant >= len(typ.Variants) {
			return loweredExpr{}, fmt.Errorf("invalid enum variant %d for type %s", payload.Variant, typ.Name)
		}
		return loweredExpr{expr: l.enumVariantExpr(typ, typ.Variants[payload.Variant])}, nil
	case air.ExprMakeStruct:
		if !validTypeID(l.program, expr.Type) {
			return loweredExpr{}, fmt.Errorf("invalid struct type id %d", expr.Type)
		}
		typ := l.program.Types[expr.Type-1]
		if typ.Kind != air.TypeStruct {
			return loweredExpr{}, fmt.Errorf("make struct with non-struct type %s", typ.Name)
		}
		payload := expr.AggregatePayload()
		if payload == nil {
			return loweredExpr{}, fmt.Errorf("struct value is missing its payload")
		}
		var buf operandBuffer
		ops := buf.operands(len(payload.Fields))
		for i, field := range payload.Fields {
			fieldInfo, hasFieldInfo := structFieldByName(typ, field.Name)
			var value loweredExpr
			var err error
			valueType := field.Value.Type
			if hasFieldInfo {
				value, err = l.lowerExprWithExpectedType(fn, field.Value, fieldInfo.Type)
				valueType = fieldInfo.Type
			} else {
				value, err = l.lowerExpr(fn, field.Value)
			}
			if err != nil {
				return loweredExpr{}, err
			}
			if hasFieldInfo && l.isVoidType(fieldInfo.Type) {
				value = l.materializeVoidValue(value)
			}
			source := &payload.Fields[i].Value
			if hasFieldInfo {
				if declared := l.declaredFieldLayout(typ, fieldInfo); declared != air.NoType {
					value.stmts, value.expr, err = l.adaptLayout(value.stmts, value.expr, fieldInfo.Type, declared, true)
					if err != nil {
						return loweredExpr{}, err
					}
					// The adapted value is no longer the lowering of source.
					valueType, source = air.NoType, nil
				}
			}
			ops[i] = sourcedOperand(value, valueType, source)
		}
		stmts, err := l.sequenceOperands(ops)
		if err != nil {
			return loweredExpr{}, err
		}
		elts := make([]ast.Expr, len(payload.Fields))
		for i, field := range payload.Fields {
			elts[i] = &ast.KeyValueExpr{Key: l.ident(l.goFieldName(typ, field.Name)), Value: ops[i].expr}
		}
		return loweredExpr{stmts: stmts, expr: &ast.CompositeLit{Type: l.compositeTypeExpr(typ), Elts: elts}}, nil
	case air.ExprMakeTuple:
		return l.lowerMakeTuple(fn, expr)
	case air.ExprTupleElem:
		if expr.Target == nil {
			return loweredExpr{}, fmt.Errorf("tuple element access missing target")
		}
		payload := expr.FieldPayload()
		if payload == nil {
			return loweredExpr{}, fmt.Errorf("tuple element access is missing its payload")
		}
		target, err := l.lowerExpr(fn, *expr.Target)
		if err != nil {
			return loweredExpr{}, err
		}
		return loweredExpr{stmts: target.stmts, expr: selectorExpr(target.expr, air.TupleGoFieldName(payload.Field))}, nil
	case air.ExprGetField, air.ExprCall:
		return l.lowerSlotRead(fn, expr)
	case air.ExprBlock:
		return l.lowerBlockExpr(fn, expr)
	case air.ExprUnsafeBlock:
		return l.lowerUnsafeBlockExpr(fn, expr)
	case air.ExprIf:
		return l.lowerIfExpr(fn, expr)
	case air.ExprForeignCall:
		return l.lowerForeignCall(fn, expr)
	case air.ExprForeignMethodCall:
		return l.lowerForeignMethodCall(fn, expr)
	case air.ExprForeignMethodValue:
		return l.lowerForeignMethodValue(fn, expr)
	case air.ExprForeignFieldAccess:
		return l.lowerForeignFieldAccess(fn, expr)
	case air.ExprForeignStructInstance:
		return l.lowerForeignStructInstance(fn, expr)
	case air.ExprForeignValue:
		return l.lowerForeignValue(fn, expr)
	case air.ExprInterfaceConversion:
		return l.lowerInterfaceConversion(fn, expr)
	case air.ExprDiscardingFunctionCoercion:
		return l.lowerDiscardingFunctionCoercion(fn, expr)
	case air.ExprUnsafeCast:
		return l.lowerUnsafeCast(fn, expr)
	case air.ExprUnsafeIsNil:
		return l.lowerUnsafeIsNil(fn, expr)
	case air.ExprMath:
		return l.lowerMath(fn, expr)
	case air.ExprStrOp:
		return l.lowerStrOp(fn, expr)
	case air.ExprListWrite:
		return l.lowerListWrite(fn, expr)
	case air.ExprEq, air.ExprNotEq:
		payload := expr.BinaryPayload()
		if payload == nil || payload.Left == nil || payload.Right == nil {
			return loweredExpr{}, fmt.Errorf("comparison is missing an operand payload")
		}
		leftTypeID := payload.Left.Type
		rightTypeID := payload.Right.Type
		left, err := l.lowerExpr(fn, *payload.Left)
		if err != nil {
			return loweredExpr{}, err
		}
		right, err := l.lowerExpr(fn, *payload.Right)
		if err != nil {
			return loweredExpr{}, err
		}
		stmts, err := l.sequenceOperandPair(&left, payload.Left, &right, rightTypeID)
		if err != nil {
			return loweredExpr{}, err
		}
		l.castEnumIntComparisonOperands(&left, leftTypeID, &right, rightTypeID)
		var equality ast.Expr = &ast.BinaryExpr{X: left.expr, Op: l.binaryToken(expr.Kind), Y: right.expr}
		if l.isMaybeType(leftTypeID) || l.isMaybeType(rightTypeID) {
			equality = &ast.CallExpr{Fun: l.runtimeQualified("MaybeEqual"), Args: []ast.Expr{left.expr, right.expr}}
			if expr.Kind == air.ExprNotEq {
				equality = &ast.UnaryExpr{Op: token.NOT, X: equality}
			}
		}
		return loweredExpr{stmts: stmts, expr: equality}, nil
	case air.ExprAnd, air.ExprOr:
		payload := expr.BinaryPayload()
		if payload == nil || payload.Left == nil || payload.Right == nil {
			return loweredExpr{}, fmt.Errorf("logical expression is missing an operand payload")
		}
		left, err := l.lowerExpr(fn, *payload.Left)
		if err != nil {
			return loweredExpr{}, err
		}
		right, err := l.lowerExpr(fn, *payload.Right)
		if err != nil {
			return loweredExpr{}, err
		}
		if len(right.stmts) == 0 {
			return loweredExpr{
				stmts: left.stmts,
				expr:  &ast.BinaryExpr{X: left.expr, Op: l.binaryToken(expr.Kind), Y: right.expr},
			}, nil
		}

		resultName := l.nextTemp()
		result := l.ident(resultName)
		stmts := append([]ast.Stmt{}, left.stmts...)
		stmts = append(stmts, &ast.AssignStmt{Lhs: []ast.Expr{result}, Tok: token.DEFINE, Rhs: []ast.Expr{left.expr}})
		body := append([]ast.Stmt{}, right.stmts...)
		body = append(body, &ast.AssignStmt{Lhs: []ast.Expr{result}, Tok: token.ASSIGN, Rhs: []ast.Expr{right.expr}})
		condition := ast.Expr(result)
		if expr.Kind == air.ExprOr {
			condition = &ast.UnaryExpr{Op: token.NOT, X: result}
		}
		stmts = append(stmts, &ast.IfStmt{Cond: condition, Body: &ast.BlockStmt{List: body}})
		return loweredExpr{stmts: stmts, expr: result}, nil
	case air.ExprIntAdd, air.ExprIntSub, air.ExprIntMul, air.ExprIntDiv, air.ExprIntMod,
		air.ExprIntBitAnd, air.ExprIntBitOr, air.ExprIntBitXor, air.ExprIntShl, air.ExprIntShr,
		air.ExprFloatAdd, air.ExprFloatSub, air.ExprFloatMul, air.ExprFloatDiv,
		air.ExprLt, air.ExprLte, air.ExprGt, air.ExprGte, air.ExprStrConcat:
		payload := expr.BinaryPayload()
		if payload == nil || payload.Left == nil || payload.Right == nil {
			return loweredExpr{}, fmt.Errorf("binary expression is missing an operand payload")
		}
		leftTypeID := payload.Left.Type
		rightTypeID := payload.Right.Type
		left, err := l.lowerExpr(fn, *payload.Left)
		if err != nil {
			return loweredExpr{}, err
		}
		right, err := l.lowerExpr(fn, *payload.Right)
		if err != nil {
			return loweredExpr{}, err
		}
		stmts, err := l.sequenceOperandPair(&left, payload.Left, &right, rightTypeID)
		if err != nil {
			return loweredExpr{}, err
		}
		if isComparisonKind(expr.Kind) {
			l.castEnumIntComparisonOperands(&left, leftTypeID, &right, rightTypeID)
		}
		if (expr.Kind == air.ExprIntShl || expr.Kind == air.ExprIntShr) && l.mayBeGoConstant(payload.Left) {
			// Go gives an untyped constant shifted by a non-constant count
			// the type its context expects, which can be a float
			// (`float64(1 << n)` does not compile). Pin the Ard type.
			if left, err = l.typedConstant(left, leftTypeID); err != nil {
				return loweredExpr{}, err
			}
		}
		return loweredExpr{
			stmts: stmts,
			expr:  &ast.BinaryExpr{X: left.expr, Op: l.binaryToken(expr.Kind), Y: right.expr},
		}, nil
	case air.ExprNot:
		target, err := l.lowerExpr(fn, *expr.Target)
		if err != nil {
			return loweredExpr{}, err
		}
		return loweredExpr{stmts: target.stmts, expr: &ast.UnaryExpr{Op: token.NOT, X: target.expr}}, nil
	case air.ExprNeg:
		target, err := l.lowerExpr(fn, *expr.Target)
		if err != nil {
			return loweredExpr{}, err
		}
		return loweredExpr{stmts: target.stmts, expr: &ast.UnaryExpr{Op: token.SUB, X: target.expr}}, nil
	case air.ExprIntBitNot:
		target, err := l.lowerExpr(fn, *expr.Target)
		if err != nil {
			return loweredExpr{}, err
		}
		return loweredExpr{stmts: target.stmts, expr: &ast.UnaryExpr{Op: token.XOR, X: target.expr}}, nil
	default:
		return loweredExpr{}, fmt.Errorf("unsupported expression kind %d", expr.Kind)
	}
}

func (l *lowerer) lowerBlockExpr(fn air.Function, expr air.Expr) (loweredExpr, error) {
	payload := expr.BlockPayload()
	if payload == nil {
		return loweredExpr{}, fmt.Errorf("block expression is missing its payload")
	}
	if l.isVoidType(expr.Type) {
		body, err := l.lowerValueBlock(fn, payload.Body, expr.Type, nil)
		if err != nil {
			return loweredExpr{}, err
		}
		if len(body) > 0 {
			body = []ast.Stmt{&ast.BlockStmt{List: body}}
		}
		return loweredExpr{stmts: body, expr: l.ident("nil")}, nil
	}
	temp := l.nextTemp()
	decls, err := l.declareTemp(expr.Type, temp)
	if err != nil {
		return loweredExpr{}, err
	}
	body, err := l.lowerValueBlock(fn, payload.Body, expr.Type, l.ident(temp))
	if err != nil {
		return loweredExpr{}, err
	}
	if len(body) > 0 {
		decls = append(decls, &ast.BlockStmt{List: body})
	}
	return loweredExpr{stmts: decls, expr: l.ident(temp)}, nil
}

func (l *lowerer) lowerUnsafeBlockExpr(fn air.Function, expr air.Expr) (loweredExpr, error) {
	payload := expr.BlockPayload()
	if payload == nil {
		return loweredExpr{}, fmt.Errorf("unsafe block expression is missing its payload")
	}
	resultInfo, ok := l.typeInfo(expr.Type)
	if !ok || resultInfo.Kind != air.TypeResult {
		return loweredExpr{}, fmt.Errorf("unsafe block lowered with non-Result type %d", expr.Type)
	}
	resultType, err := l.goType(expr.Type)
	if err != nil {
		return loweredExpr{}, err
	}

	resultName := l.nextTemp()
	recoveredName := l.nextTemp()
	recoverAssign := &ast.AssignStmt{
		Lhs: []ast.Expr{l.ident(recoveredName)},
		Tok: token.DEFINE,
		Rhs: []ast.Expr{&ast.CallExpr{Fun: l.ident("recover")}},
	}
	recoverCond := &ast.BinaryExpr{X: l.ident(recoveredName), Op: token.NEQ, Y: l.ident("nil")}
	recoverResult := &ast.AssignStmt{
		Lhs: []ast.Expr{l.ident(resultName)},
		Tok: token.ASSIGN,
		Rhs: []ast.Expr{&ast.CompositeLit{Type: resultType, Elts: []ast.Expr{
			&ast.KeyValueExpr{Key: l.ident("Err"), Value: &ast.CallExpr{Fun: l.qualified("fmt", "fmt", "Sprint"), Args: []ast.Expr{l.ident(recoveredName)}}},
		}}},
	}
	deferRecover := &ast.DeferStmt{Call: &ast.CallExpr{Fun: &ast.FuncLit{
		Type: &ast.FuncType{Params: &ast.FieldList{}},
		Body: &ast.BlockStmt{List: []ast.Stmt{&ast.IfStmt{Init: recoverAssign, Cond: recoverCond, Body: &ast.BlockStmt{List: []ast.Stmt{recoverResult}}}}},
	}}}

	helperFn := fn
	helperFn.Signature.Return = expr.Type
	body := []ast.Stmt{deferRecover}
	prevForceValueResultReturns := l.forceValueResultReturns
	l.forceValueResultReturns = true
	defer func() { l.forceValueResultReturns = prevForceValueResultReturns }()
	var valueExpr ast.Expr
	if l.isVoidType(resultInfo.Value) {
		loweredBody, err := l.lowerValueBlock(helperFn, payload.Body, resultInfo.Value, nil)
		if err != nil {
			return loweredExpr{}, err
		}
		body = append(body, loweredBody...)
		valueExpr = l.voidValueExpr()
	} else {
		valueName := l.nextTemp()
		decls, err := l.declareTemp(resultInfo.Value, valueName)
		if err != nil {
			return loweredExpr{}, err
		}
		body = append(body, decls...)
		loweredBody, err := l.lowerValueBlock(helperFn, payload.Body, resultInfo.Value, l.ident(valueName))
		if err != nil {
			return loweredExpr{}, err
		}
		body = append(body, loweredBody...)
		valueExpr = l.ident(valueName)
	}
	body = append(body, &ast.ReturnStmt{Results: []ast.Expr{&ast.CompositeLit{Type: resultType, Elts: []ast.Expr{
		&ast.KeyValueExpr{Key: l.ident("Value"), Value: valueExpr},
		&ast.KeyValueExpr{Key: l.ident("Ok"), Value: l.ident("true")},
	}}}})

	return loweredExpr{expr: &ast.CallExpr{Fun: &ast.FuncLit{
		Type: &ast.FuncType{Results: &ast.FieldList{List: []*ast.Field{{Names: []*ast.Ident{l.ident(resultName)}, Type: resultType}}}},
		Body: &ast.BlockStmt{List: body},
	}}}, nil
}

func (l *lowerer) lowerIfExpr(fn air.Function, expr air.Expr) (loweredExpr, error) {
	payload := expr.IfPayload()
	if payload == nil || payload.Condition == nil {
		return loweredExpr{}, fmt.Errorf("if expression missing condition payload")
	}
	condition, err := l.lowerExpr(fn, *payload.Condition)
	if err != nil {
		return loweredExpr{}, err
	}
	resultExpr := l.ident("nil")
	stmts := append([]ast.Stmt{}, condition.stmts...)
	var target ast.Expr
	if !l.isVoidType(expr.Type) {
		temp := l.nextTemp()
		decls, err := l.declareTemp(expr.Type, temp)
		if err != nil {
			return loweredExpr{}, err
		}
		stmts = append(stmts, decls...)
		target = l.ident(temp)
		resultExpr = l.ident(temp)
	}
	thenBody, err := l.lowerValueBlock(fn, payload.Then, expr.Type, target)
	if err != nil {
		return loweredExpr{}, err
	}
	elseBody, err := l.lowerValueBlock(fn, payload.Else, expr.Type, target)
	if err != nil {
		return loweredExpr{}, err
	}
	stmts = append(stmts, &ast.IfStmt{
		Cond: condition.expr,
		Body: &ast.BlockStmt{List: thenBody},
		Else: &ast.BlockStmt{List: elseBody},
	})
	return loweredExpr{stmts: stmts, expr: resultExpr}, nil
}

func (l *lowerer) lowerValueBlock(fn air.Function, block air.Block, resultType air.TypeID, target ast.Expr) ([]ast.Stmt, error) {
	sourceFile := l.moduleSourceFile(fn.Module)
	stmts := []ast.Stmt{}
	for _, stmt := range block.Stmts {
		lowered, err := l.lowerStmt(fn, stmt)
		if err != nil {
			return nil, err
		}
		l.recordStmtLines(lowered, sourceFile, stmt.Pos)
		stmts = append(stmts, lowered...)
	}
	if block.Result != nil {
		resultStart := len(stmts)
		if l.isVoidType(resultType) {
			discarded, err := l.lowerDiscardedExpr(fn, *block.Result)
			if err != nil {
				return nil, err
			}
			stmts = append(stmts, discarded...)
			l.recordStmtLines(stmts[resultStart:], sourceFile, block.ResultPos)
			return stmts, nil
		}
		result, err := l.lowerExprWithExpectedType(fn, *block.Result, resultType)
		if err != nil {
			return nil, err
		}
		stmts = append(stmts, result.stmts...)
		if l.isVoidType(block.Result.Type) || isVoidExpr(result.expr) {
			stmts = l.appendVoidValueEval(stmts, result.expr)
			l.recordStmtLines(stmts[resultStart:], sourceFile, block.ResultPos)
			return stmts, nil
		}
		if target == nil {
			return nil, fmt.Errorf("non-void block result missing target")
		}
		stmts = append(stmts, &ast.AssignStmt{Lhs: []ast.Expr{target}, Tok: token.ASSIGN, Rhs: []ast.Expr{result.expr}})
		l.recordStmtLines(stmts[resultStart:], sourceFile, block.ResultPos)
	}
	return stmts, nil
}

// lowerNumericConstant materializes AIR scalar types that differ from Go's
// default int and float64 types before short declarations can erase them.
// mayBeGoConstant reports whether expr may lower to an untyped Go constant:
// an integer literal, an imported Go constant, or integer operations on
// those.
func (l *lowerer) mayBeGoConstant(expr *air.Expr) bool {
	if expr == nil {
		return false
	}
	switch expr.Kind {
	case air.ExprConstInt:
		return true
	case air.ExprForeignValue:
		payload := expr.ForeignPayload()
		return payload != nil && !payload.Variable
	case air.ExprNeg, air.ExprIntBitNot,
		air.ExprIntAdd, air.ExprIntSub, air.ExprIntMul, air.ExprIntDiv, air.ExprIntMod,
		air.ExprIntBitAnd, air.ExprIntBitOr, air.ExprIntBitXor, air.ExprIntShl, air.ExprIntShr:
	default:
		return false
	}
	if constant, ok := l.goConstantCache[expr]; ok {
		return constant
	}
	var constant bool
	if expr.Kind == air.ExprNeg || expr.Kind == air.ExprIntBitNot {
		constant = l.mayBeGoConstant(expr.Target)
	} else {
		payload := expr.BinaryPayload()
		constant = payload != nil && l.mayBeGoConstant(payload.Left) && l.mayBeGoConstant(payload.Right)
	}
	if l.goConstantCache == nil {
		l.goConstantCache = map[*air.Expr]bool{}
	}
	l.goConstantCache[expr] = constant
	return constant
}

// typedConstant converts a Go integer constant expression to its Ard type. A
// conversion, such as a sized literal's, is already typed.
func (l *lowerer) typedConstant(value loweredExpr, typeID air.TypeID) (loweredExpr, error) {
	if _, ok := value.expr.(*ast.CallExpr); ok {
		return value, nil
	}
	typ, err := l.goType(typeID)
	if err != nil {
		return loweredExpr{}, err
	}
	value.expr = &ast.CallExpr{Fun: typ, Args: []ast.Expr{value.expr}}
	return value, nil
}

func (l *lowerer) lowerNumericConstant(typeID air.TypeID, kind token.Token, value string) (loweredExpr, error) {
	// Go's AST printer emits a BasicLit's value verbatim, and the token kind is
	// not enough to make an integer-looking value (such as "3") a float literal.
	if kind == token.FLOAT && !strings.ContainsAny(value, ".eEpP") {
		value += ".0"
	}
	literal := &ast.BasicLit{Kind: kind, Value: value}
	if validTypeID(l.program, typeID) {
		typeKind := l.program.Types[typeID-1].Kind
		if (kind == token.INT && typeKind == air.TypeInt) || (kind == token.FLOAT && typeKind == air.TypeFloat64) {
			return loweredExpr{expr: literal}, nil
		}
	}
	typ, err := l.goType(typeID)
	if err != nil {
		return loweredExpr{}, err
	}
	return loweredExpr{expr: &ast.CallExpr{Fun: typ, Args: []ast.Expr{literal}}}, nil
}

func (l *lowerer) lowerExprWithExpectedType(fn air.Function, expr air.Expr, expectedType air.TypeID) (loweredExpr, error) {
	if l.shouldLoadMutableTraitValue(fn, expr, expectedType) {
		return l.lowerMutableTraitValue(fn, expr, expectedType)
	}
	return l.lowerExpr(fn, expr)
}

func (l *lowerer) shouldLoadMutableTraitValue(fn air.Function, expr air.Expr, expectedType air.TypeID) bool {
	return l.isTraitObjectType(expectedType) && l.isTraitObjectType(expr.Type) && l.exprIsMutableReference(fn, expr)
}

func (l *lowerer) lowerMutableTraitValue(fn air.Function, expr air.Expr, expectedType air.TypeID) (loweredExpr, error) {
	if !l.isTraitObjectType(expectedType) {
		return loweredExpr{}, fmt.Errorf("invalid mutable trait value type %d", expectedType)
	}
	return l.lowerExpr(fn, expr)
}

func (l *lowerer) shouldPropagateMaybeNone(expr air.Expr) bool {
	if expr.Target == nil || expr.Type == expr.Target.Type {
		return false
	}
	payload := expr.MaybeMatchPayload()
	if payload == nil || len(payload.None.Stmts) != 0 || payload.None.Result == nil {
		return false
	}
	return sameAIRExpr(*payload.None.Result, *expr.Target)
}

func sameAIRExpr(a air.Expr, b air.Expr) bool {
	return reflect.DeepEqual(a, b)
}

func (l *lowerer) declareTemp(typeID air.TypeID, name string) ([]ast.Stmt, error) {
	return l.declareReferenceAwareTemp(typeID, name, false)
}

// initializeTemp preserves assignment context unless the type cannot be
// written in Go. In that case value must already have the exact Go type.
func (l *lowerer) initializeTemp(stmts []ast.Stmt, typeID air.TypeID, name string, value ast.Expr) ([]ast.Stmt, error) {
	tok := token.DEFINE
	if !l.typeUsesUnexportedGoName(typeID) {
		decls, err := l.declareTemp(typeID, name)
		if err != nil {
			return nil, err
		}
		stmts = append(stmts, decls...)
		tok = token.ASSIGN
	}
	return append(stmts, &ast.AssignStmt{Lhs: []ast.Expr{l.ident(name)}, Tok: tok, Rhs: []ast.Expr{value}}), nil
}

func (l *lowerer) declareReferenceAwareTemp(typeID air.TypeID, name string, reference bool) ([]ast.Stmt, error) {
	typ, err := l.goType(typeID)
	if reference && l.mutableParamUsesPointer(typeID) {
		typ, err = l.mutableParamType(typeID)
	}
	if err != nil {
		return nil, err
	}
	return []ast.Stmt{&ast.DeclStmt{Decl: &ast.GenDecl{Tok: token.VAR, Specs: []ast.Spec{&ast.ValueSpec{Names: []*ast.Ident{l.ident(name)}, Type: typ}}}}}, nil
}

func (l *lowerer) nextTemp() string {
	name := fmt.Sprintf("_tmp_%d", l.tempCounter)
	l.tempCounter++
	return name
}

func (l *lowerer) lowerForeignStructInstance(fn air.Function, expr air.Expr) (loweredExpr, error) {
	payload := expr.ForeignPayload()
	if payload == nil {
		return loweredExpr{}, fmt.Errorf("foreign struct is missing its payload")
	}
	if payload.Target != "go" {
		return loweredExpr{}, fmt.Errorf("unsupported foreign struct target %q", payload.Target)
	}
	if payload.Namespace == "" || payload.Symbol == "" {
		return loweredExpr{}, fmt.Errorf("invalid foreign struct literal")
	}
	typ, err := l.goType(expr.Type)
	if err != nil {
		return loweredExpr{}, err
	}
	// AIR keeps the fields in source order, which is the order they must be
	// evaluated in (ADR 0078); Go keyed literals accept fields in any order.
	fields := make([]*air.StructFieldValue, len(payload.Fields))
	for i := range payload.Fields {
		fields[i] = &payload.Fields[i]
	}
	var buf operandBuffer
	ops := buf.operands(len(fields))
	for i, field := range fields {
		value, err := l.lowerExpr(fn, field.Value)
		if err != nil {
			return loweredExpr{}, err
		}
		ops[i] = sourcedOperand(value, field.Value.Type, &field.Value)
	}
	stmts, err := l.sequenceOperands(ops)
	if err != nil {
		return loweredExpr{}, err
	}
	elts := make([]ast.Expr, len(fields))
	for i, field := range fields {
		elts[i] = &ast.KeyValueExpr{Key: l.ident(field.Name), Value: ops[i].expr}
	}
	return loweredExpr{stmts: stmts, expr: &ast.CompositeLit{Type: typ, Elts: elts}}, nil
}

func (l *lowerer) lowerForeignFieldAccess(fn air.Function, expr air.Expr) (loweredExpr, error) {
	payload := expr.ForeignPayload()
	if payload == nil {
		return loweredExpr{}, fmt.Errorf("foreign field access is missing its payload")
	}
	if payload.Target != "go" {
		return loweredExpr{}, fmt.Errorf("unsupported foreign field target %q", payload.Target)
	}
	if expr.Target == nil || payload.Symbol == "" {
		return loweredExpr{}, fmt.Errorf("invalid foreign field access")
	}
	target, err := l.lowerExpr(fn, *expr.Target)
	if err != nil {
		return loweredExpr{}, err
	}
	return loweredExpr{stmts: target.stmts, expr: &ast.SelectorExpr{X: target.expr, Sel: l.ident(payload.Symbol)}}, nil
}

func (l *lowerer) lowerUnsafeCast(fn air.Function, expr air.Expr) (loweredExpr, error) {
	if expr.Target == nil {
		return loweredExpr{}, fmt.Errorf("unsafe::cast missing target")
	}
	payload := expr.UnsafeCastPayload()
	if payload == nil {
		return loweredExpr{}, fmt.Errorf("unsafe::cast is missing its payload")
	}
	maybeType, err := l.goType(expr.Type)
	if err != nil {
		return loweredExpr{}, err
	}
	targetType, err := l.goType(payload.TargetType)
	if err != nil {
		return loweredExpr{}, err
	}
	value, err := l.lowerExpr(fn, *expr.Target)
	if err != nil {
		return loweredExpr{}, err
	}
	resultElemType := targetType
	if payload.Pointer {
		resultElemType = &ast.StarExpr{X: targetType}
	}

	valueName := l.nextTemp()
	cases := []*ast.CaseClause{}
	if !payload.Pointer {
		cases = append(cases, &ast.CaseClause{
			List: []ast.Expr{targetType},
			Body: []ast.Stmt{&ast.ReturnStmt{Results: []ast.Expr{&ast.CallExpr{Fun: &ast.IndexExpr{X: l.runtimeQualified("Some"), Index: resultElemType}, Args: []ast.Expr{l.ident(valueName)}}}}},
		})
	}
	pointerType := &ast.StarExpr{X: targetType}
	pointerBody := []ast.Stmt{
		&ast.IfStmt{Cond: &ast.BinaryExpr{X: l.ident(valueName), Op: token.NEQ, Y: l.ident("nil")}, Body: &ast.BlockStmt{List: []ast.Stmt{&ast.ReturnStmt{Results: []ast.Expr{&ast.CallExpr{Fun: &ast.IndexExpr{X: l.runtimeQualified("Some"), Index: resultElemType}, Args: []ast.Expr{anyCastSomeArg(l.ident(valueName), payload.Pointer)}}}}}}},
	}
	cases = append(cases, &ast.CaseClause{List: []ast.Expr{pointerType}, Body: pointerBody})
	body := []ast.Stmt{
		&ast.TypeSwitchStmt{
			Assign: &ast.AssignStmt{Lhs: []ast.Expr{l.ident(valueName)}, Tok: token.DEFINE, Rhs: []ast.Expr{&ast.TypeAssertExpr{X: value.expr, Type: nil}}},
			Body:   &ast.BlockStmt{List: typeSwitchClausesToStmts(cases)},
		},
		&ast.ReturnStmt{Results: []ast.Expr{l.ident("nil")}},
	}
	return loweredExpr{stmts: value.stmts, expr: &ast.CallExpr{Fun: &ast.FuncLit{Type: &ast.FuncType{Results: &ast.FieldList{List: []*ast.Field{{Type: maybeType}}}}, Body: &ast.BlockStmt{List: body}}}}, nil
}

func (l *lowerer) lowerUnsafeIsNil(fn air.Function, expr air.Expr) (loweredExpr, error) {
	if expr.Target == nil {
		return loweredExpr{}, fmt.Errorf("unsafe::is_nil missing target")
	}
	value, err := l.lowerExpr(fn, *expr.Target)
	if err != nil {
		return loweredExpr{}, err
	}
	return loweredExpr{stmts: value.stmts, expr: &ast.CallExpr{Fun: l.runtimeQualified("IsNil"), Args: []ast.Expr{value.expr}}}, nil
}

func anyCastSomeArg(value ast.Expr, mutable bool) ast.Expr {
	if mutable {
		return value
	}
	return &ast.StarExpr{X: value}
}

func typeSwitchClausesToStmts(cases []*ast.CaseClause) []ast.Stmt {
	stmts := make([]ast.Stmt, len(cases))
	for i, clause := range cases {
		stmts[i] = clause
	}
	return stmts
}

func (l *lowerer) lowerForeignValue(fn air.Function, expr air.Expr) (loweredExpr, error) {
	payload := expr.ForeignPayload()
	if payload == nil {
		return loweredExpr{}, fmt.Errorf("foreign value is missing its payload")
	}
	if payload.Target != "go" {
		return loweredExpr{}, fmt.Errorf("unsupported foreign value target %q", payload.Target)
	}
	if payload.Namespace == "" || payload.Symbol == "" {
		return loweredExpr{}, fmt.Errorf("invalid go foreign value %q::%q", payload.Namespace, payload.Symbol)
	}
	qualifier := payload.Qualifier
	if qualifier == "" {
		qualifier = payload.Namespace
		if slash := strings.LastIndex(qualifier, "/"); slash >= 0 {
			qualifier = qualifier[slash+1:]
		}
	}
	value := loweredExpr{expr: l.qualified(qualifier, payload.Namespace, payload.Symbol)}
	if validTypeID(l.program, expr.Type) && l.program.Types[expr.Type-1].Kind == air.TypeFunction {
		return l.lowerForeignCallableValue(fn, expr, value)
	}
	return value, nil
}

func (l *lowerer) lowerInterfaceConversion(fn air.Function, expr air.Expr) (loweredExpr, error) {
	if expr.Target == nil {
		return loweredExpr{}, fmt.Errorf("interface conversion missing target")
	}
	payload := expr.InterfacePayload()
	if payload == nil {
		return loweredExpr{}, fmt.Errorf("interface conversion is missing its payload")
	}
	target, err := l.lowerExpr(fn, *expr.Target)
	if err != nil {
		return loweredExpr{}, err
	}
	switch payload.Mode {
	case air.InterfaceValue:
	case air.InterfaceReference:

	case air.InterfaceOwnedPointer:
		// Materialize fresh storage even when the source is addressable. Taking
		// the caller's address would turn value conversion into borrowed aliasing.
		tmp := l.nextTemp()
		target.stmts = append(target.stmts, &ast.AssignStmt{
			Lhs: []ast.Expr{l.ident(tmp)},
			Tok: token.DEFINE,
			Rhs: []ast.Expr{target.expr},
		})
		target.expr = &ast.UnaryExpr{Op: token.AND, X: l.ident(tmp)}
	default:
		return loweredExpr{}, fmt.Errorf("unsupported interface conversion mode %d", payload.Mode)
	}
	if validTypeID(l.program, expr.Type) && l.program.Types[expr.Type-1].Kind == air.TypeAny {
		if l.isVoidType(expr.Target.Type) || isVoidExpr(target.expr) {
			target = l.materializeVoidValue(target)
		}
		target.expr = &ast.CallExpr{Fun: l.ident("any"), Args: []ast.Expr{target.expr}}
	}
	return target, nil
}

func (l *lowerer) foreignABIValueArg(arg air.Expr, value ast.Expr, mode air.ABIParamMode) ast.Expr {
	if mode == air.ABIParamDescriptorValue {
		return l.valueThroughReference(arg.Type, value)
	}
	return value
}

func (l *lowerer) lowerSpreadArgument(fn air.Function, arg air.Expr) (loweredExpr, error) {
	lowered, err := l.lowerExpr(fn, arg)
	if err != nil {
		return loweredExpr{}, err
	}
	if info, ok := l.typeInfo(arg.Type); ok && info.Kind == air.TypeForeignType && info.ForeignPointer {
		lowered.expr = &ast.StarExpr{X: lowered.expr}
	} else {
		lowered.expr = l.valueThroughReference(arg.Type, lowered.expr)
	}
	return lowered, nil
}

// lowerForeignCallArgs lowers the arguments of a Go call, after its receiver
// when there is one, and returns them with the statements that evaluate the
// receiver and arguments in source order. receiver.expr is updated in place.
// A spread call evaluates every component into a temporary (ADR 0062).
func (l *lowerer) lowerForeignCallArgs(fn air.Function, expr air.Expr, payload *air.ForeignExprPayload, receiver *operand) ([]ast.Expr, []ast.Stmt, error) {
	spread := payload.Spread != nil
	if spread {
		var stmts []ast.Stmt
		if receiver != nil {
			stmts = append([]ast.Stmt{}, receiver.stmts...)
			stmts, receiver.expr = l.materializeCallOperand(stmts, receiver.expr)
		}
		args := make([]ast.Expr, 0, len(expr.Args))
		for i := range expr.Args {
			var arg loweredExpr
			var err error
			if i == len(expr.Args)-1 {
				arg, err = l.lowerSpreadArgument(fn, expr.Args[i])
			} else {
				arg, err = l.lowerExpr(fn, expr.Args[i])
			}
			if err != nil {
				return nil, nil, err
			}
			stmts = append(stmts, arg.stmts...)
			argExpr := arg.expr
			if i != len(expr.Args)-1 {
				argExpr = l.foreignABIValueArg(expr.Args[i], argExpr, payload.ArgABI[i])
			}
			stmts, argExpr = l.materializeCallOperand(stmts, argExpr)
			args = append(args, argExpr)
		}
		return args, stmts, nil
	}
	lead := 0
	if receiver != nil {
		lead = 1
	}
	var buf operandBuffer
	ops := buf.operands(lead + len(expr.Args))
	if receiver != nil {
		ops[0] = *receiver
	}
	for i := range expr.Args {
		arg, err := l.lowerExpr(fn, expr.Args[i])
		if err != nil {
			return nil, nil, err
		}
		op := sourcedOperand(arg, expr.Args[i].Type, &expr.Args[i])
		if adapted := l.foreignABIValueArg(expr.Args[i], arg.expr, payload.ArgABI[i]); adapted != arg.expr {
			// The adapted expression has its own Go type and reads through
			// the reference its source evaluates to.
			op.expr, op.typ, op.source = adapted, air.NoType, nil
		}
		ops[lead+i] = op
	}
	stmts, err := l.sequenceOperands(ops)
	if err != nil {
		return nil, nil, err
	}
	if receiver != nil {
		receiver.expr = ops[0].expr
	}
	return operandExprs(ops[lead:]), stmts, nil
}

func (l *lowerer) materializeCallOperand(stmts []ast.Stmt, value ast.Expr) ([]ast.Stmt, ast.Expr) {
	temp := l.nextTemp()
	stmts = append(stmts, &ast.AssignStmt{Lhs: []ast.Expr{l.ident(temp)}, Tok: token.DEFINE, Rhs: []ast.Expr{value}})
	return stmts, l.ident(temp)
}

func (l *lowerer) lowerForeignCall(fn air.Function, expr air.Expr) (loweredExpr, error) {
	sink := l.takeMaybeCallSink()
	resSink := l.takeResultCallSink()
	payload := expr.ForeignPayload()
	if payload == nil {
		return loweredExpr{}, fmt.Errorf("foreign call is missing its payload")
	}
	if payload.Target != "go" {
		return loweredExpr{}, fmt.Errorf("unsupported foreign call target %q", payload.Target)
	}
	if payload.Namespace == "" || payload.Symbol == "" {
		return loweredExpr{}, fmt.Errorf("invalid go foreign call %q::%q", payload.Namespace, payload.Symbol)
	}
	spread := payload.Spread != nil

	args, stmts, err := l.lowerForeignCallArgs(fn, expr, payload, nil)
	if err != nil {
		return loweredExpr{}, err
	}
	importPath := payload.Namespace
	functionName := payload.Symbol
	pkgName := payload.Qualifier
	if pkgName == "" {
		pkgName = importPath
		if slash := strings.LastIndex(pkgName, "/"); slash >= 0 {
			pkgName = pkgName[slash+1:]
		}
	}
	fun := l.qualified(pkgName, importPath, functionName)
	if len(payload.TypeArgs) > 0 {
		fun = l.indexWithTypeArgs(fun, payload.TypeArgs)
	}
	call := &ast.CallExpr{Fun: fun, Args: args}
	if spread {
		call.Ellipsis = token.Pos(1)
	}
	if packed, handled, err := l.lowerGoMultiResultForeignCall(payload.ResultShape, expr.Type, stmts, call); handled {
		return packed, err
	}
	if validTypeID(l.program, expr.Type) {
		info := l.program.Types[expr.Type-1]
		switch info.Kind {
		case air.TypeResult:
			if payload.ResultShape == air.ForeignResultUnknown {
				return loweredExpr{}, fmt.Errorf("Go foreign call %s.%s is missing its result shape", importPath, functionName)
			}
			switch payload.ResultShape {
			case air.ForeignResultValueError:
				if captured, ok := resSink.tryCapture(l, expr.Type, expr.Type, stmts, call); ok {
					return captured, nil
				}
				return l.lowerGoValueErrorResultCall(expr, stmts, call, info)
			case air.ForeignResultErrorOnly:
				if captured, ok := resSink.tryCapture(l, expr.Type, expr.Type, stmts, call); ok {
					return captured, nil
				}
				return l.lowerGoErrorOnlyResultCall(expr, stmts, call)
			}
		case air.TypeMaybe:
			if payload.ResultShape == air.ForeignResultUnknown {
				return loweredExpr{}, fmt.Errorf("Go foreign call %s.%s is missing its result shape", importPath, functionName)
			}
			if payload.ResultShape == air.ForeignResultValueBool {
				if captured, ok := sink.tryCapture(l, expr.Type, expr.Type, stmts, call); ok {
					return captured, nil
				}
				return l.lowerGoValueBoolMaybeCall(expr, stmts, call)
			}
		}
	}
	return loweredExpr{stmts: stmts, expr: call}, nil
}

func (l *lowerer) lowerGoValueBoolMaybeCall(expr air.Expr, stmts []ast.Stmt, call *ast.CallExpr) (loweredExpr, error) {
	if l.typeUsesUnexportedGoName(expr.Type) {
		return loweredExpr{stmts: stmts, expr: &ast.CallExpr{
			Fun: l.runtimeQualified("MaybeFromGo"), Args: []ast.Expr{call},
		}}, nil
	}
	maybeTemp := l.nextTemp()
	valueTemp := l.nextTemp()
	okTemp := l.nextTemp()
	decls, err := l.declareTemp(expr.Type, maybeTemp)
	if err != nil {
		return loweredExpr{}, err
	}
	info := l.program.Types[expr.Type-1]
	valueType, err := l.goType(info.Elem)
	if err != nil {
		return loweredExpr{}, err
	}
	stmts = append(stmts, decls...)
	stmts = append(stmts, &ast.DeclStmt{Decl: &ast.GenDecl{Tok: token.VAR, Specs: []ast.Spec{&ast.ValueSpec{Names: []*ast.Ident{l.ident(valueTemp)}, Type: valueType}}}})
	stmts = append(stmts, &ast.DeclStmt{Decl: &ast.GenDecl{Tok: token.VAR, Specs: []ast.Spec{&ast.ValueSpec{Names: []*ast.Ident{l.ident(okTemp)}, Type: l.ident("bool")}}}})
	stmts = append(stmts, &ast.AssignStmt{Lhs: []ast.Expr{l.ident(valueTemp), l.ident(okTemp)}, Tok: token.ASSIGN, Rhs: []ast.Expr{call}})
	someExpr, err := l.maybeSomeExpr(expr.Type, l.ident(valueTemp))
	if err != nil {
		return loweredExpr{}, err
	}
	noneExpr, err := l.maybeNoneExpr(expr.Type)
	if err != nil {
		return loweredExpr{}, err
	}
	stmts = append(stmts, &ast.IfStmt{
		Cond: l.ident(okTemp),
		Body: &ast.BlockStmt{List: []ast.Stmt{&ast.AssignStmt{Lhs: []ast.Expr{l.ident(maybeTemp)}, Tok: token.ASSIGN, Rhs: []ast.Expr{someExpr}}}},
		Else: &ast.BlockStmt{List: []ast.Stmt{&ast.AssignStmt{Lhs: []ast.Expr{l.ident(maybeTemp)}, Tok: token.ASSIGN, Rhs: []ast.Expr{noneExpr}}}},
	})
	return loweredExpr{stmts: stmts, expr: l.ident(maybeTemp)}, nil
}

// callReturnsABIShape reports whether an Ard call's Go results already are the
// ABI results of returnType, so its results can be returned as they are. A
// generic callee whose declared return is a bare type parameter returns one
// value even when that parameter is instantiated with an ABI-shaped type.
func (l *lowerer) callReturnsABIShape(expr air.Expr, returnType air.TypeID) bool {
	payload := expr.CallPayload()
	if payload == nil || !validFunctionID(l.program, payload.Function) {
		return false
	}
	declared := l.program.Functions[payload.Function].Signature.Return
	if !l.abiReturnShapeAvailable(declared) || l.layoutDiffers(expr.Type, declared) {
		return false
	}
	return l.abiResultCount(declared) == l.abiResultCount(returnType)
}

// abiResultCount returns how many Go results a function returning typeID has.
func (l *lowerer) abiResultCount(typeID air.TypeID) int {
	fields, err := l.goReturnFields(typeID)
	if err != nil {
		return -1
	}
	return len(fields)
}

// declareTupleCallTemps declares one temp per element of the tuple type and
// returns the statements, the temps as assignment targets, and the tuple value
// built from them.
func (l *lowerer) declareTupleCallTemps(tupleType air.TypeID) ([]ast.Stmt, []ast.Expr, ast.Expr, error) {
	elems, ok := l.tupleElems(tupleType)
	if !ok {
		return nil, nil, nil, fmt.Errorf("multi-result call does not produce a tuple type")
	}
	stmts := make([]ast.Stmt, 0, len(elems))
	temps := make([]ast.Expr, len(elems))
	for i, elemID := range elems {
		elem, err := l.goType(elemID)
		if err != nil {
			return nil, nil, nil, err
		}
		temp := l.nextTemp()
		stmts = append(stmts, &ast.DeclStmt{Decl: &ast.GenDecl{Tok: token.VAR, Specs: []ast.Spec{&ast.ValueSpec{Names: []*ast.Ident{l.ident(temp)}, Type: elem}}}})
		temps[i] = l.ident(temp)
	}
	value, err := l.tupleValueExpr(tupleType, append([]ast.Expr(nil), temps...))
	if err != nil {
		return nil, nil, nil, err
	}
	return stmts, temps, value, nil
}

// lowerGoTupleCall packs a call with one Go result per tuple element into the
// tuple value named by exprType (ADR 0077).
func (l *lowerer) lowerGoTupleCall(exprType air.TypeID, stmts []ast.Stmt, call ast.Expr) (loweredExpr, error) {
	decls, temps, value, err := l.declareTupleCallTemps(exprType)
	if err != nil {
		return loweredExpr{}, err
	}
	stmts = append(stmts, decls...)
	stmts = append(stmts, &ast.AssignStmt{Lhs: temps, Tok: token.ASSIGN, Rhs: []ast.Expr{call}})
	return loweredExpr{stmts: stmts, expr: value}, nil
}

// lowerGoTupleErrorResultCall packs a call whose Go results are the tuple
// elements followed by an error into the Result named by exprType (ADR 0077).
func (l *lowerer) lowerGoTupleErrorResultCall(exprType air.TypeID, stmts []ast.Stmt, call ast.Expr) (loweredExpr, error) {
	resultInfo, ok := l.typeInfo(exprType)
	if !ok || resultInfo.Kind != air.TypeResult {
		return loweredExpr{}, fmt.Errorf("multi-result fallible call does not produce a Result type")
	}
	resultTemp := l.nextTemp()
	resultDecls, err := l.declareTemp(exprType, resultTemp)
	if err != nil {
		return loweredExpr{}, err
	}
	decls, temps, value, err := l.declareTupleCallTemps(resultInfo.Value)
	if err != nil {
		return loweredExpr{}, err
	}
	errTemp := l.nextTemp()
	stmts = append(stmts, resultDecls...)
	stmts = append(stmts, decls...)
	stmts = append(stmts, &ast.DeclStmt{Decl: &ast.GenDecl{Tok: token.VAR, Specs: []ast.Spec{&ast.ValueSpec{Names: []*ast.Ident{l.ident(errTemp)}, Type: l.ident("error")}}}})
	stmts = append(stmts, &ast.AssignStmt{Lhs: append(temps, l.ident(errTemp)), Tok: token.ASSIGN, Rhs: []ast.Expr{call}})
	resultType, err := l.goType(exprType)
	if err != nil {
		return loweredExpr{}, err
	}
	okLit := &ast.CompositeLit{Type: resultType, Elts: []ast.Expr{
		&ast.KeyValueExpr{Key: l.ident("Value"), Value: value},
		&ast.KeyValueExpr{Key: l.ident("Ok"), Value: l.ident("true")},
	}}
	errResult := ast.Expr(&ast.CallExpr{Fun: &ast.SelectorExpr{X: l.ident(errTemp), Sel: l.ident("Error")}})
	if l.isBuiltinErrorType(resultInfo.Error) {
		errResult = l.ident(errTemp)
	}
	errLit := &ast.CompositeLit{Type: resultType, Elts: []ast.Expr{
		&ast.KeyValueExpr{Key: l.ident("Err"), Value: errResult},
	}}
	stmts = append(stmts, &ast.IfStmt{
		Cond: &ast.BinaryExpr{X: l.ident(errTemp), Op: token.NEQ, Y: l.ident("nil")},
		Body: &ast.BlockStmt{List: []ast.Stmt{&ast.AssignStmt{Lhs: []ast.Expr{l.ident(resultTemp)}, Tok: token.ASSIGN, Rhs: []ast.Expr{errLit}}}},
		Else: &ast.BlockStmt{List: []ast.Stmt{&ast.AssignStmt{Lhs: []ast.Expr{l.ident(resultTemp)}, Tok: token.ASSIGN, Rhs: []ast.Expr{okLit}}}},
	})
	return loweredExpr{stmts: stmts, expr: l.ident(resultTemp)}, nil
}

// lowerGoMultiResultForeignCall packs a foreign call whose result shape is a
// tuple. handled is false for every other shape.
func (l *lowerer) lowerGoMultiResultForeignCall(shape air.ForeignResultShape, exprType air.TypeID, stmts []ast.Stmt, call ast.Expr) (lowered loweredExpr, handled bool, err error) {
	switch shape {
	case air.ForeignResultTuple:
		lowered, err = l.lowerGoTupleCall(exprType, stmts, call)
		return lowered, true, err
	case air.ForeignResultTupleError:
		lowered, err = l.lowerGoTupleErrorResultCall(exprType, stmts, call)
		return lowered, true, err
	default:
		return loweredExpr{}, false, nil
	}
}

func (l *lowerer) lowerGoErrorOnlyResultCall(expr air.Expr, stmts []ast.Stmt, call *ast.CallExpr) (loweredExpr, error) {
	resultTemp := l.nextTemp()
	errTemp := l.nextTemp()
	decls, err := l.declareTemp(expr.Type, resultTemp)
	if err != nil {
		return loweredExpr{}, err
	}
	stmts = append(stmts, decls...)
	stmts = append(stmts, &ast.DeclStmt{Decl: &ast.GenDecl{Tok: token.VAR, Specs: []ast.Spec{&ast.ValueSpec{Names: []*ast.Ident{l.ident(errTemp)}, Type: l.ident("error")}}}})
	stmts = append(stmts, &ast.AssignStmt{Lhs: []ast.Expr{l.ident(errTemp)}, Tok: token.ASSIGN, Rhs: []ast.Expr{call}})
	resultType, err := l.goType(expr.Type)
	if err != nil {
		return loweredExpr{}, err
	}
	okLit := &ast.CompositeLit{Type: resultType, Elts: []ast.Expr{
		&ast.KeyValueExpr{Key: l.ident("Ok"), Value: l.ident("true")},
	}}
	errResult := ast.Expr(&ast.CallExpr{Fun: &ast.SelectorExpr{X: l.ident(errTemp), Sel: l.ident("Error")}})
	if resultInfo, ok := l.typeInfo(expr.Type); ok && resultInfo.Kind == air.TypeResult && l.isBuiltinErrorType(resultInfo.Error) {
		errResult = l.ident(errTemp)
	}
	errLit := &ast.CompositeLit{Type: resultType, Elts: []ast.Expr{
		&ast.KeyValueExpr{Key: l.ident("Err"), Value: errResult},
	}}
	stmts = append(stmts, &ast.IfStmt{
		Cond: &ast.BinaryExpr{X: l.ident(errTemp), Op: token.NEQ, Y: l.ident("nil")},
		Body: &ast.BlockStmt{List: []ast.Stmt{&ast.AssignStmt{Lhs: []ast.Expr{l.ident(resultTemp)}, Tok: token.ASSIGN, Rhs: []ast.Expr{errLit}}}},
		Else: &ast.BlockStmt{List: []ast.Stmt{&ast.AssignStmt{Lhs: []ast.Expr{l.ident(resultTemp)}, Tok: token.ASSIGN, Rhs: []ast.Expr{okLit}}}},
	})
	return loweredExpr{stmts: stmts, expr: l.ident(resultTemp)}, nil
}

func (l *lowerer) lowerForeignCallableValue(_ air.Function, expr air.Expr, callee loweredExpr) (loweredExpr, error) {
	payload := expr.ForeignPayload()
	if payload == nil {
		return loweredExpr{}, fmt.Errorf("foreign callable is missing its payload")
	}
	if !validTypeID(l.program, expr.Type) {
		return callee, nil
	}
	fnInfo := l.program.Types[expr.Type-1]
	if fnInfo.Kind != air.TypeFunction {
		return callee, nil
	}
	if len(payload.ArgABI) != len(fnInfo.Params) {
		return loweredExpr{}, fmt.Errorf("foreign callable %s has %d ABI modes for %d parameters", payload.Symbol, len(payload.ArgABI), len(fnInfo.Params))
	}
	needsArgAdaptation := false
	for _, mode := range payload.ArgABI {
		if mode != air.ABIParamExact {
			needsArgAdaptation = true
			break
		}
	}
	returnInfo := air.TypeInfo{}
	if validTypeID(l.program, fnInfo.Return) {
		returnInfo = l.program.Types[fnInfo.Return-1]
	}
	discardsEmptyResult := returnInfo.Kind == air.TypeResult && l.isVoidType(returnInfo.Value) && payload.ResultShape == air.ForeignResultValueError
	discardsEmptyMaybe := returnInfo.Kind == air.TypeMaybe && l.isVoidType(returnInfo.Elem) && payload.ResultShape == air.ForeignResultValueBool
	// Ard Result/Maybe returns normally use their idiomatic Go ABI in function
	// type position. Empty success values are the exception: Go returns
	// (struct{}, error/bool), while the Ard callable ABI omits struct{}.
	if !needsArgAdaptation && !discardsEmptyResult && !discardsEmptyMaybe {
		return callee, nil
	}

	callableTemp := l.nextTemp()
	stmts := append([]ast.Stmt{}, callee.stmts...)
	stmts = append(stmts, &ast.AssignStmt{Lhs: []ast.Expr{l.ident(callableTemp)}, Tok: token.DEFINE, Rhs: []ast.Expr{callee.expr}})
	params := make([]*ast.Field, len(fnInfo.Params))
	args := make([]ast.Expr, len(fnInfo.Params))
	var bodyPrefix []ast.Stmt
	for i, paramType := range fnInfo.Params {
		name := fmt.Sprintf("arg%d", i+1)
		typ, err := l.goType(paramType)
		if err != nil {
			return loweredExpr{}, err
		}
		argExpr := ast.Expr(l.ident(name))
		if fnInfo.Variadic && i == len(fnInfo.Params)-1 {
			typ = &ast.Ellipsis{Elt: typ}
			if payload.ArgABI[i] == air.ABIParamDescriptorValue {
				paramInfo := l.program.Types[paramType-1]
				if paramInfo.Kind != air.TypeReference {
					return loweredExpr{}, fmt.Errorf("variadic foreign callable %s descriptor element is not a reference", payload.Symbol)
				}
				elemType, err := l.goType(paramInfo.Elem)
				if err != nil {
					return loweredExpr{}, err
				}
				projectedName := l.nextTemp()
				indexName := l.nextTemp()
				itemName := l.nextTemp()
				projectedType := &ast.ArrayType{Elt: elemType}
				projectRange := &ast.RangeStmt{
					Key: l.ident(indexName), Value: l.ident(itemName), Tok: token.DEFINE, X: l.ident(name),
					Body: &ast.BlockStmt{List: []ast.Stmt{&ast.AssignStmt{
						Lhs: []ast.Expr{&ast.IndexExpr{X: l.ident(projectedName), Index: l.ident(indexName)}}, Tok: token.ASSIGN,
						Rhs: []ast.Expr{l.foreignABIValueArg(air.Expr{Type: paramType}, l.ident(itemName), payload.ArgABI[i])},
					}}},
				}
				bodyPrefix = append(bodyPrefix,
					&ast.DeclStmt{Decl: &ast.GenDecl{Tok: token.VAR, Specs: []ast.Spec{&ast.ValueSpec{Names: []*ast.Ident{l.ident(projectedName)}, Type: projectedType}}}},
					&ast.IfStmt{
						Cond: &ast.BinaryExpr{X: l.ident(name), Op: token.NEQ, Y: l.ident("nil")},
						Body: &ast.BlockStmt{List: []ast.Stmt{
							&ast.AssignStmt{Lhs: []ast.Expr{l.ident(projectedName)}, Tok: token.ASSIGN, Rhs: []ast.Expr{&ast.CallExpr{Fun: l.ident("make"), Args: []ast.Expr{projectedType, &ast.CallExpr{Fun: l.ident("len"), Args: []ast.Expr{l.ident(name)}}}}}},
							projectRange,
						}},
					},
				)
				argExpr = l.ident(projectedName)
			} else if payload.ArgABI[i] != air.ABIParamExact {
				return loweredExpr{}, fmt.Errorf("variadic foreign callable %s has unsupported element ABI mode %d", payload.Symbol, payload.ArgABI[i])
			}
		} else {
			argExpr = l.foreignABIValueArg(air.Expr{Type: paramType}, argExpr, payload.ArgABI[i])
		}
		params[i] = &ast.Field{Names: []*ast.Ident{l.ident(name)}, Type: typ}
		args[i] = argExpr
	}
	call := &ast.CallExpr{Fun: l.ident(callableTemp), Args: args}
	if fnInfo.Variadic {
		call.Ellipsis = token.Pos(1)
	}
	body := append([]ast.Stmt{}, bodyPrefix...)
	switch {
	case discardsEmptyResult || discardsEmptyMaybe:
		resultName := l.nextTemp()
		body = append(body,
			&ast.AssignStmt{Lhs: []ast.Expr{l.ident("_"), l.ident(resultName)}, Tok: token.DEFINE, Rhs: []ast.Expr{call}},
			&ast.ReturnStmt{Results: []ast.Expr{l.ident(resultName)}},
		)
	case l.isVoidType(fnInfo.Return):
		body = append(body, &ast.ExprStmt{X: call})
	default:
		body = append(body, &ast.ReturnStmt{Results: []ast.Expr{call}})
	}
	funcType := &ast.FuncType{Params: &ast.FieldList{List: params}}
	results, err := l.goTypeInfoReturnFields(fnInfo)
	if err != nil {
		return loweredExpr{}, err
	}
	if len(results) > 0 {
		funcType.Results = &ast.FieldList{List: results}
	}
	return loweredExpr{stmts: stmts, expr: &ast.FuncLit{Type: funcType, Body: &ast.BlockStmt{List: body}}}, nil
}

func (l *lowerer) lowerForeignMethodValue(fn air.Function, expr air.Expr) (loweredExpr, error) {
	payload := expr.ForeignPayload()
	if payload == nil {
		return loweredExpr{}, fmt.Errorf("foreign method value is missing its payload")
	}
	if payload.Target != "go" {
		return loweredExpr{}, fmt.Errorf("unsupported foreign method target %q", payload.Target)
	}
	if expr.Target == nil || payload.Symbol == "" {
		return loweredExpr{}, fmt.Errorf("invalid go foreign method value %q", payload.Symbol)
	}
	target, err := l.lowerExpr(fn, *expr.Target)
	if err != nil {
		return loweredExpr{}, err
	}
	selector := &ast.SelectorExpr{X: target.expr, Sel: l.ident(payload.Symbol)}
	return l.lowerForeignCallableValue(fn, expr, loweredExpr{stmts: target.stmts, expr: selector})
}

func (l *lowerer) resultErrorReturnIfStmt(resultType ast.Expr, errName ast.Expr) ast.Stmt {
	return &ast.IfStmt{Cond: &ast.BinaryExpr{X: errName, Op: token.NEQ, Y: l.ident("nil")}, Body: &ast.BlockStmt{List: []ast.Stmt{&ast.ReturnStmt{Results: []ast.Expr{&ast.CompositeLit{Type: resultType, Elts: []ast.Expr{&ast.KeyValueExpr{Key: l.ident("Err"), Value: &ast.CallExpr{Fun: &ast.SelectorExpr{X: errName, Sel: l.ident("Error")}}}}}}}}}}
}

func (l *lowerer) lowerForeignMethodCall(fn air.Function, expr air.Expr) (loweredExpr, error) {
	sink := l.takeMaybeCallSink()
	resSink := l.takeResultCallSink()
	payload := expr.ForeignPayload()
	if payload == nil {
		return loweredExpr{}, fmt.Errorf("foreign method call is missing its payload")
	}
	if payload.Target != "go" {
		return loweredExpr{}, fmt.Errorf("unsupported foreign method target %q", payload.Target)
	}
	if expr.Target == nil || payload.Symbol == "" {
		return loweredExpr{}, fmt.Errorf("invalid go foreign method call %q", payload.Symbol)
	}
	target, err := l.lowerExpr(fn, *expr.Target)
	if err != nil {
		return loweredExpr{}, err
	}
	spread := payload.Spread != nil
	receiver := sourcedOperand(target, expr.Target.Type, expr.Target)
	args, stmts, err := l.lowerForeignCallArgs(fn, expr, payload, &receiver)
	if err != nil {
		return loweredExpr{}, err
	}
	call := &ast.CallExpr{Fun: &ast.SelectorExpr{X: receiver.expr, Sel: l.ident(payload.Symbol)}, Args: args}
	if spread {
		call.Ellipsis = token.Pos(1)
	}
	if packed, handled, err := l.lowerGoMultiResultForeignCall(payload.ResultShape, expr.Type, stmts, call); handled {
		return packed, err
	}
	if validTypeID(l.program, expr.Type) {
		if info := l.program.Types[expr.Type-1]; info.Kind == air.TypeResult {
			if payload.ResultShape == air.ForeignResultUnknown {
				return loweredExpr{}, fmt.Errorf("Go foreign method call %s.%s is missing its result shape", payload.Receiver, payload.Symbol)
			}
			switch payload.ResultShape {
			case air.ForeignResultValueError:
				if captured, ok := resSink.tryCapture(l, expr.Type, expr.Type, stmts, call); ok {
					return captured, nil
				}
				return l.lowerGoValueErrorResultCall(expr, stmts, call, info)
			case air.ForeignResultErrorOnly:
				if captured, ok := resSink.tryCapture(l, expr.Type, expr.Type, stmts, call); ok {
					return captured, nil
				}
				return l.lowerGoErrorOnlyResultCall(expr, stmts, call)
			}
		}
		if info := l.program.Types[expr.Type-1]; info.Kind == air.TypeMaybe {
			if payload.ResultShape == air.ForeignResultUnknown {
				return loweredExpr{}, fmt.Errorf("Go foreign method call %s.%s is missing its result shape", payload.Receiver, payload.Symbol)
			}
			if payload.ResultShape == air.ForeignResultValueBool {
				if captured, ok := sink.tryCapture(l, expr.Type, expr.Type, stmts, call); ok {
					return captured, nil
				}
				return l.lowerGoValueBoolMaybeCall(expr, stmts, call)
			}
		}
	}
	return loweredExpr{stmts: stmts, expr: call}, nil
}

func (l *lowerer) lowerEmbeddedFSOperation(fn air.Function, expr air.Expr) (loweredExpr, error) {
	if expr.Target == nil || len(expr.Args) != 1 {
		return loweredExpr{}, fmt.Errorf("embedded filesystem operation has invalid operands")
	}
	target, err := l.lowerExpr(fn, *expr.Target)
	if err != nil {
		return loweredExpr{}, err
	}
	arg, err := l.lowerExpr(fn, expr.Args[0])
	if err != nil {
		return loweredExpr{}, err
	}
	stmts, err := l.sequenceOperandPair(&target, expr.Target, &arg, expr.Args[0].Type)
	if err != nil {
		return loweredExpr{}, err
	}
	var function ast.Expr
	switch expr.Kind {
	case air.ExprEmbeddedFSReadFile:
		function = l.qualified("ardembed", path.Join(l.generatedModulePath, "internal", "ardembed"), "ReadFile")
	case air.ExprEmbeddedFSReadText:
		function = l.qualified("ardembed", path.Join(l.generatedModulePath, "internal", "ardembed"), "ReadText")
	case air.ExprEmbeddedFSReadDir:
		return l.lowerEmbeddedFSReadDir(expr, stmts, target.expr, arg.expr)
	case air.ExprEmbeddedFSStat:
		stmts, pathValue := l.materializeCallOperand(stmts, arg.expr)
		return l.lowerEmbeddedFSStat(expr, stmts, target.expr, pathValue)
	case air.ExprEmbeddedFSSub:
		function = l.qualified("ardembed", path.Join(l.generatedModulePath, "internal", "ardembed"), "Sub")
	default:
		return loweredExpr{}, fmt.Errorf("unsupported embedded filesystem operation %d", expr.Kind)
	}
	call := &ast.CallExpr{Fun: function, Args: []ast.Expr{target.expr, arg.expr}}
	result, ok := l.typeInfo(expr.Type)
	if !ok || result.Kind != air.TypeResult {
		return loweredExpr{}, fmt.Errorf("embedded filesystem operation has non-Result type %d", expr.Type)
	}
	return l.lowerGoValueErrorResultCall(expr, stmts, call, result)
}

func (l *lowerer) lowerEmbeddedFSReadDir(expr air.Expr, stmts []ast.Stmt, root ast.Expr, pathExpr ast.Expr) (loweredExpr, error) {
	result, ok := l.typeInfo(expr.Type)
	if !ok || result.Kind != air.TypeResult || !validTypeID(l.program, result.Value) {
		return loweredExpr{}, fmt.Errorf("embedded read_dir has invalid Result type")
	}
	listInfo := l.program.Types[result.Value-1]
	if listInfo.Kind != air.TypeList || !validTypeID(l.program, listInfo.Elem) {
		return loweredExpr{}, fmt.Errorf("embedded read_dir has invalid list type")
	}
	resultName, rawName, errName, valueName := l.nextTemp(), l.nextTemp(), l.nextTemp(), l.nextTemp()
	resultType, err := l.goType(expr.Type)
	if err != nil {
		return loweredExpr{}, err
	}
	valueType, err := l.goType(result.Value)
	if err != nil {
		return loweredExpr{}, err
	}
	entryType, err := l.goType(listInfo.Elem)
	if err != nil {
		return loweredExpr{}, err
	}
	fsDirEntry := l.qualified("fs", "io/fs", "DirEntry")
	readDir := l.qualified("fs", "io/fs", "ReadDir")
	stmts = append(stmts,
		&ast.DeclStmt{Decl: &ast.GenDecl{Tok: token.VAR, Specs: []ast.Spec{&ast.ValueSpec{Names: []*ast.Ident{l.ident(resultName)}, Type: resultType}}}},
		&ast.DeclStmt{Decl: &ast.GenDecl{Tok: token.VAR, Specs: []ast.Spec{&ast.ValueSpec{Names: []*ast.Ident{l.ident(rawName)}, Type: &ast.ArrayType{Elt: fsDirEntry}}}}},
		&ast.DeclStmt{Decl: &ast.GenDecl{Tok: token.VAR, Specs: []ast.Spec{&ast.ValueSpec{Names: []*ast.Ident{l.ident(errName)}, Type: l.ident("error")}}}},
		&ast.AssignStmt{Lhs: []ast.Expr{l.ident(rawName), l.ident(errName)}, Tok: token.ASSIGN, Rhs: []ast.Expr{&ast.CallExpr{Fun: readDir, Args: []ast.Expr{root, pathExpr}}}},
	)
	errResult := &ast.CompositeLit{Type: resultType, Elts: []ast.Expr{&ast.KeyValueExpr{Key: l.ident("Err"), Value: l.ident(errName)}}}
	successResult := &ast.CompositeLit{Type: resultType, Elts: []ast.Expr{
		&ast.KeyValueExpr{Key: l.ident("Value"), Value: l.ident(valueName)},
		&ast.KeyValueExpr{Key: l.ident("Ok"), Value: l.ident("true")},
	}}
	indexName, entryName := l.nextTemp(), l.nextTemp()
	entryValue := &ast.CompositeLit{Type: entryType, Elts: []ast.Expr{
		&ast.KeyValueExpr{Key: l.ident("Name"), Value: &ast.CallExpr{Fun: &ast.SelectorExpr{X: l.ident(entryName), Sel: l.ident("Name")}}},
		&ast.KeyValueExpr{Key: l.ident("IsDir"), Value: &ast.CallExpr{Fun: &ast.SelectorExpr{X: l.ident(entryName), Sel: l.ident("IsDir")}}},
	}}
	successBody := []ast.Stmt{
		&ast.AssignStmt{Lhs: []ast.Expr{l.ident(valueName)}, Tok: token.DEFINE, Rhs: []ast.Expr{&ast.CallExpr{Fun: l.ident("make"), Args: []ast.Expr{valueType, &ast.CallExpr{Fun: l.ident("len"), Args: []ast.Expr{l.ident(rawName)}}}}}},
		&ast.RangeStmt{Key: l.ident(indexName), Value: l.ident(entryName), Tok: token.DEFINE, X: l.ident(rawName), Body: &ast.BlockStmt{List: []ast.Stmt{
			&ast.AssignStmt{Lhs: []ast.Expr{&ast.IndexExpr{X: l.ident(valueName), Index: l.ident(indexName)}}, Tok: token.ASSIGN, Rhs: []ast.Expr{entryValue}},
		}}},
		&ast.AssignStmt{Lhs: []ast.Expr{l.ident(resultName)}, Tok: token.ASSIGN, Rhs: []ast.Expr{successResult}},
	}
	stmts = append(stmts, &ast.IfStmt{
		Cond: &ast.BinaryExpr{X: l.ident(errName), Op: token.NEQ, Y: l.ident("nil")},
		Body: &ast.BlockStmt{List: []ast.Stmt{&ast.AssignStmt{Lhs: []ast.Expr{l.ident(resultName)}, Tok: token.ASSIGN, Rhs: []ast.Expr{errResult}}}},
		Else: &ast.BlockStmt{List: successBody},
	})
	return loweredExpr{stmts: stmts, expr: l.ident(resultName)}, nil
}

func (l *lowerer) lowerEmbeddedFSStat(expr air.Expr, stmts []ast.Stmt, root ast.Expr, pathExpr ast.Expr) (loweredExpr, error) {
	result, ok := l.typeInfo(expr.Type)
	if !ok || result.Kind != air.TypeResult || !validTypeID(l.program, result.Value) {
		return loweredExpr{}, fmt.Errorf("embedded stat has invalid Result type")
	}
	resultName, rawName, errName, valueName, sizeName, nameName := l.nextTemp(), l.nextTemp(), l.nextTemp(), l.nextTemp(), l.nextTemp(), l.nextTemp()
	resultType, err := l.goType(expr.Type)
	if err != nil {
		return loweredExpr{}, err
	}
	valueType, err := l.goType(result.Value)
	if err != nil {
		return loweredExpr{}, err
	}
	fileInfo := l.qualified("fs", "io/fs", "FileInfo")
	stat := l.qualified("fs", "io/fs", "Stat")
	valueInfo := l.program.Types[result.Value-1]
	var sizeTypeID air.TypeID
	for _, field := range valueInfo.Fields {
		if field.Name == "size" {
			sizeTypeID = field.Type
			break
		}
	}
	if !validTypeID(l.program, sizeTypeID) {
		return loweredExpr{}, fmt.Errorf("embedded stat FileInfo has no size field")
	}
	maybeInt, err := l.goType(sizeTypeID)
	if err != nil {
		return loweredExpr{}, err
	}
	stmts = append(stmts,
		&ast.DeclStmt{Decl: &ast.GenDecl{Tok: token.VAR, Specs: []ast.Spec{&ast.ValueSpec{Names: []*ast.Ident{l.ident(resultName)}, Type: resultType}}}},
		&ast.DeclStmt{Decl: &ast.GenDecl{Tok: token.VAR, Specs: []ast.Spec{&ast.ValueSpec{Names: []*ast.Ident{l.ident(rawName)}, Type: fileInfo}}}},
		&ast.DeclStmt{Decl: &ast.GenDecl{Tok: token.VAR, Specs: []ast.Spec{&ast.ValueSpec{Names: []*ast.Ident{l.ident(errName)}, Type: l.ident("error")}}}},
		&ast.AssignStmt{Lhs: []ast.Expr{l.ident(rawName), l.ident(errName)}, Tok: token.ASSIGN, Rhs: []ast.Expr{&ast.CallExpr{Fun: stat, Args: []ast.Expr{root, pathExpr}}}},
	)
	errResult := &ast.CompositeLit{Type: resultType, Elts: []ast.Expr{&ast.KeyValueExpr{Key: l.ident("Err"), Value: l.ident(errName)}}}
	isDirCall := func() ast.Expr {
		return &ast.CallExpr{Fun: &ast.SelectorExpr{X: l.ident(rawName), Sel: l.ident("IsDir")}}
	}
	successResult := &ast.CompositeLit{Type: resultType, Elts: []ast.Expr{
		&ast.KeyValueExpr{Key: l.ident("Value"), Value: l.ident(valueName)},
		&ast.KeyValueExpr{Key: l.ident("Ok"), Value: l.ident("true")},
	}}
	successBody := []ast.Stmt{
		&ast.DeclStmt{Decl: &ast.GenDecl{Tok: token.VAR, Specs: []ast.Spec{&ast.ValueSpec{Names: []*ast.Ident{l.ident(sizeName)}, Type: maybeInt}}}},
		&ast.AssignStmt{Lhs: []ast.Expr{l.ident(nameName)}, Tok: token.DEFINE, Rhs: []ast.Expr{&ast.CallExpr{Fun: &ast.SelectorExpr{X: l.ident(rawName), Sel: l.ident("Name")}}}},
		&ast.IfStmt{Cond: &ast.BinaryExpr{X: pathExpr, Op: token.EQL, Y: &ast.BasicLit{Kind: token.STRING, Value: `"."`}}, Body: &ast.BlockStmt{List: []ast.Stmt{
			&ast.AssignStmt{Lhs: []ast.Expr{l.ident(nameName)}, Tok: token.ASSIGN, Rhs: []ast.Expr{&ast.BasicLit{Kind: token.STRING, Value: `"."`}}},
		}}},
		&ast.IfStmt{Cond: &ast.UnaryExpr{Op: token.NOT, X: isDirCall()}, Body: &ast.BlockStmt{List: []ast.Stmt{
			&ast.AssignStmt{Lhs: []ast.Expr{l.ident(sizeName)}, Tok: token.ASSIGN, Rhs: []ast.Expr{&ast.CallExpr{Fun: l.runtimeQualified("Some"), Args: []ast.Expr{&ast.CallExpr{Fun: l.ident("int"), Args: []ast.Expr{&ast.CallExpr{Fun: &ast.SelectorExpr{X: l.ident(rawName), Sel: l.ident("Size")}}}}}}}},
		}}},
		&ast.AssignStmt{Lhs: []ast.Expr{l.ident(valueName)}, Tok: token.DEFINE, Rhs: []ast.Expr{&ast.CompositeLit{Type: valueType, Elts: []ast.Expr{
			&ast.KeyValueExpr{Key: l.ident("Name"), Value: l.ident(nameName)},
			&ast.KeyValueExpr{Key: l.ident("IsDir"), Value: isDirCall()},
			&ast.KeyValueExpr{Key: l.ident("Size"), Value: l.ident(sizeName)},
		}}}},
		&ast.AssignStmt{Lhs: []ast.Expr{l.ident(resultName)}, Tok: token.ASSIGN, Rhs: []ast.Expr{successResult}},
	}
	stmts = append(stmts, &ast.IfStmt{
		Cond: &ast.BinaryExpr{X: l.ident(errName), Op: token.NEQ, Y: l.ident("nil")},
		Body: &ast.BlockStmt{List: []ast.Stmt{&ast.AssignStmt{Lhs: []ast.Expr{l.ident(resultName)}, Tok: token.ASSIGN, Rhs: []ast.Expr{errResult}}}},
		Else: &ast.BlockStmt{List: successBody},
	})
	return loweredExpr{stmts: stmts, expr: l.ident(resultName)}, nil
}

func (l *lowerer) lowerGoValueErrorResultCall(expr air.Expr, stmts []ast.Stmt, call *ast.CallExpr, result air.TypeInfo) (loweredExpr, error) {
	if l.typeUsesUnexportedGoName(expr.Type) {
		helper := "ResultFromGo"
		if info, ok := l.typeInfo(expr.Type); ok && !l.isBuiltinErrorType(info.Error) {
			helper = "StringResultFromGo"
		}
		return loweredExpr{stmts: stmts, expr: &ast.CallExpr{
			Fun: l.runtimeQualified(helper), Args: []ast.Expr{call},
		}}, nil
	}
	resultTemp := l.nextTemp()
	valueTemp := l.nextTemp()
	errTemp := l.nextTemp()
	decls, err := l.declareTemp(expr.Type, resultTemp)
	if err != nil {
		return loweredExpr{}, err
	}
	// The temp must use the call site's instantiated value type; the callee's
	// declared type may be an uninstantiated type parameter.
	valueTypeID := result.Value
	if exprInfo, ok := l.typeInfo(expr.Type); ok && exprInfo.Kind == air.TypeResult && validTypeID(l.program, exprInfo.Value) {
		valueTypeID = exprInfo.Value
	}
	valueType, err := l.goType(valueTypeID)
	if err != nil {
		return loweredExpr{}, err
	}
	stmts = append(stmts, decls...)
	stmts = append(stmts, &ast.DeclStmt{Decl: &ast.GenDecl{Tok: token.VAR, Specs: []ast.Spec{&ast.ValueSpec{Names: []*ast.Ident{l.ident(valueTemp)}, Type: valueType}}}})
	stmts = append(stmts, &ast.DeclStmt{Decl: &ast.GenDecl{Tok: token.VAR, Specs: []ast.Spec{&ast.ValueSpec{Names: []*ast.Ident{l.ident(errTemp)}, Type: l.ident("error")}}}})
	stmts = append(stmts, &ast.AssignStmt{Lhs: []ast.Expr{l.ident(valueTemp), l.ident(errTemp)}, Tok: token.ASSIGN, Rhs: []ast.Expr{call}})
	resultType, err := l.goType(expr.Type)
	if err != nil {
		return loweredExpr{}, err
	}
	okLit := &ast.CompositeLit{Type: resultType, Elts: []ast.Expr{
		&ast.KeyValueExpr{Key: l.ident("Value"), Value: l.ident(valueTemp)},
		&ast.KeyValueExpr{Key: l.ident("Ok"), Value: l.ident("true")},
	}}
	errResult := ast.Expr(&ast.CallExpr{Fun: &ast.SelectorExpr{X: l.ident(errTemp), Sel: l.ident("Error")}})
	if exprInfo, ok := l.typeInfo(expr.Type); ok && exprInfo.Kind == air.TypeResult && l.isBuiltinErrorType(exprInfo.Error) {
		errResult = l.ident(errTemp)
	}
	errLit := &ast.CompositeLit{Type: resultType, Elts: []ast.Expr{
		&ast.KeyValueExpr{Key: l.ident("Err"), Value: errResult},
	}}
	stmts = append(stmts, &ast.IfStmt{
		Cond: &ast.BinaryExpr{X: l.ident(errTemp), Op: token.NEQ, Y: l.ident("nil")},
		Body: &ast.BlockStmt{List: []ast.Stmt{&ast.AssignStmt{Lhs: []ast.Expr{l.ident(resultTemp)}, Tok: token.ASSIGN, Rhs: []ast.Expr{errLit}}}},
		Else: &ast.BlockStmt{List: []ast.Stmt{&ast.AssignStmt{Lhs: []ast.Expr{l.ident(resultTemp)}, Tok: token.ASSIGN, Rhs: []ast.Expr{okLit}}}},
	})
	return loweredExpr{stmts: stmts, expr: l.ident(resultTemp)}, nil
}

func (l *lowerer) binaryToken(kind air.ExprKind) token.Token {
	switch kind {
	case air.ExprIntAdd, air.ExprFloatAdd, air.ExprStrConcat:
		return token.ADD
	case air.ExprIntSub, air.ExprFloatSub:
		return token.SUB
	case air.ExprIntMul, air.ExprFloatMul:
		return token.MUL
	case air.ExprIntDiv, air.ExprFloatDiv:
		return token.QUO
	case air.ExprIntMod:
		return token.REM
	case air.ExprIntBitAnd:
		return token.AND
	case air.ExprIntBitOr:
		return token.OR
	case air.ExprIntBitXor:
		return token.XOR
	case air.ExprIntShl:
		return token.SHL
	case air.ExprIntShr:
		return token.SHR
	case air.ExprEq:
		return token.EQL
	case air.ExprNotEq:
		return token.NEQ
	case air.ExprLt:
		return token.LSS
	case air.ExprLte:
		return token.LEQ
	case air.ExprGt:
		return token.GTR
	case air.ExprGte:
		return token.GEQ
	case air.ExprAnd:
		return token.LAND
	case air.ExprOr:
		return token.LOR
	default:
		return token.ILLEGAL
	}
}

func isComparisonKind(kind air.ExprKind) bool {
	switch kind {
	case air.ExprLt, air.ExprLte, air.ExprGt, air.ExprGte:
		return true
	default:
		return false
	}
}

func (l *lowerer) castEnumIntComparisonOperands(left *loweredExpr, leftTypeID air.TypeID, right *loweredExpr, rightTypeID air.TypeID) {
	leftInfo, leftOK := l.typeInfo(leftTypeID)
	rightInfo, rightOK := l.typeInfo(rightTypeID)
	if !leftOK || !rightOK {
		return
	}

	if leftInfo.Kind == air.TypeEnum && rightInfo.Kind == air.TypeInt {
		right.expr = castGoExprToType(right.expr, l.namedTypeExpr(leftInfo))
	}
	if leftInfo.Kind == air.TypeInt && rightInfo.Kind == air.TypeEnum {
		left.expr = castGoExprToType(left.expr, l.namedTypeExpr(rightInfo))
	}
}

func castGoExprToType(expr ast.Expr, typ ast.Expr) ast.Expr {
	return &ast.CallExpr{Fun: typ, Args: []ast.Expr{expr}}
}

func (l *lowerer) typeInfo(id air.TypeID) (air.TypeInfo, bool) {
	if id <= 0 || int(id) > len(l.program.Types) {
		return air.TypeInfo{}, false
	}
	return l.program.Types[id-1], true
}

func (l *lowerer) voidTypeExpr() ast.Expr {
	return &ast.StructType{Fields: &ast.FieldList{}}
}

func (l *lowerer) voidValueExpr() ast.Expr {
	return &ast.CompositeLit{Type: l.voidTypeExpr()}
}

func (l *lowerer) appendVoidValueEval(stmts []ast.Stmt, expr ast.Expr) []ast.Stmt {
	if isVoidExpr(expr) {
		return stmts
	}
	if _, ok := expr.(*ast.CallExpr); ok {
		return append(stmts, &ast.ExprStmt{X: expr})
	}
	return append(stmts, &ast.AssignStmt{Lhs: []ast.Expr{l.ident("_")}, Tok: token.ASSIGN, Rhs: []ast.Expr{expr}})
}

func (l *lowerer) materializeVoidValue(value loweredExpr) loweredExpr {
	value.stmts = l.appendVoidValueEval(value.stmts, value.expr)
	value.expr = l.voidValueExpr()
	return value
}

// zeroValueExpr returns Go's zero value for typeID, written for a position
// whose Go type is already fixed by its context: a function result or an
// assignment to a declared variable. There an untyped constant (0, "", false,
// nil) takes the context's type, so a named scalar such as time.Duration can
// use a bare 0. Where the expression's own type matters, for example a value
// bound with :=, use selfTypedZeroValueExpr instead.
//
// Every type kind must produce a valid expression: a composite literal T{} is
// only used for struct, array, slice and map types, nil for pointer,
// interface, function and channel types, and *new(T), which is the zero value
// of any Go type, for anything else.
func (l *lowerer) zeroValueExpr(typeID air.TypeID) (ast.Expr, error) {
	if l.isVoidType(typeID) {
		return l.voidValueExpr(), nil
	}
	if !validTypeID(l.program, typeID) {
		return l.ident("nil"), nil
	}
	info := l.program.Types[typeID-1]
	switch info.Kind {
	case air.TypeInt, air.TypeScalar, air.TypeByte, air.TypeRune, air.TypeEnum:
		return &ast.BasicLit{Kind: token.INT, Value: "0"}, nil
	case air.TypeFloat64:
		return &ast.BasicLit{Kind: token.FLOAT, Value: "0"}, nil
	case air.TypeBool:
		return l.ident("false"), nil
	case air.TypeStr:
		return &ast.BasicLit{Kind: token.STRING, Value: "\"\""}, nil
	case air.TypeAny, air.TypeFunction, air.TypeTraitObject, air.TypeReference, air.TypeMaybe, air.TypeEmbeddedFS,
		air.TypeChannel, air.TypeReceiver, air.TypeSender:
		return l.ident("nil"), nil
	case air.TypeForeignType:
		return l.foreignZeroValueExpr(typeID, info)
	case air.TypeStruct, air.TypeUnion, air.TypeTuple, air.TypeResult,
		air.TypeList, air.TypeSlice, air.TypeFixedArray, air.TypeMap:
		return l.compositeZeroValueExpr(typeID)
	default:
		// TypeParam, and any kind without a known literal form: a composite
		// literal T{} is illegal for a type parameter, while *new(T) is the
		// zero value of every Go type.
		return l.newZeroValueExpr(typeID)
	}
}

// foreignZeroValueExpr classifies a Go named type by the underlying shape the
// frontend recorded for it. A shape it does not recognise falls back to
// *new(T) rather than guessing a literal form.
func (l *lowerer) foreignZeroValueExpr(typeID air.TypeID, info air.TypeInfo) (ast.Expr, error) {
	switch {
	case info.ForeignPointer, info.ForeignInterface:
		return l.ident("nil"), nil
	case info.ForeignStruct:
		return l.compositeZeroValueExpr(typeID)
	case validTypeID(l.program, info.Key) && validTypeID(l.program, info.Value):
		// A named map type.
		return l.compositeZeroValueExpr(typeID)
	case validTypeID(l.program, info.Elem):
		// A named slice type.
		return l.compositeZeroValueExpr(typeID)
	case validTypeID(l.program, info.Value):
		// A named scalar, array or function type; Value is its underlying type.
		switch l.program.Types[info.Value-1].Kind {
		case air.TypeInt, air.TypeScalar, air.TypeByte, air.TypeRune, air.TypeFloat64, air.TypeBool, air.TypeStr:
			// An untyped constant converts to the named type in a typed context.
			return l.zeroValueExpr(info.Value)
		case air.TypeFunction:
			return l.ident("nil"), nil
		case air.TypeFixedArray:
			return l.compositeZeroValueExpr(typeID)
		}
	}
	return l.newZeroValueExpr(typeID)
}

// selfTypedZeroValueExpr returns Go's zero value for typeID as an expression
// whose own Go type is exactly that type, for positions with no fixed type
// context. The literal forms are kept where they already have the type (an
// untyped 0, "" or false defaults to int, string or bool, and T{} names T);
// any other type uses *new(T), since an untyped constant or nil there would
// take the wrong type, or none, when bound with :=.
func (l *lowerer) selfTypedZeroValueExpr(typeID air.TypeID) (ast.Expr, error) {
	zero, err := l.zeroValueExpr(typeID)
	if err != nil || !validTypeID(l.program, typeID) {
		return zero, err
	}
	switch l.program.Types[typeID-1].Kind {
	case air.TypeInt, air.TypeBool, air.TypeStr:
		return zero, nil
	}
	switch zero.(type) {
	case *ast.CompositeLit, *ast.StarExpr:
		return zero, nil
	}
	return l.newZeroValueExpr(typeID)
}

func (l *lowerer) compositeZeroValueExpr(typeID air.TypeID) (ast.Expr, error) {
	typ, err := l.goType(typeID)
	if err != nil {
		return nil, err
	}
	return &ast.CompositeLit{Type: typ}, nil
}

func (l *lowerer) newZeroValueExpr(typeID air.TypeID) (ast.Expr, error) {
	typ, err := l.goType(typeID)
	if err != nil {
		return nil, err
	}
	return &ast.StarExpr{X: &ast.CallExpr{Fun: l.ident("new"), Args: []ast.Expr{typ}}}, nil
}

func (l *lowerer) isMaybeType(typeID air.TypeID) bool {
	return validTypeID(l.program, typeID) && l.program.Types[typeID-1].Kind == air.TypeMaybe
}

func (l *lowerer) mapKeyValueTypes(mapTypeID air.TypeID) (air.TypeID, air.TypeID) {
	info, ok := l.typeInfoThroughReference(mapTypeID)
	if !ok {
		return air.NoType, air.NoType
	}
	if info.Kind != air.TypeMap && !(info.Kind == air.TypeForeignType && validTypeID(l.program, info.Key) && validTypeID(l.program, info.Value)) {
		return air.NoType, air.NoType
	}
	return info.Key, info.Value
}

// mapKeyArgType is the type lowerMapKeyArg lowers a key argument to.
func (l *lowerer) mapKeyArgType(mapTypeID air.TypeID, expr air.Expr) air.TypeID {
	if keyType, _ := l.mapKeyValueTypes(mapTypeID); keyType != air.NoType {
		return keyType
	}
	return expr.Type
}

func (l *lowerer) lowerMapKeyArg(fn air.Function, mapTypeID air.TypeID, expr air.Expr) (loweredExpr, error) {
	keyType, _ := l.mapKeyValueTypes(mapTypeID)
	var key loweredExpr
	var err error
	if keyType != air.NoType {
		key, err = l.lowerExprWithExpectedType(fn, expr, keyType)
	} else {
		key, err = l.lowerExpr(fn, expr)
	}
	if err != nil {
		return loweredExpr{}, err
	}
	if l.isVoidType(keyType) || isVoidExpr(key.expr) {
		key = l.materializeVoidValue(key)
	}
	return key, nil
}

func (l *lowerer) isReferenceType(typeID air.TypeID) bool {
	return validTypeID(l.program, typeID) && l.program.Types[typeID-1].Kind == air.TypeReference
}

func (l *lowerer) traitReference(typeID air.TypeID) (air.Trait, bool) {
	if !l.isReferenceType(typeID) {
		return air.Trait{}, false
	}
	elem := l.program.Types[typeID-1].Elem
	if !l.isTraitObjectType(elem) {
		return air.Trait{}, false
	}
	traitID := l.program.Types[elem-1].Trait
	if !validTraitID(l.program, traitID) {
		return air.Trait{}, false
	}
	return l.program.Traits[traitID], true
}

func (l *lowerer) referentType(typeID air.TypeID) (air.TypeID, bool) {
	if !l.isReferenceType(typeID) {
		return typeID, false
	}
	return l.program.Types[typeID-1].Elem, true
}

func (l *lowerer) valueThroughReference(typeID air.TypeID, value ast.Expr) ast.Expr {
	if l.isReferenceType(typeID) {
		return &ast.StarExpr{X: value}
	}
	return value
}

func (l *lowerer) typeInfoThroughReference(typeID air.TypeID) (air.TypeInfo, bool) {
	if referent, reference := l.referentType(typeID); reference {
		typeID = referent
	}
	if !validTypeID(l.program, typeID) {
		return air.TypeInfo{}, false
	}
	return l.program.Types[typeID-1], true
}

func (l *lowerer) isTraitObjectType(typeID air.TypeID) bool {
	return validTypeID(l.program, typeID) && l.program.Types[typeID-1].Kind == air.TypeTraitObject
}

func (l *lowerer) mutableTraitRefType(typeID air.TypeID) (ast.Expr, error) {
	if !l.isTraitObjectType(typeID) {
		return nil, fmt.Errorf("type %d is not a trait object", typeID)
	}
	return l.goType(typeID)
}

func (l *lowerer) goTypeInfoReturnFields(info air.TypeInfo) ([]*ast.Field, error) {
	return l.goReturnFields(info.Return)
}

func (l *lowerer) goSignatureReturnFields(_ air.Signature, typeID air.TypeID) ([]*ast.Field, error) {
	return l.goReturnFields(typeID)
}

func (l *lowerer) goReturnFields(typeID air.TypeID) ([]*ast.Field, error) {
	if typeID == air.NoType || l.isVoidType(typeID) {
		return nil, nil
	}
	if !validTypeID(l.program, typeID) {
		return nil, fmt.Errorf("invalid return type id %d", typeID)
	}
	info := l.program.Types[typeID-1]
	switch info.Kind {
	case air.TypeResult:
		if !l.resultUsesGoErrorABI(typeID) {
			typ, err := l.goType(typeID)
			if err != nil {
				return nil, err
			}
			return []*ast.Field{{Type: typ}}, nil
		}
		fields, err := l.abiValueFields(info.Value)
		if err != nil {
			return nil, err
		}
		return append(fields, &ast.Field{Type: l.ident("error")}), nil
	case air.TypeTuple:
		return l.abiValueFields(typeID)
	case air.TypeMaybe:
		if l.isVoidType(info.Elem) {
			return []*ast.Field{{Type: l.ident("bool")}}, nil
		}
		elemType, err := l.goType(info.Elem)
		if err != nil {
			return nil, err
		}
		return []*ast.Field{{Type: elemType}, {Type: l.ident("bool")}}, nil
	default:
		typ, err := l.goType(typeID)
		if err != nil {
			return nil, err
		}
		return []*ast.Field{{Type: typ}}, nil
	}
}

func (l *lowerer) usesABIResultReturn(typeID air.TypeID) bool {
	return !l.forceValueResultReturns && l.abiReturnShapeAvailable(typeID)
}

func (l *lowerer) abiReturnShapeAvailable(typeID air.TypeID) bool {
	if !validTypeID(l.program, typeID) {
		return false
	}
	info := l.program.Types[typeID-1]
	return (info.Kind == air.TypeResult && l.resultUsesGoErrorABI(typeID)) || info.Kind == air.TypeMaybe || info.Kind == air.TypeTuple
}

// abiSpreadTuple reports whether a value of typeID occupies one Go result per
// tuple element in ABI return position, returning those element types. This is
// the case for a tuple return and for the success value of a fallible tuple
// return (ADR 0077). The decision reads the declared type: a type parameter
// that is later instantiated with a tuple stays a single struct-valued result.
func (l *lowerer) abiSpreadTuple(typeID air.TypeID) ([]air.TypeID, bool) {
	return l.tupleElems(typeID)
}

// abiValueFields returns the Go result fields a success value of typeID
// contributes in ABI return position: none for Void, one per element for a
// tuple, and otherwise the value itself.
func (l *lowerer) abiValueFields(typeID air.TypeID) ([]*ast.Field, error) {
	if l.isVoidType(typeID) {
		return nil, nil
	}
	types := []air.TypeID{typeID}
	if elems, ok := l.abiSpreadTuple(typeID); ok {
		types = elems
	}
	fields := make([]*ast.Field, len(types))
	for i, elemID := range types {
		elem, err := l.goType(elemID)
		if err != nil {
			return nil, err
		}
		fields[i] = &ast.Field{Type: elem}
	}
	return fields, nil
}

// abiZeroValues returns the zero expressions for the results abiValueFields
// describes, used when a failing return leaves the success results unset.
func (l *lowerer) abiZeroValues(typeID air.TypeID) ([]ast.Expr, error) {
	if l.isVoidType(typeID) {
		return nil, nil
	}
	types := []air.TypeID{typeID}
	if elems, ok := l.abiSpreadTuple(typeID); ok {
		types = elems
	}
	zeros := make([]ast.Expr, len(types))
	for i, elemID := range types {
		zero, err := l.zeroValueExpr(elemID)
		if err != nil {
			return nil, err
		}
		zeros[i] = zero
	}
	return zeros, nil
}

// abiSpreadValue returns the Go results a success value of typeID contributes
// in ABI return position, reading a tuple's elements out of value. value must
// be cheap and free of side effects, because a tuple reads it once per
// element.
func (l *lowerer) abiSpreadValue(typeID air.TypeID, value ast.Expr) []ast.Expr {
	elems, ok := l.abiSpreadTuple(typeID)
	if !ok {
		return []ast.Expr{value}
	}
	results := make([]ast.Expr, len(elems))
	for i := range elems {
		results[i] = selectorExpr(value, air.TupleGoFieldName(i))
	}
	return results
}

// lowerABISuccessValue lowers the success value of an ABI return into its Go
// results. A tuple literal contributes its elements directly; any other tuple
// expression is evaluated once into a temp and read element by element.
func (l *lowerer) lowerABISuccessValue(fn air.Function, value air.Expr, typeID air.TypeID) ([]ast.Stmt, []ast.Expr, error) {
	if _, ok := l.abiSpreadTuple(typeID); ok && value.Kind == air.ExprMakeTuple && value.Type == typeID {
		return l.lowerTupleElements(fn, value)
	}
	lowered, err := l.lowerExprWithExpectedType(fn, value, typeID)
	if err != nil {
		return nil, nil, err
	}
	if _, ok := l.abiSpreadTuple(typeID); !ok {
		return lowered.stmts, []ast.Expr{lowered.expr}, nil
	}
	stmts, temp := l.bindTemp(lowered.stmts, lowered.expr)
	return stmts, l.abiSpreadValue(typeID, temp), nil
}

// bindTemp evaluates expr once into a fresh temp, unless it already is a plain
// identifier, and returns the expression to read it through.
func (l *lowerer) bindTemp(stmts []ast.Stmt, expr ast.Expr) ([]ast.Stmt, ast.Expr) {
	if ident, ok := expr.(*ast.Ident); ok {
		return stmts, ident
	}
	temp := l.nextTemp()
	stmts = append(stmts, &ast.AssignStmt{Lhs: []ast.Expr{l.ident(temp)}, Tok: token.DEFINE, Rhs: []ast.Expr{expr}})
	return stmts, l.ident(temp)
}

func (l *lowerer) isBuiltinErrorType(typeID air.TypeID) bool {
	if !validTypeID(l.program, typeID) {
		return false
	}
	info := l.program.Types[typeID-1]
	return info.Kind == air.TypeTraitObject && int(info.Trait) < len(l.program.Traits) && l.program.Traits[info.Trait].BuiltinError
}

func (l *lowerer) resultUsesGoErrorABI(typeID air.TypeID) bool {
	if !validTypeID(l.program, typeID) {
		return false
	}
	info := l.program.Types[typeID-1]
	return info.Kind == air.TypeResult && (l.resultErrorIsStr(typeID) || l.isBuiltinErrorType(info.Error))
}

func (l *lowerer) resultErrorIsStr(typeID air.TypeID) bool {
	if !validTypeID(l.program, typeID) {
		return false
	}
	info := l.program.Types[typeID-1]
	return info.Kind == air.TypeResult && validTypeID(l.program, info.Error) && l.program.Types[info.Error-1].Kind == air.TypeStr
}

func (l *lowerer) mutableParamUsesPointer(typeID air.TypeID) bool {
	if !validTypeID(l.program, typeID) || l.isVoidType(typeID) {
		return false
	}
	info := l.program.Types[typeID-1]
	switch info.Kind {
	case air.TypeReference:
		// The type already is the pointer-shaped handle; legacy mutable flags
		// must not add another layer (ADR 0057).
		return false
	case air.TypeMap, air.TypeChannel, air.TypeReceiver, air.TypeSender:
		return false
	case air.TypeForeignType:
		// Named Go map and slice types are descriptors like their unnamed
		// shapes: content mutation flows through the value without a pointer.
		if info.Key != air.NoType && info.Value != air.NoType {
			return false
		}
		if info.Elem != air.NoType {
			return false
		}
		return !info.ForeignPointer && !info.ForeignInterface
	default:
		return true
	}
}

func (l *lowerer) mutableParamType(typeID air.TypeID) (ast.Expr, error) {
	typ, err := l.goType(typeID)
	if err != nil {
		return nil, err
	}
	if !l.mutableParamUsesPointer(typeID) {
		return typ, nil
	}
	if l.isTraitObjectType(typeID) {
		return typ, nil
	}
	return &ast.StarExpr{X: typ}, nil
}

func (l *lowerer) goParamType(param air.Param) (ast.Expr, error) {
	return l.goType(param.Type)
}

func (l *lowerer) goFunctionParamType(_ air.Function, param air.Param) (ast.Expr, error) {
	if param.ABI == air.ABIParamDescriptorValue {
		return l.goType(l.program.Types[param.Type-1].Elem)
	}
	return l.goParamType(param)
}

func (l *lowerer) modulePathForType(typeID air.TypeID) string {
	if validTypeID(l.program, typeID) && l.typeModulePaths != nil {
		return l.typeModulePaths[typeID]
	}
	if validTypeID(l.program, typeID) && l.program.Types[typeID-1].ModulePath != "" {
		return l.program.Types[typeID-1].ModulePath
	}
	for _, module := range l.program.Modules {
		for _, moduleTypeID := range module.Types {
			if moduleTypeID == typeID {
				return module.Path
			}
		}
	}
	return ""
}

func goScalarTypeName(name string) string {
	switch name {
	case "Int8":
		return "int8"
	case "Int16":
		return "int16"
	case "Int32":
		return "int32"
	case "Int64":
		return "int64"
	case "Uint":
		return "uint"
	case "Uint8":
		return "uint8"
	case "Uint16":
		return "uint16"
	case "Uint32":
		return "uint32"
	case "Uint64":
		return "uint64"
	case "Uintptr":
		return "uintptr"
	case "Float32":
		return "float32"
	default:
		return name
	}
}

func (l *lowerer) goType(typeID air.TypeID) (ast.Expr, error) {
	if cached, ok := l.goTypeCache[typeID]; ok {
		return cached, nil
	}
	expr, err := l.buildGoType(typeID)
	if err != nil {
		return nil, err
	}
	if l.goTypeCache == nil {
		l.goTypeCache = map[air.TypeID]ast.Expr{}
	}
	l.goTypeCache[typeID] = expr
	return expr, nil
}

func (l *lowerer) buildGoType(typeID air.TypeID) (ast.Expr, error) {
	if !validTypeID(l.program, typeID) {
		return nil, fmt.Errorf("invalid type id %d", typeID)
	}
	info := l.program.Types[typeID-1]
	switch info.Kind {
	case air.TypeVoid:
		return l.voidTypeExpr(), nil
	case air.TypeInt:
		return l.ident("int"), nil
	case air.TypeScalar:
		return l.ident(goScalarTypeName(info.Name)), nil
	case air.TypeForeignType:
		if info.ForeignTarget != "go" {
			return nil, fmt.Errorf("unsupported foreign type target %q", info.ForeignTarget)
		}
		typ := l.qualified(info.ForeignQualifier, info.ForeignNamespace, info.ForeignSymbol)
		if len(info.GenericArgs) > 0 {
			args := make([]ast.Expr, 0, len(info.GenericArgs))
			for _, argID := range info.GenericArgs {
				arg, err := l.goType(argID)
				if err != nil {
					return nil, err
				}
				args = append(args, arg)
			}
			typ = &ast.IndexListExpr{X: typ, Indices: args}
		}
		if info.ForeignPointer {
			return &ast.StarExpr{X: typ}, nil
		}
		return typ, nil
	case air.TypeByte:
		return l.ident("byte"), nil
	case air.TypeRune:
		return l.ident("rune"), nil
	case air.TypeFloat64:
		return l.ident("float64"), nil
	case air.TypeBool:
		return l.ident("bool"), nil
	case air.TypeStr:
		return l.ident("string"), nil
	case air.TypeEmbeddedFS:
		return l.qualified("fs", "io/fs", "FS"), nil
	case air.TypeMaybe:
		elem, err := l.goType(info.Elem)
		if err != nil {
			return nil, err
		}
		return &ast.StarExpr{X: elem}, nil
	case air.TypeFunction:
		params := make([]*ast.Field, 0, len(info.Params))
		for i, paramTypeID := range info.Params {
			paramType, err := l.goType(paramTypeID)
			if err != nil {
				return nil, err
			}
			if info.Variadic && i == len(info.Params)-1 {
				paramType = &ast.Ellipsis{Elt: paramType}
			}
			params = append(params, &ast.Field{Type: paramType})
		}
		fnType := &ast.FuncType{Params: &ast.FieldList{List: params}}
		results, err := l.goTypeInfoReturnFields(info)
		if err != nil {
			return nil, err
		}
		if len(results) > 0 {
			fnType.Results = &ast.FieldList{List: results}
		}
		return fnType, nil
	case air.TypeResult:
		l.markRuntimeHelper("result")
		value, err := l.goType(info.Value)
		if err != nil {
			return nil, err
		}
		errType, err := l.goType(info.Error)
		if err != nil {
			return nil, err
		}
		return &ast.IndexListExpr{X: l.runtimeQualified("Result"), Indices: []ast.Expr{value, errType}}, nil
	case air.TypeTuple:
		// A tuple value is an anonymous struct with one exported field per
		// element, so the same tuple type is identical in every generated
		// package (ADR 0077).
		fields := make([]*ast.Field, len(info.Elems))
		for i, elemID := range info.Elems {
			elem, err := l.goType(elemID)
			if err != nil {
				return nil, err
			}
			fields[i] = &ast.Field{Names: []*ast.Ident{l.ident(air.TupleGoFieldName(i))}, Type: elem}
		}
		return &ast.StructType{Fields: &ast.FieldList{List: fields}}, nil
	case air.TypeList, air.TypeSlice:
		elem, err := l.goType(info.Elem)
		if err != nil {
			return nil, err
		}
		return &ast.ArrayType{Elt: elem}, nil
	case air.TypeFixedArray:
		elem, err := l.goType(info.Elem)
		if err != nil {
			return nil, err
		}
		return &ast.ArrayType{Len: l.ident(fmt.Sprintf("%d", info.Length)), Elt: elem}, nil
	case air.TypeChannel:
		elem, err := l.goType(info.Elem)
		if err != nil {
			return nil, err
		}
		return &ast.ChanType{Dir: ast.SEND | ast.RECV, Value: elem}, nil
	case air.TypeReceiver:
		elem, err := l.goType(info.Elem)
		if err != nil {
			return nil, err
		}
		return &ast.ChanType{Dir: ast.RECV, Value: elem}, nil
	case air.TypeSender:
		elem, err := l.goType(info.Elem)
		if err != nil {
			return nil, err
		}
		return &ast.ChanType{Dir: ast.SEND, Value: elem}, nil
	case air.TypeReference:
		if l.isTraitObjectType(info.Elem) {
			return l.goType(info.Elem)
		}
		elem, err := l.goType(info.Elem)
		if err != nil {
			return nil, err
		}
		return &ast.StarExpr{X: elem}, nil
	case air.TypeMap:
		key, err := l.goType(info.Key)
		if err != nil {
			return nil, err
		}
		value, err := l.goType(info.Value)
		if err != nil {
			return nil, err
		}
		return &ast.MapType{Key: key, Value: value}, nil
	case air.TypeParam:
		return l.ident(info.Name), nil
	case air.TypeStruct, air.TypeEnum:
		return l.namedTypeExpr(info), nil
	case air.TypeUnion:
		return l.namedTypeExpr(info), nil
	case air.TypeAny:
		return l.ident("any"), nil
	case air.TypeTraitObject:
		if l.isBuiltinErrorType(typeID) {
			return l.ident("error"), nil
		}
		return l.traitInterfaceTypeExpr(l.program.Traits[info.Trait]), nil
	default:
		return nil, fmt.Errorf("unsupported Go type kind %d", info.Kind)
	}
}

func (l *lowerer) isVoidType(typeID air.TypeID) bool {
	return validTypeID(l.program, typeID) && l.program.Types[typeID-1].Kind == air.TypeVoid
}

func (l *lowerer) typeKind(typeID air.TypeID) air.TypeKind {
	if !validTypeID(l.program, typeID) {
		return air.TypeVoid
	}
	return l.program.Types[typeID-1].Kind
}

func (l *lowerer) maybeElemIsVoid(typeID air.TypeID) bool {
	if !validTypeID(l.program, typeID) {
		return false
	}
	info := l.program.Types[typeID-1]
	return info.Kind == air.TypeMaybe && l.isVoidType(info.Elem)
}

func (l *lowerer) resultValueIsVoid(typeID air.TypeID) bool {
	if !validTypeID(l.program, typeID) {
		return false
	}
	info := l.program.Types[typeID-1]
	return info.Kind == air.TypeResult && l.isVoidType(info.Value)
}

func (l *lowerer) resultErrorIsVoid(typeID air.TypeID) bool {
	if !validTypeID(l.program, typeID) {
		return false
	}
	info := l.program.Types[typeID-1]
	return info.Kind == air.TypeResult && l.isVoidType(info.Error)
}

func (l *lowerer) lowerCallArgs(fn air.Function, rawArgs []air.Expr, params []air.Param) ([]ast.Expr, []ast.Stmt, []ast.Stmt, error) {
	var buf operandBuffer
	ops := buf.operands(len(rawArgs))
	writeback, err := l.lowerCallArgOperands(ops, fn, rawArgs, params, nil)
	if err != nil {
		return nil, nil, nil, err
	}
	stmts, err := l.sequenceOperands(ops)
	if err != nil {
		return nil, nil, nil, err
	}
	return operandExprs(ops), stmts, writeback, nil
}

// lowerCallArgOperands lowers call arguments into ops, one operand per
// argument, each adapted to its parameter in params. When declared is given,
// an argument is also adapted to the Go layout of its declared parameter type
// (see adaptLayout). The statements an adaptation emits belong to its
// argument, so they run in the argument's place in source order.
func (l *lowerer) lowerCallArgOperands(ops []operand, fn air.Function, rawArgs []air.Expr, params []air.Param, declared []air.Param) ([]ast.Stmt, error) {
	var writeback []ast.Stmt
	for i, arg := range rawArgs {
		var loweredArg loweredExpr
		var err error
		argType := arg.Type
		if i < len(params) && !l.isReferenceType(params[i].Type) {
			loweredArg, err = l.lowerExprWithExpectedType(fn, arg, params[i].Type)
			argType = params[i].Type
		} else {
			loweredArg, err = l.lowerExpr(fn, arg)
		}
		if err != nil {
			return nil, err
		}
		stmts := loweredArg.stmts
		argExpr := loweredArg.expr
		if i < len(params) && l.isVoidType(params[i].Type) {
			stmts = l.appendVoidValueEval(stmts, argExpr)
			argExpr = l.voidValueExpr()
		}
		if i < len(params) {
			adapted, setup, post, err := l.adaptCallArgWithStmts(fn, arg, argExpr, params[i])
			if err != nil {
				return nil, err
			}
			if adapted != argExpr {
				// The adapted expression has its own Go type.
				argType = air.NoType
				argExpr = adapted
			}
			stmts = append(stmts, setup...)
			writeback = append(writeback, post...)
		}
		if i < len(declared) {
			adapted := argExpr
			stmts, adapted, err = l.adaptLayout(stmts, argExpr, arg.Type, declared[i].Type, true)
			if err != nil {
				return nil, err
			}
			if adapted != argExpr {
				argType = air.NoType
				argExpr = adapted
			}
		}
		ops[i] = operand{stmts: stmts, expr: argExpr, typ: argType}
		if argExpr == loweredArg.expr {
			ops[i].source = &rawArgs[i]
		}
	}
	return writeback, nil
}

func (l *lowerer) lowerCallArgsMaterialized(fn air.Function, rawArgs []air.Expr, params []air.Param) ([]ast.Expr, []ast.Stmt, []ast.Stmt, error) {
	args := make([]ast.Expr, 0, len(rawArgs))
	var stmts []ast.Stmt
	var writeback []ast.Stmt
	for i, arg := range rawArgs {
		var param []air.Param
		if i < len(params) {
			param = params[i : i+1]
		}
		loweredArgs, setup, post, err := l.lowerCallArgs(fn, []air.Expr{arg}, param)
		if err != nil {
			return nil, nil, nil, err
		}
		stmts = append(stmts, setup...)
		var materialized ast.Expr
		stmts, materialized = l.materializeCallOperand(stmts, loweredArgs[0])
		args = append(args, materialized)
		writeback = append(writeback, post...)
	}
	return args, stmts, writeback, nil
}

func (l *lowerer) finishCallWithWriteback(typeID air.TypeID, stmts []ast.Stmt, call ast.Expr, writeback []ast.Stmt) (loweredExpr, error) {
	if len(writeback) == 0 {
		return loweredExpr{stmts: stmts, expr: call}, nil
	}
	if l.isVoidType(typeID) {
		stmts = append(stmts, &ast.ExprStmt{X: call})
		stmts = append(stmts, writeback...)
		return loweredExpr{stmts: stmts, expr: l.ident("nil")}, nil
	}
	resultTemp := l.nextTemp()
	resultType, err := l.goType(typeID)
	if err != nil {
		return loweredExpr{}, err
	}
	stmts = append(stmts,
		&ast.DeclStmt{Decl: &ast.GenDecl{Tok: token.VAR, Specs: []ast.Spec{&ast.ValueSpec{Names: []*ast.Ident{l.ident(resultTemp)}, Type: resultType}}}},
		&ast.AssignStmt{Lhs: []ast.Expr{l.ident(resultTemp)}, Tok: token.ASSIGN, Rhs: []ast.Expr{call}},
	)
	stmts = append(stmts, writeback...)
	return loweredExpr{stmts: stmts, expr: l.ident(resultTemp)}, nil
}

func (l *lowerer) lowerDiscardingFunctionCoercion(fn air.Function, expr air.Expr) (loweredExpr, error) {
	if expr.Target == nil {
		return loweredExpr{}, fmt.Errorf("discarding function coercion missing target")
	}
	target, err := l.lowerExpr(fn, *expr.Target)
	if err != nil {
		return loweredExpr{}, err
	}
	actualType, err := l.goType(expr.Target.Type)
	if err != nil {
		return loweredExpr{}, err
	}
	expectedTypeExpr, err := l.goType(expr.Type)
	if err != nil {
		return loweredExpr{}, err
	}
	expectedType, ok := expectedTypeExpr.(*ast.FuncType)
	if !ok {
		return loweredExpr{}, fmt.Errorf("discarding function coercion target type %d is not a function", expr.Type)
	}

	args := make([]ast.Expr, 0, len(expectedType.Params.List))
	params := make([]*ast.Field, 0, len(expectedType.Params.List))
	variadic := false
	for i, field := range expectedType.Params.List {
		name := fmt.Sprintf("arg%d", i)
		args = append(args, l.ident(name))
		params = append(params, &ast.Field{Names: []*ast.Ident{l.ident(name)}, Type: field.Type})
		if i == len(expectedType.Params.List)-1 {
			_, variadic = field.Type.(*ast.Ellipsis)
		}
	}
	original := l.ident("original")
	call := &ast.CallExpr{Fun: original, Args: args}
	if variadic {
		call.Ellipsis = token.Pos(1)
	}
	wrapper := &ast.FuncLit{
		Type: &ast.FuncType{Params: &ast.FieldList{List: params}},
		Body: &ast.BlockStmt{List: []ast.Stmt{&ast.ExprStmt{X: call}}},
	}
	adapter := &ast.FuncLit{
		Type: &ast.FuncType{
			Params:  &ast.FieldList{List: []*ast.Field{{Names: []*ast.Ident{original}, Type: actualType}}},
			Results: &ast.FieldList{List: []*ast.Field{{Type: expectedTypeExpr}}},
		},
		Body: &ast.BlockStmt{List: []ast.Stmt{&ast.ReturnStmt{Results: []ast.Expr{wrapper}}}},
	}
	return loweredExpr{stmts: target.stmts, expr: &ast.CallExpr{Fun: adapter, Args: []ast.Expr{target.expr}}}, nil
}

func (l *lowerer) adaptCallArgWithStmts(_ air.Function, arg air.Expr, argExpr ast.Expr, param air.Param) (ast.Expr, []ast.Stmt, []ast.Stmt, error) {
	if param.ABI == air.ABIParamDescriptorValue {
		return l.valueThroughReference(arg.Type, argExpr), nil, nil, nil
	}
	return argExpr, nil, nil, nil
}

func (l *lowerer) implRequiresPointerReceiver(implID air.ImplID) bool {
	if implID < 0 || int(implID) >= len(l.program.Impls) {
		return false
	}
	for _, methodID := range l.program.Impls[implID].Methods {
		if !validFunctionID(l.program, methodID) {
			continue
		}
		methodFn := l.program.Functions[methodID]
		if len(methodFn.Signature.Params) > 0 && l.isReferenceType(methodFn.Signature.Params[0].Type) {
			return true
		}
		if l.hasPromotedPointerReceiver(methodFn) {
			return true
		}
	}
	return false
}

func addressOfPlace(place ast.Expr) ast.Expr {
	if star, ok := place.(*ast.StarExpr); ok {
		return star.X
	}
	return &ast.UnaryExpr{Op: token.AND, X: place}
}

// lowerMutRef lowers one of AIR's explicit reference creation modes. Every
// Ard-owned TypeReference is represented by a direct Go pointer, including
// descriptor referents; copying a reference therefore copies only the handle.
func (l *lowerer) lowerMutRef(fn air.Function, expr air.Expr) (loweredExpr, error) {
	if expr.Target == nil {
		return loweredExpr{}, fmt.Errorf("mut ref missing operand")
	}
	payload := expr.ReferencePayload()
	if payload == nil {
		return loweredExpr{}, fmt.Errorf("mut ref is missing its payload")
	}
	target, err := l.lowerExpr(fn, *expr.Target)
	if err != nil {
		return loweredExpr{}, err
	}
	if l.isReferenceType(expr.Type) {
		reference := l.program.Types[expr.Type-1]
		if l.isTraitObjectType(reference.Elem) {
			return target, nil
		}
	}
	switch payload.Mode {
	case air.ExistingReference:
		return target, nil
	case air.AddressablePlace:
		return loweredExpr{stmts: target.stmts, expr: addressOfPlace(target.expr)}, nil
	case air.FreshValue:
		// Composite literals can be addressed directly. Every other expression
		// is evaluated once into escaping stable storage first.
		if _, isComposite := target.expr.(*ast.CompositeLit); isComposite {
			return loweredExpr{stmts: target.stmts, expr: &ast.UnaryExpr{Op: token.AND, X: target.expr}}, nil
		}
		tmp := l.nextTemp()
		stmts := append([]ast.Stmt{}, target.stmts...)
		stmts = append(stmts, &ast.AssignStmt{Lhs: []ast.Expr{l.ident(tmp)}, Tok: token.DEFINE, Rhs: []ast.Expr{target.expr}})
		return loweredExpr{stmts: stmts, expr: &ast.UnaryExpr{Op: token.AND, X: l.ident(tmp)}}, nil
	default:
		return loweredExpr{}, fmt.Errorf("mut ref has invalid mode %d", payload.Mode)
	}
}

func (l *lowerer) localValueExpr(fn air.Function, local air.LocalID) ast.Expr {
	name := ast.Expr(l.ident(l.localName(fn, local)))
	if l.foreignABIValueReferenceParam(fn, local) {
		return &ast.UnaryExpr{Op: token.AND, X: name}
	}
	if l.captureMode(fn, local) == air.CaptureSlot {
		return &ast.StarExpr{X: name}
	}
	if int(local) >= 0 && int(local) < len(fn.Locals) && l.isReferenceType(fn.Locals[local].Type) {
		// First-class references load their current handle. Only ExprDeref
		// reads the referent (ADR 0057).
		return name
	}
	if l.localIsPointerParam(fn, local) || l.isPromotedReceiverLocal(fn, local) {
		return &ast.StarExpr{X: name}
	}
	return name
}

// isPromotedReceiverLocal reports whether local is the `self` of a value
// method emitted with a pointer receiver; its Go name holds a pointer.
func (l *lowerer) isPromotedReceiverLocal(fn air.Function, local air.LocalID) bool {
	return local == 0 && l.hasPromotedPointerReceiver(fn)
}

func (l *lowerer) localAssignExpr(fn air.Function, local air.LocalID) ast.Expr {
	if l.captureMode(fn, local) == air.CaptureSlot {
		return &ast.StarExpr{X: l.ident(l.localName(fn, local))}
	}
	if int(local) >= 0 && int(local) < len(fn.Locals) && l.isReferenceType(fn.Locals[local].Type) {
		return l.ident(l.localName(fn, local))
	}
	return l.localValueExpr(fn, local)
}

func (l *lowerer) foreignABIValueReferenceParam(fn air.Function, local air.LocalID) bool {
	index := int(local)
	if index < 0 || index >= len(fn.Signature.Params) {
		return false
	}
	return fn.Signature.Params[index].ABI == air.ABIParamDescriptorValue
}

func (l *lowerer) captureMode(fn air.Function, local air.LocalID) air.CaptureMode {
	for _, capture := range fn.Captures {
		if capture.Local == local {
			return capture.Mode
		}
	}
	return air.CaptureValue
}

func (l *lowerer) localIsReference(fn air.Function, local air.LocalID) bool {
	idx := int(local)
	return idx >= 0 && idx < len(fn.Locals) && fn.Locals[idx].Reference
}

func (l *lowerer) localIsPointerParam(fn air.Function, local air.LocalID) bool {
	idx := int(local)
	if idx >= 0 && idx < len(fn.Locals) && l.isReferenceType(fn.Locals[idx].Type) {
		return false
	}
	if l.localIsReference(fn, local) {
		// Reference locals hold a Go pointer only when the referent's
		// representation requires one; descriptor-backed referents are
		// stored as their sharing value forms (ADR 0040).
		idx := int(local)
		if idx >= 0 && idx < len(fn.Locals) {
			return l.mutableParamUsesPointer(fn.Locals[idx].Type)
		}
		return true
	}
	if idx >= 0 && idx < len(fn.Signature.Params) {
		return false
	}
	for _, capture := range fn.Captures {
		if capture.Local == local {
			return capture.Mode == air.CaptureSlot
		}
	}
	return false
}

func (l *lowerer) runtimeQualified(name string) ast.Expr {
	return l.qualified("ard", l.runtimeImportPath(), name)
}

func (l *lowerer) runtimeImportPath() string {
	if l.runtimeImport == "" {
		l.runtimeImport = path.Join(l.generatedModulePath, "internal", "ard")
	}
	return l.runtimeImport
}

func (l *lowerer) qualified(alias string, importPath string, name string) ast.Expr {
	alias = l.registerImport(alias, importPath)
	return &ast.SelectorExpr{X: l.ident(alias), Sel: l.ident(name)}
}

func (l *lowerer) registerImport(alias string, importPath string) string {
	if alias == "" || importPath == "" {
		return alias
	}
	key := importAliasKey{alias: alias, path: importPath}
	if resolved, ok := l.resolvedImportAliases[key]; ok {
		return resolved
	}
	if l.currentImports == nil {
		l.currentImports = map[string]string{}
	}
	if l.resolvedImportAliases == nil {
		l.resolvedImportAliases = map[importAliasKey]string{}
	}
	if existing, ok := l.currentImports[alias]; ok && existing == importPath {
		return alias
	}
	chosen := alias
	for i := 1; ; i++ {
		if l.importAliasAvailable(chosen, importPath) {
			l.currentImports[chosen] = importPath
			l.resolvedImportAliases[key] = chosen
			if l.reservedGoIdentifiers != nil {
				l.reservedGoIdentifiers[chosen] = true
			}
			return chosen
		}
		chosen = fmt.Sprintf("%s_%d", alias, i)
	}
}

func (l *lowerer) importAliasAvailable(alias string, importPath string) bool {
	if existing, ok := l.currentImports[alias]; ok {
		return existing == importPath
	}
	if fixedPath, ok := generatedImportAliasPath(alias); ok && fixedPath != importPath {
		return false
	}
	if l.reservedGoIdentifiers == nil && l.program != nil {
		l.reservedGoIdentifiers = l.buildReservedGoIdentifiers()
	}
	if l.reservedGoIdentifiers[alias] && !l.aliasReservedForImport(alias, importPath) {
		return false
	}
	return !l.importAliasCollidesWithTopLevel(alias)
}

func (l *lowerer) aliasReservedForImport(alias string, importPath string) bool {
	return false
}

func (l *lowerer) importAliasCollidesWithTopLevel(alias string) bool {
	if l.program == nil {
		return false
	}
	if l.namePlan != nil {
		return l.namePlan.importAliasCollides(l.useModulePackages, l.currentModule, alias)
	}
	if !l.useModulePackages {
		return l.importAliasCollidesWithProgramTopLevel(alias)
	}
	if l.currentModule < 0 || int(l.currentModule) >= len(l.program.Modules) {
		return false
	}
	return l.importAliasCollidesWithModuleTopLevel(alias, l.currentModule)
}

func (l *lowerer) importAliasCollidesWithProgramTopLevel(alias string) bool {
	for _, typ := range l.program.Types {
		if l.typeTopLevelNameCollidesWithImportAlias(typ, alias) {
			return true
		}
	}
	for _, global := range l.program.Globals {
		if globalName(l.program, global) == alias {
			return true
		}
	}
	for _, fn := range l.program.Functions {
		if functionName(l.program, fn) == alias {
			return true
		}
	}
	for _, trait := range l.program.Traits {
		if l.traitInterfaceTypeName(trait) == alias {
			return true
		}
	}
	return false
}

func (l *lowerer) importAliasCollidesWithModuleTopLevel(alias string, moduleID air.ModuleID) bool {
	for _, typ := range l.typesForModule(moduleID, moduleID) {
		if l.typeTopLevelNameCollidesWithImportAlias(*typ, alias) {
			return true
		}
	}
	for _, globalID := range l.program.Modules[moduleID].Globals {
		if globalID >= 0 && int(globalID) < len(l.program.Globals) && globalName(l.program, l.program.Globals[globalID]) == alias {
			return true
		}
	}
	for _, functionID := range l.functionsForModule(moduleID) {
		if validFunctionID(l.program, functionID) && functionName(l.program, l.program.Functions[functionID]) == alias {
			return true
		}
	}
	for _, trait := range l.program.Traits {
		owner, ok := l.ownerModuleForTrait(trait.ID)
		if ok && owner == moduleID && l.traitInterfaceTypeName(trait) == alias {
			return true
		}
	}
	return false
}

func (l *lowerer) typeTopLevelNameCollidesWithImportAlias(typ air.TypeInfo, alias string) bool {
	if typeName(l.program, typ) == alias {
		return true
	}
	for _, variant := range typ.Variants {
		if enumVariantName(l.program, typ, variant) == alias {
			return true
		}
	}
	return false
}

func (l *lowerer) toStringExpr(typeID air.TypeID, expr ast.Expr) ast.Expr {
	if validTypeID(l.program, typeID) {
		switch l.program.Types[typeID-1].Kind {
		case air.TypeRune:
			return &ast.CallExpr{Fun: l.ident("string"), Args: []ast.Expr{expr}}
		case air.TypeFloat64:
			return &ast.CallExpr{Fun: l.runtimeQualified("FloatText"), Args: []ast.Expr{expr, intLit(64)}}
		case air.TypeScalar:
			if l.program.Types[typeID-1].Name == "Float32" {
				return &ast.CallExpr{Fun: l.runtimeQualified("FloatText"), Args: []ast.Expr{expr, intLit(32)}}
			}
		}
	}
	return &ast.CallExpr{Fun: l.qualified("fmt", "fmt", "Sprint"), Args: []ast.Expr{expr}}
}

func (l *lowerer) lowerUnionWrap(fn air.Function, expr air.Expr) (loweredExpr, error) {
	if expr.Target == nil {
		return loweredExpr{}, fmt.Errorf("union wrap missing target")
	}
	payload := expr.TagPayload()
	if payload == nil {
		return loweredExpr{}, fmt.Errorf("union wrap is missing its payload")
	}
	if !validTypeID(l.program, expr.Type) {
		return loweredExpr{}, fmt.Errorf("invalid union type id %d", expr.Type)
	}
	unionType := l.program.Types[expr.Type-1]
	if unionType.Kind != air.TypeUnion {
		return loweredExpr{}, fmt.Errorf("union wrap with non-union type %s", unionType.Name)
	}
	var matchedMember air.UnionMember
	foundMember := false
	for _, member := range unionType.Members {
		if member.Tag == payload.Tag {
			matchedMember = member
			foundMember = true
			break
		}
	}
	if !foundMember {
		return loweredExpr{}, fmt.Errorf("invalid union tag %d for %s", payload.Tag, unionType.Name)
	}
	var target loweredExpr
	var err error
	if matchedMember.Type != air.NoType {
		target, err = l.lowerExprWithExpectedType(fn, *expr.Target, matchedMember.Type)
	} else {
		target, err = l.lowerExpr(fn, *expr.Target)
	}
	if err != nil {
		return loweredExpr{}, err
	}
	fieldValue := target.expr
	if validTypeID(l.program, matchedMember.Type) && l.program.Types[matchedMember.Type-1].Kind == air.TypeVoid {
		target = l.materializeVoidValue(target)
		fieldValue = target.expr
	}
	return loweredExpr{stmts: target.stmts, expr: l.unionWrapValueExpr(unionType, matchedMember, fieldValue)}, nil
}

func (l *lowerer) lowerMaybeExpect(fn air.Function, expr air.Expr) (loweredExpr, error) {
	if expr.Target == nil {
		return loweredExpr{}, fmt.Errorf("maybe expect missing target")
	}
	if len(expr.Args) != 1 {
		return loweredExpr{}, fmt.Errorf("maybe expect expects one argument")
	}
	needValue := !l.isVoidType(expr.Type)
	var stmts []ast.Stmt
	var cond, someValue ast.Expr
	if m, ok, err := l.tryLowerMaybePair(fn, *expr.Target, needValue); err != nil {
		return loweredExpr{}, err
	} else if ok {
		stmts, cond, someValue = m.stmts, m.cond, m.value
	} else {
		target, err := l.lowerExpr(fn, *expr.Target)
		if err != nil {
			return loweredExpr{}, err
		}
		resultTemp := l.nextTemp()
		resultDecls, err := l.declareTemp(expr.Target.Type, resultTemp)
		if err != nil {
			return loweredExpr{}, err
		}
		resultExpr := l.ident(resultTemp)
		stmts = append(target.stmts, resultDecls...)
		stmts = append(stmts, &ast.AssignStmt{Lhs: []ast.Expr{resultExpr}, Tok: token.ASSIGN, Rhs: []ast.Expr{target.expr}})
		maybeTarget := l.valueThroughReference(expr.Target.Type, resultExpr)
		cond = l.maybeIsSomeExpr(maybeTarget)
		someValue = l.maybeValueExpr(maybeTarget)
	}
	message, err := l.lowerExpr(fn, expr.Args[0])
	if err != nil {
		return loweredExpr{}, err
	}
	// The target is evaluated before the branch; the message is evaluated only
	// when the value is absent (ADR 0079).
	panicBody := lazyOperandBody(message, &ast.ExprStmt{X: &ast.CallExpr{Fun: l.ident("panic"), Args: []ast.Expr{message.expr}}})
	if !needValue {
		stmts = append(stmts, &ast.IfStmt{
			Cond: cond,
			Body: &ast.BlockStmt{},
			Else: &ast.BlockStmt{List: panicBody},
		})
		return loweredExpr{stmts: stmts, expr: l.ident("nil")}, nil
	}
	temp := l.nextTemp()
	returnsReference := expr.MaybeCallPayload() != nil && expr.MaybeCallPayload().ReturnsReference
	decls, err := l.declareReferenceAwareTemp(expr.Type, temp, returnsReference)
	if err != nil {
		return loweredExpr{}, err
	}
	stmts = append(stmts, decls...)
	stmts = append(stmts, &ast.IfStmt{
		Cond: cond,
		Body: &ast.BlockStmt{List: []ast.Stmt{&ast.AssignStmt{Lhs: []ast.Expr{l.ident(temp)}, Tok: token.ASSIGN, Rhs: []ast.Expr{someValue}}}},
		Else: &ast.BlockStmt{List: panicBody},
	})
	return loweredExpr{stmts: stmts, expr: l.ident(temp)}, nil
}

func (l *lowerer) lowerMaybeIsNone(fn air.Function, expr air.Expr) (loweredExpr, error) {
	if expr.Target == nil {
		return loweredExpr{}, fmt.Errorf("maybe is_none missing target")
	}
	if m, ok, err := l.tryLowerMaybePair(fn, *expr.Target, false); err != nil {
		return loweredExpr{}, err
	} else if ok {
		return loweredExpr{stmts: m.stmts, expr: negateBoolExpr(m.cond)}, nil
	}
	target, err := l.lowerExpr(fn, *expr.Target)
	if err != nil {
		return loweredExpr{}, err
	}
	return loweredExpr{stmts: target.stmts, expr: l.maybeIsNoneExpr(l.valueThroughReference(expr.Target.Type, target.expr))}, nil
}

func (l *lowerer) lowerMaybeIsSome(fn air.Function, expr air.Expr) (loweredExpr, error) {
	if expr.Target == nil {
		return loweredExpr{}, fmt.Errorf("maybe is_some missing target")
	}
	if m, ok, err := l.tryLowerMaybePair(fn, *expr.Target, false); err != nil {
		return loweredExpr{}, err
	} else if ok {
		return loweredExpr{stmts: m.stmts, expr: m.cond}, nil
	}
	target, err := l.lowerExpr(fn, *expr.Target)
	if err != nil {
		return loweredExpr{}, err
	}
	return loweredExpr{stmts: target.stmts, expr: l.maybeIsSomeExpr(l.valueThroughReference(expr.Target.Type, target.expr))}, nil
}

func (l *lowerer) lowerMaybeOr(fn air.Function, expr air.Expr) (loweredExpr, error) {
	if expr.Target == nil || len(expr.Args) != 1 {
		return loweredExpr{}, fmt.Errorf("maybe or expects target and one arg")
	}
	needValue := !l.isVoidType(expr.Type)
	var stmts []ast.Stmt
	var cond, someValue ast.Expr
	if m, ok, err := l.tryLowerMaybePair(fn, *expr.Target, needValue); err != nil {
		return loweredExpr{}, err
	} else if ok {
		stmts, cond, someValue = m.stmts, m.cond, m.value
	} else {
		target, err := l.lowerExpr(fn, *expr.Target)
		if err != nil {
			return loweredExpr{}, err
		}
		targetTemp := l.nextTemp()
		targetDecls, err := l.declareTemp(expr.Target.Type, targetTemp)
		if err != nil {
			return loweredExpr{}, err
		}
		targetExpr := l.ident(targetTemp)
		stmts = append(target.stmts, targetDecls...)
		stmts = append(stmts, &ast.AssignStmt{Lhs: []ast.Expr{targetExpr}, Tok: token.ASSIGN, Rhs: []ast.Expr{target.expr}})
		maybeTarget := l.valueThroughReference(expr.Target.Type, targetExpr)
		cond = l.maybeIsSomeExpr(maybeTarget)
		someValue = l.maybeValueExpr(maybeTarget)
	}
	defaultValue, err := l.lowerExprWithExpectedType(fn, expr.Args[0], expr.Type)
	if err != nil {
		return loweredExpr{}, err
	}
	resultTemp := l.nextTemp()
	returnsReference := expr.MaybeCallPayload() != nil && expr.MaybeCallPayload().ReturnsReference
	resultDecls, err := l.declareReferenceAwareTemp(expr.Type, resultTemp, returnsReference)
	if err != nil {
		return loweredExpr{}, err
	}
	resultExpr := l.ident(resultTemp)
	// The target is evaluated before the branch; the default is evaluated only
	// when the value is absent (ADR 0079).
	if l.isVoidType(expr.Type) || isVoidExpr(defaultValue.expr) {
		defaultValue = l.materializeVoidValue(defaultValue)
	}
	defaultBody := lazyOperandBody(defaultValue, &ast.AssignStmt{Lhs: []ast.Expr{resultExpr}, Tok: token.ASSIGN, Rhs: []ast.Expr{defaultValue.expr}})
	stmts = append(stmts, resultDecls...)
	someBody := []ast.Stmt{}
	if needValue {
		someBody = []ast.Stmt{&ast.AssignStmt{Lhs: []ast.Expr{resultExpr}, Tok: token.ASSIGN, Rhs: []ast.Expr{someValue}}}
	} else if someValue != nil {
		someBody = l.appendVoidValueEval(someBody, someValue)
	}
	stmts = append(stmts, &ast.IfStmt{
		Cond: cond,
		Body: &ast.BlockStmt{List: someBody},
		Else: &ast.BlockStmt{List: defaultBody},
	})
	return loweredExpr{stmts: stmts, expr: resultExpr}, nil
}

func (l *lowerer) lowerResultOr(fn air.Function, expr air.Expr) (loweredExpr, error) {
	if expr.Target == nil || len(expr.Args) != 1 {
		return loweredExpr{}, fmt.Errorf("result or expects target and one arg")
	}
	needValue := !l.isVoidType(expr.Type)
	var stmts []ast.Stmt
	var okCond, okValue ast.Expr
	if r, ok, err := l.tryLowerResultPair(fn, *expr.Target, needValue, false); err != nil {
		return loweredExpr{}, err
	} else if ok {
		stmts, okCond, okValue = r.stmts, r.okCond, r.value
	} else {
		target, err := l.lowerExpr(fn, *expr.Target)
		if err != nil {
			return loweredExpr{}, err
		}
		targetTemp := l.nextTemp()
		targetDecls, err := l.declareTemp(expr.Target.Type, targetTemp)
		if err != nil {
			return loweredExpr{}, err
		}
		targetExpr := l.ident(targetTemp)
		stmts = append(target.stmts, targetDecls...)
		stmts = append(stmts, &ast.AssignStmt{Lhs: []ast.Expr{targetExpr}, Tok: token.ASSIGN, Rhs: []ast.Expr{target.expr}})
		okCond = &ast.SelectorExpr{X: targetExpr, Sel: l.ident("Ok")}
		okValue = &ast.SelectorExpr{X: targetExpr, Sel: l.ident("Value")}
	}
	defaultValue, err := l.lowerExprWithExpectedType(fn, expr.Args[0], expr.Type)
	if err != nil {
		return loweredExpr{}, err
	}
	resultTemp := l.nextTemp()
	resultDecls, err := l.declareTemp(expr.Type, resultTemp)
	if err != nil {
		return loweredExpr{}, err
	}
	resultExpr := l.ident(resultTemp)
	// The target is evaluated before the branch; the default is evaluated only
	// when the value is absent (ADR 0079).
	if l.isVoidType(expr.Type) || isVoidExpr(defaultValue.expr) {
		defaultValue = l.materializeVoidValue(defaultValue)
	}
	defaultBody := lazyOperandBody(defaultValue, &ast.AssignStmt{Lhs: []ast.Expr{resultExpr}, Tok: token.ASSIGN, Rhs: []ast.Expr{defaultValue.expr}})
	okBody := []ast.Stmt{}
	if needValue {
		okBody = []ast.Stmt{&ast.AssignStmt{Lhs: []ast.Expr{resultExpr}, Tok: token.ASSIGN, Rhs: []ast.Expr{okValue}}}
	} else if okValue != nil {
		okBody = l.appendVoidValueEval(okBody, okValue)
	}
	stmts = append(stmts, resultDecls...)
	stmts = append(stmts, &ast.IfStmt{
		Cond: okCond,
		Body: &ast.BlockStmt{List: okBody},
		Else: &ast.BlockStmt{List: defaultBody},
	})
	return loweredExpr{stmts: stmts, expr: resultExpr}, nil
}

func (l *lowerer) lowerMaybeSet(fn air.Function, expr air.Expr) (loweredExpr, error) {
	if expr.Target == nil || len(expr.Args) != 1 {
		return loweredExpr{}, fmt.Errorf("maybe set expects target and one arg")
	}
	if !validTypeID(l.program, expr.Target.Type) {
		return loweredExpr{}, fmt.Errorf("maybe set target type is invalid")
	}
	maybeType := expr.Target.Type
	if referent, reference := l.referentType(maybeType); reference {
		maybeType = referent
	}
	maybeInfo := l.program.Types[maybeType-1]
	if maybeInfo.Kind != air.TypeMaybe {
		return loweredExpr{}, fmt.Errorf("maybe set target is not Maybe")
	}
	target, err := l.lowerMutationTarget(fn, expr.Target, "maybe set")
	if err != nil {
		return loweredExpr{}, err
	}
	value, err := l.lowerExprWithExpectedType(fn, expr.Args[0], maybeInfo.Elem)
	if err != nil {
		return loweredExpr{}, err
	}
	if l.isVoidType(maybeInfo.Elem) || isVoidExpr(value.expr) {
		value = l.materializeVoidValue(value)
	}
	ops := [2]operand{target, valueOperand(value, maybeInfo.Elem)}
	stmts, err := l.sequenceOperands(ops[:])
	if err != nil {
		return loweredExpr{}, err
	}
	some, err := l.maybeSomeExpr(maybeType, ops[1].expr)
	if err != nil {
		return loweredExpr{}, err
	}
	stmts = append(stmts, &ast.AssignStmt{Lhs: []ast.Expr{ops[0].expr}, Tok: token.ASSIGN, Rhs: []ast.Expr{some}})
	return loweredExpr{stmts: stmts, expr: l.voidValueExpr()}, nil
}

func (l *lowerer) lowerMaybeClear(fn air.Function, expr air.Expr) (loweredExpr, error) {
	if expr.Target == nil || len(expr.Args) != 0 {
		return loweredExpr{}, fmt.Errorf("maybe clear expects target and no args")
	}
	if !validTypeID(l.program, expr.Target.Type) {
		return loweredExpr{}, fmt.Errorf("maybe clear target type is invalid")
	}
	maybeType := expr.Target.Type
	if referent, reference := l.referentType(maybeType); reference {
		maybeType = referent
	}
	maybeInfo := l.program.Types[maybeType-1]
	if maybeInfo.Kind != air.TypeMaybe {
		return loweredExpr{}, fmt.Errorf("maybe clear target is not Maybe")
	}
	target, err := l.lowerMutationTarget(fn, expr.Target, "maybe clear")
	if err != nil {
		return loweredExpr{}, err
	}
	none, err := l.maybeNoneExpr(maybeType)
	if err != nil {
		return loweredExpr{}, err
	}
	stmts := append([]ast.Stmt{}, target.stmts...)
	stmts = append(stmts, &ast.AssignStmt{Lhs: []ast.Expr{target.expr}, Tok: token.ASSIGN, Rhs: []ast.Expr{none}})
	return loweredExpr{stmts: stmts, expr: l.voidValueExpr()}, nil
}

// callbackValueCall returns a callback call as one value. A callback whose
// function type returns ABI results (a Result, a Maybe, or a tuple) is packed
// into its value representation; the statements that do so are returned for
// the caller to place before it reads the value.
func (l *lowerer) callbackValueCall(callbackType air.TypeID, call *ast.CallExpr) ([]ast.Stmt, ast.Expr, error) {
	cbInfo, ok := l.functionTypeInfo(callbackType)
	if !ok || !l.usesABIResultReturn(cbInfo.Return) {
		return nil, call, nil
	}
	packed, err := l.packABICallResult(cbInfo.Return, cbInfo.Return, nil, call)
	if err != nil {
		return nil, nil, err
	}
	return packed.stmts, packed.expr, nil
}

func (l *lowerer) lowerMaybeMap(fn air.Function, expr air.Expr) (loweredExpr, error) {
	if expr.Target == nil || len(expr.Args) != 1 {
		return loweredExpr{}, fmt.Errorf("maybe map expects target and callback")
	}
	target, err := l.lowerExpr(fn, *expr.Target)
	if err != nil {
		return loweredExpr{}, err
	}
	callback, err := l.lowerExpr(fn, expr.Args[0])
	if err != nil {
		return loweredExpr{}, err
	}
	resultTemp := l.nextTemp()
	resultDecls, err := l.declareTemp(expr.Type, resultTemp)
	if err != nil {
		return loweredExpr{}, err
	}
	targetTemp := l.nextTemp()
	targetDecls, err := l.declareTemp(expr.Target.Type, targetTemp)
	if err != nil {
		return loweredExpr{}, err
	}
	resultExpr := l.ident(resultTemp)
	targetExpr := l.ident(targetTemp)
	stmts, err := l.sequenceOperandPair(&target, expr.Target, &callback, expr.Args[0].Type)
	if err != nil {
		return loweredExpr{}, err
	}
	stmts = append(stmts, targetDecls...)
	stmts = append(stmts, &ast.AssignStmt{Lhs: []ast.Expr{targetExpr}, Tok: token.ASSIGN, Rhs: []ast.Expr{target.expr}})
	stmts = l.evaluateBranchCallee(stmts, &callback, expr.Args[0])
	stmts = append(stmts, resultDecls...)
	maybeTarget := l.valueThroughReference(expr.Target.Type, targetExpr)
	call := &ast.CallExpr{Fun: callback.expr, Args: []ast.Expr{l.maybeValueExpr(maybeTarget)}}
	someBody, valueExpr, err := l.callbackValueCall(expr.Args[0].Type, call)
	if err != nil {
		return loweredExpr{}, err
	}
	if l.maybeElemIsVoid(expr.Type) || isVoidExpr(call) {
		valueExpr = l.voidValueExpr()
		someBody = l.appendVoidValueEval(someBody, call)
	}
	someExpr, err := l.maybeSomeExpr(expr.Type, valueExpr)
	if err != nil {
		return loweredExpr{}, err
	}
	someBody = append(someBody, &ast.AssignStmt{Lhs: []ast.Expr{resultExpr}, Tok: token.ASSIGN, Rhs: []ast.Expr{someExpr}})
	noneExpr, err := l.maybeNoneExpr(expr.Type)
	if err != nil {
		return loweredExpr{}, err
	}
	stmts = append(stmts, &ast.IfStmt{
		Cond: l.maybeIsSomeExpr(maybeTarget),
		Body: &ast.BlockStmt{List: someBody},
		Else: &ast.BlockStmt{List: []ast.Stmt{
			&ast.AssignStmt{Lhs: []ast.Expr{resultExpr}, Tok: token.ASSIGN, Rhs: []ast.Expr{noneExpr}},
		}},
	})
	return loweredExpr{stmts: stmts, expr: resultExpr}, nil
}

func (l *lowerer) lowerMaybeAndThen(fn air.Function, expr air.Expr) (loweredExpr, error) {
	if expr.Target == nil || len(expr.Args) != 1 {
		return loweredExpr{}, fmt.Errorf("maybe and_then expects target and callback")
	}
	target, err := l.lowerExpr(fn, *expr.Target)
	if err != nil {
		return loweredExpr{}, err
	}
	callback, err := l.lowerExpr(fn, expr.Args[0])
	if err != nil {
		return loweredExpr{}, err
	}
	resultTemp := l.nextTemp()
	resultDecls, err := l.declareTemp(expr.Type, resultTemp)
	if err != nil {
		return loweredExpr{}, err
	}
	targetTemp := l.nextTemp()
	targetDecls, err := l.declareTemp(expr.Target.Type, targetTemp)
	if err != nil {
		return loweredExpr{}, err
	}
	resultExpr := l.ident(resultTemp)
	targetExpr := l.ident(targetTemp)
	stmts, err := l.sequenceOperandPair(&target, expr.Target, &callback, expr.Args[0].Type)
	if err != nil {
		return loweredExpr{}, err
	}
	stmts = append(stmts, targetDecls...)
	stmts = append(stmts, &ast.AssignStmt{Lhs: []ast.Expr{targetExpr}, Tok: token.ASSIGN, Rhs: []ast.Expr{target.expr}})
	stmts = l.evaluateBranchCallee(stmts, &callback, expr.Args[0])
	stmts = append(stmts, resultDecls...)
	maybeTarget := l.valueThroughReference(expr.Target.Type, targetExpr)
	call := &ast.CallExpr{Fun: callback.expr, Args: []ast.Expr{l.maybeValueExpr(maybeTarget)}}
	callExpr := ast.Expr(call)
	callStmts := []ast.Stmt{}
	if cbInfo, ok := l.functionTypeInfo(expr.Args[0].Type); ok && l.usesABIResultReturn(cbInfo.Return) {
		packed, err := l.packABICallResult(expr.Type, cbInfo.Return, nil, call)
		if err != nil {
			return loweredExpr{}, err
		}
		callStmts = packed.stmts
		callExpr = packed.expr
	}
	noneExpr, err := l.maybeNoneExpr(expr.Type)
	if err != nil {
		return loweredExpr{}, err
	}
	stmts = append(stmts, &ast.IfStmt{
		Cond: l.maybeIsSomeExpr(maybeTarget),
		Body: &ast.BlockStmt{List: append(callStmts, &ast.AssignStmt{Lhs: []ast.Expr{resultExpr}, Tok: token.ASSIGN, Rhs: []ast.Expr{callExpr}})},
		Else: &ast.BlockStmt{List: []ast.Stmt{&ast.AssignStmt{Lhs: []ast.Expr{resultExpr}, Tok: token.ASSIGN, Rhs: []ast.Expr{noneExpr}}}},
	})
	return loweredExpr{stmts: stmts, expr: resultExpr}, nil
}

func (l *lowerer) lowerResultIsOk(fn air.Function, expr air.Expr) (loweredExpr, error) {
	if expr.Target == nil {
		return loweredExpr{}, fmt.Errorf("result is_ok missing target")
	}
	if r, ok, err := l.tryLowerResultPair(fn, *expr.Target, false, false); err != nil {
		return loweredExpr{}, err
	} else if ok {
		return loweredExpr{stmts: r.stmts, expr: r.okCond}, nil
	}
	target, err := l.lowerExpr(fn, *expr.Target)
	if err != nil {
		return loweredExpr{}, err
	}
	return loweredExpr{stmts: target.stmts, expr: &ast.SelectorExpr{X: target.expr, Sel: l.ident("Ok")}}, nil
}

func (l *lowerer) lowerResultIsErr(fn air.Function, expr air.Expr) (loweredExpr, error) {
	if expr.Target == nil {
		return loweredExpr{}, fmt.Errorf("result is_err missing target")
	}
	if r, ok, err := l.tryLowerResultPair(fn, *expr.Target, false, false); err != nil {
		return loweredExpr{}, err
	} else if ok {
		return loweredExpr{stmts: r.stmts, expr: negateBoolExpr(r.okCond)}, nil
	}
	target, err := l.lowerExpr(fn, *expr.Target)
	if err != nil {
		return loweredExpr{}, err
	}
	return loweredExpr{stmts: target.stmts, expr: &ast.UnaryExpr{Op: token.NOT, X: &ast.SelectorExpr{X: target.expr, Sel: l.ident("Ok")}}}, nil
}

func (l *lowerer) lowerResultMap(fn air.Function, expr air.Expr) (loweredExpr, error) {
	if expr.Target == nil || len(expr.Args) != 1 {
		return loweredExpr{}, fmt.Errorf("result map expects target and callback")
	}
	target, err := l.lowerExpr(fn, *expr.Target)
	if err != nil {
		return loweredExpr{}, err
	}
	callback, err := l.lowerExpr(fn, expr.Args[0])
	if err != nil {
		return loweredExpr{}, err
	}
	resultTemp := l.nextTemp()
	resultDecls, err := l.declareTemp(expr.Type, resultTemp)
	if err != nil {
		return loweredExpr{}, err
	}
	targetTemp := l.nextTemp()
	targetDecls, err := l.declareTemp(expr.Target.Type, targetTemp)
	if err != nil {
		return loweredExpr{}, err
	}
	resultExpr := l.ident(resultTemp)
	targetExpr := l.ident(targetTemp)
	stmts, err := l.sequenceOperandPair(&target, expr.Target, &callback, expr.Args[0].Type)
	if err != nil {
		return loweredExpr{}, err
	}
	stmts = append(stmts, targetDecls...)
	stmts = append(stmts, &ast.AssignStmt{Lhs: []ast.Expr{targetExpr}, Tok: token.ASSIGN, Rhs: []ast.Expr{target.expr}})
	stmts = l.evaluateBranchCallee(stmts, &callback, expr.Args[0])
	stmts = append(stmts, resultDecls...)
	resultType, err := l.goType(expr.Type)
	if err != nil {
		return loweredExpr{}, err
	}
	call := &ast.CallExpr{Fun: callback.expr, Args: []ast.Expr{&ast.SelectorExpr{X: targetExpr, Sel: l.ident("Value")}}}
	okBody, valueExpr, err := l.callbackValueCall(expr.Args[0].Type, call)
	if err != nil {
		return loweredExpr{}, err
	}
	if l.resultValueIsVoid(expr.Type) || isVoidExpr(call) {
		valueExpr = l.voidValueExpr()
		okBody = l.appendVoidValueEval(okBody, call)
	}
	okBody = append(okBody, &ast.AssignStmt{
		Lhs: []ast.Expr{resultExpr},
		Tok: token.ASSIGN,
		Rhs: []ast.Expr{&ast.CompositeLit{Type: resultType, Elts: []ast.Expr{
			&ast.KeyValueExpr{Key: l.ident("Value"), Value: valueExpr},
			&ast.KeyValueExpr{Key: l.ident("Ok"), Value: l.ident("true")},
		}}},
	})
	stmts = append(stmts, &ast.IfStmt{
		Cond: &ast.SelectorExpr{X: targetExpr, Sel: l.ident("Ok")},
		Body: &ast.BlockStmt{List: okBody},
		Else: &ast.BlockStmt{List: []ast.Stmt{
			&ast.AssignStmt{
				Lhs: []ast.Expr{resultExpr},
				Tok: token.ASSIGN,
				Rhs: []ast.Expr{&ast.CompositeLit{Type: resultType, Elts: []ast.Expr{
					&ast.KeyValueExpr{Key: l.ident("Err"), Value: &ast.SelectorExpr{X: targetExpr, Sel: l.ident("Err")}},
				}}},
			},
		}},
	})
	return loweredExpr{stmts: stmts, expr: resultExpr}, nil
}

func (l *lowerer) lowerResultMapErr(fn air.Function, expr air.Expr) (loweredExpr, error) {
	if expr.Target == nil || len(expr.Args) != 1 {
		return loweredExpr{}, fmt.Errorf("result map_err expects target and callback")
	}
	target, err := l.lowerExpr(fn, *expr.Target)
	if err != nil {
		return loweredExpr{}, err
	}
	callback, err := l.lowerExpr(fn, expr.Args[0])
	if err != nil {
		return loweredExpr{}, err
	}
	resultTemp := l.nextTemp()
	resultDecls, err := l.declareTemp(expr.Type, resultTemp)
	if err != nil {
		return loweredExpr{}, err
	}
	targetTemp := l.nextTemp()
	targetDecls, err := l.declareTemp(expr.Target.Type, targetTemp)
	if err != nil {
		return loweredExpr{}, err
	}
	resultExpr := l.ident(resultTemp)
	targetExpr := l.ident(targetTemp)
	stmts, err := l.sequenceOperandPair(&target, expr.Target, &callback, expr.Args[0].Type)
	if err != nil {
		return loweredExpr{}, err
	}
	stmts = append(stmts, targetDecls...)
	stmts = append(stmts, &ast.AssignStmt{Lhs: []ast.Expr{targetExpr}, Tok: token.ASSIGN, Rhs: []ast.Expr{target.expr}})
	stmts = l.evaluateBranchCallee(stmts, &callback, expr.Args[0])
	stmts = append(stmts, resultDecls...)
	resultType, err := l.goType(expr.Type)
	if err != nil {
		return loweredExpr{}, err
	}
	call := &ast.CallExpr{Fun: callback.expr, Args: []ast.Expr{&ast.SelectorExpr{X: targetExpr, Sel: l.ident("Err")}}}
	errBody, errExpr, err := l.callbackValueCall(expr.Args[0].Type, call)
	if err != nil {
		return loweredExpr{}, err
	}
	if l.resultErrorIsVoid(expr.Type) || isVoidExpr(call) {
		errExpr = l.voidValueExpr()
		errBody = l.appendVoidValueEval(errBody, call)
	}
	errBody = append(errBody, &ast.AssignStmt{
		Lhs: []ast.Expr{resultExpr},
		Tok: token.ASSIGN,
		Rhs: []ast.Expr{&ast.CompositeLit{Type: resultType, Elts: []ast.Expr{
			&ast.KeyValueExpr{Key: l.ident("Err"), Value: errExpr},
		}}},
	})
	stmts = append(stmts, &ast.IfStmt{
		Cond: &ast.SelectorExpr{X: targetExpr, Sel: l.ident("Ok")},
		Body: &ast.BlockStmt{List: []ast.Stmt{
			&ast.AssignStmt{
				Lhs: []ast.Expr{resultExpr},
				Tok: token.ASSIGN,
				Rhs: []ast.Expr{&ast.CompositeLit{Type: resultType, Elts: []ast.Expr{
					&ast.KeyValueExpr{Key: l.ident("Value"), Value: &ast.SelectorExpr{X: targetExpr, Sel: l.ident("Value")}},
					&ast.KeyValueExpr{Key: l.ident("Ok"), Value: l.ident("true")},
				}}},
			},
		}},
		Else: &ast.BlockStmt{List: errBody},
	})
	return loweredExpr{stmts: stmts, expr: resultExpr}, nil
}

func (l *lowerer) lowerResultAndThen(fn air.Function, expr air.Expr) (loweredExpr, error) {
	if expr.Target == nil || len(expr.Args) != 1 {
		return loweredExpr{}, fmt.Errorf("result and_then expects target and callback")
	}
	target, err := l.lowerExpr(fn, *expr.Target)
	if err != nil {
		return loweredExpr{}, err
	}
	callback, err := l.lowerExpr(fn, expr.Args[0])
	if err != nil {
		return loweredExpr{}, err
	}
	resultTemp := l.nextTemp()
	resultDecls, err := l.declareTemp(expr.Type, resultTemp)
	if err != nil {
		return loweredExpr{}, err
	}
	targetTemp := l.nextTemp()
	targetDecls, err := l.declareTemp(expr.Target.Type, targetTemp)
	if err != nil {
		return loweredExpr{}, err
	}
	resultExpr := l.ident(resultTemp)
	targetExpr := l.ident(targetTemp)
	stmts, err := l.sequenceOperandPair(&target, expr.Target, &callback, expr.Args[0].Type)
	if err != nil {
		return loweredExpr{}, err
	}
	stmts = append(stmts, targetDecls...)
	stmts = append(stmts, &ast.AssignStmt{Lhs: []ast.Expr{targetExpr}, Tok: token.ASSIGN, Rhs: []ast.Expr{target.expr}})
	stmts = l.evaluateBranchCallee(stmts, &callback, expr.Args[0])
	stmts = append(stmts, resultDecls...)
	resultType, err := l.goType(expr.Type)
	if err != nil {
		return loweredExpr{}, err
	}
	call := &ast.CallExpr{Fun: callback.expr, Args: []ast.Expr{&ast.SelectorExpr{X: targetExpr, Sel: l.ident("Value")}}}
	callExpr := ast.Expr(call)
	callStmts := []ast.Stmt{}
	if cbInfo, ok := l.functionTypeInfo(expr.Args[0].Type); ok && l.usesABIResultReturn(cbInfo.Return) {
		packed, err := l.packABICallResult(expr.Type, cbInfo.Return, nil, call)
		if err != nil {
			return loweredExpr{}, err
		}
		callStmts = packed.stmts
		callExpr = packed.expr
	}
	stmts = append(stmts, &ast.IfStmt{
		Cond: &ast.SelectorExpr{X: targetExpr, Sel: l.ident("Ok")},
		Body: &ast.BlockStmt{List: append(callStmts,
			&ast.AssignStmt{Lhs: []ast.Expr{resultExpr}, Tok: token.ASSIGN, Rhs: []ast.Expr{callExpr}},
		)},
		Else: &ast.BlockStmt{List: []ast.Stmt{
			&ast.AssignStmt{
				Lhs: []ast.Expr{resultExpr},
				Tok: token.ASSIGN,
				Rhs: []ast.Expr{&ast.CompositeLit{Type: resultType, Elts: []ast.Expr{
					&ast.KeyValueExpr{Key: l.ident("Err"), Value: &ast.SelectorExpr{X: targetExpr, Sel: l.ident("Err")}},
				}}},
			},
		}},
	})
	return loweredExpr{stmts: stmts, expr: resultExpr}, nil
}

func (l *lowerer) lowerResultExpect(fn air.Function, expr air.Expr) (loweredExpr, error) {
	if expr.Target == nil {
		return loweredExpr{}, fmt.Errorf("result expect missing target")
	}
	if len(expr.Args) != 1 {
		return loweredExpr{}, fmt.Errorf("result expect expects one argument")
	}
	needValue := !l.isVoidType(expr.Type)
	var stmts []ast.Stmt
	var okCond, okValue, errVal ast.Expr
	if r, ok, err := l.tryLowerResultPair(fn, *expr.Target, needValue, true); err != nil {
		return loweredExpr{}, err
	} else if ok {
		stmts, okCond, okValue, errVal = r.stmts, r.okCond, r.value, r.errExpr
	} else {
		target, err := l.lowerExpr(fn, *expr.Target)
		if err != nil {
			return loweredExpr{}, err
		}
		resultTemp := l.nextTemp()
		resultDecls, err := l.declareTemp(expr.Target.Type, resultTemp)
		if err != nil {
			return loweredExpr{}, err
		}
		resultExpr := l.ident(resultTemp)
		stmts = append(target.stmts, resultDecls...)
		stmts = append(stmts, &ast.AssignStmt{Lhs: []ast.Expr{resultExpr}, Tok: token.ASSIGN, Rhs: []ast.Expr{target.expr}})
		okCond = &ast.SelectorExpr{X: resultExpr, Sel: l.ident("Ok")}
		okValue = &ast.SelectorExpr{X: resultExpr, Sel: l.ident("Value")}
		errVal = &ast.SelectorExpr{X: resultExpr, Sel: l.ident("Err")}
	}
	message, err := l.lowerExpr(fn, expr.Args[0])
	if err != nil {
		return loweredExpr{}, err
	}
	panicMsg := &ast.BinaryExpr{X: message.expr, Op: token.ADD, Y: &ast.BinaryExpr{X: &ast.BasicLit{Kind: token.STRING, Value: `": "`}, Op: token.ADD, Y: &ast.CallExpr{Fun: l.qualified("fmt", "fmt", "Sprint"), Args: []ast.Expr{errVal}}}}
	// The target is evaluated before the branch; the message is evaluated only
	// when the value is an error (ADR 0079).
	panicBody := lazyOperandBody(message, &ast.ExprStmt{X: &ast.CallExpr{Fun: l.ident("panic"), Args: []ast.Expr{panicMsg}}})
	if !needValue {
		stmts = append(stmts, &ast.IfStmt{
			Cond: okCond,
			Body: &ast.BlockStmt{},
			Else: &ast.BlockStmt{List: panicBody},
		})
		return loweredExpr{stmts: stmts, expr: l.ident("nil")}, nil
	}
	temp := l.nextTemp()
	decls, err := l.declareTemp(expr.Type, temp)
	if err != nil {
		return loweredExpr{}, err
	}
	stmts = append(stmts, decls...)
	stmts = append(stmts, &ast.IfStmt{
		Cond: okCond,
		Body: &ast.BlockStmt{List: []ast.Stmt{&ast.AssignStmt{Lhs: []ast.Expr{l.ident(temp)}, Tok: token.ASSIGN, Rhs: []ast.Expr{okValue}}}},
		Else: &ast.BlockStmt{List: panicBody},
	})
	return loweredExpr{stmts: stmts, expr: l.ident(temp)}, nil
}

// lowerResultExpectErr lowers `result.expect_err(message)`: the error, or a
// panic with the message when the Result holds a value.
func (l *lowerer) lowerResultExpectErr(fn air.Function, expr air.Expr) (loweredExpr, error) {
	if expr.Target == nil || len(expr.Args) != 1 {
		return loweredExpr{}, fmt.Errorf("result expect_err expects target and one arg")
	}
	needErr := !l.isVoidType(expr.Type)
	var stmts []ast.Stmt
	var okCond, errVal ast.Expr
	if r, ok, err := l.tryLowerResultPair(fn, *expr.Target, false, needErr); err != nil {
		return loweredExpr{}, err
	} else if ok {
		stmts, okCond, errVal = r.stmts, r.okCond, r.errExpr
	} else {
		target, err := l.lowerExpr(fn, *expr.Target)
		if err != nil {
			return loweredExpr{}, err
		}
		resultTemp := l.nextTemp()
		resultDecls, err := l.declareTemp(expr.Target.Type, resultTemp)
		if err != nil {
			return loweredExpr{}, err
		}
		resultExpr := l.ident(resultTemp)
		stmts = append(target.stmts, resultDecls...)
		stmts = append(stmts, &ast.AssignStmt{Lhs: []ast.Expr{resultExpr}, Tok: token.ASSIGN, Rhs: []ast.Expr{target.expr}})
		okCond = &ast.SelectorExpr{X: resultExpr, Sel: l.ident("Ok")}
		errVal = &ast.SelectorExpr{X: resultExpr, Sel: l.ident("Err")}
	}
	message, err := l.lowerExpr(fn, expr.Args[0])
	if err != nil {
		return loweredExpr{}, err
	}
	// The target is evaluated before the branch; the message is evaluated
	// only when the Result holds a value (ADR 0079).
	panicBody := lazyOperandBody(message, &ast.ExprStmt{X: &ast.CallExpr{Fun: l.ident("panic"), Args: []ast.Expr{message.expr}}})
	if !needErr {
		stmts = append(stmts, &ast.IfStmt{Cond: okCond, Body: &ast.BlockStmt{List: panicBody}})
		return loweredExpr{stmts: stmts, expr: l.ident("nil")}, nil
	}
	temp := l.nextTemp()
	decls, err := l.declareTemp(expr.Type, temp)
	if err != nil {
		return loweredExpr{}, err
	}
	stmts = append(stmts, decls...)
	stmts = append(stmts, &ast.IfStmt{
		Cond: okCond,
		Body: &ast.BlockStmt{List: panicBody},
		Else: &ast.BlockStmt{List: []ast.Stmt{&ast.AssignStmt{Lhs: []ast.Expr{l.ident(temp)}, Tok: token.ASSIGN, Rhs: []ast.Expr{errVal}}}},
	})
	return loweredExpr{stmts: stmts, expr: l.ident(temp)}, nil
}

// An opaque try payload can be read from its wrapper before checking the
// discriminant. The read is total (Maybe.Value returns zero for None), and
// the failure branch still returns from the enclosing Ard function.
func (l *lowerer) lowerTryValue(typeID air.TypeID, stmts []ast.Stmt, value ast.Expr, hasCatch bool) (ast.Expr, []ast.Stmt, []ast.Stmt, error) {
	if l.isVoidType(typeID) {
		return l.ident("nil"), stmts, []ast.Stmt{&ast.AssignStmt{Lhs: []ast.Expr{l.ident("_")}, Tok: token.ASSIGN, Rhs: []ast.Expr{value}}}, nil
	}
	temp := l.nextTemp()
	ident := l.ident(temp)
	if l.typeUsesUnexportedGoName(typeID) {
		stmts = append(stmts, &ast.AssignStmt{Lhs: []ast.Expr{ident}, Tok: token.DEFINE, Rhs: []ast.Expr{value}})
		return ident, stmts, nil, nil
	}
	decls, err := l.declareTemp(typeID, temp)
	if err != nil {
		return nil, nil, nil, err
	}
	stmts = append(stmts, decls...)
	body := []ast.Stmt{&ast.AssignStmt{Lhs: []ast.Expr{ident}, Tok: token.ASSIGN, Rhs: []ast.Expr{value}}}
	if hasCatch {
		body = append(body, &ast.AssignStmt{Lhs: []ast.Expr{l.ident("_")}, Tok: token.ASSIGN, Rhs: []ast.Expr{ident}})
	}
	return ident, stmts, body, nil
}

func (l *lowerer) lowerTryResult(fn air.Function, expr air.Expr) (loweredExpr, error) {
	catchPayload := expr.TryPayload()
	if expr.Target == nil {
		return loweredExpr{}, fmt.Errorf("try result missing target")
	}
	needValue := !l.isVoidType(expr.Type)
	var stmts []ast.Stmt
	var okCond, value, errVal, rawErr, targetExpr ast.Expr
	if r, ok, err := l.tryLowerResultPair(fn, *expr.Target, needValue, true); err != nil {
		return loweredExpr{}, err
	} else if ok {
		stmts, okCond, value, errVal, rawErr = r.stmts, r.okCond, r.value, r.errExpr, r.rawErr
	} else {
		target, err := l.lowerExpr(fn, *expr.Target)
		if err != nil {
			return loweredExpr{}, err
		}
		targetTemp := l.nextTemp()
		targetExpr = l.ident(targetTemp)
		stmts, err = l.initializeTemp(target.stmts, expr.Target.Type, targetTemp, target.expr)
		if err != nil {
			return loweredExpr{}, err
		}
		okCond = selectorExpr(targetExpr, "Ok")
		value = selectorExpr(targetExpr, "Value")
		errVal = selectorExpr(targetExpr, "Err")
	}
	if value == nil {
		value = l.voidValueExpr()
	}
	resultExpr, stmts, okBody, err := l.lowerTryValue(expr.Type, stmts, value, catchPayload != nil)
	if err != nil {
		return loweredExpr{}, err
	}
	var elseBody []ast.Stmt
	if catchPayload != nil {
		var catchDecls []ast.Stmt
		var catchTarget ast.Expr
		if !l.isVoidType(fn.Signature.Return) {
			catchTargetName := l.nextTemp()
			var err error
			catchDecls, err = l.declareTemp(fn.Signature.Return, catchTargetName)
			if err != nil {
				return loweredExpr{}, err
			}
			catchTarget = l.ident(catchTargetName)
		}
		errName := l.localName(fn, catchPayload.CatchLocal)
		l.declaredLocals[catchPayload.CatchLocal] = true
		errBind := &ast.AssignStmt{Lhs: []ast.Expr{l.ident(errName)}, Tok: token.DEFINE, Rhs: []ast.Expr{errVal}}
		catchBody, err := l.lowerValueBlock(fn, catchPayload.Catch, fn.Signature.Return, catchTarget)
		if err != nil {
			return loweredExpr{}, err
		}
		elseBody = append(catchDecls, errBind, &ast.AssignStmt{Lhs: []ast.Expr{l.ident("_")}, Tok: token.ASSIGN, Rhs: []ast.Expr{l.ident(errName)}})
		elseBody = append(elseBody, catchBody...)
		if l.usesABIResultReturn(fn.Signature.Return) {
			// The enclosing function uses the (T, error) tuple ABI (ADR 0038),
			// so the caught Result must be unpacked into that shape rather than
			// returned as a Result value. (#282)
			packed, err := l.returnPackedABIValue(fn.Signature.Return, catchTarget)
			if err != nil {
				return loweredExpr{}, err
			}
			elseBody = append(elseBody, packed...)
		} else if !l.isVoidType(fn.Signature.Return) {
			elseBody = append(elseBody, &ast.ReturnStmt{Results: []ast.Expr{catchTarget}})
		} else {
			elseBody = append(elseBody, &ast.ReturnStmt{})
		}
	} else {
		if l.usesABIResultReturn(fn.Signature.Return) {
			retInfo := l.program.Types[fn.Signature.Return-1]
			if retInfo.Kind != air.TypeResult {
				return loweredExpr{}, fmt.Errorf("cannot propagate Result try through non-Result ABI return")
			}
			var errExpr ast.Expr
			if rawErr != nil && l.resultUsesGoErrorABI(fn.Signature.Return) {
				errExpr = rawErr
			} else {
				errExpr = l.goErrorValueExpr(retInfo.Error, errVal)
			}
			zeros, err := l.abiZeroValues(retInfo.Value)
			if err != nil {
				return loweredExpr{}, err
			}
			elseBody = []ast.Stmt{&ast.ReturnStmt{Results: append(zeros, errExpr)}}
		} else {
			var returnExpr ast.Expr
			if fn.Signature.Return == expr.Target.Type && targetExpr != nil {
				returnExpr = targetExpr
			} else {
				returnType, err := l.goType(fn.Signature.Return)
				if err != nil {
					return loweredExpr{}, err
				}
				returnExpr = &ast.CompositeLit{Type: returnType, Elts: []ast.Expr{
					&ast.KeyValueExpr{Key: l.ident("Err"), Value: errVal},
				}}
			}
			elseBody = []ast.Stmt{&ast.ReturnStmt{Results: []ast.Expr{returnExpr}}}
		}
	}
	if l.typeUsesUnexportedGoName(expr.Type) {
		stmts = append(stmts, &ast.IfStmt{Cond: negateBoolExpr(okCond), Body: &ast.BlockStmt{List: elseBody}})
	} else {
		stmts = append(stmts, &ast.IfStmt{Cond: okCond, Body: &ast.BlockStmt{List: okBody}, Else: &ast.BlockStmt{List: elseBody}})
	}
	return loweredExpr{stmts: stmts, expr: resultExpr}, nil
}

func (l *lowerer) lowerTryMaybe(fn air.Function, expr air.Expr) (loweredExpr, error) {
	catchPayload := expr.TryPayload()
	if expr.Target == nil {
		return loweredExpr{}, fmt.Errorf("try maybe missing target")
	}
	targetTypeID := expr.Target.Type
	var stmts []ast.Stmt
	var cond, value ast.Expr
	var targetExpr ast.Expr
	if m, ok, err := l.tryLowerMaybePair(fn, *expr.Target, true); err != nil {
		return loweredExpr{}, err
	} else if ok {
		stmts, cond, value = m.stmts, m.cond, m.value
	} else {
		target, err := l.lowerExpr(fn, *expr.Target)
		if err != nil {
			return loweredExpr{}, err
		}
		targetTemp := l.nextTemp()
		targetExpr = l.ident(targetTemp)
		stmts, err = l.initializeTemp(target.stmts, targetTypeID, targetTemp, target.expr)
		if err != nil {
			return loweredExpr{}, err
		}
		maybeTarget := l.valueThroughReference(targetTypeID, targetExpr)
		cond = l.maybeIsSomeExpr(maybeTarget)
		if l.typeUsesUnexportedGoName(expr.Type) {
			value = &ast.CallExpr{Fun: l.runtimeQualified("ValueOrZero"), Args: []ast.Expr{maybeTarget}}
		} else {
			value = l.maybeValueExpr(maybeTarget)
		}
	}
	resultExpr, stmts, someBody, err := l.lowerTryValue(expr.Type, stmts, value, catchPayload != nil)
	if err != nil {
		return loweredExpr{}, err
	}
	var noneBody []ast.Stmt
	if catchPayload != nil {
		var catchDecls []ast.Stmt
		var catchTarget ast.Expr
		if !l.isVoidType(fn.Signature.Return) {
			catchTargetName := l.nextTemp()
			var err error
			catchDecls, err = l.declareTemp(fn.Signature.Return, catchTargetName)
			if err != nil {
				return loweredExpr{}, err
			}
			catchTarget = l.ident(catchTargetName)
		}
		catchBody, err := l.lowerValueBlock(fn, catchPayload.Catch, fn.Signature.Return, catchTarget)
		if err != nil {
			return loweredExpr{}, err
		}
		noneBody = append(catchDecls, catchBody...)
		if l.usesABIResultReturn(fn.Signature.Return) {
			// Unpack the caught value into the enclosing function's tuple ABI
			// rather than returning a Result/Maybe value directly. (#282)
			packed, err := l.returnPackedABIValue(fn.Signature.Return, catchTarget)
			if err != nil {
				return loweredExpr{}, err
			}
			noneBody = append(noneBody, packed...)
		} else if !l.isVoidType(fn.Signature.Return) {
			noneBody = append(noneBody, &ast.ReturnStmt{Results: []ast.Expr{catchTarget}})
		} else {
			noneBody = append(noneBody, &ast.ReturnStmt{})
		}
	} else {
		if l.usesABIResultReturn(fn.Signature.Return) {
			retInfo := l.program.Types[fn.Signature.Return-1]
			if retInfo.Kind != air.TypeMaybe {
				return loweredExpr{}, fmt.Errorf("cannot propagate Maybe try through non-Maybe ABI return")
			}
			if retInfo.Kind == air.TypeMaybe {
				if l.isVoidType(retInfo.Elem) {
					noneBody = []ast.Stmt{&ast.ReturnStmt{Results: []ast.Expr{l.ident("false")}}}
				} else {
					zero, err := l.zeroValueExpr(retInfo.Elem)
					if err != nil {
						return loweredExpr{}, err
					}
					noneBody = []ast.Stmt{&ast.ReturnStmt{Results: []ast.Expr{zero, l.ident("false")}}}
				}
			}
		} else {
			var returnExpr ast.Expr
			if fn.Signature.Return == targetTypeID {
				if targetExpr != nil {
					returnExpr = targetExpr
				} else {
					noneExpr, err := l.maybeNoneExpr(targetTypeID)
					if err != nil {
						return loweredExpr{}, err
					}
					returnExpr = noneExpr
				}
			} else {
				zero, err := l.zeroValueExpr(fn.Signature.Return)
				if err != nil {
					return loweredExpr{}, err
				}
				returnExpr = zero
			}
			noneBody = []ast.Stmt{&ast.ReturnStmt{Results: []ast.Expr{returnExpr}}}
		}
	}
	if l.typeUsesUnexportedGoName(expr.Type) {
		stmts = append(stmts, &ast.IfStmt{Cond: negateBoolExpr(cond), Body: &ast.BlockStmt{List: noneBody}})
	} else {
		stmts = append(stmts, &ast.IfStmt{Cond: cond, Body: &ast.BlockStmt{List: someBody}, Else: &ast.BlockStmt{List: noneBody}})
	}
	return loweredExpr{stmts: stmts, expr: resultExpr}, nil
}

func (l *lowerer) lowerMatchMaybe(fn air.Function, expr air.Expr) (loweredExpr, error) {
	if expr.Target == nil {
		return loweredExpr{}, fmt.Errorf("maybe match missing target")
	}
	payload := expr.MaybeMatchPayload()
	if payload == nil {
		return loweredExpr{}, fmt.Errorf("maybe match is missing its payload")
	}
	var stmts []ast.Stmt
	var cond, someValue ast.Expr
	if m, ok, err := l.tryLowerMaybePair(fn, *expr.Target, true); err != nil {
		return loweredExpr{}, err
	} else if ok {
		stmts, cond, someValue = m.stmts, m.cond, m.value
	} else {
		target, err := l.lowerExpr(fn, *expr.Target)
		if err != nil {
			return loweredExpr{}, err
		}
		targetTypeID := expr.Target.Type
		targetTemp := l.nextTemp()
		targetDecls, err := l.declareTemp(targetTypeID, targetTemp)
		if err != nil {
			return loweredExpr{}, err
		}
		targetExpr := l.ident(targetTemp)
		stmts = append([]ast.Stmt{}, target.stmts...)
		stmts = append(stmts, targetDecls...)
		stmts = append(stmts, &ast.AssignStmt{Lhs: []ast.Expr{targetExpr}, Tok: token.ASSIGN, Rhs: []ast.Expr{target.expr}})
		maybeTarget := l.valueThroughReference(targetTypeID, targetExpr)
		cond = l.maybeIsSomeExpr(maybeTarget)
		someValue = l.maybeValueExpr(maybeTarget)
	}
	resultExpr := l.ident("nil")
	var assignTarget ast.Expr
	if !l.isVoidType(expr.Type) {
		temp := l.nextTemp()
		decls, err := l.declareTemp(expr.Type, temp)
		if err != nil {
			return loweredExpr{}, err
		}
		stmts = append(stmts, decls...)
		assignTarget = l.ident(temp)
		resultExpr = l.ident(temp)
	}
	someName := l.localName(fn, payload.SomeLocal)
	l.declaredLocals[payload.SomeLocal] = true
	someDecl := &ast.AssignStmt{Lhs: []ast.Expr{l.ident(someName)}, Tok: token.DEFINE, Rhs: []ast.Expr{someValue}}
	someBody, err := l.lowerValueBlock(fn, payload.Some, expr.Type, assignTarget)
	if err != nil {
		return loweredExpr{}, err
	}
	someBody = append([]ast.Stmt{someDecl, &ast.AssignStmt{Lhs: []ast.Expr{l.ident("_")}, Tok: token.ASSIGN, Rhs: []ast.Expr{l.ident(someName)}}}, someBody...)
	var noneBody []ast.Stmt
	if l.shouldPropagateMaybeNone(expr) {
		noneBody = nil
	} else {
		noneBody, err = l.lowerValueBlock(fn, payload.None, expr.Type, assignTarget)
		if err != nil {
			return loweredExpr{}, err
		}
	}
	stmts = append(stmts, &ast.IfStmt{
		Cond: cond,
		Body: &ast.BlockStmt{List: someBody},
		Else: &ast.BlockStmt{List: noneBody},
	})
	return loweredExpr{stmts: stmts, expr: resultExpr}, nil
}

func (l *lowerer) lowerOptionalListIntArg(fn air.Function, arg air.Expr, fallback ast.Expr) ([]ast.Stmt, ast.Expr, bool, error) {
	if m, ok, err := l.tryLowerMaybePair(fn, arg, true); err != nil {
		return nil, nil, false, err
	} else if ok {
		stmts := append([]ast.Stmt{}, m.stmts...)
		switch arg.Kind {
		case air.ExprMakeMaybeNone:
			return stmts, fallback, true, nil
		case air.ExprMakeMaybeSome:
			return stmts, m.value, false, nil
		default:
			temp := l.nextTemp()
			stmts = append(stmts,
				&ast.AssignStmt{Lhs: []ast.Expr{l.ident(temp)}, Tok: token.DEFINE, Rhs: []ast.Expr{fallback}},
				&ast.IfStmt{
					Cond: m.cond,
					Body: &ast.BlockStmt{List: []ast.Stmt{&ast.AssignStmt{Lhs: []ast.Expr{l.ident(temp)}, Tok: token.ASSIGN, Rhs: []ast.Expr{m.value}}}},
				},
			)
			return stmts, l.ident(temp), false, nil
		}
	}
	lowered, err := l.lowerExpr(fn, arg)
	if err != nil {
		return nil, nil, false, err
	}
	temp := l.nextTemp()
	stmts, err := l.initializeTemp(lowered.stmts, arg.Type, temp, lowered.expr)
	if err != nil {
		return nil, nil, false, err
	}
	valTemp := l.nextTemp()
	stmts = append(stmts,
		&ast.AssignStmt{Lhs: []ast.Expr{l.ident(valTemp)}, Tok: token.DEFINE, Rhs: []ast.Expr{fallback}},
		&ast.IfStmt{
			Cond: l.maybeIsSomeExpr(l.ident(temp)),
			Body: &ast.BlockStmt{List: []ast.Stmt{&ast.AssignStmt{Lhs: []ast.Expr{l.ident(valTemp)}, Tok: token.ASSIGN, Rhs: []ast.Expr{l.maybeValueExpr(l.ident(temp))}}}},
		},
	)
	return stmts, l.ident(valTemp), false, nil
}

func (l *lowerer) lowerMakeListSized(fn air.Function, expr air.Expr) (loweredExpr, error) {
	if len(expr.Args) < 1 || len(expr.Args) > 2 {
		return loweredExpr{}, fmt.Errorf("sized list construction expects one or two arguments")
	}
	listType, err := l.goType(expr.Type)
	if err != nil {
		return loweredExpr{}, err
	}
	hasCap := len(expr.Args) == 2 && expr.Args[1].Kind != air.ExprMakeMaybeNone
	reverseOrder := hasCap && expr.Args[0].Kind != air.ExprMakeMaybeNone && len(expr.ArgOrder()) == 2 && expr.ArgOrder()[0] == 1 && expr.ArgOrder()[1] == 0
	var stmts []ast.Stmt
	var sizeVal ast.Expr
	var capVal ast.Expr
	var capIsNone bool
	if reverseOrder {
		capArg, err := l.lowerExpr(fn, expr.Args[1])
		if err != nil {
			return loweredExpr{}, err
		}
		sizeArg, err := l.lowerExpr(fn, expr.Args[0])
		if err != nil {
			return loweredExpr{}, err
		}
		capTemp := l.nextTemp()
		stmts, err = l.initializeTemp(capArg.stmts, expr.Args[1].Type, capTemp, capArg.expr)
		if err != nil {
			return loweredExpr{}, err
		}
		sizeTemp := l.nextTemp()
		sizeStmts, err := l.initializeTemp(sizeArg.stmts, expr.Args[0].Type, sizeTemp, sizeArg.expr)
		if err != nil {
			return loweredExpr{}, err
		}
		stmts = append(stmts, sizeStmts...)
		sizeValTemp := l.nextTemp()
		capValTemp := l.nextTemp()
		stmts = append(stmts,
			&ast.AssignStmt{Lhs: []ast.Expr{l.ident(sizeValTemp)}, Tok: token.DEFINE, Rhs: []ast.Expr{&ast.CallExpr{Fun: l.runtimeQualified("ValueOrZero"), Args: []ast.Expr{l.ident(sizeTemp)}}}},
			&ast.AssignStmt{Lhs: []ast.Expr{l.ident(capValTemp)}, Tok: token.DEFINE, Rhs: []ast.Expr{l.ident(sizeValTemp)}},
			&ast.IfStmt{
				Cond: l.maybeIsSomeExpr(l.ident(capTemp)),
				Body: &ast.BlockStmt{List: []ast.Stmt{&ast.AssignStmt{Lhs: []ast.Expr{l.ident(capValTemp)}, Tok: token.ASSIGN, Rhs: []ast.Expr{l.maybeValueExpr(l.ident(capTemp))}}}},
			},
		)
		sizeVal = l.ident(sizeValTemp)
		capVal = l.ident(capValTemp)
	} else {
		var sizeStmts []ast.Stmt
		sizeStmts, sizeVal, _, err = l.lowerOptionalListIntArg(fn, expr.Args[0], &ast.BasicLit{Kind: token.INT, Value: "0"})
		if err != nil {
			return loweredExpr{}, err
		}
		stmts = append(stmts, sizeStmts...)
		if hasCap {
			var capStmts []ast.Stmt
			capStmts, capVal, capIsNone, err = l.lowerOptionalListIntArg(fn, expr.Args[1], sizeVal)
			if err != nil {
				return loweredExpr{}, err
			}
			stmts = append(stmts, capStmts...)
		} else {
			capIsNone = true
		}
	}
	makeArgs := []ast.Expr{listType, sizeVal}
	if hasCap && !capIsNone {
		makeArgs = append(makeArgs, capVal)
	}
	return loweredExpr{
		stmts: stmts,
		expr:  &ast.CallExpr{Fun: l.ident("make"), Args: makeArgs},
	}, nil
}

func (l *lowerer) lowerMakeList(fn air.Function, expr air.Expr) (loweredExpr, error) {
	infer := l.typeUsesUnexportedGoName(expr.Type)
	var typ ast.Expr
	var err error
	if !infer {
		typ, err = l.goType(expr.Type)
		if err != nil {
			return loweredExpr{}, err
		}
	}
	var buf operandBuffer
	ops := buf.operands(len(expr.Args))
	elemType := air.NoType
	if validTypeID(l.program, expr.Type) {
		if info := l.program.Types[expr.Type-1]; info.Kind == air.TypeList || info.Kind == air.TypeFixedArray {
			elemType = info.Elem
		}
	}
	if infer && (expr.Kind != air.ExprMakeList || l.program.Types[expr.Type-1].Kind != air.TypeList || len(expr.Args) == 0) {
		return loweredExpr{}, fmt.Errorf("cannot infer a Go type for this list or array literal")
	}
	for i, arg := range expr.Args {
		if infer && arg.Type != elemType {
			return loweredExpr{}, fmt.Errorf("cannot infer the exact Go element type of this list literal")
		}
		var loweredArg loweredExpr
		argType := arg.Type
		if elemType != air.NoType {
			loweredArg, err = l.lowerExprWithExpectedType(fn, arg, elemType)
			argType = elemType
		} else {
			loweredArg, err = l.lowerExpr(fn, arg)
		}
		if err != nil {
			return loweredExpr{}, err
		}
		if l.isVoidType(elemType) || isVoidExpr(loweredArg.expr) {
			loweredArg = l.materializeVoidValue(loweredArg)
		}
		ops[i] = sourcedOperand(loweredArg, argType, &expr.Args[i])
	}
	stmts, err := l.sequenceOperands(ops)
	if err != nil {
		return loweredExpr{}, err
	}
	if infer {
		l.literalHelpers.list = true
		return loweredExpr{stmts: stmts, expr: &ast.CallExpr{Fun: l.runtimeQualified("ListLiteral"), Args: operandExprs(ops)}}, nil
	}
	return loweredExpr{stmts: stmts, expr: &ast.CompositeLit{Type: typ, Elts: operandExprs(ops)}}, nil
}

// tupleElems returns the element types of a tuple type.
func (l *lowerer) tupleElems(typeID air.TypeID) ([]air.TypeID, bool) {
	if !validTypeID(l.program, typeID) {
		return nil, false
	}
	info := l.program.Types[typeID-1]
	if info.Kind != air.TypeTuple {
		return nil, false
	}
	return info.Elems, true
}

// lowerTupleElements lowers a tuple constructor's elements in order, each in
// value position, and returns their Go expressions.
func (l *lowerer) lowerTupleElements(fn air.Function, expr air.Expr) ([]ast.Stmt, []ast.Expr, error) {
	elems, ok := l.tupleElems(expr.Type)
	if !ok || len(elems) != len(expr.Args) {
		return nil, nil, fmt.Errorf("tuple constructor does not match its tuple type")
	}
	var buf operandBuffer
	ops := buf.operands(len(expr.Args))
	for i, arg := range expr.Args {
		lowered, err := l.lowerExprWithExpectedType(fn, arg, elems[i])
		if err != nil {
			return nil, nil, err
		}
		if l.isVoidType(elems[i]) || isVoidExpr(lowered.expr) {
			lowered = l.materializeVoidValue(lowered)
		}
		ops[i] = sourcedOperand(lowered, elems[i], &expr.Args[i])
	}
	stmts, err := l.sequenceOperands(ops)
	if err != nil {
		return nil, nil, err
	}
	return stmts, operandExprs(ops), nil
}

// tupleValueExpr builds the struct value of a tuple type from one Go
// expression per element.
func (l *lowerer) tupleValueExpr(typeID air.TypeID, values []ast.Expr) (ast.Expr, error) {
	typ, err := l.goType(typeID)
	if err != nil {
		return nil, err
	}
	return &ast.CompositeLit{Type: typ, Elts: values}, nil
}

func (l *lowerer) lowerMakeTuple(fn air.Function, expr air.Expr) (loweredExpr, error) {
	stmts, values, err := l.lowerTupleElements(fn, expr)
	if err != nil {
		return loweredExpr{}, err
	}
	if l.typeUsesUnexportedGoName(expr.Type) {
		elems, _ := l.tupleElems(expr.Type) // lowerTupleElements checked the shape.
		for i, elem := range elems {
			if l.typeUsesUnexportedGoName(elem) {
				if expr.Args[i].Type != elem {
					return loweredExpr{}, fmt.Errorf("cannot infer the exact Go type of tuple element %d", i+1)
				}
				continue
			}
			// A typed identity call gives the argument the same assignment
			// context as a field in the original literal (e.g. interfaces and
			// untyped constants), without spelling any of the opaque fields.
			typ, err := l.goType(elem)
			if err != nil {
				return loweredExpr{}, err
			}
			values[i] = &ast.CallExpr{Fun: &ast.IndexExpr{X: l.runtimeQualified("Read"), Index: typ}, Args: []ast.Expr{values[i]}}
		}
		name := l.literalHelpers.useTuple(len(elems))
		return loweredExpr{stmts: stmts, expr: &ast.CallExpr{Fun: l.runtimeQualified(name), Args: values}}, nil
	}
	value, err := l.tupleValueExpr(expr.Type, values)
	if err != nil {
		return loweredExpr{}, err
	}
	return loweredExpr{stmts: stmts, expr: value}, nil
}

func (l *lowerer) lowerMakeClosure(fn air.Function, expr air.Expr) (loweredExpr, error) {
	payload := expr.CallPayload()
	if payload == nil || !validFunctionID(l.program, payload.Function) {
		return loweredExpr{}, fmt.Errorf("closure has invalid function payload")
	}
	closureFn := l.program.Functions[payload.Function]
	if l.inlineClosures[payload.Function] {
		return l.lowerInlineClosure(fn, expr, closureFn)
	}
	closureType, err := l.goType(expr.Type)
	if err != nil {
		return loweredExpr{}, err
	}
	funcType, _ := closureType.(*ast.FuncType)
	callArgs := make([]ast.Expr, 0, len(payload.CaptureLocals)+len(closureFn.Signature.Params))
	captureNames, stmts, err := l.lowerClosureCaptureSnapshots(fn, expr, closureFn)
	if err != nil {
		return loweredExpr{}, err
	}
	for _, name := range captureNames {
		callArgs = append(callArgs, l.ident(name))
	}
	params := []*ast.Field{}
	for i, param := range closureFn.Signature.Params {
		paramType, err := l.goParamType(param)
		if err != nil {
			return loweredExpr{}, err
		}
		name := l.localName(closureFn, air.LocalID(i))
		params = append(params, &ast.Field{Names: []*ast.Ident{l.ident(name)}, Type: paramType})
		callArgs = append(callArgs, l.ident(name))
	}
	bodyStmts := []ast.Stmt{}
	closureFun := l.functionExpr(closureFn)
	if len(closureFn.TypeParams) > 0 {
		closureFun = l.indexWithTypeParamNames(closureFun, closureFn.TypeParams)
	}
	call := &ast.CallExpr{Fun: closureFun, Args: callArgs}
	if funcType == nil {
		funcType = &ast.FuncType{Params: &ast.FieldList{List: params}}
	} else {
		funcType = &ast.FuncType{Params: &ast.FieldList{List: params}, Results: funcType.Results}
	}
	if funcType.Results == nil || len(funcType.Results.List) == 0 {
		bodyStmts = append(bodyStmts, &ast.ExprStmt{X: call})
	} else if l.usesABIResultReturn(closureFn.Signature.Return) {
		bodyStmts = append(bodyStmts, &ast.ReturnStmt{Results: l.unpackABIResultExprs(closureFn.Signature.Return, call)})
	} else {
		bodyStmts = append(bodyStmts, &ast.ReturnStmt{Results: []ast.Expr{call}})
	}
	funcLit := &ast.FuncLit{Type: funcType, Body: &ast.BlockStmt{List: bodyStmts}}
	return loweredExpr{stmts: stmts, expr: funcLit}, nil
}

func (l *lowerer) lowerClosureCaptureSnapshots(parent air.Function, expr air.Expr, closureFn air.Function) ([]string, []ast.Stmt, error) {
	payload := expr.CallPayload()
	if payload == nil {
		return nil, nil, fmt.Errorf("closure %s is missing its payload", closureFn.Name)
	}
	if len(payload.CaptureLocals) != len(closureFn.Captures) {
		return nil, nil, fmt.Errorf("closure %s has %d capture locals, want %d", closureFn.Name, len(payload.CaptureLocals), len(closureFn.Captures))
	}
	names := make([]string, len(payload.CaptureLocals))
	stmts := make([]ast.Stmt, 0, len(payload.CaptureLocals))
	for i, local := range payload.CaptureLocals {
		capture := closureFn.Captures[i]
		captured := l.localValueExpr(parent, local)
		if capture.Mode == air.CaptureSlot {
			captured = addressOfPlace(l.localAssignExpr(parent, local))
		}
		// Ard captures snapshot either the current value/reference handle or the
		// stable binding slot when the closure value is created (ADR 0057). Give
		// the Go literal a fresh lexical local so later outer rebinding cannot
		// change value/reference captures.
		temp := l.nextTemp()
		names[i] = temp
		stmts = append(stmts, &ast.AssignStmt{Lhs: []ast.Expr{l.ident(temp)}, Tok: token.DEFINE, Rhs: []ast.Expr{captured}})
	}
	return names, stmts, nil
}

func (l *lowerer) lowerInlineClosure(parent air.Function, expr air.Expr, closureFn air.Function) (loweredExpr, error) {
	captureNames, stmts, err := l.lowerClosureCaptureSnapshots(parent, expr, closureFn)
	if err != nil {
		return loweredExpr{}, err
	}
	inlineFn := closureFn
	// Allocate source locals before pinning captures to generated snapshot names.
	// Reallocating after replacing a capture with `_tmp_n` can unnecessarily
	// suffix a source local such as `tmp_n`, making its final name invisible to
	// the module's import-collision plan.
	sourceNames := l.allocateLocalNames(closureFn)
	allocatedNames := make(map[air.LocalID]string, len(sourceNames))
	for local, name := range sourceNames {
		allocatedNames[local] = name
	}
	inlineOwner := functionLocalOwner(inlineFn.ID)
	l.localNameCache[inlineOwner] = allocatedNames
	defer func() { l.localNameCache[inlineOwner] = sourceNames }()
	for i, capture := range inlineFn.Captures {
		if int(capture.Local) < 0 || int(capture.Local) >= len(inlineFn.Locals) {
			return loweredExpr{}, fmt.Errorf("closure %s has invalid capture local %d", closureFn.Name, capture.Local)
		}
		// Generated temps start with `_`, while Ard local names are sanitized to
		// omit leading underscores, so the pinned snapshot cannot shadow a source
		// local allocated above.
		allocatedNames[capture.Local] = captureNames[i]
	}

	closureType, err := l.goType(expr.Type)
	if err != nil {
		return loweredExpr{}, err
	}
	funcType, _ := closureType.(*ast.FuncType)
	params := []*ast.Field{}
	for i, param := range inlineFn.Signature.Params {
		paramType, err := l.goParamType(param)
		if err != nil {
			return loweredExpr{}, err
		}
		name := l.localName(inlineFn, air.LocalID(i))
		params = append(params, &ast.Field{Names: []*ast.Ident{l.ident(name)}, Type: paramType})
	}
	if funcType == nil {
		funcType = &ast.FuncType{Params: &ast.FieldList{List: params}}
	} else {
		funcType = &ast.FuncType{Params: &ast.FieldList{List: params}, Results: funcType.Results}
	}
	savedDeclared := l.declaredLocals
	savedUnboxed := l.unboxedLocals
	l.declaredLocals = map[air.LocalID]bool{}
	l.unboxedLocals = l.analyzeUnboxedLocals(inlineFn)
	defer func() {
		l.declaredLocals = savedDeclared
		l.unboxedLocals = savedUnboxed
	}()
	defer l.enterOperandReadScope(inlineFn)()
	for _, capture := range inlineFn.Captures {
		l.declaredLocals[capture.Local] = true
	}
	for _, local := range inlineFn.Locals {
		if int(local.ID) < len(inlineFn.Signature.Params) {
			l.declaredLocals[local.ID] = true
		}
	}
	body, err := l.lowerBlock(inlineFn, inlineFn.Body, inlineFn.Signature.Return)
	if err != nil {
		return loweredExpr{}, err
	}
	funcLit := &ast.FuncLit{Type: funcType, Body: body}
	if len(stmts) == 0 {
		return loweredExpr{expr: funcLit}, nil
	}
	// Keep snapshot evaluation at the closure expression's exact position. If
	// setup statements escaped to the surrounding expression, a later closure
	// argument could snapshot before an earlier argument's side effects, and
	// statement-restricted contexts such as while conditions could not use it.
	factoryBody := append(stmts, &ast.ReturnStmt{Results: []ast.Expr{funcLit}})
	factory := &ast.FuncLit{
		Type: &ast.FuncType{
			Params:  &ast.FieldList{},
			Results: &ast.FieldList{List: []*ast.Field{{Type: closureType}}},
		},
		Body: &ast.BlockStmt{List: factoryBody},
	}
	return loweredExpr{expr: &ast.CallExpr{Fun: factory}}, nil
}

func (l *lowerer) lowerCallClosure(fn air.Function, expr air.Expr) (loweredExpr, error) {
	sink := l.takeMaybeCallSink()
	resSink := l.takeResultCallSink()
	if expr.Target == nil {
		return loweredExpr{}, fmt.Errorf("call closure missing target")
	}
	payload := expr.CallPayload()
	if payload == nil {
		return loweredExpr{}, fmt.Errorf("closure call is missing its payload")
	}
	spreadCall := payload.Spread != nil
	// A callee read out of a generic slot is called with the layout of its
	// declared type rather than adapted first. A spread call adapts it.
	var target loweredExpr
	var err error
	declared := air.NoType
	if spreadCall {
		target, err = l.lowerExpr(fn, *expr.Target)
	} else {
		target, declared, err = l.lowerInDeclaredLayout(fn, *expr.Target)
	}
	if err != nil {
		return loweredExpr{}, err
	}
	var targetInfo air.TypeInfo
	hasFunctionType := false
	if validTypeID(l.program, expr.Target.Type) {
		info := l.program.Types[expr.Target.Type-1]
		if info.Kind == air.TypeFunction {
			targetInfo = info
			hasFunctionType = true
		}
		// A named Go func type is called through its underlying signature.
		// Value is overloaded for foreign types (named maps store their value
		// type there and also set Key), so require Key to be unset.
		if info.Kind == air.TypeForeignType && validTypeID(l.program, info.Value) && info.Key == air.NoType {
			if underlying := l.program.Types[info.Value-1]; underlying.Kind == air.TypeFunction {
				targetInfo = underlying
				hasFunctionType = true
			}
		}
	}
	params := []air.Param{}
	if hasFunctionType {
		paramCount := len(targetInfo.Params)
		if targetInfo.Variadic && len(expr.Args) > paramCount {
			paramCount = len(expr.Args)
		}
		params = make([]air.Param, paramCount)
		for i := range params {
			paramIndex := i
			if paramIndex >= len(targetInfo.Params) {
				paramIndex = len(targetInfo.Params) - 1
			}
			params[i] = air.Param{Type: targetInfo.Params[paramIndex]}
		}
	}
	var calleeExpr ast.Expr
	var args []ast.Expr
	var stmts []ast.Stmt
	var writeback []ast.Stmt
	if spreadCall {
		// A spread call evaluates every component into a temporary (ADR 0062).
		callArgs := expr.Args[:len(expr.Args)-1]
		callParams := params[:len(params)-1]
		calleeStmts := append([]ast.Stmt{}, target.stmts...)
		calleeStmts, calleeExpr = l.materializeCallOperand(calleeStmts, target.expr)
		args, stmts, writeback, err = l.lowerCallArgsMaterialized(fn, callArgs, callParams)
		if err != nil {
			return loweredExpr{}, err
		}
		spread, err := l.lowerSpreadArgument(fn, expr.Args[len(expr.Args)-1])
		if err != nil {
			return loweredExpr{}, err
		}
		stmts = append(stmts, spread.stmts...)
		var spreadExpr ast.Expr
		stmts, spreadExpr = l.materializeCallOperand(stmts, spread.expr)
		args = append(args, spreadExpr)
		stmts = append(calleeStmts, stmts...)
	} else {
		var buf operandBuffer
		ops := buf.operands(1 + len(expr.Args))
		ops[0] = sourcedOperand(target, expr.Target.Type, expr.Target)
		var declaredParams []air.Param
		if declared != air.NoType {
			ops[0].typ = air.NoType
			declaredParams = make([]air.Param, len(params))
			for i, paramType := range l.program.Types[declared-1].Params {
				declaredParams[i].Type = paramType
			}
		}
		post, err := l.lowerCallArgOperands(ops[1:], fn, expr.Args, params, declaredParams)
		if err != nil {
			return loweredExpr{}, err
		}
		stmts, err = l.sequenceOperandsInOrder(ops, operandOrderAfter(1, expr.ArgOrder()))
		if err != nil {
			return loweredExpr{}, err
		}
		calleeExpr, args, writeback = ops[0].expr, operandExprs(ops[1:]), post
	}
	call := &ast.CallExpr{Fun: calleeExpr, Args: args}
	if spreadCall {
		call.Ellipsis = token.Pos(1)
	}
	if declared != air.NoType {
		declaredReturn := l.program.Types[declared-1].Return
		if l.returnShapeOf(targetInfo.Return) != l.returnShapeOf(declaredReturn) || l.layoutDiffers(targetInfo.Return, declaredReturn) {
			packed, err := l.packLayoutCall(stmts, call, writeback, targetInfo.Return, declaredReturn)
			if err != nil {
				return loweredExpr{}, err
			}
			packed.stmts, packed.expr, err = l.adaptLayout(packed.stmts, packed.expr, targetInfo.Return, declaredReturn, false)
			return packed, err
		}
	}
	if hasFunctionType && l.abiReturnShapeAvailable(targetInfo.Return) && len(writeback) == 0 {
		if captured, ok := sink.tryCapture(l, expr.Type, targetInfo.Return, stmts, call); ok {
			return captured, nil
		}
		if captured, ok := resSink.tryCapture(l, expr.Type, targetInfo.Return, stmts, call); ok {
			return captured, nil
		}
		return l.packABICallResult(expr.Type, targetInfo.Return, stmts, call)
	}
	return l.finishCallWithWriteback(expr.Type, stmts, call, writeback)
}

func (l *lowerer) lowerCheckedSlice(fn air.Function, expr air.Expr, capToLength bool) (loweredExpr, error) {
	if !validTypeID(l.program, expr.Type) || l.program.Types[expr.Type-1].Kind != air.TypeMaybe {
		return loweredExpr{}, fmt.Errorf("checked slice lowered with non-Maybe type %d", expr.Type)
	}
	stmts, inBounds, sliceExpr, err := l.lowerCheckedSliceBounds(fn, expr, capToLength)
	if err != nil {
		return loweredExpr{}, err
	}
	resultTemp := l.nextTemp()
	decls, err := l.declareTemp(expr.Type, resultTemp)
	if err != nil {
		return loweredExpr{}, err
	}
	stmts = append(stmts, decls...)
	noneExpr, err := l.maybeNoneExpr(expr.Type)
	if err != nil {
		return loweredExpr{}, err
	}
	someExpr, err := l.maybeSomeExpr(expr.Type, sliceExpr)
	if err != nil {
		return loweredExpr{}, err
	}
	stmts = append(stmts, &ast.IfStmt{
		Cond: inBounds,
		Body: &ast.BlockStmt{List: []ast.Stmt{&ast.AssignStmt{Lhs: []ast.Expr{l.ident(resultTemp)}, Tok: token.ASSIGN, Rhs: []ast.Expr{someExpr}}}},
		Else: &ast.BlockStmt{List: []ast.Stmt{&ast.AssignStmt{Lhs: []ast.Expr{l.ident(resultTemp)}, Tok: token.ASSIGN, Rhs: []ast.Expr{noneExpr}}}},
	})
	return loweredExpr{stmts: stmts, expr: l.ident(resultTemp)}, nil
}

func (l *lowerer) lowerSliceToList(fn air.Function, expr air.Expr) (loweredExpr, error) {
	if expr.Target == nil || len(expr.Args) != 0 {
		return loweredExpr{}, fmt.Errorf("slice to_list expects a target and no args")
	}
	target, err := l.lowerExpr(fn, *expr.Target)
	if err != nil {
		return loweredExpr{}, err
	}
	resultType, err := l.goType(expr.Type)
	if err != nil {
		return loweredExpr{}, err
	}
	stmts := append([]ast.Stmt{}, target.stmts...)
	sourceTemp := l.nextTemp()
	resultTemp := l.nextTemp()
	stmts = append(stmts,
		&ast.AssignStmt{
			Lhs: []ast.Expr{l.ident(sourceTemp)}, Tok: token.DEFINE,
			Rhs: []ast.Expr{l.valueThroughReference(expr.Target.Type, target.expr)},
		},
		&ast.AssignStmt{
			Lhs: []ast.Expr{l.ident(resultTemp)}, Tok: token.DEFINE,
			Rhs: []ast.Expr{&ast.CallExpr{
				Fun:  l.ident("make"),
				Args: []ast.Expr{resultType, &ast.CallExpr{Fun: l.ident("len"), Args: []ast.Expr{l.ident(sourceTemp)}}},
			}},
		},
		&ast.ExprStmt{X: &ast.CallExpr{Fun: l.ident("copy"), Args: []ast.Expr{l.ident(resultTemp), l.ident(sourceTemp)}}},
	)
	return loweredExpr{stmts: stmts, expr: l.ident(resultTemp)}, nil
}

func (l *lowerer) lowerListSet(fn air.Function, expr air.Expr) (loweredExpr, error) {
	if expr.Target == nil || len(expr.Args) != 2 {
		return loweredExpr{}, fmt.Errorf("list set expects target and two args")
	}
	target, err := l.lowerExpr(fn, *expr.Target)
	if err != nil {
		return loweredExpr{}, err
	}
	index, err := l.lowerExpr(fn, expr.Args[0])
	if err != nil {
		return loweredExpr{}, err
	}
	elemType := air.NoType
	if info, ok := l.typeInfoThroughReference(expr.Target.Type); ok && (info.Kind == air.TypeList || info.Kind == air.TypeSlice) {
		elemType = info.Elem
	}
	var value loweredExpr
	if elemType != air.NoType {
		value, err = l.lowerExprWithExpectedType(fn, expr.Args[1], elemType)
	} else {
		value, err = l.lowerExpr(fn, expr.Args[1])
	}
	if err != nil {
		return loweredExpr{}, err
	}

	stmts := append([]ast.Stmt{}, target.stmts...)
	targetTemp := l.nextTemp()
	stmts = append(stmts, &ast.AssignStmt{
		Lhs: []ast.Expr{l.ident(targetTemp)}, Tok: token.DEFINE,
		Rhs: []ast.Expr{l.valueThroughReference(expr.Target.Type, target.expr)},
	})
	// The index and the value are each evaluated into a temporary, in the
	// order they are written (ADR 0078).
	var indexTemp, valueTemp string
	bindIndex := func() {
		stmts = append(stmts, index.stmts...)
		indexTemp = l.nextTemp()
		stmts = append(stmts, &ast.AssignStmt{Lhs: []ast.Expr{l.ident(indexTemp)}, Tok: token.DEFINE, Rhs: []ast.Expr{index.expr}})
	}
	bindValue := func() {
		stmts = append(stmts, value.stmts...)
		valueExpr := value.expr
		if l.isVoidType(elemType) || isVoidExpr(valueExpr) {
			stmts = l.appendVoidValueEval(stmts, valueExpr)
			valueExpr = l.voidValueExpr()
		}
		valueTemp = l.nextTemp()
		stmts = append(stmts, &ast.AssignStmt{Lhs: []ast.Expr{l.ident(valueTemp)}, Tok: token.DEFINE, Rhs: []ast.Expr{valueExpr}})
	}
	if order := expr.ArgOrder(); order != nil && order[0] == 1 {
		bindValue()
		bindIndex()
	} else {
		bindIndex()
		bindValue()
	}
	resultTemp := l.nextTemp()
	stmts = append(stmts, &ast.AssignStmt{Lhs: []ast.Expr{l.ident(resultTemp)}, Tok: token.DEFINE, Rhs: []ast.Expr{l.ident("false")}})

	valid := &ast.BinaryExpr{
		X:  &ast.BinaryExpr{X: l.ident(indexTemp), Op: token.GEQ, Y: &ast.BasicLit{Kind: token.INT, Value: "0"}},
		Op: token.LAND,
		Y:  &ast.BinaryExpr{X: l.ident(indexTemp), Op: token.LSS, Y: &ast.CallExpr{Fun: l.ident("len"), Args: []ast.Expr{l.ident(targetTemp)}}},
	}
	stmts = append(stmts, &ast.IfStmt{
		Cond: valid,
		Body: &ast.BlockStmt{List: []ast.Stmt{
			&ast.AssignStmt{Lhs: []ast.Expr{&ast.IndexExpr{X: l.ident(targetTemp), Index: l.ident(indexTemp)}}, Tok: token.ASSIGN, Rhs: []ast.Expr{l.ident(valueTemp)}},
			&ast.AssignStmt{Lhs: []ast.Expr{l.ident(resultTemp)}, Tok: token.ASSIGN, Rhs: []ast.Expr{l.ident("true")}},
		}},
	})
	return loweredExpr{stmts: stmts, expr: l.ident(resultTemp)}, nil
}

// lowerListStore writes `xs[i] = v` as Go's own element assignment, which
// stops the program when i is out of range. The target is a place, so an
// array is written where it is held.
func (l *lowerer) lowerListStore(fn air.Function, expr air.Expr) (loweredExpr, error) {
	if expr.Target == nil || len(expr.Args) != 2 {
		return loweredExpr{}, fmt.Errorf("list store expects target, index and value")
	}
	target, err := l.lowerExpr(fn, *expr.Target)
	if err != nil {
		return loweredExpr{}, err
	}
	index, err := l.lowerExpr(fn, expr.Args[0])
	if err != nil {
		return loweredExpr{}, err
	}
	elemType := air.NoType
	if info, ok := l.typeInfoThroughReference(expr.Target.Type); ok {
		elemType = info.Elem
	}
	var value loweredExpr
	if elemType != air.NoType {
		value, err = l.lowerExprWithExpectedType(fn, expr.Args[1], elemType)
	} else {
		value, err = l.lowerExpr(fn, expr.Args[1])
	}
	if err != nil {
		return loweredExpr{}, err
	}
	if l.isVoidType(elemType) || isVoidExpr(value.expr) {
		value = l.materializeVoidValue(value)
	}
	target.expr = l.valueThroughReference(expr.Target.Type, target.expr)
	ops := [3]operand{
		placeOperand(target, expr.Target),
		sourcedOperand(index, expr.Args[0].Type, &expr.Args[0]),
		sourcedOperand(value, elemType, &expr.Args[1]),
	}
	stmts, err := l.sequenceOperandsInOrder(ops[:], operandOrderAfter(1, expr.ArgOrder()))
	if err != nil {
		return loweredExpr{}, err
	}
	stmts = append(stmts, &ast.AssignStmt{
		Lhs: []ast.Expr{&ast.IndexExpr{X: ops[0].expr, Index: ops[1].expr}},
		Tok: token.ASSIGN,
		Rhs: []ast.Expr{ops[2].expr},
	})
	return loweredExpr{stmts: stmts, expr: l.ident("nil")}, nil
}

func (l *lowerer) lowerListSwap(fn air.Function, expr air.Expr) (loweredExpr, error) {
	if expr.Target == nil || len(expr.Args) != 2 {
		return loweredExpr{}, fmt.Errorf("list swap expects target and two indexes")
	}
	target, err := l.lowerExpr(fn, *expr.Target)
	if err != nil {
		return loweredExpr{}, err
	}
	left, err := l.lowerExpr(fn, expr.Args[0])
	if err != nil {
		return loweredExpr{}, err
	}
	right, err := l.lowerExpr(fn, expr.Args[1])
	if err != nil {
		return loweredExpr{}, err
	}
	target.expr = l.valueThroughReference(expr.Target.Type, target.expr)
	ops := [3]operand{
		placeOperand(target, expr.Target),
		sourcedOperand(left, expr.Args[0].Type, &expr.Args[0]),
		sourcedOperand(right, expr.Args[1].Type, &expr.Args[1]),
	}
	stmts, err := l.sequenceOperandsInOrder(ops[:], operandOrderAfter(1, expr.ArgOrder()))
	if err != nil {
		return loweredExpr{}, err
	}
	// The receiver is used four times and the indexes are evaluated below.
	if stmts, err = l.evaluateOnce(stmts, &ops[0]); err != nil {
		return loweredExpr{}, err
	}
	targetExpr := ops[0].expr
	left.expr, right.expr = ops[1].expr, ops[2].expr
	leftName := l.nextTemp()
	rightName := l.nextTemp()
	stmts = append(stmts,
		&ast.AssignStmt{Lhs: []ast.Expr{l.ident(leftName)}, Tok: token.DEFINE, Rhs: []ast.Expr{left.expr}},
		&ast.AssignStmt{Lhs: []ast.Expr{l.ident(rightName)}, Tok: token.DEFINE, Rhs: []ast.Expr{right.expr}},
		&ast.AssignStmt{Lhs: []ast.Expr{&ast.IndexExpr{X: targetExpr, Index: l.ident(leftName)}, &ast.IndexExpr{X: targetExpr, Index: l.ident(rightName)}}, Tok: token.ASSIGN, Rhs: []ast.Expr{&ast.IndexExpr{X: targetExpr, Index: l.ident(rightName)}, &ast.IndexExpr{X: targetExpr, Index: l.ident(leftName)}}},
	)
	return loweredExpr{stmts: stmts, expr: l.ident("nil")}, nil
}

func (l *lowerer) lowerListPrepend(fn air.Function, expr air.Expr) (loweredExpr, error) {
	if expr.Target == nil || len(expr.Args) != 1 {
		return loweredExpr{}, fmt.Errorf("list prepend expects target and value")
	}
	listInfo, ok := l.typeInfoThroughReference(expr.Target.Type)
	if !ok {
		return loweredExpr{}, fmt.Errorf("invalid list prepend target type")
	}
	if listInfo.Kind != air.TypeList {
		return loweredExpr{}, fmt.Errorf("list prepend target type kind %d", listInfo.Kind)
	}
	target, err := l.lowerMutationTarget(fn, expr.Target, "list prepend")
	if err != nil {
		return loweredExpr{}, err
	}
	value, err := l.lowerExprWithExpectedType(fn, expr.Args[0], listInfo.Elem)
	if err != nil {
		return loweredExpr{}, err
	}
	if l.isVoidType(listInfo.Elem) || isVoidExpr(value.expr) {
		value = l.materializeVoidValue(value)
	}
	elemType, err := l.goType(listInfo.Elem)
	if err != nil {
		return loweredExpr{}, err
	}
	ops := [2]operand{target, valueOperand(value, listInfo.Elem)}
	stmts, err := l.sequenceOperands(ops[:])
	if err != nil {
		return loweredExpr{}, err
	}
	// The target is used three times; the value is evaluated in the append.
	if stmts, err = l.evaluateOnce(stmts, &ops[0]); err != nil {
		return loweredExpr{}, err
	}
	targetExpr, valueExpr := ops[0].expr, ops[1].expr
	assign := &ast.AssignStmt{Lhs: []ast.Expr{targetExpr}, Tok: token.ASSIGN, Rhs: []ast.Expr{&ast.CallExpr{Fun: l.ident("append"), Args: []ast.Expr{&ast.CompositeLit{Type: &ast.ArrayType{Elt: elemType}, Elts: []ast.Expr{valueExpr}}, targetExpr}, Ellipsis: 2}}}
	stmts = append(stmts, assign)
	return loweredExpr{stmts: stmts, expr: &ast.CallExpr{Fun: l.ident("len"), Args: []ast.Expr{targetExpr}}}, nil
}

func (l *lowerer) lowerListSort(fn air.Function, expr air.Expr) (loweredExpr, error) {
	if expr.Target == nil || len(expr.Args) != 1 {
		return loweredExpr{}, fmt.Errorf("list sort expects target and comparator")
	}
	target, err := l.lowerExpr(fn, *expr.Target)
	if err != nil {
		return loweredExpr{}, err
	}
	cmp, err := l.lowerExpr(fn, expr.Args[0])
	if err != nil {
		return loweredExpr{}, err
	}
	target.expr = l.valueThroughReference(expr.Target.Type, target.expr)
	ops := [2]operand{placeOperand(target, expr.Target), sourcedOperand(cmp, expr.Args[0].Type, &expr.Args[0])}
	stmts, err := l.sequenceOperands(ops[:])
	if err != nil {
		return loweredExpr{}, err
	}
	// The less function uses the receiver and calls the comparator once per
	// comparison.
	for i := range ops {
		if stmts, err = l.evaluateOnce(stmts, &ops[i]); err != nil {
			return loweredExpr{}, err
		}
	}
	targetExpr := ops[0].expr
	cmp.expr = ops[1].expr
	sortAlias := l.registerImport("sort", "sort")
	lessFunc := &ast.FuncLit{
		Type: &ast.FuncType{
			Params: &ast.FieldList{List: []*ast.Field{
				{Names: []*ast.Ident{l.ident("i")}, Type: l.ident("int")},
				{Names: []*ast.Ident{l.ident("j")}, Type: l.ident("int")},
			}},
			Results: &ast.FieldList{List: []*ast.Field{{Type: l.ident("bool")}}},
		},
		Body: &ast.BlockStmt{List: []ast.Stmt{
			&ast.ReturnStmt{Results: []ast.Expr{&ast.CallExpr{Fun: cmp.expr, Args: []ast.Expr{
				&ast.IndexExpr{X: targetExpr, Index: l.ident("i")},
				&ast.IndexExpr{X: targetExpr, Index: l.ident("j")},
			}}}},
		}},
	}
	stmts = append(stmts, &ast.ExprStmt{X: &ast.CallExpr{Fun: &ast.SelectorExpr{X: l.ident(sortAlias), Sel: l.ident("SliceStable")}, Args: []ast.Expr{targetExpr, lessFunc}}})
	return loweredExpr{stmts: stmts, expr: l.ident("nil")}, nil
}

func (l *lowerer) lowerListPush(fn air.Function, expr air.Expr) (loweredExpr, error) {
	if expr.Target == nil {
		return loweredExpr{}, fmt.Errorf("list push missing target")
	}
	if len(expr.Args) != 1 {
		return loweredExpr{}, fmt.Errorf("list push expects one arg")
	}
	target, err := l.lowerMutationTarget(fn, expr.Target, "list push")
	if err != nil {
		return loweredExpr{}, err
	}
	var value loweredExpr
	valueType := expr.Args[0].Type
	info, ok := l.typeInfoThroughReference(expr.Target.Type)
	isList := ok && info.Kind == air.TypeList
	if isList {
		valueType = info.Elem
		value, err = l.lowerExprWithExpectedType(fn, expr.Args[0], info.Elem)
	} else {
		value, err = l.lowerExpr(fn, expr.Args[0])
	}
	if err != nil {
		return loweredExpr{}, err
	}
	if isList && l.isVoidType(info.Elem) {
		value = l.materializeVoidValue(value)
	}
	if isVoidExpr(value.expr) {
		value.expr = l.voidValueExpr()
	}
	ops := [2]operand{target, valueOperand(value, valueType)}
	stmts, err := l.sequenceOperands(ops[:])
	if err != nil {
		return loweredExpr{}, err
	}
	// The target is used three times; the value is evaluated in the append.
	if stmts, err = l.evaluateOnce(stmts, &ops[0]); err != nil {
		return loweredExpr{}, err
	}
	targetExpr, valueExpr := ops[0].expr, ops[1].expr
	assign := &ast.AssignStmt{
		Lhs: []ast.Expr{targetExpr},
		Tok: token.ASSIGN,
		Rhs: []ast.Expr{&ast.CallExpr{Fun: l.ident("append"), Args: []ast.Expr{targetExpr, valueExpr}}},
	}
	stmts = append(stmts, assign)
	return loweredExpr{stmts: stmts, expr: &ast.CallExpr{Fun: l.ident("len"), Args: []ast.Expr{targetExpr}}}, nil
}

func (l *lowerer) lowerListTruncate(fn air.Function, expr air.Expr) (loweredExpr, error) {
	if expr.Target == nil || len(expr.Args) != 1 {
		return loweredExpr{}, fmt.Errorf("list truncate expects target and length")
	}
	target, err := l.lowerMutationTarget(fn, expr.Target, "list truncate")
	if err != nil {
		return loweredExpr{}, err
	}
	size, err := l.lowerExpr(fn, expr.Args[0])
	if err != nil {
		return loweredExpr{}, err
	}
	ops := [2]operand{target, sourcedOperand(size, expr.Args[0].Type, &expr.Args[0])}
	stmts, err := l.sequenceOperands(ops[:])
	if err != nil {
		return loweredExpr{}, err
	}
	// The target is used up to four times (len check, clear, slice, assign).
	if stmts, err = l.evaluateOnce(stmts, &ops[0]); err != nil {
		return loweredExpr{}, err
	}
	targetExpr := ops[0].expr
	sizeName := l.nextTemp()
	stmts = append(stmts,
		&ast.AssignStmt{Lhs: []ast.Expr{l.ident(sizeName)}, Tok: token.DEFINE, Rhs: []ast.Expr{ops[1].expr}},
		&ast.IfStmt{
			Cond: &ast.BinaryExpr{X: l.ident(sizeName), Op: token.LSS, Y: &ast.BasicLit{Kind: token.INT, Value: "0"}},
			Body: &ast.BlockStmt{List: []ast.Stmt{
				&ast.AssignStmt{Lhs: []ast.Expr{l.ident(sizeName)}, Tok: token.ASSIGN, Rhs: []ast.Expr{&ast.BasicLit{Kind: token.INT, Value: "0"}}},
			}},
		},
		&ast.IfStmt{
			Cond: &ast.BinaryExpr{X: l.ident(sizeName), Op: token.LSS, Y: &ast.CallExpr{Fun: l.ident("len"), Args: []ast.Expr{targetExpr}}},
			Body: &ast.BlockStmt{List: []ast.Stmt{
				&ast.ExprStmt{X: &ast.CallExpr{Fun: l.ident("clear"), Args: []ast.Expr{&ast.SliceExpr{X: targetExpr, Low: l.ident(sizeName)}}}},
				&ast.AssignStmt{Lhs: []ast.Expr{targetExpr}, Tok: token.ASSIGN, Rhs: []ast.Expr{&ast.SliceExpr{X: targetExpr, High: l.ident(sizeName)}}},
			}},
		},
	)
	return loweredExpr{stmts: stmts, expr: l.ident("nil")}, nil
}

// lowerMutationTarget lowers the receiver of a built-in method that writes
// to it in place, such as push, prepend, and Maybe set and clear, to a place
// operand. The checker accepts a mutable reference, or a field reached through
// one, as such a receiver; the field may be a Go struct's (#678). A reference
// lowers to a dereference, which is a place even when the reference comes
// from a call (#600, #601).
func (l *lowerer) lowerMutationTarget(fn air.Function, target *air.Expr, method string) (operand, error) {
	switch target.Kind {
	case air.ExprLoadLocal, air.ExprLoadGlobal, air.ExprGetField, air.ExprForeignFieldAccess, air.ExprListAt:
	default:
		if !l.isReferenceType(target.Type) {
			return operand{}, fmt.Errorf("%s requires a variable, field, element, or mutable reference target", method)
		}
	}
	lowered, err := l.lowerExpr(fn, *target)
	if err != nil {
		return operand{}, err
	}
	lowered.expr = l.valueThroughReference(target.Type, lowered.expr)
	return placeOperand(lowered, target), nil
}

func (l *lowerer) lowerMakeMap(fn air.Function, expr air.Expr) (loweredExpr, error) {
	payload := expr.AggregatePayload()
	if payload == nil {
		return loweredExpr{}, fmt.Errorf("map value is missing its payload")
	}
	keyType, valueType := l.mapKeyValueTypes(expr.Type)
	typ, err := l.goType(expr.Type)
	if err != nil {
		return loweredExpr{}, err
	}
	// Keys and values alternate in source order.
	var buf operandBuffer
	ops := buf.operands(2 * len(payload.Entries))[:0]
	for i := range payload.Entries {
		key, err := l.lowerValueOperand(fn, &payload.Entries[i].Key, keyType)
		if err != nil {
			return loweredExpr{}, err
		}
		value, err := l.lowerValueOperand(fn, &payload.Entries[i].Value, valueType)
		if err != nil {
			return loweredExpr{}, err
		}
		ops = append(ops, key, value)
	}
	stmts, err := l.sequenceOperands(ops)
	if err != nil {
		return loweredExpr{}, err
	}
	elts := make([]ast.Expr, len(payload.Entries))
	for i := range payload.Entries {
		elts[i] = &ast.KeyValueExpr{Key: ops[2*i].expr, Value: ops[2*i+1].expr}
	}
	return loweredExpr{stmts: stmts, expr: &ast.CompositeLit{Type: typ, Elts: elts}}, nil
}

func (l *lowerer) lowerMapHas(fn air.Function, expr air.Expr) (loweredExpr, error) {
	if expr.Target == nil || len(expr.Args) != 1 {
		return loweredExpr{}, fmt.Errorf("map has expects target and one arg")
	}
	target, err := l.lowerExpr(fn, *expr.Target)
	if err != nil {
		return loweredExpr{}, err
	}
	key, err := l.lowerMapKeyArg(fn, expr.Target.Type, expr.Args[0])
	if err != nil {
		return loweredExpr{}, err
	}
	temp := l.nextTemp()
	decls, err := l.declareTemp(expr.Type, temp)
	if err != nil {
		return loweredExpr{}, err
	}
	okName := l.nextTemp()
	stmts, err := l.sequenceOperandPair(&target, expr.Target, &key, l.mapKeyArgType(expr.Target.Type, expr.Args[0]))
	if err != nil {
		return loweredExpr{}, err
	}
	stmts = append(stmts, decls...)
	lookup := &ast.IndexExpr{X: l.valueThroughReference(expr.Target.Type, target.expr), Index: key.expr}
	stmts = append(stmts, &ast.AssignStmt{Lhs: []ast.Expr{l.ident("_"), l.ident(okName)}, Tok: token.DEFINE, Rhs: []ast.Expr{lookup}})
	stmts = append(stmts, &ast.AssignStmt{Lhs: []ast.Expr{l.ident(temp)}, Tok: token.ASSIGN, Rhs: []ast.Expr{l.ident(okName)}})
	return loweredExpr{stmts: stmts, expr: l.ident(temp)}, nil
}

func (l *lowerer) lowerAsyncStart(fn air.Function, expr air.Expr) (loweredExpr, error) {
	if len(expr.Args) != 1 {
		return loweredExpr{}, fmt.Errorf("async start expects one arg")
	}
	task, err := l.lowerExpr(fn, expr.Args[0])
	if err != nil {
		return loweredExpr{}, err
	}
	stmts := append(task.stmts, &ast.GoStmt{Call: &ast.CallExpr{Fun: task.expr}})
	return loweredExpr{stmts: stmts, expr: l.voidValueExpr()}, nil
}

// lowerMakeChannel lowers Chan::new to `make(chan T)` or `make(chan T, capacity)`.
func (l *lowerer) lowerMakeChannel(fn air.Function, expr air.Expr) (loweredExpr, error) {
	if len(expr.Args) != 1 {
		return loweredExpr{}, fmt.Errorf("make channel expects one arg")
	}
	chanType, err := l.goType(expr.Type)
	if err != nil {
		return loweredExpr{}, err
	}
	capacity, err := l.lowerExpr(fn, expr.Args[0])
	if err != nil {
		return loweredExpr{}, err
	}
	call := &ast.CallExpr{Fun: l.ident("make"), Args: []ast.Expr{chanType, &ast.CallExpr{Fun: l.runtimeQualified("ValueOrZero"), Args: []ast.Expr{capacity.expr}}}}
	return loweredExpr{stmts: capacity.stmts, expr: call}, nil
}

// lowerChannelSend lowers Chan.send/Sender.send to `ch <- value` and yields Void.
func (l *lowerer) lowerChannelSend(fn air.Function, expr air.Expr) (loweredExpr, error) {
	if len(expr.Args) != 2 {
		return loweredExpr{}, fmt.Errorf("channel send expects two args")
	}
	ch, err := l.lowerExpr(fn, expr.Args[0])
	if err != nil {
		return loweredExpr{}, err
	}
	value, err := l.lowerExpr(fn, expr.Args[1])
	if err != nil {
		return loweredExpr{}, err
	}
	stmts, err := l.sequenceOperandPair(&ch, &expr.Args[0], &value, expr.Args[1].Type)
	if err != nil {
		return loweredExpr{}, err
	}
	stmts = append(stmts, &ast.SendStmt{Chan: ch.expr, Value: value.expr})
	return loweredExpr{stmts: stmts, expr: l.voidValueExpr()}, nil
}

// lowerChannelRecv lowers Chan.recv/Receiver.recv to `v, ok := <-ch` wrapped into a
// Maybe (some on a live receive, none on a closed-and-drained channel).
func (l *lowerer) lowerChannelRecv(fn air.Function, expr air.Expr) (loweredExpr, error) {
	if len(expr.Args) != 1 {
		return loweredExpr{}, fmt.Errorf("channel recv expects one arg")
	}
	ch, err := l.lowerExpr(fn, expr.Args[0])
	if err != nil {
		return loweredExpr{}, err
	}
	temp := l.nextTemp()
	decls, err := l.declareTemp(expr.Type, temp)
	if err != nil {
		return loweredExpr{}, err
	}
	valueTemp := l.nextTemp()
	okName := l.nextTemp()
	recv := ast.Expr(&ast.UnaryExpr{Op: token.ARROW, X: ch.expr})
	stmts := append(ch.stmts, decls...)
	someExpr, err := l.maybeSomeExpr(expr.Type, l.ident(valueTemp))
	if err != nil {
		return loweredExpr{}, err
	}
	stmts = append(stmts, &ast.IfStmt{
		Init: &ast.AssignStmt{Lhs: []ast.Expr{l.ident(valueTemp), l.ident(okName)}, Tok: token.DEFINE, Rhs: []ast.Expr{recv}},
		Cond: l.ident(okName),
		Body: &ast.BlockStmt{List: []ast.Stmt{
			&ast.AssignStmt{Lhs: []ast.Expr{l.ident(temp)}, Tok: token.ASSIGN, Rhs: []ast.Expr{someExpr}},
		}},
	})
	return loweredExpr{stmts: stmts, expr: l.ident(temp)}, nil
}

// lowerChannelClose lowers Chan.close/Sender.close to `close(ch)` and yields Void.
func (l *lowerer) lowerChannelClose(fn air.Function, expr air.Expr) (loweredExpr, error) {
	if len(expr.Args) != 1 {
		return loweredExpr{}, fmt.Errorf("channel close expects one arg")
	}
	ch, err := l.lowerExpr(fn, expr.Args[0])
	if err != nil {
		return loweredExpr{}, err
	}
	stmts := append(ch.stmts, &ast.ExprStmt{X: &ast.CallExpr{Fun: l.ident("close"), Args: []ast.Expr{ch.expr}}})
	return loweredExpr{stmts: stmts, expr: l.voidValueExpr()}, nil
}

// lowerChannelNarrow converts a bidirectional channel to a directional view via
// a Go conversion to the result's directional channel type (ADR 0032 Layer 2).
func (l *lowerer) lowerChannelNarrow(fn air.Function, expr air.Expr) (loweredExpr, error) {
	if len(expr.Args) != 1 {
		return loweredExpr{}, fmt.Errorf("channel narrow expects one arg")
	}
	ch, err := l.lowerExpr(fn, expr.Args[0])
	if err != nil {
		return loweredExpr{}, err
	}
	typ, err := l.goType(expr.Type)
	if err != nil {
		return loweredExpr{}, err
	}
	// (<-chan T)(ch) / (chan<- T)(ch). Parenthesize the channel type so it parses
	// as a conversion.
	return loweredExpr{stmts: ch.stmts, expr: &ast.CallExpr{
		Fun:  &ast.ParenExpr{X: typ},
		Args: []ast.Expr{ch.expr},
	}}, nil
}

// lowerSelect emits a native Go select statement (ADR 0032). Channel and send
// operands are hoisted before the select so they are evaluated once; recv arms
// with a binding build the element Maybe from the comma-ok receive.
// channelOperand is a channel operand read through its reference, if any.
func (l *lowerer) channelOperand(ch loweredExpr, source *air.Expr) operand {
	if l.isReferenceType(source.Type) {
		ch.expr = l.valueThroughReference(source.Type, ch.expr)
		return valueOperand(ch, air.NoType)
	}
	return sourcedOperand(ch, source.Type, source)
}

func (l *lowerer) lowerSelect(fn air.Function, expr air.Expr) (loweredExpr, error) {
	payload := expr.SelectPayload()
	if payload == nil {
		return loweredExpr{}, fmt.Errorf("select is missing its payload")
	}
	var preStmts []ast.Stmt
	var resultExpr ast.Expr = l.ident("nil")
	var assignTarget ast.Expr
	if !l.isVoidType(expr.Type) {
		temp := l.nextTemp()
		decls, err := l.declareTemp(expr.Type, temp)
		if err != nil {
			return loweredExpr{}, err
		}
		preStmts = append(preStmts, decls...)
		assignTarget = l.ident(temp)
		resultExpr = l.ident(temp)
	}

	// Channel operands and sent values are evaluated in source order on entry
	// to the select. slots[i] is where ops[i] is used in its clause.
	var ops []operand
	var slots []*ast.Expr
	clauses := []ast.Stmt{}
	for _, arm := range payload.Cases {
		clause := &ast.CommClause{}
		switch arm.Kind {
		case air.SelectArmDefault:
			body, err := l.lowerValueBlock(fn, arm.Body, expr.Type, assignTarget)
			if err != nil {
				return loweredExpr{}, err
			}
			clause.Body = body

		case air.SelectArmSend:
			if arm.Channel == nil || arm.Value == nil {
				return loweredExpr{}, fmt.Errorf("select send arm missing channel or value")
			}
			ch, err := l.lowerExpr(fn, *arm.Channel)
			if err != nil {
				return loweredExpr{}, err
			}
			val, err := l.lowerExpr(fn, *arm.Value)
			if err != nil {
				return loweredExpr{}, err
			}
			send := &ast.SendStmt{}
			ops = append(ops, l.channelOperand(ch, arm.Channel), sourcedOperand(val, arm.Value.Type, arm.Value))
			slots = append(slots, &send.Chan, &send.Value)
			clause.Comm = send
			body, err := l.lowerValueBlock(fn, arm.Body, expr.Type, assignTarget)
			if err != nil {
				return loweredExpr{}, err
			}
			clause.Body = body

		case air.SelectArmRecv:
			if arm.Channel == nil {
				return loweredExpr{}, fmt.Errorf("select recv arm missing channel")
			}
			ch, err := l.lowerExpr(fn, *arm.Channel)
			if err != nil {
				return loweredExpr{}, err
			}
			receive := &ast.UnaryExpr{Op: token.ARROW}
			ops = append(ops, l.channelOperand(ch, arm.Channel))
			slots = append(slots, &receive.X)
			recv := ast.Expr(receive)
			if arm.HasBind {
				valueTemp := l.nextTemp()
				okTemp := l.nextTemp()
				clause.Comm = &ast.AssignStmt{
					Lhs: []ast.Expr{l.ident(valueTemp), l.ident(okTemp)},
					Tok: token.DEFINE,
					Rhs: []ast.Expr{recv},
				}
				bindName := l.localName(fn, arm.BindLocal)
				l.declaredLocals[arm.BindLocal] = true
				maybeTypeID := fn.Locals[arm.BindLocal].Type
				decls, err := l.declareTemp(maybeTypeID, bindName)
				if err != nil {
					return loweredExpr{}, err
				}
				someExpr, err := l.maybeSomeExpr(maybeTypeID, l.ident(valueTemp))
				if err != nil {
					return loweredExpr{}, err
				}
				body, err := l.lowerValueBlock(fn, arm.Body, expr.Type, assignTarget)
				if err != nil {
					return loweredExpr{}, err
				}
				prefix := append([]ast.Stmt{}, decls...)
				prefix = append(prefix,
					&ast.IfStmt{
						Cond: l.ident(okTemp),
						Body: &ast.BlockStmt{List: []ast.Stmt{
							&ast.AssignStmt{Lhs: []ast.Expr{l.ident(bindName)}, Tok: token.ASSIGN, Rhs: []ast.Expr{someExpr}},
						}},
					},
					&ast.AssignStmt{Lhs: []ast.Expr{l.ident("_")}, Tok: token.ASSIGN, Rhs: []ast.Expr{l.ident(bindName)}},
				)
				clause.Body = append(prefix, body...)
			} else {
				clause.Comm = &ast.ExprStmt{X: recv}
				body, err := l.lowerValueBlock(fn, arm.Body, expr.Type, assignTarget)
				if err != nil {
					return loweredExpr{}, err
				}
				clause.Body = body
			}

		default:
			return loweredExpr{}, fmt.Errorf("unknown select arm kind %d", arm.Kind)
		}
		clauses = append(clauses, clause)
	}

	operandStmts, err := l.sequenceOperands(ops)
	if err != nil {
		return loweredExpr{}, err
	}
	for i := range ops {
		*slots[i] = ops[i].expr
	}
	preStmts = append(preStmts, operandStmts...)
	preStmts = append(preStmts, &ast.SelectStmt{Body: &ast.BlockStmt{List: clauses}})
	return loweredExpr{stmts: preStmts, expr: resultExpr}, nil
}

func (l *lowerer) lowerMapGet(fn air.Function, expr air.Expr) (loweredExpr, error) {
	stmts, lookup, err := l.lowerMapGetLookup(fn, expr)
	if err != nil {
		return loweredExpr{}, err
	}
	temp := l.nextTemp()
	decls, err := l.declareTemp(expr.Type, temp)
	if err != nil {
		return loweredExpr{}, err
	}
	valueTemp := l.nextTemp()
	okName := l.nextTemp()
	stmts = append(stmts, decls...)
	someExpr, err := l.maybeSomeExpr(expr.Type, l.ident(valueTemp))
	if err != nil {
		return loweredExpr{}, err
	}
	stmts = append(stmts, &ast.IfStmt{
		Init: &ast.AssignStmt{Lhs: []ast.Expr{l.ident(valueTemp), l.ident(okName)}, Tok: token.DEFINE, Rhs: []ast.Expr{lookup}},
		Cond: l.ident(okName),
		Body: &ast.BlockStmt{List: []ast.Stmt{
			&ast.AssignStmt{Lhs: []ast.Expr{l.ident(temp)}, Tok: token.ASSIGN, Rhs: []ast.Expr{someExpr}},
		}},
	})
	return loweredExpr{stmts: stmts, expr: l.ident(temp)}, nil
}

func (l *lowerer) lowerMapSet(fn air.Function, expr air.Expr) (loweredExpr, error) {
	if expr.Target == nil || len(expr.Args) != 2 {
		return loweredExpr{}, fmt.Errorf("map set expects target and two args")
	}
	target, err := l.lowerExpr(fn, *expr.Target)
	if err != nil {
		return loweredExpr{}, err
	}
	keyType, valueType := l.mapKeyValueTypes(expr.Target.Type)
	key, err := l.lowerValueOperand(fn, &expr.Args[0], keyType)
	if err != nil {
		return loweredExpr{}, err
	}
	value, err := l.lowerValueOperand(fn, &expr.Args[1], valueType)
	if err != nil {
		return loweredExpr{}, err
	}
	ops := [3]operand{sourcedOperand(target, expr.Target.Type, expr.Target), key, value}
	stmts, err := l.sequenceOperandsInOrder(ops[:], operandOrderAfter(1, expr.ArgOrder()))
	if err != nil {
		return loweredExpr{}, err
	}
	stmts = append(stmts, &ast.AssignStmt{Lhs: []ast.Expr{&ast.IndexExpr{X: l.valueThroughReference(expr.Target.Type, ops[0].expr), Index: ops[1].expr}}, Tok: token.ASSIGN, Rhs: []ast.Expr{ops[2].expr}})
	return loweredExpr{stmts: stmts, expr: l.voidValueExpr()}, nil
}

func (l *lowerer) lowerMapDelete(fn air.Function, expr air.Expr) (loweredExpr, error) {
	if expr.Target == nil || len(expr.Args) != 1 {
		return loweredExpr{}, fmt.Errorf("map delete expects target and one arg")
	}
	target, err := l.lowerExpr(fn, *expr.Target)
	if err != nil {
		return loweredExpr{}, err
	}
	key, err := l.lowerMapKeyArg(fn, expr.Target.Type, expr.Args[0])
	if err != nil {
		return loweredExpr{}, err
	}
	stmts, err := l.sequenceOperandPair(&target, expr.Target, &key, l.mapKeyArgType(expr.Target.Type, expr.Args[0]))
	if err != nil {
		return loweredExpr{}, err
	}
	stmts = append(stmts, &ast.ExprStmt{X: &ast.CallExpr{Fun: l.ident("delete"), Args: []ast.Expr{l.valueThroughReference(expr.Target.Type, target.expr), key.expr}}})
	return loweredExpr{stmts: stmts, expr: l.ident("nil")}, nil
}

func (l *lowerer) lowerMapKeys(fn air.Function, expr air.Expr) (loweredExpr, error) {
	if expr.Target == nil {
		return loweredExpr{}, fmt.Errorf("map keys missing target")
	}
	target, err := l.lowerExpr(fn, *expr.Target)
	if err != nil {
		return loweredExpr{}, err
	}
	keys, err := l.mapKeysExpr(expr.Target.Type, target.expr)
	if err != nil {
		return loweredExpr{}, err
	}
	return loweredExpr{stmts: target.stmts, expr: keys}, nil
}

func (l *lowerer) lowerMapKeyAt(fn air.Function, expr air.Expr) (loweredExpr, error) {
	if expr.Target == nil || len(expr.Args) != 1 {
		return loweredExpr{}, fmt.Errorf("map key_at expects target and one arg")
	}
	target, err := l.lowerExpr(fn, *expr.Target)
	if err != nil {
		return loweredExpr{}, err
	}
	index, err := l.lowerExpr(fn, expr.Args[0])
	if err != nil {
		return loweredExpr{}, err
	}
	stmts, err := l.sequenceOperandPair(&target, expr.Target, &index, expr.Args[0].Type)
	if err != nil {
		return loweredExpr{}, err
	}
	keys, err := l.mapKeysExpr(expr.Target.Type, target.expr)
	if err != nil {
		return loweredExpr{}, err
	}
	return loweredExpr{stmts: stmts, expr: &ast.IndexExpr{X: keys, Index: index.expr}}, nil
}

func (l *lowerer) lowerMapValueAt(fn air.Function, expr air.Expr) (loweredExpr, error) {
	if expr.Target == nil || len(expr.Args) != 1 {
		return loweredExpr{}, fmt.Errorf("map value_at expects target and one arg")
	}
	target, err := l.lowerExpr(fn, *expr.Target)
	if err != nil {
		return loweredExpr{}, err
	}
	index, err := l.lowerExpr(fn, expr.Args[0])
	if err != nil {
		return loweredExpr{}, err
	}
	stmts, err := l.sequenceOperandPair(&target, expr.Target, &index, expr.Args[0].Type)
	if err != nil {
		return loweredExpr{}, err
	}
	keys, err := l.mapKeysExpr(expr.Target.Type, target.expr)
	if err != nil {
		return loweredExpr{}, err
	}
	keyExpr := &ast.IndexExpr{X: keys, Index: index.expr}
	return loweredExpr{stmts: stmts, expr: &ast.IndexExpr{X: l.valueThroughReference(expr.Target.Type, target.expr), Index: keyExpr}}, nil
}

func (l *lowerer) mapKeysExpr(typeID air.TypeID, mapExpr ast.Expr) (ast.Expr, error) {
	info, ok := l.typeInfoThroughReference(typeID)
	if !ok {
		return nil, fmt.Errorf("invalid map type %d", typeID)
	}
	mapExpr = l.valueThroughReference(typeID, mapExpr)
	if info.Kind != air.TypeMap && !(info.Kind == air.TypeForeignType && validTypeID(l.program, info.Key) && validTypeID(l.program, info.Value)) {
		return nil, fmt.Errorf("type %s is not a map", info.Name)
	}
	mapValueType := typeID
	if referent, reference := l.referentType(typeID); reference {
		mapValueType = referent
	}
	mapType, err := l.goType(mapValueType)
	if err != nil {
		return nil, err
	}
	keyType, err := l.goType(info.Key)
	if err != nil {
		return nil, err
	}
	keysType := &ast.ArrayType{Elt: keyType}
	return &ast.CallExpr{
		Fun: &ast.FuncLit{
			Type: &ast.FuncType{
				Params:  &ast.FieldList{List: []*ast.Field{{Names: []*ast.Ident{l.ident("m")}, Type: mapType}}},
				Results: &ast.FieldList{List: []*ast.Field{{Type: keysType}}},
			},
			Body: &ast.BlockStmt{List: []ast.Stmt{
				&ast.AssignStmt{
					Lhs: []ast.Expr{l.ident("keys")},
					Tok: token.DEFINE,
					Rhs: []ast.Expr{&ast.CallExpr{Fun: l.ident("make"), Args: []ast.Expr{keysType, &ast.BasicLit{Kind: token.INT, Value: "0"}, &ast.CallExpr{Fun: l.ident("len"), Args: []ast.Expr{l.ident("m")}}}}},
				},
				&ast.RangeStmt{
					Key: l.ident("k"),
					Tok: token.DEFINE,
					X:   l.ident("m"),
					Body: &ast.BlockStmt{List: []ast.Stmt{&ast.AssignStmt{
						Lhs: []ast.Expr{l.ident("keys")},
						Tok: token.ASSIGN,
						Rhs: []ast.Expr{&ast.CallExpr{Fun: l.ident("append"), Args: []ast.Expr{l.ident("keys"), l.ident("k")}}},
					}}},
				},
				&ast.ReturnStmt{Results: []ast.Expr{l.ident("keys")}},
			}},
		},
		Args: []ast.Expr{mapExpr},
	}, nil
}

func mustTypeExpr(l *lowerer, typeID air.TypeID) ast.Expr {
	typ, err := l.goType(typeID)
	if err != nil {
		panic(err)
	}
	return typ
}

func (l *lowerer) lowerTraitReferenceProjection(fn air.Function, expr air.Expr) (loweredExpr, error) {
	payload := expr.TraitPayload()
	if expr.Target == nil || payload == nil || !l.isReferenceType(expr.Type) || !validImplID(l.program, payload.Impl) {
		return loweredExpr{}, fmt.Errorf("invalid mutable trait reference projection")
	}
	reference := l.program.Types[expr.Type-1]
	if !l.isTraitObjectType(reference.Elem) {
		return loweredExpr{}, fmt.Errorf("mutable trait projection destination is not a trait reference")
	}
	traitID := l.program.Types[reference.Elem-1].Trait
	if !validTraitID(l.program, traitID) {
		return loweredExpr{}, fmt.Errorf("invalid mutable trait projection trait %d", traitID)
	}
	target, err := l.lowerExpr(fn, *expr.Target)
	if err != nil {
		return loweredExpr{}, err
	}
	traitType, err := l.goType(reference.Elem)
	if err != nil {
		return loweredExpr{}, err
	}
	return loweredExpr{stmts: target.stmts, expr: &ast.CallExpr{Fun: traitType, Args: []ast.Expr{target.expr}}}, nil
}

func (l *lowerer) lowerTraitCall(fn air.Function, expr air.Expr) (loweredExpr, error) {
	sink := l.takeMaybeCallSink()
	resSink := l.takeResultCallSink()
	if expr.Target == nil {
		return loweredExpr{}, fmt.Errorf("trait call missing target")
	}
	payload := expr.TraitPayload()
	if payload == nil {
		return loweredExpr{}, fmt.Errorf("trait call is missing its payload")
	}
	target, err := l.lowerExpr(fn, *expr.Target)
	if err != nil {
		return loweredExpr{}, err
	}
	if payload.Trait < 0 || int(payload.Trait) >= len(l.program.Traits) {
		return loweredExpr{}, fmt.Errorf("invalid trait id %d", payload.Trait)
	}
	trait := l.program.Traits[payload.Trait]
	if payload.Method < 0 || payload.Method >= len(trait.Methods) {
		return loweredExpr{}, fmt.Errorf("invalid trait method %d for %s", payload.Method, trait.Name)
	}
	method := trait.Methods[payload.Method]
	targetIsTraitObject := validTypeID(l.program, expr.Target.Type) && l.program.Types[expr.Target.Type-1].Kind == air.TypeTraitObject
	if l.isReferenceType(expr.Target.Type) {
		targetIsTraitObject = l.isTraitObjectType(l.program.Types[expr.Target.Type-1].Elem)
	}
	if trait.Name == "ToString" && method.Name == "to_str" && !targetIsTraitObject {
		return loweredExpr{stmts: target.stmts, expr: l.toStringExpr(expr.Target.Type, target.expr)}, nil
	}
	if !targetIsTraitObject {
		return loweredExpr{}, fmt.Errorf("unsupported trait call %s.%s", trait.Name, method.Name)
	}
	return l.lowerNativeTraitInterfaceCall(fn, target, expr, sink, resSink)
}

func (l *lowerer) lowerNativeTraitInterfaceCall(fn air.Function, target loweredExpr, expr air.Expr, sink *maybeCallSink, resSink *resultCallSink) (loweredExpr, error) {
	payload := expr.TraitPayload()
	if payload == nil {
		return loweredExpr{}, fmt.Errorf("native trait call is missing its payload")
	}
	if payload.Trait < 0 || int(payload.Trait) >= len(l.program.Traits) {
		return loweredExpr{}, fmt.Errorf("invalid trait id %d", payload.Trait)
	}
	trait := l.program.Traits[payload.Trait]
	if payload.Method < 0 || payload.Method >= len(trait.Methods) {
		return loweredExpr{}, fmt.Errorf("invalid trait method %d for %s", payload.Method, trait.Name)
	}
	method := trait.Methods[payload.Method]
	methodName := traitDispatchMethodName(trait.ID, payload.Method)
	if l.usesNativeTraitInterface(l.traitObjectTypeID(trait.ID)) {
		var ok bool
		methodName, ok = goMethodName(method.Name)
		if !ok {
			return loweredExpr{}, fmt.Errorf("trait method %s cannot be lowered as a Go method", method.Name)
		}
	}
	var buf operandBuffer
	ops := buf.operands(1 + len(expr.Args))
	ops[0] = sourcedOperand(target, expr.Target.Type, expr.Target)
	writeback, err := l.lowerCallArgOperands(ops[1:], fn, expr.Args, method.Signature.Params, nil)
	if err != nil {
		return loweredExpr{}, err
	}
	stmts, err := l.sequenceOperandsInOrder(ops, operandOrderAfter(1, expr.ArgOrder()))
	if err != nil {
		return loweredExpr{}, err
	}
	call := &ast.CallExpr{Fun: &ast.SelectorExpr{X: ops[0].expr, Sel: l.ident(methodName)}, Args: operandExprs(ops[1:])}
	if l.abiReturnShapeAvailable(method.Signature.Return) && len(writeback) == 0 {
		if captured, ok := sink.tryCapture(l, expr.Type, method.Signature.Return, stmts, call); ok {
			return captured, nil
		}
		if captured, ok := resSink.tryCapture(l, expr.Type, method.Signature.Return, stmts, call); ok {
			return captured, nil
		}
		return l.packABICallResult(expr.Type, method.Signature.Return, stmts, call)
	}
	return l.finishCallWithWriteback(expr.Type, stmts, call, writeback)
}

func (l *lowerer) exprIsMutableReference(fn air.Function, expr air.Expr) bool {
	if l.isReferenceType(expr.Type) {
		return true
	}
	switch expr.Kind {
	case air.ExprLoadLocal:
		payload := expr.LocalPayload()
		return payload != nil && l.localIsPointerParam(fn, payload.Local)
	default:
		return false
	}
}

func (l *lowerer) isBuiltinToStringTraitCall(expr air.Expr, typeID air.TypeID) bool {
	payload := expr.TraitPayload()
	if payload == nil {
		return false
	}
	if payload.Trait < 0 || int(payload.Trait) >= len(l.program.Traits) || payload.Method < 0 {
		return false
	}
	trait := l.program.Traits[payload.Trait]
	if payload.Method >= len(trait.Methods) || trait.Name != "ToString" || trait.Methods[payload.Method].Name != "to_str" {
		return false
	}
	if !validTypeID(l.program, typeID) {
		return false
	}
	switch l.program.Types[typeID-1].Kind {
	case air.TypeInt, air.TypeScalar, air.TypeFloat64, air.TypeBool, air.TypeByte, air.TypeRune, air.TypeStr:
		return true
	default:
		return false
	}
}

func exportedFieldName(name string) string {
	return naturalGoIdentifier(name, true)
}

func (l *lowerer) goFieldName(typ air.TypeInfo, fieldName string) string {
	// Struct fields are always exported so every struct is serializable through
	// encoding/json regardless of the struct's visibility (ADR 0031). The JSON
	// wire name is pinned to the Ard field name via a struct tag.
	return naturalGoIdentifier(fieldName, true)
}

func (l *lowerer) convertStdlibError(typeID air.TypeID, expr ast.Expr) (ast.Expr, error) {
	if !validTypeID(l.program, typeID) {
		return nil, fmt.Errorf("invalid error type id %d", typeID)
	}
	info := l.program.Types[typeID-1]
	if info.Kind == air.TypeStr {
		return &ast.CallExpr{Fun: l.qualified("fmt", "fmt", "Sprint"), Args: []ast.Expr{expr}}, nil
	}
	if info.Kind != air.TypeStruct {
		return nil, fmt.Errorf("unsupported stdlib error target kind %d", info.Kind)
	}
	elts := make([]ast.Expr, 0, len(info.Fields))
	for _, field := range info.Fields {
		elts = append(elts, &ast.KeyValueExpr{Key: l.ident(l.goFieldName(info, field.Name)), Value: &ast.SelectorExpr{X: expr, Sel: l.ident(exportedFieldName(field.Name))}})
	}
	return &ast.CompositeLit{Type: l.compositeTypeExpr(info), Elts: elts}, nil
}

func (l *lowerer) wrapValueErrorCall(resultTypeID air.TypeID, call ast.Expr) (loweredExpr, error) {
	if !validTypeID(l.program, resultTypeID) {
		return loweredExpr{}, fmt.Errorf("invalid result type id %d", resultTypeID)
	}
	resultType := l.program.Types[resultTypeID-1]
	if resultType.Kind != air.TypeResult {
		return loweredExpr{}, fmt.Errorf("expected result type, got kind %d", resultType.Kind)
	}
	valueType, err := l.goType(resultType.Value)
	if err != nil {
		return loweredExpr{}, err
	}
	valueTemp := l.nextTemp()
	errTemp := l.nextTemp()
	nativeTraitValue := l.usesNativeTraitInterface(resultType.Value)
	valueDeclType := valueType
	valueExpr := ast.Expr(l.ident(valueTemp))
	if nativeTraitValue {
		valueDeclType = l.ident("any")
		valueExpr, err = l.nativeTraitInterfaceAssertion(resultType.Value, l.ident(valueTemp))
		if err != nil {
			return loweredExpr{}, err
		}
	}
	decls := []ast.Stmt{
		&ast.DeclStmt{Decl: &ast.GenDecl{Tok: token.VAR, Specs: []ast.Spec{&ast.ValueSpec{Names: []*ast.Ident{l.ident(valueTemp)}, Type: valueDeclType}}}},
		&ast.DeclStmt{Decl: &ast.GenDecl{Tok: token.VAR, Specs: []ast.Spec{&ast.ValueSpec{Names: []*ast.Ident{l.ident(errTemp)}, Type: l.ident("error")}}}},
	}
	stmts := append([]ast.Stmt{}, decls...)
	stmts = append(stmts, &ast.AssignStmt{Lhs: []ast.Expr{l.ident(valueTemp), l.ident(errTemp)}, Tok: token.ASSIGN, Rhs: []ast.Expr{call}})
	errExpr, err := l.convertStdlibError(resultType.Error, l.ident(errTemp))
	if err != nil {
		return loweredExpr{}, err
	}
	if nativeTraitValue {
		resultTemp := l.nextTemp()
		resultTypeExpr, err := l.goType(resultTypeID)
		if err != nil {
			return loweredExpr{}, err
		}
		stmts = append(stmts,
			&ast.DeclStmt{Decl: &ast.GenDecl{Tok: token.VAR, Specs: []ast.Spec{&ast.ValueSpec{Names: []*ast.Ident{l.ident(resultTemp)}, Type: resultTypeExpr}}}},
			&ast.IfStmt{
				Cond: &ast.BinaryExpr{X: l.ident(errTemp), Op: token.EQL, Y: l.ident("nil")},
				Body: &ast.BlockStmt{List: []ast.Stmt{
					&ast.AssignStmt{Lhs: []ast.Expr{&ast.SelectorExpr{X: l.ident(resultTemp), Sel: l.ident("Value")}}, Tok: token.ASSIGN, Rhs: []ast.Expr{valueExpr}},
					&ast.AssignStmt{Lhs: []ast.Expr{&ast.SelectorExpr{X: l.ident(resultTemp), Sel: l.ident("Ok")}}, Tok: token.ASSIGN, Rhs: []ast.Expr{l.ident("true")}},
				}},
				Else: &ast.BlockStmt{List: []ast.Stmt{
					&ast.AssignStmt{Lhs: []ast.Expr{&ast.SelectorExpr{X: l.ident(resultTemp), Sel: l.ident("Err")}}, Tok: token.ASSIGN, Rhs: []ast.Expr{errExpr}},
				}},
			},
		)
		return loweredExpr{stmts: stmts, expr: l.ident(resultTemp)}, nil
	}
	resultExpr := &ast.CompositeLit{Type: mustTypeExpr(l, resultTypeID), Elts: []ast.Expr{
		&ast.KeyValueExpr{Key: l.ident("Value"), Value: valueExpr},
		&ast.KeyValueExpr{Key: l.ident("Err"), Value: errExpr},
		&ast.KeyValueExpr{Key: l.ident("Ok"), Value: &ast.BinaryExpr{X: l.ident(errTemp), Op: token.EQL, Y: l.ident("nil")}},
	}}
	return loweredExpr{stmts: stmts, expr: resultExpr}, nil
}

func (l *lowerer) wrapErrorCall(resultTypeID air.TypeID, call ast.Expr) (loweredExpr, error) {
	if !validTypeID(l.program, resultTypeID) {
		return loweredExpr{}, fmt.Errorf("invalid result type id %d", resultTypeID)
	}
	resultType := l.program.Types[resultTypeID-1]
	if resultType.Kind != air.TypeResult {
		return loweredExpr{}, fmt.Errorf("expected result type, got kind %d", resultType.Kind)
	}
	if !validTypeID(l.program, resultType.Value) || l.program.Types[resultType.Value-1].Kind != air.TypeVoid {
		return loweredExpr{}, fmt.Errorf("expected void result value, got type %d", resultType.Value)
	}
	errTemp := l.nextTemp()
	stmts := []ast.Stmt{
		&ast.DeclStmt{Decl: &ast.GenDecl{Tok: token.VAR, Specs: []ast.Spec{&ast.ValueSpec{Names: []*ast.Ident{l.ident(errTemp)}, Type: l.ident("error")}}}},
		&ast.AssignStmt{Lhs: []ast.Expr{l.ident(errTemp)}, Tok: token.ASSIGN, Rhs: []ast.Expr{call}},
	}
	errExpr, err := l.convertStdlibError(resultType.Error, l.ident(errTemp))
	if err != nil {
		return loweredExpr{}, err
	}
	resultExpr := &ast.CompositeLit{Type: mustTypeExpr(l, resultTypeID), Elts: []ast.Expr{
		&ast.KeyValueExpr{Key: l.ident("Value"), Value: l.voidValueExpr()},
		&ast.KeyValueExpr{Key: l.ident("Err"), Value: errExpr},
		&ast.KeyValueExpr{Key: l.ident("Ok"), Value: &ast.BinaryExpr{X: l.ident(errTemp), Op: token.EQL, Y: l.ident("nil")}},
	}}
	return loweredExpr{stmts: stmts, expr: resultExpr}, nil
}

func (l *lowerer) lowerUnionArgToAny(expr ast.Expr, typeID air.TypeID) (loweredExpr, error) {
	if !validTypeID(l.program, typeID) {
		return loweredExpr{}, fmt.Errorf("invalid union type id %d", typeID)
	}
	info := l.program.Types[typeID-1]
	if info.Kind != air.TypeUnion {
		return loweredExpr{expr: expr}, nil
	}
	temp := l.nextTemp()
	wrappedExpr := expr
	if _, ok := expr.(*ast.CompositeLit); ok {
		wrappedExpr = &ast.ParenExpr{X: expr}
	}
	stmts := []ast.Stmt{
		&ast.DeclStmt{Decl: &ast.GenDecl{Tok: token.VAR, Specs: []ast.Spec{&ast.ValueSpec{Names: []*ast.Ident{l.ident(temp)}, Type: l.ident("any")}}}},
	}
	cases := make([]ast.Stmt, 0, len(info.Members))
	for _, member := range info.Members {
		valueExpr := l.unionMemberReadExpr(info, member, wrappedExpr)
		if validTypeID(l.program, member.Type) && l.program.Types[member.Type-1].Kind == air.TypeVoid {
			valueExpr = l.ident("nil")
		}
		cases = append(cases, &ast.CaseClause{
			List: []ast.Expr{&ast.BasicLit{Kind: token.INT, Value: fmt.Sprintf("%d", member.Tag)}},
			Body: []ast.Stmt{&ast.AssignStmt{Lhs: []ast.Expr{l.ident(temp)}, Tok: token.ASSIGN, Rhs: []ast.Expr{valueExpr}}},
		})
	}
	stmts = append(stmts, &ast.SwitchStmt{Tag: &ast.SelectorExpr{X: wrappedExpr, Sel: l.ident(l.unionTagFieldNameFor(info))}, Body: &ast.BlockStmt{List: cases}})
	return loweredExpr{stmts: stmts, expr: l.ident(temp)}, nil
}

func (l *lowerer) lowerUnionSliceArgToAny(expr ast.Expr, typeID air.TypeID) (loweredExpr, error) {
	if !validTypeID(l.program, typeID) {
		return loweredExpr{}, fmt.Errorf("invalid list type id %d", typeID)
	}
	listInfo := l.program.Types[typeID-1]
	if listInfo.Kind != air.TypeList || !validTypeID(l.program, listInfo.Elem) {
		return loweredExpr{expr: expr}, nil
	}
	elemInfo := l.program.Types[listInfo.Elem-1]
	if elemInfo.Kind != air.TypeUnion {
		l.markRuntimeHelper("list_to_any_slice")
		return loweredExpr{expr: &ast.CallExpr{Fun: l.ident("ardListToAnySlice"), Args: []ast.Expr{expr}}}, nil
	}
	valueTemp := l.nextTemp()
	indexTemp := l.nextTemp()
	outTemp := l.nextTemp()
	stmts := []ast.Stmt{
		&ast.DeclStmt{Decl: &ast.GenDecl{Tok: token.VAR, Specs: []ast.Spec{&ast.ValueSpec{Names: []*ast.Ident{l.ident(outTemp)}, Type: &ast.ArrayType{Elt: l.ident("any")}}}}},
		&ast.AssignStmt{Lhs: []ast.Expr{l.ident(outTemp)}, Tok: token.ASSIGN, Rhs: []ast.Expr{&ast.CallExpr{Fun: l.ident("make"), Args: []ast.Expr{&ast.ArrayType{Elt: l.ident("any")}, &ast.CallExpr{Fun: l.ident("len"), Args: []ast.Expr{expr}}}}}},
		&ast.RangeStmt{Key: l.ident(indexTemp), Value: l.ident(valueTemp), Tok: token.DEFINE, X: expr, Body: &ast.BlockStmt{List: []ast.Stmt{
			&ast.SwitchStmt{Tag: &ast.SelectorExpr{X: l.ident(valueTemp), Sel: l.ident(l.unionTagFieldNameFor(elemInfo))}, Body: &ast.BlockStmt{List: unionSliceCaseClauses(l, l.program, elemInfo, outTemp, indexTemp, valueTemp)}},
		}}},
	}
	return loweredExpr{stmts: stmts, expr: l.ident(outTemp)}, nil
}

func unionSliceCaseClauses(l *lowerer, program *air.Program, unionInfo air.TypeInfo, outTemp string, indexTemp string, valueTemp string) []ast.Stmt {
	cases := make([]ast.Stmt, 0, len(unionInfo.Members))
	for _, member := range unionInfo.Members {
		valueExpr := l.unionMemberReadExpr(unionInfo, member, ast.NewIdent(valueTemp))
		if validTypeID(program, member.Type) && program.Types[member.Type-1].Kind == air.TypeVoid {
			valueExpr = ast.NewIdent("nil")
		}
		cases = append(cases, &ast.CaseClause{
			List: []ast.Expr{&ast.BasicLit{Kind: token.INT, Value: fmt.Sprintf("%d", member.Tag)}},
			Body: []ast.Stmt{&ast.AssignStmt{Lhs: []ast.Expr{&ast.IndexExpr{X: ast.NewIdent(outTemp), Index: ast.NewIdent(indexTemp)}}, Tok: token.ASSIGN, Rhs: []ast.Expr{valueExpr}}},
		})
	}
	return cases
}

func (l *lowerer) nativeTraitInterfaceAssertion(typeID air.TypeID, value ast.Expr) (ast.Expr, error) {
	traitType, err := l.goType(typeID)
	if err != nil {
		return nil, err
	}
	return &ast.TypeAssertExpr{X: &ast.CallExpr{Fun: l.ident("any"), Args: []ast.Expr{value}}, Type: traitType}, nil
}

func isVoidExpr(expr ast.Expr) bool {
	if ident, ok := expr.(*ast.Ident); ok {
		return ident.Name == "nil"
	}
	lit, ok := expr.(*ast.CompositeLit)
	if !ok {
		return false
	}
	switch typ := lit.Type.(type) {
	case *ast.Ident:
		return typ.Name == "Void"
	case *ast.SelectorExpr:
		return typ.Sel != nil && typ.Sel.Name == "Void"
	case *ast.StructType:
		return typ.Fields == nil || len(typ.Fields.List) == 0
	default:
		return false
	}
}

func (l *lowerer) maybeElemTypeExpr(maybeTypeID air.TypeID) (ast.Expr, error) {
	if !validTypeID(l.program, maybeTypeID) {
		return nil, fmt.Errorf("invalid maybe type id %d", maybeTypeID)
	}
	info := l.program.Types[maybeTypeID-1]
	if info.Kind != air.TypeMaybe {
		return nil, fmt.Errorf("expected maybe type, got kind %d", info.Kind)
	}
	elem, err := l.goType(info.Elem)
	if err != nil {
		return nil, err
	}
	return elem, nil
}

func (l *lowerer) maybeSomeExpr(maybeTypeID air.TypeID, value ast.Expr) (ast.Expr, error) {
	elemType, err := l.maybeElemTypeExpr(maybeTypeID)
	if err != nil {
		return nil, err
	}
	return &ast.CallExpr{Fun: &ast.IndexExpr{X: l.runtimeQualified("Some"), Index: elemType}, Args: []ast.Expr{value}}, nil
}

func (l *lowerer) maybeNoneExpr(maybeTypeID air.TypeID) (ast.Expr, error) {
	elemType, err := l.maybeElemTypeExpr(maybeTypeID)
	if err != nil {
		return nil, err
	}
	return &ast.CallExpr{Fun: &ast.ParenExpr{X: &ast.StarExpr{X: elemType}}, Args: []ast.Expr{l.ident("nil")}}, nil
}

func (l *lowerer) maybeIsSomeExpr(expr ast.Expr) ast.Expr {
	return &ast.BinaryExpr{X: expr, Op: token.NEQ, Y: l.ident("nil")}
}

func (l *lowerer) maybeIsNoneExpr(expr ast.Expr) ast.Expr {
	return &ast.BinaryExpr{X: expr, Op: token.EQL, Y: l.ident("nil")}
}

func (l *lowerer) maybeValueExpr(expr ast.Expr) ast.Expr {
	return &ast.StarExpr{X: expr}
}

func (l *lowerer) collectInlineClosureFunctions() map[air.FunctionID]bool {
	uses := map[air.FunctionID]int{}
	directRefs := map[air.FunctionID]bool{}
	for _, fn := range l.program.Functions {
		walkBlockExprs(fn.Body, func(expr air.Expr) {
			payload := expr.CallPayload()
			if payload == nil {
				return
			}
			switch expr.Kind {
			case air.ExprMakeClosure:
				uses[payload.Function]++
			case air.ExprCall, air.ExprFunctionRef:
				directRefs[payload.Function] = true
			}
		})
	}
	inline := map[air.FunctionID]bool{}
	for _, fn := range l.program.Functions {
		if uses[fn.ID] == 0 || directRefs[fn.ID] || !l.canInlineClosureFunction(fn) {
			continue
		}
		inline[fn.ID] = true
	}
	return inline
}

func (l *lowerer) canInlineClosureFunction(fn air.Function) bool {
	return fn.Kind == air.FunctionClosure && !functionDirectlyReferences(fn.Body, fn.ID)
}

func functionDirectlyReferences(block air.Block, function air.FunctionID) bool {
	found := false
	walkBlockExprs(block, func(expr air.Expr) {
		if found {
			return
		}
		switch expr.Kind {
		case air.ExprCall, air.ExprFunctionRef:
			payload := expr.CallPayload()
			found = payload != nil && payload.Function == function
		}
	})
	return found
}

func walkBlockExprs(block air.Block, visit func(air.Expr)) {
	for _, stmt := range block.Stmts {
		if stmt.Value != nil {
			walkExpr(*stmt.Value, visit)
		}
		if stmt.Expr != nil {
			walkExpr(*stmt.Expr, visit)
		}
		if stmt.Target != nil {
			walkExpr(*stmt.Target, visit)
		}
		if stmt.Condition != nil {
			walkExpr(*stmt.Condition, visit)
		}
		walkBlockExprs(stmt.Body, visit)
	}
	if block.Result != nil {
		walkExpr(*block.Result, visit)
	}
}

func walkExpr(expr air.Expr, visit func(air.Expr)) {
	visit(expr)
	for i := range expr.Args {
		walkExpr(expr.Args[i], visit)
	}
	if expr.Target != nil {
		walkExpr(*expr.Target, visit)
	}
	switch payload := expr.Payload.(type) {
	case *air.AggregateExprPayload:
		for i := range payload.Entries {
			walkExpr(payload.Entries[i].Key, visit)
			walkExpr(payload.Entries[i].Value, visit)
		}
		for i := range payload.Fields {
			walkExpr(payload.Fields[i].Value, visit)
		}
	case *air.ForeignExprPayload:
		for i := range payload.Fields {
			walkExpr(payload.Fields[i].Value, visit)
		}
	case *air.BinaryExprPayload:
		if payload.Left != nil {
			walkExpr(*payload.Left, visit)
		}
		if payload.Right != nil {
			walkExpr(*payload.Right, visit)
		}
	case *air.BlockExprPayload:
		walkBlockExprs(payload.Body, visit)
	case *air.IfExprPayload:
		if payload.Condition != nil {
			walkExpr(*payload.Condition, visit)
		}
		walkBlockExprs(payload.Then, visit)
		walkBlockExprs(payload.Else, visit)
	case *air.MatchExprPayload:
		for i := range payload.Arms {
			walkBlockExprs(payload.Arms[i].Body, visit)
		}
	case *air.MaybeMatchExprPayload:
		walkBlockExprs(payload.Some, visit)
		walkBlockExprs(payload.None, visit)
	case *air.TryExprPayload:
		walkBlockExprs(payload.Catch, visit)
	case *air.SelectExprPayload:
		for i := range payload.Cases {
			arm := payload.Cases[i]
			if arm.Channel != nil {
				walkExpr(*arm.Channel, visit)
			}
			if arm.Value != nil {
				walkExpr(*arm.Value, visit)
			}
			walkBlockExprs(arm.Body, visit)
		}
	}
}

func validFunctionID(program *air.Program, id air.FunctionID) bool {
	return id >= 0 && int(id) < len(program.Functions)
}

func validTypeID(program *air.Program, id air.TypeID) bool {
	return id > 0 && int(id) <= len(program.Types)
}

func validTraitID(program *air.Program, id air.TraitID) bool {
	return id >= 0 && int(id) < len(program.Traits)
}

func validImplID(program *air.Program, id air.ImplID) bool {
	return id >= 0 && int(id) < len(program.Impls)
}

func (l *lowerer) canDefineMethodsOnType(info air.TypeInfo) bool {
	if !l.useModulePackages {
		return true
	}
	owner, ok := l.ownerModuleForType(info.ID)
	return !ok || owner == l.currentModule
}

// writeJSONDecodePrimitiveListLoop emits specialized loops for primitive JSON arrays.
// The generic element-helper path eagerly constructs item paths with fmt.Sprintf
// for every successful element. Primitive lists are common and can validate tokens
// directly, keeping detailed item paths only on error. A small default capacity
// avoids repeated growth for typical short JSON arrays while preserving [] for
// empty arrays instead of a nil slice.
func (l *lowerer) buildReservedGoIdentifiers() map[string]bool {
	return map[string]bool{}
}
