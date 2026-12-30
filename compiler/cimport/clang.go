package cimport

// Reading a header with clang (ADR 0136).
//
// The native target has no Go toolchain, so it cannot ask cgo what a header
// declares. It asks clang instead: the header's AST as JSON, the sizes of
// C's integers from the macros clang defines, and the values of the macros a
// program names from small probes clang evaluates. What it finds is the same
// Decls Resolve finds through cgo, so GenerateBinding and the checker see the
// same thing on either target. TestClangReadsWhatCgoReads holds the two
// readers to each other.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/constant"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// ClangRequest asks clang for the declarations of Names.
type ClangRequest struct {
	// Compiler runs clang for the target platform, such as ["clang"] or
	// ["zig", "cc", "-target", "x86_64-windows-gnu"].
	Compiler []string
	// CFlags are the import's compiler flags, such as -I and -D.
	CFlags []string
	// Includes are the lines that include the import's headers, in order.
	Includes []string
	// Files are written beside the probes, such as the headers Includes
	// names in quotes.
	Files map[string][]byte
	Names []string
}

// ClangDecls are the declarations ResolveClang found, and how the header
// spells each function's parameters, which a caller in C casts to.
type ClangDecls struct {
	*Decls
	// Params holds the spelling of each function's parameter types.
	Params map[string][]string
}

// ErrNotClang reports a compiler that cannot print what it parsed.
var ErrNotClang = errors.New("the C compiler did not print its AST as JSON; reading a header needs clang")

// ResolveClang finds the declarations of req.Names as Resolve does, from
// clang. Names the headers do not declare, or that Ard cannot use, are in
// Decls.Unknown with the reasons Resolve gives; an error means clang failed
// for another reason, such as a missing header.
func ResolveClang(ctx context.Context, req ClangRequest) (*ClangDecls, error) {
	if len(req.Compiler) == 0 {
		return nil, fmt.Errorf("no C compiler to read headers with")
	}
	dir, err := os.MkdirTemp("", "ard-cimport-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	for name, data := range req.Files {
		if name != filepath.Base(name) {
			return nil, fmt.Errorf("cannot stage %q beside the probe", name)
		}
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
			return nil, err
		}
	}
	c := &clangRun{ctx: ctx, req: req, dir: dir, prelude: strings.Join(req.Includes, "\n") + "\n"}
	sizes, err := c.sizes()
	if err != nil {
		return nil, err
	}
	unit, err := c.ast("probe.c", c.prelude)
	if err != nil {
		return nil, err
	}
	r := newClangReader(sizes)
	r.index(unit)
	for _, name := range req.Names {
		r.requested[name] = true
	}

	decls := &Decls{
		Functions: map[string]*Function{},
		Types:     map[string]*Type{},
		Constants: map[string]Constant{},
		Variables: map[string]*Type{},
		Unknown:   map[string]string{},
	}
	out := &ClangDecls{Decls: decls, Params: map[string][]string{}}
	names := append([]string(nil), req.Names...)
	sort.Strings(names)
	var macros []string
	for i, name := range names {
		if i > 0 && name == names[i-1] {
			continue
		}
		switch {
		case name == "malloc":
			// cgo gives C.malloc a meaning of its own, so the Go target
			// cannot call the C library's through an import.
			decls.Unknown[name] = "cgo reserves C.malloc"
		case r.functions[name] != nil:
			fn := r.functions[name]
			if fn.Variadic {
				decls.Unknown[name] = "it is a variadic function, which cgo cannot call"
				continue
			}
			function := &Function{Result: r.resolve(resultSpelling(fn.Type.QualType))}
			var spellings []string
			for _, param := range fn.Inner {
				if param.Kind == "ParmVarDecl" {
					r.param = true
					function.Params = append(function.Params, r.resolve(param.Type.QualType))
					spellings = append(spellings, param.Type.QualType)
				}
			}
			decls.Functions[name] = function
			out.Params[name] = spellings
		case cSpelling(name) != name && !strings.Contains(name, "_"):
			// cgo's own names for C's types: C.uint is `unsigned int`.
			decls.Types[name] = r.read(cSpelling(name))
		case r.tagged(name) != nil:
			decls.Types[name] = r.tagged(name)
		case r.typedefs[name] != nil && !isCgoReserved(name):
			// cgo reads C.struct_x as `struct x`, never as a typedef.
			decls.Types[name] = r.named(name)
		case r.variables[name] != nil:
			decls.Variables[name] = r.resolve(r.variables[name].Type.QualType)
		default:
			if value, ok := r.enumConstants[name]; ok {
				decls.Constants[name] = Constant{Value: constant.MakeInt64(value)}
				continue
			}
			macros = append(macros, name)
		}
	}
	if len(macros) > 0 {
		values, failed, err := c.macroValues(macros)
		if err != nil {
			return nil, err
		}
		// A macro that is not a value may be a type, as cgo also finds.
		var notValues []string
		for _, name := range macros {
			if values[name] == nil && failed[name] != "" {
				notValues = append(notValues, name)
			}
		}
		types, err := c.macroTypes(notValues)
		if err != nil {
			return nil, err
		}
		for _, name := range macros {
			switch {
			case values[name] != nil:
				decls.Constants[name] = Constant{Value: values[name]}
			case types[name] != "":
				inner := r.read(types[name])
				named := *inner
				named.Name, named.Cgo = name, name
				decls.Types[name] = &named
			case failed[name] != "":
				decls.Unknown[name] = failed[name]
			default:
				decls.Unknown[name] = "the headers do not declare it"
			}
		}
	}
	if err := c.unionSizes(r); err != nil {
		return nil, err
	}
	decls.Typedefs, decls.Spellings = r.structTypedefs()
	if err := c.layouts(r, decls); err != nil {
		return nil, err
	}
	return out, nil
}

