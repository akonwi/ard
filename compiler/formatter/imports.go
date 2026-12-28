package formatter

import (
	"github.com/akonwi/ard/compiler/parse"
)

// removeUnusedImports drops the imports the program does not use and
// returns them, so the printer can keep their comments.
func removeUnusedImports(program *parse.Program) []parse.Import {
	if program == nil || len(program.Imports) == 0 {
		return nil
	}
	used := parse.ImportUses(program)
	var imports, removed []parse.Import
	for _, imp := range program.Imports {
		name := imp.Name
		if name == "" {
			name = defaultImportName(imp.Path)
		}
		// An import named _ is for the module's #init functions alone
		// (ADR 0093).
		if _, ok := used[name]; ok || name == "_" {
			imports = append(imports, imp)
		} else {
			removed = append(removed, imp)
		}
	}
	program.Imports = imports
	return removed
}
