package checker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/akonwi/ard/compiler/cimport"
	"github.com/akonwi/ard/compiler/manifest"
	"github.com/akonwi/ard/compiler/parse"
	"github.com/akonwi/ard/compiler/platform"
)

// CImportResolver resolves `use c:` imports to the Go packages generated for
// them (ADR 0092).
type CImportResolver interface {
	// ResolveCImport is the Go import path of the package generated for the
	// C import name of the Ard package packageID, and the C names it could
	// not bind, with why.
	ResolveCImport(packageID string, name string) (path string, unsupported map[string]string, err error)
}

type cImportKey struct {
	packageID string
	name      string
}

type cImportResult struct {
	path        string
	unsupported map[string]string
	// naming says why the import's structs are named by their tags.
	naming string
	err    error
}

// CImportNamingProblems is implemented by a CImportResolver that may fail
// to read the typedefs that name an import's structs (ADR 0135).
type CImportNamingProblems interface {
	// CImportNamingProblem says why the C import name of the Ard package
	// packageID names its structs by their tags, or is "".
	CImportNamingProblem(packageID string, name string) string
}

// CImportNamingProblem implements CImportNamingProblems.
func (r *GoPackagesResolver) CImportNamingProblem(packageID string, name string) string {
	return r.cImports[cImportKey{packageID: packageID, name: name}].naming
}

// PrimeImports generates a Go package for each C import, then loads every Go
// package the program imports, as Prime does, with those for C among them.
func (r *GoPackagesResolver) PrimeImports(mr *ModuleResolver, imports ForeignImports) error {
	paths := append([]string(nil), imports.Go...)
	if !r.primed && (imports.CRuntime || len(imports.C) > 0) {
		paths = append(paths, r.prepareC(mr, imports.C, imports.CExports)...)
	}
	return r.Prime(paths)
}

// ResolveCImport implements CImportResolver.
func (r *GoPackagesResolver) ResolveCImport(packageID string, name string) (string, map[string]string, error) {
	result, ok := r.cImports[cImportKey{packageID: packageID, name: name}]
	if !ok {
		return "", nil, fmt.Errorf("internal compiler bug: C import %q was not collected by the import pre-scan; please report this", name)
	}
	return result.path, result.unsupported, result.err
}

// CModuleRoots maps the Go modules generated for C imports to their
// directories, for the build to use the same packages the checker did.
func (r *GoPackagesResolver) CModuleRoots() map[string]string {
	return r.cModuleRoots
}

// prepareC writes the ard/c Go module and a Go module for each C import,
// adds them to the modules packages are resolved with, and returns their
// import paths.
func (r *GoPackagesResolver) prepareC(mr *ModuleResolver, uses []CImportUse, exports []CExport) []string {
	r.cImports = map[cImportKey]cImportResult{}
	r.cModuleRoots = map[string]string{}
	fail := func(err error) []string {
		for _, use := range uses {
			r.cImports[cImportKey{packageID: use.PackageID, name: use.Name}] = cImportResult{err: err}
		}
		return nil
	}
	cacheRoot := filepath.Join(ArdCacheDir(), "c")
	runtimeDir, err := writeCModule(cacheRoot, map[string][]byte{
		"go.mod": []byte("module " + cimport.RuntimeModulePath + "\n\ngo 1.27\n"),
		"c.go":   cimport.RuntimeSource(),
	})
	if err != nil {
		return fail(fmt.Errorf("write the ard/c Go package: %w", err))
	}
	r.addCModuleRoot(cimport.RuntimeModulePath, runtimeDir)
	paths := []string{cimport.RuntimeModulePath}

	target := r.Platform
	if target.IsZero() {
		target = platform.Detect(r.ProjectRoot)
	}
	env := r.cToolchainEnv(os.Environ())
	if r.missingCompiler != nil {
		err := fmt.Errorf("C imports need a C compiler: %w", r.missingCompiler)
		if hint := r.missingCompiler.Hint(); hint != "" {
			err = fmt.Errorf("%w; %s", err, hint)
		}
		fail(err)
		return paths
	}
	configs := map[string]map[string]manifest.CConfig{}
	header := exportHeader(exports)
	for _, use := range uses {
		key := cImportKey{packageID: use.PackageID, name: use.Name}
		result := r.prepareCImport(mr, use, target, env, cacheRoot, configs, header)
		r.cImports[key] = result
		if result.err == nil {
			paths = append(paths, result.path)
		}
	}
	if mr != nil && mr.project != nil {
		mr.project.CModuleRoots = r.cModuleRoots
	}
	return paths
}

func (r *GoPackagesResolver) addCModuleRoot(modulePath, dir string) {
	if r.DependencyModuleRoots == nil {
		r.DependencyModuleRoots = map[string]string{}
	}
	r.DependencyModuleRoots[modulePath] = dir
	r.cModuleRoots[modulePath] = dir
}