// structTypedefs are the typedefs that name a struct or union directly,
// and those that name one through other typedefs (spellings), each keyed to
// that struct (Decls.Typedefs, Decls.Spellings), as cgo's reader finds
// them in the headers' debug information (ADR 0135).
func (r *clangReader) structTypedefs() (typedefs, spellings map[string]string) {
	typedefs, spellings = map[string]string{}, map[string]string{}
	unnamed := map[string][]string{}
	through := map[string]*clangNode{}
	for name, typedef := range r.typedefs {
		if isCgoReserved(name) {
			continue
		}
		target, direct := r.typedefTarget(typedef), true
		if target == nil {
			target, direct = r.typedefChainTarget(typedef, 0), false
		}
		if target == nil || target.Kind != "RecordDecl" || (target.TagUsed != "struct" && target.TagUsed != "union") {
			continue
		}
		switch {
		case target.Name != "" && direct:
			typedefs[name] = target.TagUsed + "_" + target.Name
		case target.Name != "":
			spellings[name] = target.TagUsed + "_" + target.Name
		case direct:
			unnamed[target.ID] = append(unnamed[target.ID], name)
		default:
			through[name] = target
		}
	}
	for _, names := range unnamed {
		key := UnnamedStructKey(names)
		for _, name := range names {
			typedefs[name] = key
		}
	}
	for name, target := range through {
		if names := unnamed[target.ID]; len(names) > 0 {
			spellings[name] = UnnamedStructKey(names)
		}
	}
	return typedefs, spellings
}

// typedefChainTarget is the struct, union or enum a typedef of another
// typedef names, through qualifiers and typedefs but not pointers.
func (r *clangReader) typedefChainTarget(typedef *clangNode, depth int) *clangNode {
	if depth > 64 {
		return nil
	}
	var walk func(n *clangNode) *clangNode
	walk = func(n *clangNode) *clangNode {
		switch n.Kind {
		case "PointerType", "FunctionProtoType", "FunctionNoProtoType", "ConstantArrayType", "IncompleteArrayType", "RecordType", "EnumType":
			return nil
		case "TypedefType":
			if n.Decl == nil || r.typedefs[n.Decl.Name] == nil {
				return nil
			}
			inner := r.typedefs[n.Decl.Name]
			if target := r.typedefTarget(inner); target != nil {
				return target
			}
			return r.typedefChainTarget(inner, depth+1)
		}
		for _, inner := range n.Inner {
			if found := walk(inner); found != nil {
				return found
			}
		}
		return nil
	}
	for _, inner := range typedef.Inner {
		if found := walk(inner); found != nil {
			return found
		}
	}
	return nil
}

