package checker

import (
	"fmt"
	"go/token"
	"regexp"
	"sort"
	"strings"

	"github.com/akonwi/ard/compiler/cimport"
	"github.com/akonwi/ard/compiler/parse"
)

const exportAttributeName = "export"

// CExport is a top-level Ard function C can call (ADR 0092): its C name and
// its C signature, as C spells the types, such as "int32_t" or "void *".
type CExport struct {
	Name   string
	Params []string
	Result string
}

// Declaration is the C prototype of the export.
func (e CExport) Declaration() string {
	params := "void"
	if len(e.Params) > 0 {
		params = strings.Join(e.Params, ", ")
	}
	return fmt.Sprintf("%s %s(%s);", e.Result, e.Name, params)
}

// exportDecl is an export as the program declares it, for finding exports
// that share a C name.
type exportDecl struct {
	name string
	span SourceSpan
}

// cScalarTypes are the C spellings of the Ard types an export can take and
// return, by Ard name.
var cScalarTypes = map[string]string{
	"Int8": "int8_t", "Int16": "int16_t", "Int32": "int32_t", "Int64": "int64_t",
	"Uint8": "uint8_t", "Byte": "uint8_t", "Uint16": "uint16_t", "Uint32": "uint32_t", "Uint64": "uint64_t",
	"Uint": "size_t", "Uintptr": "uintptr_t",
	"Float32": "float", "Float64": "double", "Bool": "bool",
}

// cDeclaredType is the C type of an export's parameter or result as the
// source writes it, before checking. names are the module's names for ard/c
// and its C imports.
// The header C sources include is written from these, before the program
// is checked, since checking compiles those sources.
func cDeclaredType(t parse.DeclaredType, names cImportNames) (string, bool) {
	if t == nil || t.IsNullable() {
		return "", false
	}
	switch t := t.(type) {
	case *parse.FloatType:
		return "double", true
	case *parse.BooleanType:
		return "bool", true
	case *parse.MutableType:
		if !t.Pointer || t.ReadOnly {
			return "", false
		}
		inner, ok := cDeclaredType(t.Inner, names)
		if !ok || strings.HasSuffix(inner, "*") {
			return "", false
		}
		return inner + " *", true
	case *parse.CustomType:
		if c, ok := cScalarTypes[t.Name]; ok && len(t.TypeArgs) == 0 {
			return c, true
		}
		if prefix, _, ok := strings.Cut(t.Name, "::"); ok && names.imports[prefix] && len(t.TypeArgs) == 0 {
			// A type a C import declares that an export can take is a
			// typed pointer, which C holds as any pointer (ADR 0135).
			return "void *", true
		}
		cAlias := names.c
		if cAlias == "" {
			return "", false
		}
		switch t.Name {
		case cAlias + "::Pointer":
			if len(t.TypeArgs) == 0 {
				return "void *", true
			}
		case cAlias + "::Handle":
			// A handle is a C address, which C holds as a void * context.
			if len(t.TypeArgs) == 1 {
				return "void *", true
			}
		}
	}
	return "", false
}

// cTypeOf is the C type of a checked Ard type an export takes or returns.
func cTypeOf(t Type) (string, bool) {
	switch t {
	case Float64:
		return "double", true
	case Bool:
		return "bool", true
	case Byte:
		return "uint8_t", true
	}
	if scalar, ok := t.(*scalarType); ok {
		c, ok := cScalarTypes[scalar.name]
		return c, ok
	}
	if ref, ok := t.(*MutableRef); ok && !ref.readOnly {
		inner, ok := cTypeOf(ref.of)
		if !ok || strings.HasSuffix(inner, "*") {
			return "", false
		}
		if _, isForeign := ref.of.(*ForeignType); isForeign {
			return "", false
		}
		return inner + " *", true
	}
	if foreign, ok := t.(*ForeignType); ok && !foreign.Pointer && foreign.Namespace == cimport.RuntimeModulePath {
		switch foreign.Name {
		case cimport.GoPrefix + "Pointer":
			return "void *", true
		case cimport.GoPrefix + "Handle":
			return "void *", true
		}
	}
	return "", false
}

func isReferenceResult(t parse.DeclaredType) bool {
	_, ok := t.(*parse.MutableType)
	return ok
}

// cImportNames are the names a module imports ard/c and its C imports
// under.
type cImportNames struct {
	c       string
	imports map[string]bool
}

// cAliasOf is the names a module imports ard/c and its C imports under.
func cAliasOf(program *parse.Program) cImportNames {
	names := cImportNames{imports: map[string]bool{}}
	for _, imp := range program.Imports {
		switch {
		case imp.Path == CModulePath:
			names.c = imp.Name
		case imp.Kind == parse.ImportKindC:
			names.imports[imp.Name] = true
		}
	}
	return names
}