func (r *GoPackagesResolver) prepareCImport(mr *ModuleResolver, use CImportUse, target platform.Platform, env []string, cacheRoot string, configs map[string]map[string]manifest.CConfig, header []byte) cImportResult {
	fail := func(err error) cImportResult { return cImportResult{err: err} }
	if mr == nil || mr.project == nil {
		return fail(fmt.Errorf("C imports need an Ard project"))
	}
	pkg := mr.packageInfo(use.PackageID)
	packageConfigs, ok := configs[use.PackageID]
	if !ok {
		document, err := manifest.ParseFile(filepath.Join(pkg.RootPath, "ard.toml"))
		if err != nil && !os.IsNotExist(err) {
			return fail(fmt.Errorf("read the C tables of %s: %w", filepath.Join(pkg.RootPath, "ard.toml"), err))
		}
		if document != nil {
			packageConfigs = document.C
		}
		configs[use.PackageID] = packageConfigs
	}
	imp := cimport.Import{Name: use.Name, Config: packageConfigs[use.Name]}
	if strings.Contains(use.Name, "/") {
		if !strings.HasPrefix(use.Name, "ffi/") {
			return fail(fmt.Errorf("a project C directory must be under ffi/"))
		}
		imp.Dir = filepath.Join(pkg.RootPath, filepath.FromSlash(use.Name))
		if info, err := os.Stat(imp.Dir); err != nil || !info.IsDir() {
			return fail(fmt.Errorf("no C directory %s in %s", use.Name, pkg.RootPath))
		}
	} else if _, declared := packageConfigs[use.Name]; !declared {
		return fail(fmt.Errorf("C library %s is not declared; add a [c.%s] table to ard.toml", use.Name, use.Name))
	}
	preamble, err := cimport.Preamble(imp, target)
	if err != nil {
		return fail(err)
	}
	// The headers of a project directory, and ard_export.h, which they may
	// include, are beside the preamble for the probe as for the build.
	var staged map[string][]byte
	if imp.Dir != "" {
		staged = map[string][]byte{}
		if err := addCSources(staged, imp.Dir, cHeaderExtensions); err != nil {
			return fail(err)
		}
		staged[ExportHeaderName] = header
	}
	decls, err := cimport.Resolve(context.Background(), cimport.Request{Preamble: preamble, Files: staged, Names: use.Names, Env: env, Import: imp, Target: target})
	if err != nil {
		return fail(err)
	}
	pkgName := cimport.PackageName(use.Name)
	binding, err := cimport.GenerateBinding(pkgName, preamble, decls)
	if err != nil {
		return fail(err)
	}
	path := cimport.ModuleHost + "/p" + cacheSourceHash(use.PackageID)[:12] + "/" + use.Name
	files := map[string][]byte{
		"go.mod":        []byte("module " + path + "\n\ngo 1.27\n\nrequire " + cimport.RuntimeModulePath + " " + DependencyGoModuleVersion(cimport.RuntimeModulePath) + "\n"),
		pkgName + ".go": binding.Source,
	}
	if imp.Dir != "" {
		if err := addCSources(files, imp.Dir, cSourceExtensions); err != nil {
			return fail(err)
		}
		inputs, err := cInputsHash(imp.Dir)
		if err != nil {
			return fail(err)
		}
		// The go command keys its build cache on the package's own files,
		// not headers it includes from elsewhere, such as subdirectories.
		files["ard_inputs.go"] = []byte("// Code generated by ard. DO NOT EDIT.\n\n// C inputs " + inputs + "\n\npackage " + pkgName + "\n")
		files[ExportHeaderName] = header
	}
	dir, err := writeCModule(cacheRoot, files)
	if err != nil {
		return fail(fmt.Errorf("write the Go package for C import %s: %w", use.Name, err))
	}
	r.addCModuleRoot(path, dir)
	return cImportResult{path: path, unsupported: binding.Unsupported, naming: binding.NamingProblem}
}

// cSourceExtensions are the files of a project C directory cgo compiles, or
// that they include; cHeaderExtensions are the headers alone.
var (
	cSourceExtensions = map[string]bool{
		".c": true, ".cc": true, ".cpp": true, ".cxx": true, ".m": true, ".s": true, ".S": true,
		".h": true, ".hh": true, ".hpp": true, ".hxx": true,
	}
	cHeaderExtensions = map[string]bool{".h": true, ".hh": true, ".hpp": true, ".hxx": true}
)

// addCSources adds the files directly in dir with the given extensions,
// which cgo compiles into the generated package, or includes, as it does
// the files beside a Go package.
func addCSources(files map[string][]byte, dir string, extensions map[string]bool) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.IsDir() || !extensions[filepath.Ext(entry.Name())] {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			return err
		}
		files[entry.Name()] = data
	}
	return nil
}

// cInputsHash hashes every C file under dir, at any depth.
func cInputsHash(dir string) (string, error) {
	hash := sha256.New()
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() || !cSourceExtensions[filepath.Ext(path)] {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, path)
		fmt.Fprintf(hash, "%s\x00%d\x00", filepath.ToSlash(rel), len(data))
		hash.Write(data)
		return nil
	})
	return hex.EncodeToString(hash.Sum(nil)), err
}

