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
//
// A target may supply some modules only to a program that turns the
// collector off, where every value has one owner (ADR 0095): a module that
// every target shares and that is not written to that rule is replaced, for
// such a program alone, by one that is.
type TargetModules struct {
	sources map[string]string
	owned   map[string]string
	runtime *GoPackage

	mu     sync.Mutex
	loaded map[string]*targetModule
}

type targetModule struct {
	module      Module
	diagnostics []Diagnostic
	// loading is set while the module is being checked.
	loading bool
}

// NewTargetModules returns the modules whose Ard source is given by import
// path, built on the given runtime package, which may be nil.
func NewTargetModules(sources map[string]string, runtime *GoPackage) *TargetModules {
	return &TargetModules{sources: sources, runtime: runtime, loaded: map[string]*targetModule{}}
}

// WithoutCollector adds the modules that are supplied only to a program that
// turns the collector off. One of them takes the place of any other module
// of the same path in such a program.
func (t *TargetModules) WithoutCollector(sources map[string]string) *TargetModules {
	t.owned = sources
	return t
}

// runtimeFor returns the target's runtime package if path names it and the
// importer is one of the target's own modules.
func (t *TargetModules) runtimeFor(path string, options CheckOptions) (*GoPackage, bool) {
	if t == nil || t.runtime == nil || !options.inTargetModule || path != t.runtime.Path {
		return nil, false
	}
	return t.runtime, true
}

// targetModuleOptions are the options one of the target's modules is checked
// with when c imports it: c's own, with the platform c was told to work for.
// Such a module has no project to learn the platform from, and would ask the
// go tool for it.
func (c *Checker) targetModuleOptions() CheckOptions {
	options := c.options
	options.Platform = c.namedPlatform()
	return options
}

// load returns the module at path, the diagnostics checking it produced, and
// whether the target has such a module at all for a program that does or
// does not give every value one owner.
func (t *TargetModules) load(path string, options CheckOptions, singleOwner bool) (Module, []Diagnostic, bool) {
	if t == nil {
		return nil, nil, false
	}
	source, ok := t.owned[path]
	if !ok || !singleOwner {
		source, ok = t.sources[path]
	}
	if !ok {
		return nil, nil, false
	}
	t.mu.Lock()
	loaded := t.loaded[path]
	if loaded == nil {
		loaded = &targetModule{loading: true}
		t.loaded[path] = loaded
		t.mu.Unlock()
	} else {
		defer t.mu.Unlock()
		if loaded.loading {
			// The module is being checked further up, and got here through
			// what it imports.
			message := "the target's module " + path + " imports itself through another"
			return nil, []Diagnostic{NewDiagnostic(Error, message, path, parse.Location{})}, true
		}
		return loaded.module, loaded.diagnostics, true
	}

	// The lock is not held while the module is checked: a module of the
	// target may import another, which is loaded through here in turn.
	var module Module
	var diagnostics []Diagnostic
	result := parse.Parse([]byte(source), path)
	if len(result.Errors) > 0 {
		for _, parseError := range result.Errors {
			diagnostics = append(diagnostics, NewDiagnostic(Error, parseError.Message, path, parseError.Location))
		}
	} else {
		options.ModulePath = ""
		options.inTargetModule = true
		// The module has no project of its own to say so.
		options.SingleOwnerValues = singleOwner
		module, diagnostics = check(result.Program, nil, path, path, options)
	}
	t.mu.Lock()
	loaded.module, loaded.diagnostics, loaded.loading = module, diagnostics, false
	t.mu.Unlock()
	return module, diagnostics, true
}
