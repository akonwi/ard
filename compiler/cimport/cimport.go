// Package cimport finds the C declarations an Ard program uses, through cgo
// (ADR 0092). Ard does not parse C: it writes a Go package that includes the
// import's headers and mentions each name the program uses, and reads the
// types cgo gives those names, as the C compiler ADR 0091 chose for the
// platform sees them.
package cimport

import (
	"context"
	"fmt"
	"go/constant"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"golang.org/x/tools/go/packages"

	"github.com/akonwi/ard/compiler/manifest"
	"github.com/akonwi/ard/compiler/platform"
	"github.com/akonwi/ard/compiler/toolchain"
)

// Import is a `use c:` import.
type Import struct {
	// Name is the name in `use c:<name>`: a library declared in ard.toml or
	// a project directory under ffi/.
	Name string
	// Dir is the project C directory's absolute path, for a directory.
	Dir string
	// Config is the import's `[c.<name>]` table, if any.
	Config manifest.CConfig
}

// Preamble is the cgo preamble for imp on target: its flags and the
// `#include`s of its headers. A project directory's headers are included by
// absolute path, in name order.
func Preamble(imp Import, target platform.Platform) (string, error) {
	var b strings.Builder
	cflags := append([]string(nil), imp.Config.Flags.CFlags...)
	ldflags := append([]string(nil), imp.Config.Flags.LDFlags...)
	names := make([]string, 0, len(imp.Config.Platforms))
	for name := range imp.Config.Platforms {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if platform.Matches(name, target) {
			cflags = append(cflags, imp.Config.Platforms[name].CFlags...)
			ldflags = append(ldflags, imp.Config.Platforms[name].LDFlags...)
		}
	}
	var headers []string
	if imp.Dir != "" {
		entries, err := os.ReadDir(imp.Dir)
		if err != nil {
			return "", fmt.Errorf("read C directory %s: %w", imp.Name, err)
		}
		for _, entry := range entries {
			// By name: the package cgo compiles the preamble in holds a
			// copy of each, beside ard_export.h, which they may include.
			if !entry.IsDir() && filepath.Ext(entry.Name()) == ".h" {
				headers = append(headers, fmt.Sprintf("#include %q", entry.Name()))
			}
		}
		if len(headers) == 0 {
			return "", fmt.Errorf("C directory %s has no headers", imp.Name)
		}
		cflags = append(cflags, "-I"+imp.Dir)
	} else {
		for _, header := range imp.Config.Headers {
			headers = append(headers, "#include <"+header+">")
		}
	}
	if len(cflags) > 0 {
		fmt.Fprintf(&b, "#cgo CFLAGS: %s\n", quoteFlags(cflags))
	}
	if len(ldflags) > 0 {
		fmt.Fprintf(&b, "#cgo LDFLAGS: %s\n", quoteFlags(ldflags))
	}
	if imp.Config.PkgConfig != "" {
		fmt.Fprintf(&b, "#cgo pkg-config: %s\n", imp.Config.PkgConfig)
	}
	for _, header := range headers {
		b.WriteString(header + "\n")
	}
	return b.String(), nil
}