// exportAttribute finds a declaration's #export attribute.
func exportAttribute(attributes []parse.Attribute) (parse.Attribute, bool) {
	for _, attribute := range attributes {
		if attribute.Namespace == nil && attribute.Name.Name == exportAttributeName {
			return attribute, true
		}
	}
	return parse.Attribute{}, false
}

// exportName is the C name an #export attribute gives a function named
// name, or "" when its argument is not a name.
func exportName(attribute parse.Attribute, name string) string {
	if len(attribute.Arguments) == 0 {
		return name
	}
	if len(attribute.Arguments) != 1 || attribute.Arguments[0].Name != "" || attribute.Arguments[0].Value.Kind != parse.AttributeString {
		return ""
	}
	return attribute.Arguments[0].Value.Text
}

// declaredExport is the export a top-level function declares, as the source
// writes it, when its name and types are C's.
func declaredExport(def *parse.FunctionDeclaration, cAlias cImportNames) (CExport, bool) {
	attribute, ok := exportAttribute(def.Attributes)
	if !ok {
		return CExport{}, false
	}
	export := CExport{Name: exportName(attribute, def.Name), Result: "void"}
	if exportNameProblem(export.Name) != "" {
		return CExport{}, false
	}
	for _, param := range def.Parameters {
		c, ok := cDeclaredType(param.Type, cAlias)
		if !ok {
			return CExport{}, false
		}
		export.Params = append(export.Params, c)
	}
	if def.ReturnType != nil {
		if _, void := def.ReturnType.(*parse.VoidType); !void {
			c, ok := cDeclaredType(def.ReturnType, cAlias)
			if !ok || isReferenceResult(def.ReturnType) {
				return CExport{}, false
			}
			export.Result = c
		}
	}
	return export, true
}

// DeclaredExports are the exports a module declares, as its source writes
// them, for the header C sources include.
func DeclaredExports(program *parse.Program) []CExport {
	cAlias := cAliasOf(program)
	var exports []CExport
	for _, statement := range program.Statements {
		def, ok := statement.(*parse.FunctionDeclaration)
		if !ok {
			continue
		}
		if export, ok := declaredExport(def, cAlias); ok {
			exports = append(exports, export)
		}
	}
	return exports
}

var cIdentifier = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

var cKeywords = map[string]bool{
	"auto": true, "break": true, "case": true, "char": true, "const": true, "continue": true,
	"default": true, "do": true, "double": true, "else": true, "enum": true, "extern": true,
	"float": true, "for": true, "goto": true, "if": true, "inline": true, "int": true, "long": true,
	"register": true, "restrict": true, "return": true, "short": true, "signed": true, "sizeof": true,
	"static": true, "struct": true, "switch": true, "typedef": true, "union": true, "unsigned": true,
	"void": true, "volatile": true, "while": true, "bool": true, "true": true, "false": true,
}

// exportNameProblem says why name cannot name an export, or "".
func exportNameProblem(name string) string {
	switch {
	case !cIdentifier.MatchString(name):
		return fmt.Sprintf("%q is not a C name", name)
	case cKeywords[name]:
		return fmt.Sprintf("%q is a C keyword", name)
	case token.Lookup(name).IsKeyword() || name == "init" || name == "main" || name == "C" || name == "unsafe" || name == exportHooksName:
		return fmt.Sprintf("Ard's generated Go reserves %q", name)
	case strings.HasPrefix(name, "_cgo") || strings.HasPrefix(name, "_C"):
		return fmt.Sprintf("cgo reserves names that start with %q", name[:2])
	case strings.HasPrefix(name, ExportAddressPrefix) || strings.HasPrefix(name, ExportCPrefix):
		return fmt.Sprintf("Ard's generated code reserves names that start with %q", reservedPrefix(name))
	}
	return ""
}

// ExportAddressPrefix and ExportCPrefix start the names of the Go and C
// functions Ard generates beside exports, which share their namespaces.
const (
	ExportAddressPrefix = "ArdAddress_"
	ExportCPrefix       = "_ard_"
)

func reservedPrefix(name string) string {
	if strings.HasPrefix(name, ExportAddressPrefix) {
		return ExportAddressPrefix
	}
	return ExportCPrefix
}

// exportHooksName is the variable the generated Go uses to reach exported
// functions from C.
const exportHooksName = "ArdHooks"

