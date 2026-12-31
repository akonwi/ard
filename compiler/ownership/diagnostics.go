package ownership

import (
	"github.com/akonwi/ard/compiler/air"
	"github.com/akonwi/ard/compiler/checker"
	"github.com/akonwi/ard/compiler/parse"
)

// CheckerDiagnostics converts ownership diagnostics to the compiler's
// diagnostic form. A position names a statement, so each label runs from
// there to the end of its line.
func CheckerDiagnostics(found []Diagnostic) []checker.Diagnostic {
	span := func(file string, pos air.SourcePos) checker.SourceSpan {
		row, col := int(pos.Line), int(pos.Col)
		if col < 1 {
			col = 1
		}
		return checker.SourceSpan{FilePath: file, Location: parse.Location{
			Start: parse.Point{Row: row, Col: col},
			End:   parse.Point{Row: row + 1, Col: 1},
		}}
	}
	result := make([]checker.Diagnostic, 0, len(found))
	for _, d := range found {
		kind := checker.Error
		if d.Warning {
			kind = checker.Warn
		}
		diagnostic := checker.Diagnostic{
			Kind:    kind,
			Message: d.Message,
			Title:   d.Message,
			Primary: checker.DiagnosticLabel{Span: span(d.File, d.Pos)},
		}
		if d.Help != "" {
			diagnostic.Text = "help: " + d.Help
		}
		if d.Related.Line > 0 {
			diagnostic.Secondary = []checker.DiagnosticLabel{{Span: span(d.File, d.Related), Message: d.RelatedNote}}
		}
		result = append(result, diagnostic)
	}
	return result
}
