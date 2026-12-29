package native

// `use c:` on the native target (ADR 0136).
//
// The checker sees a C import as main's Go target does: as the Go package
// cimport.GenerateBinding writes for it, whose functions take and return
// the Ard types ADR 0092 maps C's to. On the Go target cgo reads the header
// and the go command type-checks that package. Here clang reads the header
// (cimport.ResolveClang), and go/types, linked into the compiler, checks the
// package in process. Nothing asks for the Go toolchain. The import "C" in
// the package is answered by a package holding the import's constants, so
// that each has its value; the rest of what the package says of C is in the
// bodies of its functions, which the checker never reads.
//
// The backend calls the C functions themselves, through a C file of its own
// for each import (cshim.go), and needs C's own view of them, which the
// resolver keeps: the CImports it returns.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"go/ast"
	"go/constant"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"github.com/akonwi/ard/compiler/checker"
	"github.com/akonwi/ard/compiler/cimport"
	"github.com/akonwi/ard/compiler/manifest"
	"github.com/akonwi/ard/compiler/platform"
)

// CImport is one `use c:` import, as the build needs it.
type CImport struct {
	// Name is the name in `use c:<name>`.
	Name string
	// Path is the import's Go package path, which is the namespace of its
	// names in AIR.
	Path string
	// Dir is a project C directory's absolute path, or empty for a library.
	Dir string
	// Includes are the lines that include its headers.
	Includes []string
	// CFlags are passed when its headers are read and its C is compiled,
	// and LDFlags when the program is linked.
	CFlags, LDFlags []string
	// Sources are the C files of a project directory, by absolute path.
	Sources []string
	// Decls are C's declarations of the names the program uses.
	Decls *cimport.ClangDecls

	pkg *types.Package
}

// CImports are the C imports of a program, by their Go package path.
type CImports struct {
	byPath map[string]*CImport
	// ExportHeader is ard_export.h, which a project directory's C may
	// include.
	ExportHeader []byte
}

// Lookup is the import whose Go package path is path.
func (c *CImports) Lookup(path string) *CImport {
	if c == nil {
		return nil
	}
	return c.byPath[path]
}

