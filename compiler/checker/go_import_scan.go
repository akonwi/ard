package checker

import (
	"path/filepath"
	"sort"
	"strings"

	"github.com/akonwi/ard/compiler/parse"
	"github.com/akonwi/ard/compiler/platform"
)

// GoImportScanEntry pairs a parsed program with its canonical module path
// for CollectGoImportPaths.
type GoImportScanEntry struct {
	Program    *parse.Program
	ModulePath string
	// Selected reports that Program already holds only the declarations
	// for the target platform (ADR 0082).
	Selected bool
	// Platform overrides the resolver's platform for selecting the
	// declarations of every scanned module.
	Platform platform.Platform
}

// CollectGoImportPaths walks the Ard import graph reachable from the given
// entry programs and returns every `use go:` path, deduplicated and sorted.
// It parses reachable modules only for their import statements — no type
// checking — so a Go package resolver can be primed with the program's whole
// Go import set before any checking begins (ADR 0044).
//
// The scan is best-effort on invalid programs: imports that fail to resolve
// or parse are skipped here and reported properly by the checker at the
// importing `use` statement. For valid programs the scan is complete because
// `use go:` is the only mechanism that introduces a Go package path.
func CollectGoImportPaths(resolver *ModuleResolver, entries ...GoImportScanEntry) []string {
	return CollectForeignImports(resolver, entries...).Go
}

// ForeignImports are the foreign imports reachable from a program.
type ForeignImports struct {
	// Go holds every `use go:` path, sorted.
	Go []string
	// C holds every `use c:` import, with the C names the program uses
	// through it (ADR 0092).
	C []CImportUse
	// CExports are the functions the program exports to C, as its source
	// declares them, for the header C sources include.
	CExports []CExport
	// CRuntime reports that the program imports C or `ard/c`, and so needs
	// the ard/c Go package.
	CRuntime bool
}

// CImportUse is one `use c:` import of an Ard package, and the C names its
// modules use through it.
type CImportUse struct {
	PackageID string
	// Name is the name in `use c:<name>`.
	Name  string
	Names []string
}

// CollectForeignImports walks the Ard import graph as CollectGoImportPaths
// does, and also finds each `use c:` import and the C names used through it,
// which must be known before the Go packages for C can be generated.
func CollectForeignImports(resolver *ModuleResolver, entries ...GoImportScanEntry) ForeignImports {
	var result ForeignImports
	type cKey struct{ packageID, name string }
	cNames := map[cKey]map[string]bool{}
	goPaths := map[string]bool{}
	visited := map[string]bool{}
	queue := entries
	var target platform.Platform
	targetFor := func() platform.Platform {
		if target.IsZero() {
			for _, entry := range entries {
				if !entry.Platform.IsZero() {
					target = entry.Platform
					return target
				}
			}
			if resolver != nil {
				target = resolver.Platform()
			} else {
				target = platform.Detect("")
			}
		}
		return target
	}
	for len(queue) > 0 {
		entry := queue[0]
		queue = queue[1:]
		if entry.Program == nil {
			continue
		}
		program := entry.Program
		if !entry.Selected {
			// `use` lines for other platforms load no packages.
			program = SelectPlatform(program, targetFor())
		}
		var uses map[string]map[string]bool
		result.CExports = append(result.CExports, DeclaredExports(program)...)
		for _, imp := range program.Imports {
			if imp.Kind == parse.ImportKindGo {
				path := imp.Path
				if resolver != nil {
					canonicalPath, err := resolver.resolveGoImportPath(entry.ModulePath, path)
					if err != nil {
						continue
					}
					path = canonicalPath
				}
				goPaths[path] = true
				continue
			}
			if imp.Kind == parse.ImportKindC {
				result.CRuntime = true
				key := cKey{name: imp.Path}
				if resolver != nil {
					key.packageID = resolver.packageIDForModule(entry.ModulePath)
				}
				if cNames[key] == nil {
					cNames[key] = map[string]bool{}
				}
				if uses == nil {
					uses = parse.ImportUses(program)
				}
				for name := range uses[imp.Name] {
					if name != "" {
						cNames[key][name] = true
					}
				}
				continue
			}
			if imp.Path == CModulePath {
				result.CRuntime = true
			}
			if strings.HasPrefix(imp.Path, "ard/") || resolver == nil {
				continue
			}
			resolved, err := resolver.ResolveImport(entry.ModulePath, imp.Path)
			if err != nil {
				continue
			}
			filePath := filepath.Clean(resolved.FilePath)
			if visited[filePath] {
				continue
			}
			visited[filePath] = true
			program, err := resolver.LoadModuleFile(filePath)
			if err != nil {
				continue
			}
			queue = append(queue, GoImportScanEntry{Program: program, ModulePath: resolved.ModulePath})
		}
	}
	result.Go = make([]string, 0, len(goPaths))
	for path := range goPaths {
		result.Go = append(result.Go, path)
	}
	sort.Strings(result.Go)
	for key, names := range cNames {
		use := CImportUse{PackageID: key.packageID, Name: key.name}
		for name := range names {
			use.Names = append(use.Names, name)
		}
		sort.Strings(use.Names)
		result.C = append(result.C, use)
	}
	sort.Slice(result.CExports, func(i, j int) bool { return result.CExports[i].Name < result.CExports[j].Name })
	sort.Slice(result.C, func(i, j int) bool {
		if result.C[i].PackageID != result.C[j].PackageID {
			return result.C[i].PackageID < result.C[j].PackageID
		}
		return result.C[i].Name < result.C[j].Name
	})
	return result
}
