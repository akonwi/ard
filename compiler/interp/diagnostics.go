package interp

import (
	"fmt"

	"github.com/akonwi/ard/compiler/checker"
)

// CompileError reports parse or checker diagnostics from Compile or CompileSource.
// Diagnostics includes all diagnostics from the failed phase, including warnings.
// Error retains the short summary of the first error for existing callers.
type CompileError struct {
	Diagnostics []checker.Diagnostic
	summary     string
}

func (e *CompileError) Error() string { return e.summary }

func newCompileError(phase string, diagnostics []checker.Diagnostic) *CompileError {
	result := &CompileError{Diagnostics: diagnostics, summary: phase + " error"}
	for _, d := range diagnostics {
		if d.Kind == checker.Error {
			loc := d.Location().Start
			result.summary = fmt.Sprintf("%s error at %s:%d:%d: %s", phase, d.FilePath(), loc.Row, loc.Col, d.Message)
			break
		}
	}
	return result
}