// writeCModule writes a generated Go module to a directory under root named
// by its content, so a module is never changed once written and a check and
// a build that generate the same module share it. It returns the directory.
func writeCModule(root string, files map[string][]byte) (string, error) {
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	hash := sha256.New()
	for _, name := range names {
		fmt.Fprintf(hash, "%s\x00%d\x00", name, len(files[name]))
		hash.Write(files[name])
	}
	dir := filepath.Join(root, hex.EncodeToString(hash.Sum(nil))[:24])
	if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
		return dir, nil
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		return "", err
	}
	temp, err := os.MkdirTemp(root, ".tmp-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(temp)
	// go.mod last, since its presence marks a complete module.
	for _, name := range names {
		if name == "go.mod" {
			continue
		}
		if err := os.WriteFile(filepath.Join(temp, name), files[name], 0o644); err != nil {
			return "", err
		}
	}
	if err := os.WriteFile(filepath.Join(temp, "go.mod"), files["go.mod"], 0o644); err != nil {
		return "", err
	}
	if err := os.Rename(temp, dir); err != nil {
		// Another process wrote the same module first.
		if _, statErr := os.Stat(filepath.Join(dir, "go.mod")); statErr == nil {
			return dir, nil
		}
		return "", err
	}
	return dir, nil
}

// resolveCImport is the Go package for a `use c:` import, or for `use
// ard/c`, with the C names it could not bind marked unsupported.
func (c *Checker) resolveCImport(imp parse.Import) *GoPackage {
	root, projectRoot := "", ""
	if c.moduleResolver != nil && c.moduleResolver.project != nil {
		root = c.moduleResolver.packageInfo(c.moduleResolver.packageIDForModule(c.modulePath)).RootPath
		projectRoot = c.moduleResolver.project.RootPath
	}
	fail := func(err error) *GoPackage {
		c.addDiagnostic(cImportResolutionDiagnostic{Path: imp.Path, Cause: cImportFailure(err, imp.Path, root, projectRoot), Span: c.sourceSpan(imp.PathLocation)}.build())
		return nil
	}
	if c.options.GoResolver == nil {
		return fail(fmt.Errorf("C imports need a Go package resolver"))
	}
	if imp.Path == CModulePath {
		pkg, err := c.options.GoResolver.ResolveGoPackage(cimport.RuntimeModulePath)
		if err != nil {
			return fail(err)
		}
		return pkg
	}
	resolver, ok := c.options.GoResolver.(CImportResolver)
	if !ok {
		return fail(fmt.Errorf("C imports are not supported here"))
	}
	packageID := ""
	if c.moduleResolver != nil {
		packageID = c.moduleResolver.packageIDForModule(c.modulePath)
	}
	path, unsupported, err := resolver.ResolveCImport(packageID, imp.Path)
	if err != nil {
		return fail(err)
	}
	if naming, ok := resolver.(CImportNamingProblems); ok {
		if problem := naming.CImportNamingProblem(packageID, imp.Path); problem != "" {
			c.addDiagnostic(cImportNamingDiagnostic{Path: imp.Path, Problem: problem, Span: c.sourceSpan(imp.PathLocation)}.build())
		}
	}
	pkg, err := c.options.GoResolver.ResolveGoPackage(path)
	if err != nil {
		if c.moduleResolver == nil || c.moduleResolver.project == nil {
			return fail(err)
		}
		root := c.moduleResolver.packageInfo(packageID).RootPath
		explained, unexported := exportsOutsideProgram(err.Error(), root, imp.Path, c.sourceSpan(imp.PathLocation))
		if len(explained) == 0 {
			return fail(err)
		}
		for _, diagnostic := range explained {
			c.addDiagnostic(diagnostic)
		}
		if len(unexported) > 0 {
			return fail(err)
		}
		return nil
	}
	for name, why := range unsupported {
		if pkg.Functions[name] != nil || pkg.Types[name] != nil || pkg.Constants[name] != nil {
			continue
		}
		pkg.UnsupportedFunctions[name] = why
		pkg.UnsupportedTypes[name] = why
		pkg.UnsupportedConstants[name] = why
		pkg.UnsupportedVariables[name] = why
	}
	return pkg
}

// ExportHeaderName is the header that declares the program's exported
// functions to a project C directory's sources (ADR 0092).
const ExportHeaderName = "ard_export.h"

// exportHeader declares exports to C.
func exportHeader(exports []CExport) []byte {
	var b strings.Builder
	b.WriteString("// Code generated by ard. DO NOT EDIT.\n//\n// The Ard functions this program exports to C (ADR 0092).\n\n")
	b.WriteString("#ifndef ARD_EXPORT_H\n#define ARD_EXPORT_H\n\n#include <stdbool.h>\n#include <stddef.h>\n#include <stdint.h>\n\n")
	// C++ and Objective-C++ sources call the exports by their C names.
	b.WriteString("#ifdef __cplusplus\nextern \"C\" {\n#endif\n\n")
	seen := map[string]bool{}
	for _, export := range exports {
		if seen[export.Name] {
			continue
		}
		seen[export.Name] = true
		b.WriteString(export.Declaration() + "\n")
	}
	b.WriteString("\n#ifdef __cplusplus\n}\n#endif\n\n#endif\n")
	return []byte(b.String())
}
