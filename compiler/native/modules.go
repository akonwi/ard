package native

import (
	"embed"
	"strings"

	"github.com/akonwi/ard/compiler/air"
	"github.com/akonwi/ard/compiler/checker"
)

// The `ard/` modules the native target implements itself, in Ard, on top of
// the runtime functions that runtimePackage declares as `ard/rt`.
//
//go:embed lib/*.ard
var moduleFS embed.FS

// Modules returns the native target's own `ard/` modules for one checked
// program.
func Modules() *checker.TargetModules {
	sources := map[string]string{}
	entries, err := moduleFS.ReadDir("lib")
	if err != nil {
		panic(err)
	}
	for _, entry := range entries {
		data, err := moduleFS.ReadFile("lib/" + entry.Name())
		if err != nil {
			panic(err)
		}
		sources["ard/"+strings.TrimSuffix(entry.Name(), ".ard")] = string(data)
	}
	return checker.NewTargetModules(sources, runtimePackage())
}

// FollowsOwnership reports whether a module of a program built without the
// collector is held to the ownership rules, and so frees what it owns. The
// program's own modules are, and so are the target's, which are written to
// the rules because they run either way. The modules of the standard
// library that every target shares are not.
func FollowsOwnership(module air.Module) bool {
	if !strings.HasPrefix(module.Path, "ard/") {
		return true
	}
	_, err := moduleFS.Open("lib/" + strings.TrimPrefix(module.Path, "ard/") + ".ard")
	return err == nil
}