// quoteFlags joins flags for a #cgo line, which splits on spaces and reads
// quotes as the shell does. A flag such as "-framework Metal" is two.
func quoteFlags(flags []string) string {
	var fields []string
	for _, flag := range flags {
		for _, field := range strings.Fields(flag) {
			if strings.ContainsAny(field, `'"\`) {
				field = "'" + strings.ReplaceAll(field, "'", `'\''`) + "'"
			}
			fields = append(fields, field)
		}
	}
	return strings.Join(fields, " ")
}

// Request asks for the declarations of Names under Preamble.
type Request struct {
	Preamble string
	// Files are written beside the preamble, such as the headers it
	// includes by name.
	Files map[string][]byte
	Names []string
	// Env is the go command's environment, with the platform and the C
	// compiler (ADR 0091). cgo is turned on.
	Env []string
}

// Decls are the C declarations found for a Request, by C name.
type Decls struct {
	Functions map[string]*Function
	Types     map[string]*Type
	Constants map[string]Constant
	Variables map[string]*Type
	// Unknown holds the names cgo could not resolve, with why.
	Unknown map[string]string
}

// Function is a C function's signature. Result is Void for none.
type Function struct {
	Params []*Type
	Result *Type
}

// Constant is a macro or enum constant: an integer, float or string.
type Constant struct {
	Value constant.Value
}

// Kind is the kind of a C type.
type Kind int

const (
	Void Kind = iota
	Bool
	Int
	Float
	Pointer
	Array
	Struct
	// Opaque is a struct or union whose fields C does not declare.
	Opaque
	// FuncPointer is a pointer to a function; cgo keeps no signature.
	FuncPointer
)

// Type is a C type.
type Type struct {
	Kind Kind
	// Name is the C spelling, such as "unsigned char", "size_t", "struct
	// sqlite3" or "nt_point", or "" for an unnamed type.
	Name string
	// Cgo is the type's name in Go after "C.", such as "uchar", "size_t",
	// "struct_sqlite3" or "nt_point", or "" for an unnamed type.
	Cgo string
	// Bits and Signed describe Int and Float.
	Bits   int
	Signed bool
	// Char marks char, signed char and unsigned char.
	Char bool
	// Tag is an Opaque struct's or union's name in Go after "C.", such as
	// "struct_sqlite3", whatever typedef names it: a pointer to it is a
	// typed pointer with this identity (ADR 0135).
	Tag string
	// Elem is a Pointer's or Array's element.
	Elem *Type
	Len  int64
	// Fields are a Struct's. Size and Align are its layout in Go, which
	// the binding asserts is C's.
	Fields      []Field
	Size, Align int64
}

// Field is a struct field, by its C name.
type Field struct {
	Name string
	// Cgo is the field's name in Go, which cgo changes for Go keywords.
	Cgo  string
	Type *Type
	// Offset is the field's offset in Go.
	Offset int64
}

// Resolve finds the declarations of req.Names. Names the headers do not
// declare, or that Ard cannot use, are in Decls.Unknown; an error means cgo
// failed for another reason, such as a missing header.
func Resolve(ctx context.Context, req Request) (*Decls, error) {
	dir, err := os.MkdirTemp("", "ard-cimport-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module ardcimport\n\ngo 1.27\n"), 0o644); err != nil {
		return nil, err
	}
	for name, data := range req.Files {
		if name != filepath.Base(name) || name == "go.mod" || filepath.Ext(name) == ".go" {
			return nil, fmt.Errorf("cannot stage %q beside the preamble", name)
		}
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
			return nil, err
		}
	}
	decls := &Decls{
		Functions: map[string]*Function{},
		Types:     map[string]*Type{},
		Constants: map[string]Constant{},
		Variables: map[string]*Type{},
		Unknown:   map[string]string{},
	}
	names := append([]string(nil), req.Names...)
	sort.Strings(names)
	names = dedupe(names)

	// First, each name as a value: cgo says what kind of thing it is.
	var pkg *packages.Package
	for {
		p := newProbe(req.Preamble, names, nil)
		pkg, err = load(ctx, dir, req.Env, p)
		if err != nil {
			return nil, err
		}
		failed := failedNames(pkg, p)
		if len(failed) == 0 {
			if cgoFailed(pkg) {
				return nil, &CompilerError{Output: errorText(pkg)}
			}
			break
		}
		for name, why := range failed {
			decls.Unknown[name] = why
		}
		names = without(names, failed)
	}
	var functions []string
	for _, name := range names {
		if pkg.Types.Scope().Lookup("_Cfpvar_fp_"+name) != nil {
			functions = append(functions, name)
		}
	}
	// Then each function called, for cgo to give its signature. The calls
	// have no arguments, which go/types reports and Ard ignores.
	if len(functions) > 0 {
		for {
			p := newProbe(req.Preamble, names, functions)
			pkg, err = load(ctx, dir, req.Env, p)
			if err != nil {
				return nil, err
			}
			failed := failedNames(pkg, p)
			if len(failed) == 0 {
				if cgoFailed(pkg) {
					return nil, &CompilerError{Output: errorText(pkg)}
				}
				break
			}
			for name, why := range failed {
				decls.Unknown[name] = why
			}
			names = without(names, failed)
			functions = without(functions, failed)
		}
	}

	conv := converter{seen: map[types.Type]*Type{}, sizes: pkg.TypesSizes}
	scope := pkg.Types.Scope()
	for _, name := range names {
		switch {
		case scope.Lookup("_Cfunc_"+name) != nil:
			signature := scope.Lookup("_Cfunc_" + name).Type().(*types.Signature)
			function := &Function{Result: &Type{Kind: Void}}
			for i := 0; i < signature.Params().Len(); i++ {
				function.Params = append(function.Params, conv.convert(signature.Params().At(i).Type()))
			}
			if signature.Results().Len() == 1 {
				function.Result = conv.convert(signature.Results().At(0).Type())
			}
			decls.Functions[name] = function
		case lookupConst(scope, name) != nil:
			decls.Constants[name] = Constant{Value: lookupConst(scope, name).Val()}
		case scope.Lookup("_Cvar_"+name) != nil:
			pointer := scope.Lookup("_Cvar_" + name).Type().(*types.Pointer)
			decls.Variables[name] = conv.convert(pointer.Elem())
		case scope.Lookup("_Ctype_"+name) != nil:
			decls.Types[name] = conv.convert(scope.Lookup("_Ctype_" + name).Type())
		default:
			decls.Unknown[name] = "cgo does not say what it is"
		}
	}
	if err := resolveTypedefs(ctx, dir, req, decls, &conv); err != nil {
		return nil, err
	}
	return decls, nil
}

// resolveTypedefs adds the typedef that has the name of a struct the
// declarations reach only through pointers, as `typedef struct sqlite3
// sqlite3` does. cgo spells such a pointer by the struct's tag, `struct
// sqlite3 *`, in signatures and fields; with the typedef, Ard names the
// typed pointer as C programs write it (ADR 0135, TypedPointerName).
func resolveTypedefs(ctx context.Context, dir string, req Request, decls *Decls, conv *converter) error {
	tags := map[string]bool{}
	seen := map[*Type]bool{}
	var walk func(t *Type)
	walk = func(t *Type) {
		if t == nil || seen[t] {
			return
		}
		seen[t] = true
		if tag := opaquePointerTag(t); tag != "" {
			tags[tag] = true
		}
		walk(t.Elem)
		for _, field := range t.Fields {
			walk(field.Type)
		}
	}
	for _, f := range decls.Functions {
		for _, t := range f.Params {
			walk(t)
		}
		walk(f.Result)
	}
	for _, t := range decls.Types {
		walk(t)
	}
	var candidates []string
	for tag := range tags {
		name := tagName(tag)
		_, known := decls.Types[name]
		_, function := decls.Functions[name]
		_, constant := decls.Constants[name]
		_, variable := decls.Variables[name]
		_, unknown := decls.Unknown[name]
		if !known && !function && !constant && !variable && !unknown && token.IsIdentifier(name) {
			candidates = append(candidates, name)
		}
	}
	if len(candidates) == 0 {
		return nil
	}
	sort.Strings(candidates)
	for len(candidates) > 0 {
		p := newProbe(req.Preamble, candidates, nil)
		pkg, err := load(ctx, dir, req.Env, p)
		if err != nil {
			return err
		}
		failed := failedNames(pkg, p)
		if len(failed) > 0 {
			candidates = without(candidates, failed)
			continue
		}
		if cgoFailed(pkg) {
			return nil
		}
		scope := pkg.Types.Scope()
		for _, name := range candidates {
			obj := scope.Lookup("_Ctype_" + name)
			if obj == nil {
				continue
			}
			if t := conv.convert(obj.Type()); t.Kind == Opaque && tags[t.Tag] && tagName(t.Tag) == name {
				decls.Types[name] = t
			}
		}
		return nil
	}
	return nil
}

// tagName is the name in a struct's or union's tag: sqlite3 in
// struct_sqlite3.
func tagName(tag string) string {
	for _, prefix := range []string{"struct_", "union_"} {
		if name, ok := strings.CutPrefix(tag, prefix); ok {
			return name
		}
	}
	return tag
}

// TypedPointerName is the name of a typed pointer to the struct or union
// with the given tag, as cgo spells it (struct_sqlite3), among decls: the
// typedef of that struct with the struct's own name, sqlite3 for `typedef
// struct sqlite3 sqlite3`, or else the tag. A second reader of headers names
// it the same way (ADR 0135).
func (d *Decls) TypedPointerName(tag string) string {
	name := tagName(tag)
	if t, ok := d.Types[name]; ok && t.Kind == Opaque && t.Tag == tag {
		return name
	}
	return tag
}

// opaquePointerTag is the tag of the struct t points to, directly or
// through one more pointer, when C does not complete it.
func opaquePointerTag(t *Type) string {
	if t == nil || t.Kind != Pointer {
		return ""
	}
	elem := t.Elem
	if elem.Kind == Pointer {
		elem = elem.Elem
	}
	if elem != nil && elem.Kind == Opaque {
		return elem.Tag
	}
	return ""
}

func lookupConst(scope *types.Scope, name string) *types.Const {
	for _, prefix := range []string{"_Ciconst_", "_Cfconst_", "_Csconst_"} {
		if c, ok := scope.Lookup(prefix + name).(*types.Const); ok {
			return c
		}
	}
	return nil
}

// probe is a Go file that mentions each name on its own line, so that an
// error's line says which name it is about.
type probe struct {
	source string
	// first is the line of names[0].
	first int
	names []string
}

// newProbe mentions each name as a value, and calls each of functions.
func newProbe(preamble string, names []string, functions []string) probe {
	var b strings.Builder
	b.WriteString("package ardcimport\n\n/*\n")
	b.WriteString(preamble)
	b.WriteString("*/\nimport \"C\"\n\n")
	first := strings.Count(b.String(), "\n") + 1
	isFunction := map[string]bool{}
	for _, name := range functions {
		isFunction[name] = true
	}
	for _, name := range names {
		if isFunction[name] {
			fmt.Fprintf(&b, "func _() { C.%s() }\n", name)
		} else {
			fmt.Fprintf(&b, "var _ = C.%s\n", name)
		}
	}
	return probe{source: b.String(), first: first, names: names}
}

// nameAt is the name on line, if any.
func (p probe) nameAt(line int) (string, bool) {
	index := line - p.first
	if index < 0 || index >= len(p.names) {
		return "", false
	}
	return p.names[index], true
}

func load(ctx context.Context, dir string, env []string, p probe) (*packages.Package, error) {
	if err := os.WriteFile(filepath.Join(dir, "probe.go"), []byte(p.source), 0o644); err != nil {
		return nil, err
	}
	tc, err := toolchain.Current()
	if err != nil {
		return nil, err
	}
	base := make([]string, 0, len(env)+1)
	for _, kv := range env {
		if !strings.HasPrefix(kv, "CGO_ENABLED=") {
			base = append(base, kv)
		}
	}
	cfg := &packages.Config{
		Context: ctx,
		Mode:    packages.NeedName | packages.NeedTypes | packages.NeedSyntax | packages.NeedTypesInfo | packages.NeedCompiledGoFiles | packages.NeedTypesSizes,
		Dir:     dir,
		Env:     tc.EnvIn(dir, append(base, "CGO_ENABLED=1")),
	}
	pkgs, err := packages.Load(cfg, ".")
	if err != nil {
		return nil, err
	}
	if len(pkgs) != 1 {
		return nil, fmt.Errorf("cgo: listed %d packages", len(pkgs))
	}
	return pkgs[0], nil
}

func dedupe(sorted []string) []string {
	out := sorted[:0]
	for i, name := range sorted {
		if i == 0 || name != sorted[i-1] {
			out = append(out, name)
		}
	}
	return out
}

func without(names []string, drop map[string]string) []string {
	var out []string
	for _, name := range names {
		if _, ok := drop[name]; !ok {
			out = append(out, name)
		}
	}
	return out
}

var errorLine = regexp.MustCompile(`probe\.go:(\d+):\d+: (.*)`)

// failedNames finds the names cgo could not resolve, from the errors on
// their lines. Type errors, such as a type used as a value or a call without
// arguments, are expected and not failures.
func failedNames(pkg *packages.Package, p probe) map[string]string {
	failed := map[string]string{}
	broken := cgoFailed(pkg)
	for _, line := range strings.Split(errorText(pkg), "\n") {
		match := errorLine.FindStringSubmatch(line)
		if match == nil {
			continue
		}
		number, _ := strconv.Atoi(match[1])
		name, ok := p.nameAt(number)
		if !ok {
			continue
		}
		message := match[2]
		switch {
		case strings.Contains(message, "could not determine what C."+name):
			failed[name] = "the headers do not declare it"
		case strings.Contains(message, "unexpected type: ..."):
			failed[name] = "it is a variadic function, which cgo cannot call"
		case broken && !strings.Contains(message, "not an expression") && !strings.Contains(message, "arguments in call"):
			failed[name] = message
		}
	}
	return failed
}

// cgoFailed reports that cgo produced no package to type-check.
func cgoFailed(pkg *packages.Package) bool {
	return pkg.Types == nil || pkg.Types.Scope().Lookup("_Cgo_ptr") == nil
}

func errorText(pkg *packages.Package) string {
	var lines []string
	for _, e := range pkg.Errors {
		if e.Pos == "" {
			lines = append(lines, e.Msg)
			continue
		}
		lines = append(lines, e.Pos+": "+e.Msg)
	}
	return strings.Join(lines, "\n")
}

// CompilerError is a failure to compile the C a probe includes: cgo's
// output, with the C compiler's diagnostics in it.
type CompilerError struct {
	Output string
}

func (e *CompilerError) Error() string { return "cgo: " + e.Output }

// converter turns cgo's Go types into C types.
type converter struct {
	seen  map[types.Type]*Type
	sizes types.Sizes
}

func (c *converter) convert(t types.Type) *Type {
	if known, ok := c.seen[t]; ok {
		return known
	}
	switch t := t.(type) {
	case *types.Alias:
		inner := c.convert(types.Unalias(t))
		name, ok := strings.CutPrefix(t.Obj().Name(), "_Ctype_")
		if !ok {
			return inner
		}
		if inner.Name == "" {
			// A typedef of an unnamed struct names the struct itself,
			// which cgo spells by its own name wherever it is used.
			inner.Name = cSpelling(name)
			inner.Cgo = name
			return inner
		}
		named := *inner
		named.Name = cSpelling(name)
		named.Cgo = name
		if named.Kind == Opaque && named.Tag == "" && (strings.HasPrefix(name, "struct_") || strings.HasPrefix(name, "union_")) {
			// cgo declares an incomplete union as an alias of its own
			// Incomplete type.
			named.Tag = name
		}
		return &named
	case *types.Named:
		name, ok := strings.CutPrefix(t.Obj().Name(), "_Ctype_")
		if !ok {
			return &Type{Kind: Opaque, Name: t.Obj().Name()}
		}
		result := &Type{Name: cSpelling(name)}
		if result.Name != "" {
			result.Cgo = name
		}
		c.seen[t] = result
		switch name {
		case "char", "schar", "uchar":
			result.Char = true
		}
		switch u := t.Underlying().(type) {
		case *types.Basic:
			fill(result, u)
		case *types.Array:
			if name == "void" {
				result.Kind = Void
			} else {
				result.Kind = Array
				result.Elem = c.convert(u.Elem())
				result.Len = u.Len()
			}
		case *types.Struct:
			if u.NumFields() == 1 && u.Field(0).Name() == "_" {
				result.Kind = Opaque
				if strings.HasPrefix(name, "struct_") || strings.HasPrefix(name, "union_") {
					result.Tag = name
				}
				break
			}
			result.Kind = Struct
			vars := make([]*types.Var, u.NumFields())
			for i := range vars {
				vars[i] = u.Field(i)
			}
			var offsets []int64
			if c.sizes != nil {
				offsets = c.sizes.Offsetsof(vars)
				result.Size, result.Align = c.sizes.Sizeof(u), c.sizes.Alignof(u)
			}
			for i, field := range vars {
				converted := Field{Name: cFieldName(field.Name()), Cgo: field.Name(), Type: c.convert(field.Type())}
				if offsets != nil {
					converted.Offset = offsets[i]
				}
				result.Fields = append(result.Fields, converted)
			}
		case *types.Pointer:
			// A typedef of a pointer, such as `typedef int *intp`; cgo
			// spells a function pointer *[0]byte.
			if array, ok := u.Elem().(*types.Array); ok && array.Len() == 0 {
				result.Kind = FuncPointer
			} else {
				result.Kind = Pointer
				result.Elem = c.convert(u.Elem())
			}
		default:
			result.Kind = Opaque
		}
		return result
	case *types.Pointer:
		if array, ok := t.Elem().(*types.Array); ok && array.Len() == 0 {
			return &Type{Kind: FuncPointer}
		}
		return &Type{Kind: Pointer, Elem: c.convert(t.Elem())}
	case *types.Array:
		return &Type{Kind: Array, Elem: c.convert(t.Elem()), Len: t.Len()}
	case *types.Basic:
		if t.Kind() == types.UnsafePointer {
			return &Type{Kind: Pointer, Elem: &Type{Kind: Void, Name: "void"}}
		}
		result := &Type{}
		fill(result, t)
		return result
	}
	return &Type{Kind: Opaque}
}

func fill(result *Type, basic *types.Basic) {
	info := basic.Info()
	switch {
	case info&types.IsBoolean != 0:
		result.Kind = Bool
	case info&types.IsInteger != 0:
		result.Kind = Int
		result.Signed = info&types.IsUnsigned == 0
		result.Bits = map[types.BasicKind]int{
			types.Int8: 8, types.Uint8: 8, types.Int16: 16, types.Uint16: 16,
			types.Int32: 32, types.Uint32: 32, types.Int64: 64, types.Uint64: 64,
			types.Uintptr: 64,
		}[basic.Kind()]
	case info&types.IsFloat != 0:
		result.Kind = Float
		result.Bits = 64
		if basic.Kind() == types.Float32 {
			result.Bits = 32
		}
	default:
		result.Kind = Opaque
	}
}

// cSpelling is the C spelling of a name in cgo's _Ctype_ namespace.
func cSpelling(name string) string {
	switch name {
	case "schar":
		return "signed char"
	case "uchar":
		return "unsigned char"
	case "ushort":
		return "unsigned short"
	case "uint":
		return "unsigned int"
	case "ulong":
		return "unsigned long"
	case "longlong":
		return "long long"
	case "ulonglong":
		return "unsigned long long"
	}
	for _, kind := range []string{"struct", "union", "enum"} {
		if rest, ok := strings.CutPrefix(name, kind+"_"); ok {
			if strings.HasPrefix(rest, "__") {
				return "" // cgo's name for an unnamed struct
			}
			return kind + " " + rest
		}
	}
	return name
}

// cFieldName undoes cgo's renaming of fields named like Go keywords.
func cFieldName(name string) string {
	if rest, ok := strings.CutPrefix(name, "_"); ok && token.Lookup(rest).IsKeyword() {
		return rest
	}
	return name
}