// checkExportAttributes rejects #export on anything but a top-level
// function.
func (c *Checker) checkExportAttributes() {
	for _, statement := range c.input.Statements {
		if _, ok := statement.(*parse.FunctionDeclaration); ok {
			continue
		}
		if attribute, ok := exportAttribute(parse.DeclarationAttributes(statement)); ok {
			c.addAttributeDiagnostic(DiagnosticCodeInvalidAttributeArgument, "#export applies only to top-level functions", "Invalid #export", attribute.GetLocation())
		}
	}
}

// checkExport checks a top-level function's #export attribute, if any, and
// records the export on fn.
func (c *Checker) checkExport(def *parse.FunctionDeclaration, fn *FunctionDef) {
	attribute, ok := exportAttribute(def.Attributes)
	if !ok {
		return
	}
	// The hoisted signature may carry the export as the source declares it;
	// only a valid one stays.
	fn.Export = nil
	invalid := func(message string, location parse.Location) {
		c.addAttributeDiagnostic(DiagnosticCodeInvalidAttributeArgument, message, "Invalid #export", location)
	}
	name := exportName(attribute, def.Name)
	if name == "" {
		invalid("#export takes at most one argument, the C name as a string, such as #export(\"ntOnFrame\")", attribute.GetLocation())
		return
	}
	if problem := exportNameProblem(name); problem != "" {
		invalid(fmt.Sprintf("Cannot export %s as %s: %s", def.Name, name, problem), attribute.GetLocation())
		return
	}
	switch {
	case def.IsTest:
		invalid("A test cannot be exported", attribute.GetLocation())
		return
	case len(def.TypeParams) > 0 || len(fn.GenericParams) > 0 || len(genericParamsForFunction(fn)) > 0:
		invalid("A generic function cannot be exported", attribute.GetLocation())
		return
	}
	cAlias := cAliasOf(c.input)
	export := CExport{Name: name, Result: "void"}
	typeProblem := func(t Type, declared parse.DeclaredType, what string, location parse.Location) (string, bool) {
		checked, ok := cTypeOf(t)
		if !ok {
			invalid(fmt.Sprintf("An exported function's %s must have a C type, such as Int32, Float64, &mut Int32, c::Pointer or c::Handle<T>, not %s", what, t), location)
			return "", false
		}
		if written, ok := cDeclaredType(declared, cAlias); !ok || written != checked {
			invalid(fmt.Sprintf("Write the C type of an exported function's %s directly, as %s rather than through an alias", what, t), location)
			return "", false
		}
		return checked, true
	}
	valid := true
	for i, param := range def.Parameters {
		if i >= len(fn.Parameters) || fn.Parameters[i].Type == nil {
			return
		}
		cType, ok := typeProblem(fn.Parameters[i].Type, param.Type, "parameter "+param.Name, param.GetLocation())
		valid = valid && ok
		export.Params = append(export.Params, cType)
	}
	if fn.ReturnType != nil && fn.ReturnType != Void {
		location := def.GetLocation()
		if def.ReturnType != nil {
			location = def.ReturnType.GetLocation()
		}
		if _, reference := fn.ReturnType.(*MutableRef); reference {
			// cgo panics when C is handed a pointer into Go's memory that
			// it may keep.
			invalid("An exported function cannot return a reference, which would give C a pointer into Ard's memory; return a c::Pointer to C memory instead", location)
			return
		}
		cType, ok := typeProblem(fn.ReturnType, def.ReturnType, "result", location)
		valid = valid && ok
		export.Result = cType
	}
	if !valid {
		return
	}
	fn.Export = &export
	c.program.exports = append(c.program.exports, exportDecl{name: name, span: c.sourceSpan(attribute.GetLocation())})
}

// checkDuplicateExports reports exports anywhere in the program that share
// a C name, which C cannot tell apart.
func (c *Checker) checkDuplicateExports() {
	for _, diagnostic := range duplicateExports([]*Program{c.program}) {
		c.addDiagnostic(diagnostic)
	}
}

// DuplicateExports reports exports that share a C name anywhere in the
// modules and the modules they import, which are linked into one program,
// such as the test files of one run.
func DuplicateExports(modules []Module) []Diagnostic {
	programs := make([]*Program, 0, len(modules))
	for _, module := range modules {
		if module != nil {
			programs = append(programs, module.Program())
		}
	}
	return duplicateExports(programs)
}

