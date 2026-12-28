package checker

import (
	"go/token"
	"go/types"

	"github.com/akonwi/ard/compiler/cimport"
)

// goVisibleName is the Ard name of the Go name goName declared in pkg, and
// whether Ard sees it. In the packages Ard generates for C (ADR 0092), Go's
// C_x is Ard's x and other names are hidden; elsewhere Ard sees exported
// names as Go spells them.
func goVisibleName(pkg *types.Package, goName string) (string, bool) {
	if pkg != nil && cimport.IsGoPath(pkg.Path()) {
		return cimport.ArdName(goName)
	}
	return goName, token.IsExported(goName)
}

// goSymbolName is the Go name of the Ard name name declared in the Go
// package at path: the inverse of goVisibleName.
func goSymbolName(path string, name string) string {
	if cimport.IsGoPath(path) {
		return cimport.GoPrefix + name
	}
	return name
}

// ardTypeName is the Ard name of the Go type goName declared in the package
// at path, for messages.
func ardTypeName(path string, goName string) string {
	if cimport.IsGoPath(path) {
		if name, ok := cimport.ArdName(goName); ok {
			return name
		}
	}
	return goName
}

// CModulePath is the module with c::Pointer, c::string and the rest of
// Ard's side of C (ADR 0092). It is the ard/c Go package Ard generates.
const CModulePath = "ard/c"
