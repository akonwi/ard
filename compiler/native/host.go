package native

import (
	"fmt"
	"sort"
	"strings"

	"github.com/akonwi/ard/compiler/checker"
)

// HostResolver answers `use go:` imports for the native target.
//
// The native target has no Go toolchain, so Go packages cannot be imported.
// Until Ard has a library surface of its own, the target implements a small
// fixed set of functions under their Go names so that existing programs can
// print and parse without change. Every function listed here is implemented
// by the native runtime; nothing is resolved from Go.
type HostResolver struct {
	packages map[string]*checker.GoPackage
}

// NewHostResolver returns the resolver for the native target's built-in
// host packages.
func NewHostResolver() *HostResolver {
	r := &HostResolver{packages: map[string]*checker.GoPackage{}}
	r.packages["fmt"] = fmtPackage()
	r.packages["strconv"] = strconvPackage()
	r.packages["strings"] = stringsPackage()
	return r
}

// ResolveGoPackage implements checker.GoPackageResolver.
func (r *HostResolver) ResolveGoPackage(path string) (*checker.GoPackage, error) {
	pkg, ok := r.packages[path]
	if !ok {
		return nil, fmt.Errorf("Go package %q is not available on the native target (available: %s)", path, strings.Join(r.available(), ", "))
	}
	return pkg, nil
}

func (r *HostResolver) available() []string {
	names := make([]string, 0, len(r.packages))
	for name := range r.packages {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func newHostPackage(path string) *checker.GoPackage {
	return &checker.GoPackage{
		Path:                 path,
		TypesName:            path,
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

func hostFunc(pkg *checker.GoPackage, name string, ret checker.Type, shape checker.ForeignResultShape, params ...checker.Parameter) {
	pkg.Functions[name] = &checker.FunctionDef{
		Name:               name,
		Parameters:         params,
		ReturnType:         ret,
		ForeignResultShape: shape,
	}
}

func fmtPackage() *checker.GoPackage {
	pkg := newHostPackage("fmt")
	values := checker.Parameter{Name: "a", Type: checker.Any, Variadic: true}
	written := checker.MakeResult(checker.Int, checker.BuiltinError)
	hostFunc(pkg, "Println", written, checker.ForeignResultValueError, values)
	hostFunc(pkg, "Print", written, checker.ForeignResultValueError, values)
	hostFunc(pkg, "Sprint", checker.Str, checker.ForeignResultDirect, values)
	hostFunc(pkg, "Sprintln", checker.Str, checker.ForeignResultDirect, values)
	return pkg
}

func strconvPackage() *checker.GoPackage {
	pkg := newHostPackage("strconv")
	hostFunc(pkg, "Itoa", checker.Str, checker.ForeignResultDirect, checker.Parameter{Name: "i", Type: checker.Int})
	hostFunc(pkg, "Atoi", checker.MakeResult(checker.Int, checker.BuiltinError), checker.ForeignResultValueError, checker.Parameter{Name: "s", Type: checker.Str})
	return pkg
}

func stringsPackage() *checker.GoPackage {
	pkg := newHostPackage("strings")
	s := checker.Parameter{Name: "s", Type: checker.Str}
	hostFunc(pkg, "TrimSpace", checker.Str, checker.ForeignResultDirect, s)
	hostFunc(pkg, "Contains", checker.Bool, checker.ForeignResultDirect, s, checker.Parameter{Name: "substr", Type: checker.Str})
	hostFunc(pkg, "HasPrefix", checker.Bool, checker.ForeignResultDirect, s, checker.Parameter{Name: "prefix", Type: checker.Str})
	hostFunc(pkg, "HasSuffix", checker.Bool, checker.ForeignResultDirect, s, checker.Parameter{Name: "suffix", Type: checker.Str})
	return pkg
}

// runtimePackage declares what the target's own `ard/` modules are built
// on: the runtime functions that have no Ard source. Only those modules can
// import it, as `use ard/rt`; programs use the modules.
func runtimePackage() *checker.GoPackage {
	pkg := newHostPackage(runtimePackagePath)
	pkg.TypesName = "rt"
	hostFunc(pkg, "sleep", checker.Void, checker.ForeignResultDirect, checker.Parameter{Name: "nanoseconds", Type: checker.Int})
	hostFunc(pkg, "clock_monotonic", checker.Int, checker.ForeignResultDirect)
	hostFunc(pkg, "clock_wall", checker.Int, checker.ForeignResultDirect)
	return pkg
}

const runtimePackagePath = "ard/rt"