// All are the imports, in path order.
func (c *CImports) All() []*CImport {
	if c == nil {
		return nil
	}
	paths := make([]string, 0, len(c.byPath))
	for path := range c.byPath {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	out := make([]*CImport, len(paths))
	for i, path := range paths {
		out[i] = c.byPath[path]
	}
	return out
}

// cResolver resolves a program's C imports.
type cResolver struct {
	target platform.Platform
	// cc is the compiler the program is built with, which reads its
	// headers when it is clang.
	cc     string
	ccArgs []string
	mr     *checker.ModuleResolver
	uses   map[cKey]map[string]bool
	export []checker.CExport

	fset     *token.FileSet
	packages map[string]*types.Package
	results  map[cKey]cResult
	imports  *CImports
}

type cKey struct{ packageID, name string }

type cResult struct {
	path        string
	unsupported map[string]string
	err         error
}

func newCResolver(target platform.Platform) *cResolver {
	return &cResolver{
		target:   target,
		uses:     map[cKey]map[string]bool{},
		fset:     token.NewFileSet(),
		packages: map[string]*types.Package{},
		results:  map[cKey]cResult{},
		imports:  &CImports{byPath: map[string]*CImport{}},
	}
}

// prime records the C names the program uses through each import. Every
// module's check primes it; the root's comes first and names them all.
func (r *cResolver) prime(mr *checker.ModuleResolver, imports checker.ForeignImports) {
	if r.mr == nil {
		r.mr = mr
	}
	if r.export == nil {
		r.export = imports.CExports
		r.imports.ExportHeader = checker.ExportHeader(imports.CExports)
	}
	for _, use := range imports.C {
		key := cKey{use.PackageID, use.Name}
		if r.uses[key] == nil {
			r.uses[key] = map[string]bool{}
		}
		added := false
		for _, name := range use.Names {
			if !r.uses[key][name] {
				r.uses[key][name] = true
				added = true
			}
		}
		// An import read for fewer names, as for another test file, is
		// read again for all of them.
		if result, ok := r.results[key]; ok && added {
			delete(r.results, key)
			delete(r.packages, result.path)
			delete(r.imports.byPath, result.path)
		}
	}
}

// Import answers go/types for the packages the C imports' Go packages
// import.
func (r *cResolver) Import(path string) (*types.Package, error) {
	switch path {
	case "unsafe":
		return types.Unsafe, nil
	case "sync":
		return r.check("sync", syncDeclarations, nil)
	case cimport.RuntimeModulePath:
		return r.runtime()
	}
	if pkg := r.packages[path]; pkg != nil {
		return pkg, nil
	}
	return nil, fmt.Errorf("no package %s", path)
}

// syncDeclarations declare what ard/c's Go source uses of sync, for
// go/types. Their bodies are never compiled.
const syncDeclarations = `package sync

type Mutex struct{}

func (*Mutex) Lock()   {}
func (*Mutex) Unlock() {}

type Map struct{}

func (*Map) Store(key, value any)                       {}
func (*Map) Load(key any) (any, bool)                   { return nil, false }
func (*Map) LoadAndDelete(key any) (any, bool)          { return nil, false }
`

func (r *cResolver) runtime() (*types.Package, error) {
	return r.check(cimport.RuntimeModulePath, string(cimport.RuntimeSource()), nil)
}

// check type-checks one Go file as the package at path. Its import "C" is
// answered by cPackage, or by an empty package. What is wrong in the file
// is in the bodies and layout checks that use C's own types, which the
// checker does not read, so it is not reported.
func (r *cResolver) check(path, source string, cPackage *types.Package) (*types.Package, error) {
	if pkg := r.packages[path]; pkg != nil {
		return pkg, nil
	}
	file, err := parser.ParseFile(r.fset, filepath.Base(path)+".go", source, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	if cPackage == nil {
		cPackage = types.NewPackage("C", "C")
		cPackage.MarkComplete()
	}
	conf := types.Config{
		Importer: importerFunc(func(imported string) (*types.Package, error) {
			if imported == "C" {
				return cPackage, nil
			}
			return r.Import(imported)
		}),
		Error: func(error) {},
	}
	pkg, _ := conf.Check(path, r.fset, []*ast.File{file}, nil)
	if pkg == nil {
		return nil, fmt.Errorf("type-check the Go package for %s", path)
	}
	r.packages[path] = pkg
	return pkg, nil
}

type importerFunc func(string) (*types.Package, error)

func (f importerFunc) Import(path string) (*types.Package, error) { return f(path) }

// cConstants is the package import "C" names for a binding: the import's
// constants, untyped, as cgo declares C's macros and enumerators.
func cConstants(decls *cimport.Decls) *types.Package {
	pkg := types.NewPackage("C", "C")
	for name, c := range decls.Constants {
		var t types.Type
		switch c.Value.Kind() {
		case constant.Int:
			t = types.Typ[types.UntypedInt]
		case constant.Float:
			t = types.Typ[types.UntypedFloat]
		case constant.String:
			t = types.Typ[types.UntypedString]
		default:
			continue
		}
		pkg.Scope().Insert(types.NewConst(token.NoPos, pkg, name, t, c.Value))
	}
	pkg.MarkComplete()
	return pkg
}

// resolveGoPackage is the checker's view of a C import's package, or of
// ard/c's.
func (r *cResolver) resolveGoPackage(path string) (*checker.GoPackage, error) {
	pkg, err := r.Import(path)
	if err != nil {
		return nil, err
	}
	return checker.GoPackageFromTypes(path, pkg), nil
}

func (r *cResolver) resolveCImport(packageID, name string) (string, map[string]string, error) {
	key := cKey{packageID, name}
	result, ok := r.results[key]
	if !ok {
		result = r.prepare(key)
		r.results[key] = result
	}
	return result.path, result.unsupported, result.err
}

// prepare reads the headers of one import for the names the program uses,
// and checks the Go package written for them.
func (r *cResolver) prepare(key cKey) cResult {
	fail := func(err error) cResult { return cResult{err: err} }
	if _, err := r.runtime(); err != nil {
		return fail(err)
	}
	root, err := r.packageRoot(key.packageID)
	if err != nil {
		return fail(err)
	}
	var configs map[string]manifest.CConfig
	document, err := manifest.ParseFile(filepath.Join(root, "ard.toml"))
	if err != nil && !os.IsNotExist(err) {
		return fail(fmt.Errorf("read the C tables of %s: %w", filepath.Join(root, "ard.toml"), err))
	}
	if document != nil {
		configs = document.C
	}
	config, declared := configs[key.name]
	imp := cimport.Import{Name: key.name, Config: config}
	if manifest.IsCDirectory(key.name) {
		if !strings.HasPrefix(key.name, "ffi/") {
			return fail(fmt.Errorf("a project C directory must be under ffi/"))
		}
		imp.Dir = filepath.Join(root, filepath.FromSlash(key.name))
		if info, err := os.Stat(imp.Dir); err != nil || !info.IsDir() {
			return fail(fmt.Errorf("no C directory %s in %s", key.name, root))
		}
	} else if !declared {
		return fail(fmt.Errorf("C library %s is not declared; add a [c.%s] table to ard.toml", key.name, key.name))
	}
	built := &CImport{Name: key.name, Dir: imp.Dir}
	if built.Includes, err = cimport.Includes(imp); err != nil {
		return fail(err)
	}
	built.CFlags, built.LDFlags = cimport.Flags(config, r.target)
	if imp.Dir != "" {
		built.CFlags = append(built.CFlags, "-I"+imp.Dir)
		if built.Sources, err = cSources(imp.Dir, key.name); err != nil {
			return fail(err)
		}
	}
	if config.PkgConfig != "" {
		cflags, ldflags, err := r.pkgConfig(config.PkgConfig)
		if err != nil {
			return fail(err)
		}
		built.CFlags = append(built.CFlags, cflags...)
		built.LDFlags = append(built.LDFlags, ldflags...)
	}
	compiler, err := r.headerReader()
	if err != nil {
		return fail(err)
	}
	names := make([]string, 0, len(r.uses[key]))
	for name := range r.uses[key] {
		names = append(names, name)
	}
	sort.Strings(names)
	decls, err := cimport.ResolveClang(context.Background(), cimport.ClangRequest{
		Compiler: compiler,
		CFlags:   built.CFlags,
		Includes: built.Includes,
		Files:    map[string][]byte{checker.ExportHeaderName: r.imports.ExportHeader},
		Names:    names,
	})
	if err != nil {
		return fail(err)
	}
	built.Decls = decls
	pkgName := cimport.PackageName(key.name)
	binding, err := cimport.GenerateBinding(pkgName, "", decls.Decls)
	if err != nil {
		return fail(err)
	}
	sum := sha256.Sum256([]byte(key.packageID))
	built.Path = cimport.ModuleHost + "/p" + hex.EncodeToString(sum[:])[:12] + "/" + key.name
	if built.pkg, err = r.check(built.Path, string(binding.Source), cConstants(decls.Decls)); err != nil {
		return fail(err)
	}
	r.imports.byPath[built.Path] = built
	return cResult{path: built.Path, unsupported: binding.Unsupported}
}

func (r *cResolver) packageRoot(packageID string) (string, error) {
	if r.mr == nil {
		return "", fmt.Errorf("C imports need an Ard project")
	}
	project := r.mr.GetProjectInfo()
	if project == nil {
		return "", fmt.Errorf("C imports need an Ard project")
	}
	if info, ok := project.Packages[packageID]; ok && info.RootPath != "" {
		return info.RootPath, nil
	}
	if project.RootPath == "" {
		return "", fmt.Errorf("C imports need an Ard project")
	}
	return project.RootPath, nil
}

// cSources are the C files of a project directory. What the native target
// does not build yet is refused by name.
func cSources(dir, name string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var sources []string
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		switch filepath.Ext(entry.Name()) {
		case ".c":
			sources = append(sources, filepath.Join(dir, entry.Name()))
		case ".cc", ".cpp", ".cxx", ".m", ".mm", ".s", ".S":
			return nil, fmt.Errorf("the native target builds only C sources so far, not %s/%s", name, entry.Name())
		}
	}
	return sources, nil
}

// pkgConfig asks pkg-config for a library's flags. Its answer is for the
// system doing the build, so a build for another system is refused.
func (r *cResolver) pkgConfig(name string) ([]string, []string, error) {
	if (BuildOptions{Target: r.target}).cross() {
		return nil, nil, fmt.Errorf("pkg_config gives the flags of %s for the system doing the build, not %s; name them in cflags and ldflags for that platform instead", name, r.target)
	}
	run := func(arg string) ([]string, error) {
		out, err := exec.Command("pkg-config", arg, name).Output()
		if err != nil {
			var exit *exec.ExitError
			if errors.As(err, &exit) {
				return nil, fmt.Errorf("pkg-config %s %s: %s", arg, name, strings.TrimSpace(string(exit.Stderr)))
			}
			return nil, fmt.Errorf("pkg_config needs pkg-config: %w", err)
		}
		return strings.Fields(string(out)), nil
	}
	cflags, err := run("--cflags")
	if err != nil {
		return nil, nil, err
	}
	ldflags, err := run("--libs")
	return cflags, ldflags, err
}

// errNoHeaderReader is the failure of a machine with no compiler that can
// read a header.
var errNoHeaderReader = errors.New("reading the headers of a C import needs clang or zig, and neither was found: install clang, or zig, or set CC to a clang")

// headerReader is the command that reads headers for the target: the
// compiler the program is built with when it is clang or zig, and otherwise,
// for a build for this system, clang or zig from the PATH.
func (r *cResolver) headerReader() ([]string, error) {
	options := BuildOptions{Target: r.target, CC: r.cc}
	cc, prefix, err := options.toolchain()
	if err != nil {
		return nil, err
	}
	if filepath.Base(cc) == "zig" || isClang(cc) {
		return append([]string{cc}, prefix...), nil
	}
	if options.cross() {
		return nil, errNoHeaderReader
	}
	if clang, err := exec.LookPath("clang"); err == nil {
		return []string{clang}, nil
	}
	if zig, err := exec.LookPath("zig"); err == nil {
		return []string{zig, "cc"}, nil
	}
	return nil, errNoHeaderReader
}

func isClang(cc string) bool {
	if _, err := exec.LookPath(cc); err != nil {
		return false
	}
	return strings.Contains(compilerIdentity(cc), "clang")
}