// macroTypes finds the type each name that is a macro for a type stands
// for, as its spelling.
func (c *clangRun) macroTypes(names []string) (map[string]string, error) {
	types := map[string]string{}
	if len(names) == 0 {
		return types, nil
	}
	unit, _, err := c.probe("types.c", names, func(name string) string {
		return fmt.Sprintf("typedef %[1]s __ard_t_%[1]s;", name)
	})
	if err != nil {
		return nil, err
	}
	for _, n := range unit.Inner {
		if name, ok := strings.CutPrefix(n.Name, "__ard_t_"); ok && n.Kind == "TypedefDecl" {
			types[name] = n.Type.QualType
		}
	}
	return types, nil
}

// unionSizes gives each union the reader reached its size: cgo holds a
// union as an array of its bytes.
func (c *clangRun) unionSizes(r *clangReader) error {
	if len(r.unions) == 0 {
		return nil
	}
	spellings := make([]string, 0, len(r.unions))
	for spelling := range r.unions {
		spellings = append(spellings, spelling)
	}
	sort.Strings(spellings)
	index := map[string]string{}
	unit, _, err := c.probe("unions.c", spellings, func(spelling string) string {
		key := fmt.Sprintf("__ard_u%d", len(index))
		index[key] = spelling
		return fmt.Sprintf("enum { %s = sizeof(%s) };", key, spelling)
	})
	if err != nil {
		return err
	}
	for _, n := range unit.Inner {
		for _, enumerator := range n.Inner {
			spelling, ok := index[enumerator.Name]
			if !ok {
				continue
			}
			if text, ok := evaluated(enumerator); ok {
				size, _ := strconv.ParseInt(text, 10, 64)
				t := r.unions[spelling]
				*t = Type{Kind: Array, Name: t.Name, Cgo: t.Cgo, Len: size, Elem: &Type{Kind: Int, Bits: 8}}
			}
		}
	}
	return nil
}

// clangRun runs the compiler for one request.
type clangRun struct {
	ctx     context.Context
	req     ClangRequest
	dir     string
	prelude string
}

var clangErrorLine = regexp.MustCompile(`(?m)^(?:\./)?([\w.-]+\.c):(\d+):\d+: (?:fatal )?error: (.*)$`)

// run runs the compiler with args. zig's `cc` exits 1 with only
// "FileNotFound" after -fsyntax-only, since it looks for an object the
// compiler was not asked to write; what it printed is complete, so that one
// failure is not one.
func (c *clangRun) run(args ...string) ([]byte, error) {
	// Files staged beside the probes are found by headers that include
	// them in quotes, as ard_export.h is.
	argv := append(append(append([]string(nil), c.req.Compiler[1:]...), c.req.CFlags...), "-iquote", ".")
	argv = append(argv, args...)
	cmd := exec.CommandContext(c.ctx, c.req.Compiler[0], argv...)
	cmd.Dir = c.dir
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		message := strings.TrimSpace(stderr.String())
		if stdout.Len() > 0 && strings.HasSuffix(message, "error: FileNotFound") && !strings.Contains(strings.TrimSuffix(message, "error: FileNotFound"), "error:") {
			return stdout.Bytes(), nil
		}
		if _, missing := errors.AsType[*exec.Error](err); missing {
			return nil, err
		}
		if message == "" {
			message = err.Error()
		}
		return nil, &CompilerError{Output: message}
	}
	return stdout.Bytes(), nil
}