func duplicateExports(roots []*Program) []Diagnostic {
	var all []exportDecl
	walkPrograms(roots, func(p *Program) { all = append(all, p.exports...) })
	var diagnostics []Diagnostic
	first := map[string]exportDecl{}
	for _, export := range all {
		original, duplicate := first[export.name]
		if !duplicate {
			first[export.name] = export
			continue
		}
		message := fmt.Sprintf("Two functions are exported to C as %s", export.name)
		diagnostic := newLabeledDiagnostic(Error, message, "Duplicate export", message,
			DiagnosticLabel{Span: export.span, Message: "exported as " + export.name + " here"},
			DiagnosticLabel{Span: original.span, Message: "and here"})
		diagnostic.Code = DiagnosticCodeDuplicateAttribute
		diagnostics = append(diagnostics, diagnostic)
	}
	return diagnostics
}

// isCRuntimeType reports whether t is the ard/c type named name, such as
// "Pointer" or "Handle".
func isCRuntimeType(t Type, name string) bool {
	foreign, ok := t.(*ForeignType)
	return ok && !foreign.Pointer && foreign.Namespace == cimport.RuntimeModulePath && foreign.Name == cimport.GoPrefix+name
}

// handleConversion passes a c::Handle where C takes the integer or pointer
// that stands for it (ADR 0092): a Uintptr, for C's uintptr_t, or a
// c::Pointer, for a void * context.
func handleConversion(expected Type, actual Expression) (Expression, bool) {
	if actual == nil || !isCRuntimeType(actual.Type(), "Handle") {
		return nil, false
	}
	var method string
	switch {
	case expected == Uintptr:
		method = "uintptr"
	case isCRuntimeType(expected, "Pointer") && cTypedPointerOf(expected) == nil:
		method = "pointer"
	default:
		return nil, false
	}
	foreign := actual.Type().(*ForeignType)
	signature, ok := foreign.get(method).(*FunctionDef)
	if !ok {
		return nil, false
	}
	return &ForeignMethodCall{
		Subject:   actual,
		Target:    foreign.Target,
		Namespace: foreign.Namespace,
		Qualifier: foreign.Qualifier,
		Receiver:  foreign.Name,
		Symbol:    cimport.GoPrefix + method,
		Call:      &FunctionCall{Name: method, signature: signature, ReturnType: signature.ReturnType},
	}, true
}

// exportAddress passes a function exported to C where a c::Pointer is
// expected, as its C address, as C takes a function pointer (ADR 0092).
// Only a reference to the function itself converts, not a value that holds
// it, since only the function has a C address.
func exportAddress(expected Type, actual Expression) (Expression, bool) {
	if actual == nil || !isCRuntimeType(expected, "Pointer") {
		return nil, false
	}
	var declaration *FunctionDef
	switch reference := actual.(type) {
	case *Variable:
		declaration = reference.sym.callableDeclaration
	case *ModuleSymbol:
		declaration = reference.Declaration()
	}
	if declaration == nil || declaration.Export == nil {
		return nil, false
	}
	return &CFunctionAddress{Function: actual, Target: expected}, true
}

// HasExports reports whether the module exports functions to C, which C
// may call though no Ard code does.
func (p *Program) HasExports() bool {
	return p != nil && len(p.exports) > 0
}

// ReachesExports reports whether the module, or a module it imports,
// exports functions to C.
func (p *Program) ReachesExports() bool {
	reaches := false
	walkPrograms([]*Program{p}, func(program *Program) { reaches = reaches || len(program.exports) > 0 })
	return reaches
}

// walkPrograms visits roots and the modules they import, each once, in a
// stable order.
func walkPrograms(roots []*Program, visit func(*Program)) {
	seen := map[*Program]bool{}
	var walk func(program *Program)
	walk = func(program *Program) {
		if program == nil || seen[program] {
			return
		}
		seen[program] = true
		visit(program)
		paths := make([]string, 0, len(program.Imports))
		for name := range program.Imports {
			paths = append(paths, name)
		}
		sort.Strings(paths)
		for _, name := range paths {
			if module := program.Imports[name]; module != nil {
				walk(module.Program())
			}
		}
	}
	for _, root := range roots {
		walk(root)
	}
}

// unsafePointerConversion converts between c::Pointer and Go's
// unsafe.Pointer, or another named type of it, where one is passed for the
// other, as Go needs written out.
func unsafePointerConversion(expected Type, actual Expression) (Expression, bool) {
	if actual == nil || !isUnsafePointerLike(expected) || !isUnsafePointerLike(actual.Type()) {
		return nil, false
	}
	if expected.equal(actual.Type()) {
		return nil, false
	}
	// Pointers to two different C structs are not converted (ADR 0135).
	if cTypedPointerOf(expected) != nil && cTypedPointerOf(actual.Type()) != nil {
		return nil, false
	}
	return &ForeignScalarConvert{Value: actual, Target: expected}, true
}
