package interp

import (
	"context"
	"fmt"
	"io"
	"os"
	"reflect"
	"strconv"
	"strings"

	"github.com/akonwi/ard/compiler/checker"
)

// HostFunc is a fast typed runtime wrapper for a host Go function.
// Functions with Result/Maybe return shapes return the already-wrapped Ard Value.
type HostFunc func(args []Value) Value

type contextHostFunc func(context.Context, []Value) Value

// HostPackage holds both the checker metadata and runtime dispatch table for
// one Go package exposed to interpreted Ard code.
type HostPackage struct {
	CheckerPkg *checker.GoPackage
	Funcs      map[string]HostFunc
}

// HostPackageResolver implements checker.GoPackageResolver without invoking
// go/packages or the go toolchain. It also serves as the VM's lookup table for
// registered host functions.
type HostPackageResolver struct {
	packages     map[string]*HostPackage
	registered   map[string]map[string]registeredFunc
	recordTypes  map[recordKey]reflect.Type
	jsonEnabled  bool
	disableAsync bool
	stdout       io.Writer
}

// NewHostPackageResolver creates an empty HostPackageResolver.
func NewHostPackageResolver() *HostPackageResolver {
	return &HostPackageResolver{
		packages:    make(map[string]*HostPackage),
		registered:  make(map[string]map[string]registeredFunc),
		recordTypes: make(map[recordKey]reflect.Type),
		stdout:      os.Stdout,
	}
}

// SetStdout configures the output writer used by built-in fmt print functions.
func (r *HostPackageResolver) SetStdout(w io.Writer) {
	if w == nil {
		w = os.Stdout
	}
	r.stdout = w
}

// ResolveGoPackage implements checker.GoPackageResolver.
func (r *HostPackageResolver) ResolveGoPackage(path string) (*checker.GoPackage, error) {
	pkg, ok := r.packages[path]
	if !ok {
		return nil, fmt.Errorf("Go package %q is not registered in the interpreted host", path)
	}
	return pkg.CheckerPkg, nil
}

// LookupFunc returns the runtime HostFunc for (namespace, symbol).
func (r *HostPackageResolver) LookupFunc(namespace, symbol string) (HostFunc, bool) {
	pkg, ok := r.packages[namespace]
	if !ok {
		return nil, false
	}
	fn, ok := pkg.Funcs[symbol]
	return fn, ok
}

// RegisterStdlib registers the built-in fast typed wrappers for the named Go
// standard library packages. Supported: "fmt", "strings", "strconv", and virtual "json".
func (r *HostPackageResolver) RegisterStdlib(names ...string) error {
	for _, name := range names {
		switch name {
		case "fmt":
			r.packages["fmt"] = r.buildFmtPackage()
		case "strings":
			r.packages["strings"] = r.buildStringsPackage()
		case "strconv":
			r.packages["strconv"] = r.buildStrconvPackage()
		case "json":
			if r.packages["json"] != nil && !r.jsonEnabled {
				return fmt.Errorf("Go package %q is already registered", name)
			}
			r.packages["json"] = buildJSONPackage()
			r.jsonEnabled = true
		default:
			return fmt.Errorf("unsupported stdlib package %q", name)
		}
	}
	return nil
}

func newCheckerGoPkg(path, name string) *checker.GoPackage {
	return &checker.GoPackage{
		Path:                 path,
		TypesName:            name,
		Functions:            map[string]*checker.FunctionDef{},
		Types:                map[string]checker.Type{},
		Constants:            map[string]checker.Type{},
		Variables:            map[string]checker.Type{},
		UnsupportedTypes:     map[string]string{},
		UnsupportedConstants: map[string]string{},
		UnsupportedVariables: map[string]string{},
		UnsupportedFunctions: map[string]string{},
	}
}