// ast parses source, written to name, and returns its AST.
func (c *clangRun) ast(name, source string) (*clangNode, error) {
	if err := os.WriteFile(filepath.Join(c.dir, name), []byte(source), 0o644); err != nil {
		return nil, err
	}
	// Without builtins, a function the C library declares, such as strlen,
	// keeps the types its header spells (size_t) rather than the builtin's.
	out, err := c.run("-x", "c", "-fsyntax-only", "-w", "-fno-builtin", "-Xclang", "-ast-dump=json", name)
	var compiler *CompilerError
	if errors.As(err, &compiler) && (strings.Contains(compiler.Output, "ast-dump") || strings.Contains(compiler.Output, "Xclang")) {
		return nil, ErrNotClang
	}
	if err != nil {
		return nil, err
	}
	var unit clangNode
	if err := json.Unmarshal(out, &unit); err != nil || unit.Kind != "TranslationUnitDecl" {
		return nil, ErrNotClang
	}
	return &unit, nil
}

// clangSizes are the bits of C's integers on the target.
type clangSizes struct {
	short, int_, long, longLong, pointer int
	charUnsigned                         bool
}

func (c *clangRun) sizes() (clangSizes, error) {
	if err := os.WriteFile(filepath.Join(c.dir, "sizes.c"), nil, 0o644); err != nil {
		return clangSizes{}, err
	}
	out, err := c.run("-x", "c", "-E", "-dM", "sizes.c")
	if err != nil {
		return clangSizes{}, err
	}
	s := clangSizes{short: 16, int_: 32, long: 64, longLong: 64, pointer: 64}
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 3 || fields[0] != "#define" {
			continue
		}
		bytes, _ := strconv.Atoi(fields[2])
		switch fields[1] {
		case "__SIZEOF_SHORT__":
			s.short = bytes * 8
		case "__SIZEOF_INT__":
			s.int_ = bytes * 8
		case "__SIZEOF_LONG__":
			s.long = bytes * 8
		case "__SIZEOF_LONG_LONG__":
			s.longLong = bytes * 8
		case "__SIZEOF_POINTER__":
			s.pointer = bytes * 8
		case "__CHAR_UNSIGNED__":
			s.charUnsigned = true
		}
	}
	return s, nil
}

// probe parses the prelude followed by one line per name, made by line, and
// drops the names whose lines clang rejects, with its reason, until it
// accepts the rest.
func (c *clangRun) probe(file string, names []string, makeLine func(string) string) (*clangNode, map[string]string, error) {
	failed := map[string]string{}
	for len(names) > 0 {
		var b strings.Builder
		b.WriteString(c.prelude)
		line := strings.Count(c.prelude, "\n") + 1
		owner := map[int]string{}
		for _, name := range names {
			text := makeLine(name) + "\n"
			for i := 0; i < strings.Count(text, "\n"); i++ {
				owner[line+i] = name
			}
			line += strings.Count(text, "\n")
			b.WriteString(text)
		}
		unit, err := c.ast(file, b.String())
		var compiler *CompilerError
		if !errors.As(err, &compiler) {
			return unit, failed, err
		}
		rejected := map[string]bool{}
		for _, match := range clangErrorLine.FindAllStringSubmatch(compiler.Output, -1) {
			n, _ := strconv.Atoi(match[2])
			if name, ok := owner[n]; ok && match[1] == file {
				rejected[name] = true
				if failed[name] == "" {
					failed[name] = "it is not a constant: " + match[3]
				}
			}
		}
		if len(rejected) == 0 {
			return nil, failed, err
		}
		var kept []string
		for _, name := range names {
			if !rejected[name] {
				kept = append(kept, name)
			}
		}
		names = kept
	}
	return &clangNode{}, failed, nil
}

