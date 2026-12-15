package diagnostics

import (
	"io"

	"github.com/akonwi/ard/compiler/checker"
	"github.com/akonwi/ard/compiler/parse"
)

func ParseErrors(filePath string, parseErrors []parse.ParseError) []checker.Diagnostic {
	result := make([]checker.Diagnostic, len(parseErrors))
	for i, parseError := range parseErrors {
		location := normalizeParseErrorLocation(parseError.Location)
		result[i] = checker.Diagnostic{
			Kind:    checker.Error,
			Code:    checker.DiagnosticCodeParseError,
			Message: parseError.Message,
			Title:   "Parse error",
			Primary: checker.DiagnosticLabel{
				Span:    checker.SourceSpan{FilePath: filePath, Location: location},
				Message: parseError.Message,
			},
		}
	}
	return result
}

func RenderParseErrors(w io.Writer, filePath string, parseErrors []parse.ParseError) error {
	return RenderParseErrorsWithOptions(w, filePath, parseErrors, RenderOptions{})
}

// RenderParseErrorsWithOptions renders parse errors with the given options.
func RenderParseErrorsWithOptions(w io.Writer, filePath string, parseErrors []parse.ParseError, options RenderOptions) error {
	return RenderWithOptions(w, ParseErrors(filePath, parseErrors), FileSourceProvider(), options)
}

func normalizeParseErrorLocation(location parse.Location) parse.Location {
	if location.Start.Row < 1 {
		location.Start.Row = 1
	}
	if location.Start.Col < 1 {
		location.Start.Col = 1
	}
	if location.End.Row < 1 {
		location.End.Row = location.Start.Row
	}
	if location.End.Col < 1 {
		location.End.Col = location.Start.Col
	}
	return location
}
