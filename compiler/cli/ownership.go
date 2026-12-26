package cli

import (
	"fmt"
	"io"
	"path/filepath"

	"github.com/akonwi/ard/compiler/air"
	"github.com/akonwi/ard/compiler/checker"
	"github.com/akonwi/ard/compiler/diagnostics"
	"github.com/akonwi/ard/compiler/frontend"
	"github.com/akonwi/ard/compiler/ownership"
	"github.com/akonwi/ard/compiler/parse"
)

type ownershipArgs struct {
	// Inputs are the entry files to analyze. Modules they share are counted
	// once.
	Inputs []string
	// List prints every finding after the summary.
	List bool
	// Rule limits the listed findings to one rule.
	Rule ownership.Rule
	// Check reports the move rules as errors instead of printing the summary.
	Check bool
}

func parseOwnershipArgs(args []string) (ownershipArgs, error) {
	result := ownershipArgs{}
	for i := 0; i < len(args); i++ {
		switch arg := args[i]; arg {
		case "--list":
			result.List = true
		case "--check":
			result.Check = true
		case "--rule":
			if i+1 >= len(args) {
				return ownershipArgs{}, fmt.Errorf("--rule requires a rule name")
			}
			i++
			result.List = true
			result.Rule = ownership.Rule(args[i])
		default:
			if len(arg) > 0 && arg[0] == '-' {
				return ownershipArgs{}, fmt.Errorf("unknown flag: %s", arg)
			}
			result.Inputs = append(result.Inputs, arg)
		}
	}
	if len(result.Inputs) == 0 {
		return ownershipArgs{}, fmt.Errorf("expected filepath argument")
	}
	if result.Check && result.List {
		return ownershipArgs{}, fmt.Errorf("--check cannot be combined with --list or --rule")
	}
	return result, nil
}

// reportOwnership prints what a single-owner memory model would reject or
// require rewriting in the programs rooted at args.Inputs (ADR 0090). It is a
// measurement: each program is checked as usual and nothing is rejected.
func reportOwnership(out io.Writer, args ownershipArgs) error {
	collector := ownership.NewCollector(ownership.Options{})
	for _, input := range args.Inputs {
		loaded, err := loadForOwnership(input)
		if err != nil {
			return fmt.Errorf("%s: %w", input, err)
		}
		program, err := air.Lower(loaded.Module)
		if err != nil {
			return fmt.Errorf("%s: %w", input, err)
		}
		collector.Add(program, ownershipProject(loaded))
	}
	report := collector.Report()
	report.WriteSummary(out)
	if args.List {
		fmt.Fprintln(out)
		report.WriteFindings(out, args.Rule)
	}
	return nil
}

// loadForOwnership loads a program the way its project builds it. A project
// that names the native target or turns the collector off is built for the
// native target, so it is checked against that target's modules; any other
// is checked as usual.
func loadForOwnership(input string) (*frontend.LoadResult, error) {
	resolver, err := checker.NewModuleResolverWithOptions(filepath.Dir(input), checker.BuildOptions{})
	if err == nil {
		if project := resolver.GetProjectInfo(); project != nil && (project.NoCollector || project.Target == targetNative) {
			return frontend.LoadModuleWithOptions(input, nativeLoadOptions(checker.BuildOptions{}))
		}
	}
	return frontend.LoadModule(input)
}

func ownershipProject(loaded *frontend.LoadResult) ownership.Project {
	if loaded.ProjectInfo == nil {
		return ownership.Project{}
	}
	return ownership.Project{Name: loaded.ProjectInfo.ProjectName, Root: loaded.ProjectInfo.RootPath}
}

// checkOwnership prints the places the programs rooted at args.Inputs break
// the move rules of ADR 0090 and returns how many there are.
func checkOwnership(out io.Writer, args ownershipArgs) (int, error) {
	seen := map[ownership.Diagnostic]bool{}
	var found []ownership.Diagnostic
	for _, input := range args.Inputs {
		loaded, err := loadForOwnership(input)
		if err != nil {
			return 0, fmt.Errorf("%s: %w", input, err)
		}
		program, err := air.Lower(loaded.Module)
		if err != nil {
			return 0, fmt.Errorf("%s: %w", input, err)
		}
		for _, d := range ownership.Check(program, ownership.Options{Root: ownershipProject(loaded).Root}) {
			// Entry files of one project share modules.
			if !seen[d] {
				seen[d] = true
				found = append(found, d)
			}
		}
	}
	if err := diagnostics.Render(out, ownershipDiagnostics(found), diagnostics.FileSourceProvider()); err != nil {
		return len(found), err
	}
	return len(found), nil
}

// ownershipDiagnostics converts ownership diagnostics to the compiler's
// diagnostic form. A position names a statement, so each label runs from
// there to the end of its line.
func ownershipDiagnostics(found []ownership.Diagnostic) []checker.Diagnostic {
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
		diagnostic := checker.Diagnostic{
			Kind:    checker.Error,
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