func (r *HostPackageResolver) buildFmtPackage() *HostPackage {
	pkg := newCheckerGoPkg("fmt", "fmt")
	// Recognize the standard interface for diagnostics without exposing a Go
	// method-set bridge to interpreted structs.
	pkg.Types["Stringer"] = &checker.ForeignType{
		Target: "go", Namespace: "fmt", Qualifier: "fmt", Name: "Stringer", Interface: true,
		MethodsLoaded: true, UnsupportedMethods: map[string]string{
			"String": "Ard structs implementing compiled Go interfaces are not supported in interpreted mode",
		},
	}
	intErr := checker.MakeResult(checker.Int, checker.BuiltinError)

	pkg.Functions["Sprintf"] = &checker.FunctionDef{
		Name: "Sprintf",
		Parameters: []checker.Parameter{
			{Name: "format", Type: checker.Str},
			{Name: "a", Type: checker.Any, Variadic: true},
		},
		ReturnType:         checker.Str,
		ForeignResultShape: checker.ForeignResultDirect,
	}
	pkg.Functions["Sprint"] = &checker.FunctionDef{
		Name: "Sprint",
		Parameters: []checker.Parameter{
			{Name: "a", Type: checker.Any, Variadic: true},
		},
		ReturnType:         checker.Str,
		ForeignResultShape: checker.ForeignResultDirect,
	}
	pkg.Functions["Sprintln"] = &checker.FunctionDef{
		Name: "Sprintln",
		Parameters: []checker.Parameter{
			{Name: "a", Type: checker.Any, Variadic: true},
		},
		ReturnType:         checker.Str,
		ForeignResultShape: checker.ForeignResultDirect,
	}
	pkg.Functions["Println"] = &checker.FunctionDef{
		Name: "Println",
		Parameters: []checker.Parameter{
			{Name: "a", Type: checker.Any, Variadic: true},
		},
		ReturnType:         intErr,
		ForeignResultShape: checker.ForeignResultValueError,
	}
	pkg.Functions["Printf"] = &checker.FunctionDef{
		Name: "Printf",
		Parameters: []checker.Parameter{
			{Name: "format", Type: checker.Str},
			{Name: "a", Type: checker.Any, Variadic: true},
		},
		ReturnType:         intErr,
		ForeignResultShape: checker.ForeignResultValueError,
	}
	pkg.Functions["Print"] = &checker.FunctionDef{
		Name: "Print",
		Parameters: []checker.Parameter{
			{Name: "a", Type: checker.Any, Variadic: true},
		},
		ReturnType:         intErr,
		ForeignResultShape: checker.ForeignResultValueError,
	}
	pkg.Functions["Errorf"] = &checker.FunctionDef{
		Name: "Errorf",
		Parameters: []checker.Parameter{
			{Name: "format", Type: checker.Str},
			{Name: "a", Type: checker.Any, Variadic: true},
		},
		ReturnType:         checker.BuiltinError,
		ForeignResultShape: checker.ForeignResultDirect,
	}

	toAnySlice := func(vals []Value) []any {
		if len(vals) == 0 {
			return nil
		}
		out := make([]any, len(vals))
		for i, v := range vals {
			out[i] = v.ToGoAny()
		}
		return out
	}

	return &HostPackage{
		CheckerPkg: pkg,
		Funcs: map[string]HostFunc{
			"Sprintf": func(args []Value) Value {
				return StrVal(fmt.Sprintf(args[0].Str, toAnySlice(args[1:])...))
			},
			"Sprint": func(args []Value) Value {
				return StrVal(fmt.Sprint(toAnySlice(args)...))
			},
			"Sprintln": func(args []Value) Value {
				return StrVal(fmt.Sprintln(toAnySlice(args)...))
			},
			"Println": func(args []Value) Value {
				n, err := fmt.Fprintln(r.stdout, toAnySlice(args)...)
				if err != nil {
					return ErrVal(ErrorVal(err.Error()))
				}
				return OkVal(IntVal(int64(n)))
			},
			"Printf": func(args []Value) Value {
				n, err := fmt.Fprintf(r.stdout, args[0].Str, toAnySlice(args[1:])...)
				if err != nil {
					return ErrVal(ErrorVal(err.Error()))
				}
				return OkVal(IntVal(int64(n)))
			},
			"Print": func(args []Value) Value {
				n, err := fmt.Fprint(r.stdout, toAnySlice(args)...)
				if err != nil {
					return ErrVal(ErrorVal(err.Error()))
				}
				return OkVal(IntVal(int64(n)))
			},
			"Errorf": func(args []Value) Value {
				return ErrorVal(fmt.Sprintf(args[0].Str, toAnySlice(args[1:])...))
			},
		},
	}
}

