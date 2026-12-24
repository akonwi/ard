package cli

import (
	"fmt"
	"io"

	"github.com/akonwi/ard/compiler/air"
	"github.com/akonwi/ard/compiler/frontend"
	"github.com/akonwi/ard/compiler/ownership"
)

type ownershipArgs struct {
	// Inputs are the entry files to analyze. Modules they share are counted
	// once.
	Inputs []string
	// List prints every finding after the summary.
	List bool
	// Rule limits the listed findings to one rule.
	Rule ownership.Rule
}

func parseOwnershipArgs(args []string) (ownershipArgs, error) {
	result := ownershipArgs{}
	for i := 0; i < len(args); i++ {
		switch arg := args[i]; arg {
		case "--list":
			result.List = true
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
	return result, nil
}

// reportOwnership prints what a single-owner memory model would reject or
// require rewriting in the programs rooted at args.Inputs (ADR 0090). It is a
// measurement: each program is checked as usual and nothing is rejected.
func reportOwnership(out io.Writer, args ownershipArgs) error {
	collector := ownership.NewCollector(ownership.Options{})
	for _, input := range args.Inputs {
		loaded, err := frontend.LoadModule(input)
		if err != nil {
			return fmt.Errorf("%s: %w", input, err)
		}
		program, err := air.Lower(loaded.Module)
		if err != nil {
			return fmt.Errorf("%s: %w", input, err)
		}
		project := ""
		if loaded.ProjectInfo != nil {
			project = loaded.ProjectInfo.ProjectName
		}
		collector.Add(program, project)
	}
	report := collector.Report()
	report.WriteSummary(out)
	if args.List {
		fmt.Fprintln(out)
		report.WriteFindings(out, args.Rule)
	}
	return nil
}
