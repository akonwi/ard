package checker

import (
	"sync"

	"github.com/akonwi/ard/compiler/parse"
)

// TargetModules holds the `ard/` modules a target implements itself: Ard
// source that sits on that target's runtime, such as `ard/time` on the
// native target. A module here takes the place of one of the same path in
// the shared standard library.
//
// A module is checked the first time a program imports it, with the options
// of that program, and every importer in the program gets the same Module.
// One TargetModules therefore serves one checked program.
//
// The parts of a module that cannot be written in Ard come from the target's
// runtime: a package of functions the target implements, which the modules
// import by its path (`use ard/rt`). Only these modules can import it. To a
// program it is an unknown module, so the runtime's functions are reached
// through the modules alone.
type TargetModules struct {
	sources map[string]string
	runtime *GoPackage

	mu     sync.Mutex
	loaded map[string]*targetModule
}

type targetModule struct {
	module      Module
	diagnostics []Diagnostic
}

// NewTargetModules returns the modules whose Ard source is given by import
// path, built on the given runtime package, which may be nil.
func NewTargetModules(sources map[string]string, runtime *GoPackage) *TargetModules {
	return &TargetModules{sources: sources, runtime: runtime, loaded: map[string]*targetModule{}}
}

// runtimeFor returns the target's runtime package if path names it and the
// importer is one of the target's own modules.
func (t *TargetModules) runtimeFor(path string, options CheckOptions) (*GoPackage, bool) {
	if t == nil || t.runtime == nil || !options.inTargetModule || path != t.runtime.Path {
		return nil, false
	}
	return t.runtime, true
}

// load returns the module at path, the diagnostics checking it produced, and
// whether the target has such a module at all.
func (t *TargetModules) load(path string, options CheckOptions) (Module, []Diagnostic, bool) {
	if t == nil {
		return nil, nil, false
	}
	source, ok := t.sources[path]
	if !ok {
		return nil, nil, false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if loaded := t.loaded[path]; loaded != nil {
		return loaded.module, loaded.diagnostics, true
	}
	loaded := &targetModule{}
	t.loaded[path] = loaded
	result := parse.Parse([]byte(source), path)
	if len(result.Errors) > 0 {
		for _, parseError := range result.Errors {
			loaded.diagnostics = append(loaded.diagnostics, NewDiagnostic(Error, parseError.Message, path, parseError.Location))
		}
		return nil, loaded.diagnostics, true
	}
	options.ModulePath = ""
	options.inTargetModule = true
	loaded.module, loaded.diagnostics = check(result.Program, nil, path, path, options)
	return loaded.module, loaded.diagnostics, true
}