func (r *HostPackageResolver) buildStringsPackage() *HostPackage {
	pkg := newCheckerGoPkg("strings", "strings")
	strList := checker.MakeList(checker.Str)

	addFn := func(name string, params []checker.Parameter, ret checker.Type) {
		pkg.Functions[name] = &checker.FunctionDef{
			Name:               name,
			Parameters:         params,
			ReturnType:         ret,
			ForeignResultShape: checker.ForeignResultDirect,
		}
	}

	addFn("Compare", []checker.Parameter{{Name: "a", Type: checker.Str}, {Name: "b", Type: checker.Str}}, checker.Int)
	addFn("Contains", []checker.Parameter{{Name: "s", Type: checker.Str}, {Name: "substr", Type: checker.Str}}, checker.Bool)
	addFn("HasPrefix", []checker.Parameter{{Name: "s", Type: checker.Str}, {Name: "prefix", Type: checker.Str}}, checker.Bool)
	addFn("HasSuffix", []checker.Parameter{{Name: "s", Type: checker.Str}, {Name: "suffix", Type: checker.Str}}, checker.Bool)
	addFn("ToUpper", []checker.Parameter{{Name: "s", Type: checker.Str}}, checker.Str)
	addFn("ToLower", []checker.Parameter{{Name: "s", Type: checker.Str}}, checker.Str)
	addFn("TrimSpace", []checker.Parameter{{Name: "s", Type: checker.Str}}, checker.Str)
	addFn("TrimPrefix", []checker.Parameter{{Name: "s", Type: checker.Str}, {Name: "prefix", Type: checker.Str}}, checker.Str)
	addFn("TrimSuffix", []checker.Parameter{{Name: "s", Type: checker.Str}, {Name: "suffix", Type: checker.Str}}, checker.Str)
	addFn("ReplaceAll", []checker.Parameter{{Name: "s", Type: checker.Str}, {Name: "old", Type: checker.Str}, {Name: "new", Type: checker.Str}}, checker.Str)
	addFn("Replace", []checker.Parameter{{Name: "s", Type: checker.Str}, {Name: "old", Type: checker.Str}, {Name: "new", Type: checker.Str}, {Name: "n", Type: checker.Int}}, checker.Str)
	addFn("Repeat", []checker.Parameter{{Name: "s", Type: checker.Str}, {Name: "count", Type: checker.Int}}, checker.Str)
	addFn("Count", []checker.Parameter{{Name: "s", Type: checker.Str}, {Name: "substr", Type: checker.Str}}, checker.Int)
	addFn("Index", []checker.Parameter{{Name: "s", Type: checker.Str}, {Name: "substr", Type: checker.Str}}, checker.Int)
	addFn("Split", []checker.Parameter{{Name: "s", Type: checker.Str}, {Name: "sep", Type: checker.Str}}, strList)
	addFn("Fields", []checker.Parameter{{Name: "s", Type: checker.Str}}, strList)
	addFn("Join", []checker.Parameter{{Name: "elems", Type: strList}, {Name: "sep", Type: checker.Str}}, checker.Str)
	pkg.Functions["Cut"] = &checker.FunctionDef{
		Name: "Cut",
		Parameters: []checker.Parameter{
			{Name: "s", Type: checker.Str},
			{Name: "sep", Type: checker.Str},
		},
		ReturnType:         checker.MakeTuple([]checker.Type{checker.Str, checker.Str, checker.Bool}),
		ForeignResultShape: checker.ForeignResultTuple,
	}

	return &HostPackage{
		CheckerPkg: pkg,
		Funcs: map[string]HostFunc{
			"Compare":    func(a []Value) Value { return IntVal(int64(strings.Compare(a[0].Str, a[1].Str))) },
			"Contains":   func(a []Value) Value { return BoolVal(strings.Contains(a[0].Str, a[1].Str)) },
			"HasPrefix":  func(a []Value) Value { return BoolVal(strings.HasPrefix(a[0].Str, a[1].Str)) },
			"HasSuffix":  func(a []Value) Value { return BoolVal(strings.HasSuffix(a[0].Str, a[1].Str)) },
			"ToUpper":    func(a []Value) Value { return StrVal(strings.ToUpper(a[0].Str)) },
			"ToLower":    func(a []Value) Value { return StrVal(strings.ToLower(a[0].Str)) },
			"TrimSpace":  func(a []Value) Value { return StrVal(strings.TrimSpace(a[0].Str)) },
			"TrimPrefix": func(a []Value) Value { return StrVal(strings.TrimPrefix(a[0].Str, a[1].Str)) },
			"TrimSuffix": func(a []Value) Value { return StrVal(strings.TrimSuffix(a[0].Str, a[1].Str)) },
			"ReplaceAll": func(a []Value) Value { return StrVal(strings.ReplaceAll(a[0].Str, a[1].Str, a[2].Str)) },
			"Replace":    func(a []Value) Value { return StrVal(strings.Replace(a[0].Str, a[1].Str, a[2].Str, int(a[3].Num))) },
			"Repeat":     func(a []Value) Value { return StrVal(strings.Repeat(a[0].Str, int(a[1].Num))) },
			"Count":      func(a []Value) Value { return IntVal(int64(strings.Count(a[0].Str, a[1].Str))) },
			"Index":      func(a []Value) Value { return IntVal(int64(strings.Index(a[0].Str, a[1].Str))) },
			"Split": func(a []Value) Value {
				parts := strings.Split(a[0].Str, a[1].Str)
				elems := make([]Value, len(parts))
				for i, p := range parts {
					elems[i] = StrVal(p)
				}
				return NewListVal(elems)
			},
			"Fields": func(a []Value) Value {
				parts := strings.Fields(a[0].Str)
				elems := make([]Value, len(parts))
				for i, p := range parts {
					elems[i] = StrVal(p)
				}
				return NewListVal(elems)
			},
			"Join": func(a []Value) Value {
				l := a[0].Deref().Obj.(*ListVal)
				parts := make([]string, len(l.Elems))
				for i, e := range l.Elems {
					parts[i] = e.Str
				}
				return StrVal(strings.Join(parts, a[1].Str))
			},
			"Cut": func(a []Value) Value {
				before, after, found := strings.Cut(a[0].Str, a[1].Str)
				return Value{Kind: ValTuple, Obj: &TupleVal{Elems: []Value{StrVal(before), StrVal(after), BoolVal(found)}}}
			},
		},
	}
}