// macroValues finds the value of each name that is a macro for a constant:
// a float or a string from the literal it expands to, and an integer, however
// it is written, from an enumerator clang evaluates.
func (c *clangRun) macroValues(names []string) (map[string]constant.Value, map[string]string, error) {
	values := map[string]constant.Value{}
	unit, failed, err := c.probe("macros.c", names, func(name string) string {
		return fmt.Sprintf("#ifdef %[1]s\nstatic __typeof__((%[1]s)) __ard_v_%[1]s = (%[1]s);\n#endif", name)
	})
	if err != nil {
		return nil, nil, err
	}
	var ints []string
	for _, n := range unit.Inner {
		name, ok := strings.CutPrefix(n.Name, "__ard_v_")
		if n.Kind != "VarDecl" || !ok || len(n.Inner) == 0 {
			continue
		}
		init := n.Inner[len(n.Inner)-1]
		initType := init.Type.QualType
		for (init.Kind == "ImplicitCastExpr" || init.Kind == "ParenExpr") && len(init.Inner) == 1 {
			init = init.Inner[0]
		}
		switch init.Kind {
		case "FloatingLiteral":
			text := strings.Trim(string(init.Value), `"`)
			if value := constant.MakeFromLiteral(text, token.FLOAT, 0); value.Kind() != constant.Unknown {
				values[name] = value
			}
		case "StringLiteral":
			var quoted string
			if err := json.Unmarshal(init.Value, &quoted); err == nil {
				if s, err := strconv.Unquote(quoted); err == nil {
					values[name] = constant.MakeString(s)
				}
			}
		default:
			if isIntegerSpelling(initType) {
				ints = append(ints, name)
			} else if failed[name] == "" {
				failed[name] = "it is not a number or a string"
			}
		}
	}
	if len(ints) == 0 {
		return values, failed, nil
	}
	unit, intFailed, err := c.probe("ints.c", ints, func(name string) string {
		return fmt.Sprintf("enum { __ard_i_%[1]s = (%[1]s) };", name)
	})
	if err != nil {
		return nil, nil, err
	}
	for name, why := range intFailed {
		failed[name] = why
	}
	for _, n := range unit.Inner {
		if n.Kind != "EnumDecl" {
			continue
		}
		for _, enumerator := range n.Inner {
			name, ok := strings.CutPrefix(enumerator.Name, "__ard_i_")
			if !ok {
				continue
			}
			if text, ok := evaluated(enumerator); ok {
				values[name] = constant.MakeFromLiteral(text, token.INT, 0)
			}
		}
	}
	return values, failed, nil
}

// evaluated is the value clang worked out for an expression under n.
func evaluated(n *clangNode) (string, bool) {
	if n.Kind == "ConstantExpr" && len(n.Value) > 0 {
		return strings.Trim(string(n.Value), `"`), true
	}
	for _, inner := range n.Inner {
		if value, ok := evaluated(inner); ok {
			return value, true
		}
	}
	return "", false
}

func isIntegerSpelling(spelling string) bool {
	if strings.ContainsAny(spelling, "*[(") {
		return false
	}
	for _, word := range strings.Fields(spelling) {
		switch word {
		case "char", "short", "int", "long", "unsigned", "signed", "_Bool":
			return true
		}
	}
	return false
}

