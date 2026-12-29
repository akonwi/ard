package checker

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/akonwi/ard/compiler/cimport"
)

// cCompilerDiagnostic matches the first line of a C compiler diagnostic, as
// clang and gcc print it: "file:line:col: error: message", or with no
// position, "clang: error: message".
var cCompilerDiagnostic = regexp.MustCompile(`^(\S.*?): (fatal error|error|warning|note): `)

// cCompilerPosition splits a diagnostic's location into its file and its
// ":line" or ":line:col".
var cCompilerPosition = regexp.MustCompile(`^(.*?)((?::\d+){1,2})$`)

// cImportFailure is why the C import name of the package rooted at root
// failed, as the import's diagnostic says it. A failure to compile it is what
// the C compiler said about its errors (cCompilerErrors); anything else is
// the error as it is. The root project's files are shown relative to its
// root; a dependency's, in full.
func cImportFailure(err error, name string, root string, projectRoot string) string {
	output := err.Error()
	var compilerError *cimport.CompilerError
	if errors.As(err, &compilerError) {
		output = compilerError.Output
	}
	if errors := cCompilerErrors(output, name, root, root == projectRoot); errors != "" {
		return errors
	}
	return output
}

// cCompilerErrors is the C compiler's errors in the output of compiling the
// C import name, each with its source excerpt, notes, and the includes that
// led to it, or "" when the output has none. Warnings and their notes are
// left out, as are the lines of Go that wrap the compiler's output: the
// package being built, and the probes and packages Ard generates for the
// import. A file of the import's directory, copied for a probe or the
// generated package, is shown at its place in the package rooted at root:
// relative to it when relative is set, and in full otherwise.
func cCompilerErrors(output string, name string, root string, relative bool) string {
	var kept []string
	var includes []string
	keeping := false
	found := false
	for _, line := range strings.Split(output, "\n") {
		switch {
		case strings.HasPrefix(line, "In file included from "):
			location := strings.TrimSuffix(strings.TrimPrefix(line, "In file included from "), ":")
			if !generatedCFile(location) {
				includes = append(includes, "In file included from "+cSourceLocation(location, name, root, relative)+":")
			}
			continue
		case cCompilerDiagnostic.MatchString(line):
			match := cCompilerDiagnostic.FindStringSubmatch(line)
			location, severity := match[1], match[2]
			if generatedCFile(location) {
				// Go's own errors about a probe, such as that it could
				// not import C, follow the compiler's.
				keeping = false
				includes = nil
				continue
			}
			switch severity {
			case "error", "fatal error":
				keeping = true
				found = true
			case "warning":
				keeping = false
			}
			// A note belongs to the diagnostic before it.
			if keeping {
				kept = append(kept, includes...)
				kept = append(kept, cSourceLocation(location, name, root, relative)+line[len(location):])
			}
			includes = nil
			continue
		case strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t"):
			// A source excerpt, or its caret, of the diagnostic before it.
			if keeping {
				kept = append(kept, line)
			}
			continue
		}
		// Anything else is not the compiler's diagnostics: the package
		// being built ("# pkg"), a count of errors, or Go's wrapping.
		keeping = false
		includes = nil
	}
	if !found {
		return ""
	}
	return strings.Join(kept, "\n")
}

// generatedCFile reports whether a diagnostic's location is in a file Ard
// generates for a C import rather than one of the project's.
func generatedCFile(location string) bool {
	file := location
	if match := cCompilerPosition.FindStringSubmatch(location); match != nil {
		file = match[1]
	}
	base := filepath.Base(file)
	return base == "probe.go" || strings.HasSuffix(base, ".go") || strings.Contains(file, cimport.ModuleHost)
}

// cSourceLocation is a diagnostic's location with its file shown where the
// package rooted at root has it, relative to root when relative is set: a
// file of the C import name's directory was compiled from a copy, which the
// compiler names by a bare name, or by a path through a temporary directory.
func cSourceLocation(location string, name string, root string, relative bool) string {
	file, position := location, ""
	if match := cCompilerPosition.FindStringSubmatch(location); match != nil {
		file, position = match[1], match[2]
	}
	if root == "" || !strings.ContainsAny(file, `/\`+".") {
		return location
	}
	slashed := filepath.ToSlash(file)
	project := ""
	switch {
	case strings.HasPrefix(name, "ffi/") && strings.Contains(slashed, "/"+name+"/"):
		project = slashed[strings.LastIndex(slashed, "/"+name+"/")+1:]
	case strings.HasPrefix(name, "ffi/") && !strings.Contains(slashed, "/"):
		project = name + "/" + slashed
	case filepath.IsAbs(file):
		if rel, err := filepath.Rel(root, file); err == nil && !strings.HasPrefix(rel, "..") {
			project = filepath.ToSlash(rel)
		}
	}
	if project == "" {
		return location
	}
	full := filepath.Join(root, filepath.FromSlash(project))
	if _, err := os.Stat(full); err != nil {
		return location
	}
	if !relative {
		return full + position
	}
	return filepath.FromSlash(project) + position
}