func (r *HostPackageResolver) buildStrconvPackage() *HostPackage {
	pkg := newCheckerGoPkg("strconv", "strconv")

	pkg.Functions["Itoa"] = &checker.FunctionDef{
		Name:               "Itoa",
		Parameters:         []checker.Parameter{{Name: "i", Type: checker.Int}},
		ReturnType:         checker.Str,
		ForeignResultShape: checker.ForeignResultDirect,
	}
	pkg.Functions["Atoi"] = &checker.FunctionDef{
		Name:               "Atoi",
		Parameters:         []checker.Parameter{{Name: "s", Type: checker.Str}},
		ReturnType:         checker.MakeResult(checker.Int, checker.BuiltinError),
		ForeignResultShape: checker.ForeignResultValueError,
	}
	pkg.Functions["FormatBool"] = &checker.FunctionDef{
		Name:               "FormatBool",
		Parameters:         []checker.Parameter{{Name: "b", Type: checker.Bool}},
		ReturnType:         checker.Str,
		ForeignResultShape: checker.ForeignResultDirect,
	}
	pkg.Functions["ParseBool"] = &checker.FunctionDef{
		Name:               "ParseBool",
		Parameters:         []checker.Parameter{{Name: "str", Type: checker.Str}},
		ReturnType:         checker.MakeResult(checker.Bool, checker.BuiltinError),
		ForeignResultShape: checker.ForeignResultValueError,
	}
	pkg.Functions["FormatInt"] = &checker.FunctionDef{
		Name: "FormatInt",
		Parameters: []checker.Parameter{
			{Name: "i", Type: checker.Int},
			{Name: "base", Type: checker.Int},
		},
		ReturnType:         checker.Str,
		ForeignResultShape: checker.ForeignResultDirect,
	}
	pkg.Functions["ParseInt"] = &checker.FunctionDef{
		Name: "ParseInt",
		Parameters: []checker.Parameter{
			{Name: "s", Type: checker.Str},
			{Name: "base", Type: checker.Int},
			{Name: "bitSize", Type: checker.Int},
		},
		ReturnType:         checker.MakeResult(checker.Int, checker.BuiltinError),
		ForeignResultShape: checker.ForeignResultValueError,
	}
	pkg.Functions["FormatFloat"] = &checker.FunctionDef{
		Name: "FormatFloat",
		Parameters: []checker.Parameter{
			{Name: "f", Type: checker.Float64},
			{Name: "fmt", Type: checker.Byte},
			{Name: "prec", Type: checker.Int},
			{Name: "bitSize", Type: checker.Int},
		},
		ReturnType:         checker.Str,
		ForeignResultShape: checker.ForeignResultDirect,
	}
	pkg.Functions["ParseFloat"] = &checker.FunctionDef{
		Name: "ParseFloat",
		Parameters: []checker.Parameter{
			{Name: "s", Type: checker.Str},
			{Name: "bitSize", Type: checker.Int},
		},
		ReturnType:         checker.MakeResult(checker.Float64, checker.BuiltinError),
		ForeignResultShape: checker.ForeignResultValueError,
	}

	return &HostPackage{
		CheckerPkg: pkg,
		Funcs: map[string]HostFunc{
			"Itoa": func(a []Value) Value {
				return StrVal(strconv.Itoa(int(a[0].Num)))
			},
			"Atoi": func(a []Value) Value {
				v, err := strconv.Atoi(a[0].Str)
				if err != nil {
					return ErrVal(ErrorVal(err.Error()))
				}
				return OkVal(IntVal(int64(v)))
			},
			"FormatBool": func(a []Value) Value {
				return StrVal(strconv.FormatBool(a[0].Bool()))
			},
			"ParseBool": func(a []Value) Value {
				v, err := strconv.ParseBool(a[0].Str)
				if err != nil {
					return ErrVal(ErrorVal(err.Error()))
				}
				return OkVal(BoolVal(v))
			},
			"FormatInt": func(a []Value) Value {
				return StrVal(strconv.FormatInt(a[0].Num, int(a[1].Num)))
			},
			"ParseInt": func(a []Value) Value {
				v, err := strconv.ParseInt(a[0].Str, int(a[1].Num), int(a[2].Num))
				if err != nil {
					return ErrVal(ErrorVal(err.Error()))
				}
				return OkVal(IntVal(v))
			},
			"FormatFloat": func(a []Value) Value {
				return StrVal(strconv.FormatFloat(a[0].Float(), byte(a[1].Num), int(a[2].Num), int(a[3].Num)))
			},
			"ParseFloat": func(a []Value) Value {
				v, err := strconv.ParseFloat(a[0].Str, int(a[1].Num))
				if err != nil {
					return ErrVal(ErrorVal(err.Error()))
				}
				return OkVal(FloatVal(v))
			},
		},
	}
}

func buildJSONPackage() *HostPackage {
	pkg := newCheckerGoPkg("json", "json")
	pkg.Functions["encode"] = &checker.FunctionDef{Name: "encode", Parameters: []checker.Parameter{{Name: "value", Type: checker.Any}}, ReturnType: checker.Str}
	pkg.VirtualGenericFunctions = map[string]func(checker.Type) *checker.FunctionDef{
		"decode": func(t checker.Type) *checker.FunctionDef {
			return &checker.FunctionDef{Name: "decode", Parameters: []checker.Parameter{{Name: "s", Type: checker.Str}}, ReturnType: checker.MakeResult(t, checker.Str)}
		},
	}
	return &HostPackage{CheckerPkg: pkg}
}
