package native

import (
	"embed"
	"strings"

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
