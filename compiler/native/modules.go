package native

import (
	"embed"
	"slices"
	"strings"

	"github.com/akonwi/ard/compiler/air"
	"github.com/akonwi/ard/compiler/checker"
	"github.com/akonwi/ard/compiler/std_lib"
)

// The `ard/` modules the native target implements itself, in Ard, on top of
// the runtime functions that runtimePackage declares as `ard/rt`. Those in
// lib/owned are supplied only to a program that turns the collector off,
// where they take the place of shared modules that are not written to the
// ownership rules.
//
//go:embed lib/*.ard lib/owned/*.ard lib/crypto/*.ard lib/encoding/*.ard
var moduleFS embed.FS

// Modules returns the native target's own `ard/` modules for one checked
// program.
func Modules() *checker.TargetModules {
	sources := moduleSources("lib")
	for _, path := range sharedOwned {
		source, err := std_lib.Find(path)
		if err != nil {
			panic(err)
		}
		sources[path] = string(source)
	}
	return checker.NewTargetModules(sources, runtimePackage()).WithoutCollector(moduleSources("lib/owned"))
}

// sharedOwned are the modules of the standard library every target shares
// that are written to the ownership rules. The target takes them as its
// own, so that a program built without the collector frees what they own.
var sharedOwned = []string{"ard/sync", "ard/json", "ard/decode", "ard/regex", "ard/cli"}

// nested are the directories of lib whose modules are imported by the
// directory's name and their own: lib/crypto/sha2.ard is `ard/crypto/sha2`.
var nested = []string{"crypto", "encoding"}

// moduleSources returns the source of each module in a directory by its
// import path, with those of the directories under it that hold modules.
func moduleSources(dir string) map[string]string {
	sources := map[string]string{}
	read := func(dir, prefix string) {
		entries, err := moduleFS.ReadDir(dir)
		if err != nil {
			panic(err)
		}
		for _, entry := range entries {
			if entry.IsDir() {
				continue
			}
			data, err := moduleFS.ReadFile(dir + "/" + entry.Name())
			if err != nil {
				panic(err)
			}
			sources[prefix+strings.TrimSuffix(entry.Name(), ".ard")] = string(data)
		}
	}
	read(dir, "ard/")
	if dir == "lib" {
		for _, name := range nested {
			read(dir+"/"+name, "ard/"+name+"/")
		}
	}
	return sources
}

// FollowsOwnership reports whether a module of a program built without the
// collector is held to the ownership rules, and so frees what it owns. The
// program's own modules are, and so are the target's, which are written to
// the rules. The modules of the standard library that every target shares
// are not, unless the target supplies its own in their place.
func FollowsOwnership(module air.Module) bool {
	if !strings.HasPrefix(module.Path, "ard/") {
		return true
	}
	if slices.Contains(sharedOwned, module.Path) {
		return true
	}
	name := strings.TrimPrefix(module.Path, "ard/") + ".ard"
	for _, dir := range []string{"lib/", "lib/owned/"} {
		if _, err := moduleFS.Open(dir + name); err == nil {
			return true
		}
	}
	return false
}
