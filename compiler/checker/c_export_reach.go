package checker

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/akonwi/ard/compiler/parse"
)

// undeclaredCFunction finds the functions a C compiler reports called without
// a declaration: clang's "call to undeclared function 'f'" and gcc's
// "implicit declaration of function 'f'", in either's quotes.
var undeclaredCFunction = regexp.MustCompile(`(?:call to undeclared function|implicit declaration of function) ['‘]([A-Za-z_][A-Za-z0-9_]*)['’]`)

// exportsOutsideProgram explains a C import that failed to compile because
// its sources call exports that ard_export.h does not declare: the program
// does not include the modules that export them, as when they import the C
// import's own module (ADR 0092). It returns a diagnostic for each module
// of the package at root that exports some of them, and the undeclared
// names no module there exports.
func exportsOutsideProgram(cause string, root string, cDir string, span SourceSpan) ([]Diagnostic, []string) {
	matches := undeclaredCFunction.FindAllStringSubmatch(cause, -1)
	if len(matches) == 0 || root == "" {
		return nil, nil
	}
	undeclared := map[string]bool{}
	for _, match := range matches {
		undeclared[match[1]] = true
	}
	exporters := packageExporters(root, undeclared)
	byModule := map[string][]string{}
	var unexported []string
	for name := range undeclared {
		module, ok := exporters[name]
		if !ok {
			unexported = append(unexported, name)
			continue
		}
		byModule[module] = append(byModule[module], name)
	}
	sort.Strings(unexported)
	modules := make([]string, 0, len(byModule))
	for module := range byModule {
		modules = append(modules, module)
	}
	sort.Strings(modules)
	diagnostics := make([]Diagnostic, 0, len(modules))
	for _, module := range modules {
		names := byModule[module]
		sort.Strings(names)
		message := fmt.Sprintf("C code in %s calls %s, which %s exports, but %s is not part of this program", cDir, listNames(names), module, module)
		text := fmt.Sprintf("ard_export.h declares only the exports of modules the program includes. Check or build a program that imports %s, or move these exports into a module this one imports.", module)
		diagnostic := newLabeledDiagnostic(Error, message, "Export outside the program", text,
			DiagnosticLabel{Span: span, Message: message})
		diagnostic.Code = DiagnosticCodeCExportOutsideProgram
		diagnostics = append(diagnostics, diagnostic)
	}
	return diagnostics, unexported
}

// packageExporters maps each of names to the module of the package at root,
// relative to root, that exports it. It skips build output, hidden
// directories, and nested projects, which are packages of their own.
func packageExporters(root string, names map[string]bool) map[string]string {
	exporters := map[string]string{}
	_ = filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if entry.IsDir() {
			name := entry.Name()
			if path != root && (strings.HasPrefix(name, ".") || name == "ard-out") {
				return filepath.SkipDir
			}
			if path != root {
				if _, err := os.Stat(filepath.Join(path, "ard.toml")); err == nil {
					return filepath.SkipDir
				}
			}
			return nil
		}
		if filepath.Ext(path) != ".ard" {
			return nil
		}
		source, err := os.ReadFile(path)
		if err != nil {
			return nil
		}
		result := parse.Parse(source, path)
		if result.Program == nil {
			return nil
		}
		for _, export := range DeclaredExports(result.Program) {
			if !names[export.Name] {
				continue
			}
			if _, seen := exporters[export.Name]; seen {
				continue
			}
			rel, err := filepath.Rel(root, path)
			if err != nil {
				rel = path
			}
			exporters[export.Name] = filepath.ToSlash(rel)
		}
		return nil
	})
	return exporters
}

// listNames joins names as English does, naming at most three.
func listNames(names []string) string {
	const shown = 3
	if len(names) > shown+1 {
		return strings.Join(names[:shown], ", ") + fmt.Sprintf(" and %d more", len(names)-shown)
	}
	if len(names) == 1 {
		return names[0]
	}
	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
}
