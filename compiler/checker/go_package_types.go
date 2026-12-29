package checker

import "go/types"

// GoPackageFromTypes is the checker's view of a type-checked Go package, as
// the go/packages resolver gives it. A resolver that type-checks the Go
// packages generated for C imports itself, as the native target does with
// no Go toolchain (ADR 0136), uses it so that the checker sees what it would
// see through go/packages.
func GoPackageFromTypes(path string, pkg *types.Package) *GoPackage {
	return goPackageFromTypesPackage(path, pkg)
}

// ForeignImportPrimer is a GoPackageResolver, other than the go/packages
// one, that wants the program's foreign imports before checking begins, as
// the go/packages resolver gets them: a resolver for C imports must know
// the C names the program uses before it can read a header for them.
type ForeignImportPrimer interface {
	PrimeForeignImports(mr *ModuleResolver, imports ForeignImports) error
}

// ExportHeader is ard_export.h for exports, as the go/packages resolver
// writes it beside a project C directory's sources.
func ExportHeader(exports []CExport) []byte { return exportHeader(exports) }