// clangNode is one node of clang's JSON AST, with what the reader uses.
type clangNode struct {
	ID                 string          `json:"id"`
	Kind               string          `json:"kind"`
	Name               string          `json:"name"`
	TagUsed            string          `json:"tagUsed"`
	CompleteDefinition bool            `json:"completeDefinition"`
	Variadic           bool            `json:"variadic"`
	StorageClass       string          `json:"storageClass"`
	IsImplicit         bool            `json:"isImplicit"`
	IsBitfield         bool            `json:"isBitfield"`
	Value              json.RawMessage `json:"value"`
	Type               struct {
		QualType string `json:"qualType"`
	} `json:"type"`
	Decl *struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"decl"`
	Inner []*clangNode `json:"inner"`
}

// clangReader turns the declarations of a translation unit into Types, as
// converter turns cgo's.
type clangReader struct {
	sizes    clangSizes
	typedefs map[string]*clangNode
	// tags holds each struct, union and enum by "struct x", its most
	// complete declaration.
	tags          map[string]*clangNode
	byID          map[string]*clangNode
	functions     map[string]*clangNode
	variables     map[string]*clangNode
	enumConstants map[string]int64
	// records are the Types made for structs and unions, by their key, so
	// that a struct that points to itself points to the same Type.
	records map[string]*Type
	// unions are the complete unions reached, by a spelling of each, whose
	// sizes are asked for once every name is read.
	unions map[string]*Type
	// structs are the complete structs reached, each with a spelling of
	// it, which the layout pass lays out once every name is read.
	structs map[*Type]string
	// requested are the names the program uses. cgo names a typedef of an
	// unnamed struct, union or enum by the typedef only when the program
	// names it, and leaves the type unnamed otherwise.
	requested map[string]bool
	// param is set while the type of a function's parameter is read: cgo
	// gives a typedef of a function pointer unnamed there, and named in a
	// result or a field.
	param bool
}

func newClangReader(sizes clangSizes) *clangReader {
	return &clangReader{
		sizes: sizes, typedefs: map[string]*clangNode{}, tags: map[string]*clangNode{},
		byID: map[string]*clangNode{}, functions: map[string]*clangNode{}, variables: map[string]*clangNode{},
		enumConstants: map[string]int64{}, records: map[string]*Type{}, unions: map[string]*Type{}, structs: map[*Type]string{}, requested: map[string]bool{},
	}
}

func (r *clangReader) index(unit *clangNode) {
	for _, n := range unit.Inner {
		if n.IsImplicit {
			continue
		}
		switch n.Kind {
		case "TypedefDecl":
			r.typedefs[n.Name] = n
		case "RecordDecl", "EnumDecl":
			r.byID[n.ID] = n
			if n.Kind == "EnumDecl" {
				n.TagUsed = "enum"
				r.enumerate(n)
			}
			if n.Name != "" {
				key := n.TagUsed + " " + n.Name
				if old := r.tags[key]; old == nil || !old.CompleteDefinition {
					r.tags[key] = n
				}
			}
		case "FunctionDecl":
			// A later declaration may be the one that names its parameters.
			if old := r.functions[n.Name]; old == nil || len(n.Inner) >= len(old.Inner) {
				r.functions[n.Name] = n
			}
		case "VarDecl":
			if n.StorageClass == "extern" {
				r.variables[n.Name] = n
			}
		}
	}
}

func (r *clangReader) enumerate(enum *clangNode) {
	next := int64(0)
	for _, c := range enum.Inner {
		if c.Kind != "EnumConstantDecl" {
			continue
		}
		if text, ok := evaluated(c); ok {
			next, _ = strconv.ParseInt(text, 10, 64)
		}
		r.enumConstants[c.Name] = next
		next++
	}
}

// tagged is the type a cgo-style name such as struct_x names, if any.
func (r *clangReader) tagged(name string) *Type {
	for _, kind := range []string{"struct", "union", "enum"} {
		if tag, ok := strings.CutPrefix(name, kind+"_"); ok && r.tags[kind+" "+tag] != nil {
			return r.decl(r.tags[kind+" "+tag], kind+" "+tag, name)
		}
	}
	return nil
}

// typedefTarget is the struct, union or enum a typedef names directly.
func (r *clangReader) typedefTarget(typedef *clangNode) *clangNode {
	var walk func(n *clangNode) *clangNode
	walk = func(n *clangNode) *clangNode {
		switch n.Kind {
		case "PointerType", "FunctionProtoType", "FunctionNoProtoType", "ConstantArrayType", "IncompleteArrayType", "TypedefType":
			return nil
		case "RecordType", "EnumType":
			if n.Decl == nil {
				return nil
			}
			decl := r.byID[n.Decl.ID]
			if decl != nil && decl.Name != "" {
				if best := r.tags[decl.TagUsed+" "+decl.Name]; best != nil {
					return best
				}
			}
			return decl
		}
		for _, inner := range n.Inner {
			if found := walk(inner); found != nil {
				return found
			}
		}
		return nil
	}
	for _, inner := range typedef.Inner {
		if found := walk(inner); found != nil {
			return found
		}
	}
	return nil
}

// named is the type a typedef names, under the typedef's name, as cgo gives
// it for a name a program uses: Types["size_t"], Types["nt_point"].
func (r *clangReader) named(name string) *Type {
	typedef := r.typedefs[name]
	if target := r.typedefTarget(typedef); target != nil {
		if target.Name == "" {
			// A typedef of an unnamed struct names the struct itself.
			return r.decl(target, name, name)
		}
		inner := r.decl(target, target.TagUsed+" "+target.Name, target.TagUsed+"_"+target.Name)
		named := *inner
		named.Name, named.Cgo = name, name
		return &named
	}
	inner := r.read(typedef.Type.QualType)
	named := *inner
	named.Name, named.Cgo = name, name
	return &named
}

var qualifierWords = map[string]bool{
	"const": true, "volatile": true, "restrict": true, "__restrict": true, "_Nullable": true,
	"_Nonnull": true, "_Null_unspecified": true, "__unsafe_unretained": true, "_Atomic": true,
	"__strong": true, "__weak": true, "__autoreleasing": true,
}

// arraySuffix splits an array's spelling, such as `int [2][3]`, into its
// element, its first length, which is the outer one, and the lengths after
// it.
var arraySuffix = regexp.MustCompile(`^([^\[]*?)\s*\[(\d*)\]((?:\[\d*\])*)$`)

// resolve reads a type as it appears in a signature, a field or a
// variable, where cgo spells a typedef of a named struct by the struct and a
// typedef of a function pointer as a function pointer.
func (r *clangReader) resolve(spelling string) *Type {
	return r.read(strings.TrimSpace(spelling))
}

func (r *clangReader) read(spelling string) *Type {
	param := r.param
	r.param = false
	if strings.Contains(spelling, "(*") || strings.Contains(spelling, "(^") {
		return &Type{Kind: FuncPointer}
	}
	if m := arraySuffix.FindStringSubmatch(spelling); m != nil {
		n, _ := strconv.ParseInt(m[2], 10, 64)
		return &Type{Kind: Array, Elem: r.read(m[1] + " " + m[3]), Len: n}
	}
	words := strings.Fields(strings.ReplaceAll(spelling, "*", " * "))
	for i := len(words) - 1; i >= 0; i-- {
		if words[i] != "*" {
			continue
		}
		elem := r.read(strings.Join(words[:i], " "))
		switch elem.Kind {
		case Void:
			return &Type{Kind: Pointer, Elem: &Type{Kind: Void, Name: "void"}}
		case FuncPointer:
			if elem.Name == "" {
				return &Type{Kind: Pointer, Elem: &Type{Kind: FuncPointer}}
			}
		}
		return &Type{Kind: Pointer, Elem: elem}
	}
	var base []string
	for _, word := range words {
		if !qualifierWords[word] && !strings.HasPrefix(word, "__attribute__") {
			base = append(base, word)
		}
	}
	name := strings.Join(base, " ")
	if t := r.builtin(name); t != nil {
		return t
	}
	if kind, tag, ok := strings.Cut(name, " "); ok && (kind == "struct" || kind == "union" || kind == "enum") {
		if kind == "enum" {
			// cgo gives an enum by its tag the integer it is, unnamed.
			return r.decl(r.tags[name], "", "")
		}
		return r.decl(r.tags[name], name, kind+"_"+tag)
	}
	typedef := r.typedefs[name]
	if typedef == nil {
		return &Type{Kind: Opaque, Name: name}
	}
	if target := r.typedefTarget(typedef); target != nil {
		if target.Kind == "EnumDecl" {
			// An enum keeps its typedef's name, named by the program or not.
			return r.named(name)
		}
		if target.Name == "" {
			if r.requested[name] {
				return r.decl(target, name, name)
			}
			return r.unnamed(target, name)
		}
		return r.decl(target, target.TagUsed+" "+target.Name, target.TagUsed+"_"+target.Name)
	}
	inner := r.read(typedef.Type.QualType)
	if param && inner.Kind == FuncPointer {
		return inner
	}
	if inner.Kind == Struct || inner.Kind == Opaque && inner.Tag != "" {
		// A typedef of a typedef of a struct is, as cgo spells it in
		// signatures and fields, the struct: by its tag, or for an
		// unnamed one, as the inner typedef spells it.
		return inner
	}
	named := *inner
	named.Name, named.Cgo = name, name
	return &named
}

// unnamed is the Type of an unnamed struct, union or enum that the typedef
// spelled names, left unnamed as cgo leaves it.
func (r *clangReader) unnamed(decl *clangNode, spelled string) *Type {
	key := "#" + decl.ID
	if t, ok := r.records[key]; ok {
		return t
	}
	t := r.decl(decl, spelled, key)
	t.Name, t.Cgo = "", ""
	return t
}

// decl is the Type of a struct, union or enum declaration, named as given.
func (r *clangReader) decl(decl *clangNode, name, cgo string) *Type {
	if decl != nil && decl.Kind == "EnumDecl" {
		t := &Type{Kind: Int, Bits: 32, Name: name, Cgo: cgo}
		for _, c := range decl.Inner {
			if c.Kind == "EnumConstantDecl" && r.enumConstants[c.Name] < 0 {
				t.Signed = true
			}
		}
		return t
	}
	if t, ok := r.records[cgo]; ok {
		return t
	}
	t := &Type{Kind: Opaque, Name: name, Cgo: cgo}
	if decl != nil && decl.Name != "" {
		// A struct or union with a tag: a pointer to it, when C does not
		// complete it, is a typed pointer with the tag for identity
		// (ADR 0135).
		t.Tag = decl.TagUsed + "_" + decl.Name
	}
	r.records[cgo] = t
	if decl == nil || !decl.CompleteDefinition {
		return t
	}
	if decl.TagUsed == "union" {
		r.unions[name] = t
		return t
	}
	t.Kind = Struct
	r.structs[t] = name
	for _, field := range decl.Inner {
		if field.Kind != "FieldDecl" || field.IsBitfield {
			// cgo drops a bitfield, whose layout C leaves to the compiler.
			continue
		}
		cgoName := field.Name
		if token.Lookup(field.Name).IsKeyword() {
			cgoName = "_" + field.Name
		}
		t.Fields = append(t.Fields, Field{Name: field.Name, Cgo: cgoName, Type: r.resolve(field.Type.QualType)})
	}
	return t
}

func (r *clangReader) builtin(name string) *Type {
	s := r.sizes
	integer := func(cname, cgo string, bits int, signed bool) *Type {
		return &Type{Kind: Int, Name: cname, Cgo: cgo, Bits: bits, Signed: signed}
	}
	char := func(cname, cgo string, signed bool) *Type {
		t := integer(cname, cgo, 8, signed)
		t.Char = true
		return t
	}
	switch name {
	case "void":
		return &Type{Kind: Void, Name: "void", Cgo: "void"}
	case "_Bool", "bool":
		return &Type{Kind: Bool, Name: "_Bool", Cgo: "_Bool"}
	case "char":
		return char("char", "char", !s.charUnsigned)
	case "signed char":
		return char("signed char", "schar", true)
	case "unsigned char":
		return char("unsigned char", "uchar", false)
	case "short", "short int", "signed short", "signed short int":
		return integer("short", "short", s.short, true)
	case "unsigned short", "unsigned short int":
		return integer("unsigned short", "ushort", s.short, false)
	case "int", "signed", "signed int":
		return integer("int", "int", s.int_, true)
	case "unsigned int", "unsigned":
		return integer("unsigned int", "uint", s.int_, false)
	case "long", "long int", "signed long", "signed long int":
		return integer("long", "long", s.long, true)
	case "unsigned long", "unsigned long int":
		return integer("unsigned long", "ulong", s.long, false)
	case "long long", "long long int", "signed long long", "signed long long int":
		return integer("long long", "longlong", s.longLong, true)
	case "unsigned long long", "unsigned long long int":
		return integer("unsigned long long", "ulonglong", s.longLong, false)
	case "float":
		return &Type{Kind: Float, Name: "float", Cgo: "float", Bits: 32}
	case "double":
		return &Type{Kind: Float, Name: "double", Cgo: "double", Bits: 64}
	}
	return nil
}

// resultSpelling takes the result off a function type's spelling, such as
// `int (const char *, int)`.
func resultSpelling(function string) string {
	depth := 0
	for i := len(function) - 1; i >= 0; i-- {
		switch function[i] {
		case ')':
			depth++
		case '(':
			depth--
			if depth == 0 {
				return strings.TrimSpace(function[:i])
			}
		}
	}
	return function
}
