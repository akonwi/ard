package cli

import (
	"reflect"
	"testing"

	"github.com/akonwi/ard/compiler/air"
	"github.com/akonwi/ard/compiler/checker"
	"github.com/akonwi/ard/compiler/ownership"
	"github.com/akonwi/ard/compiler/parse"
)

func TestParseOwnershipArgs(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		want    ownershipArgs
		wantErr string
	}{
		{name: "one file", args: []string{"main.ard"}, want: ownershipArgs{Inputs: []string{"main.ard"}}},
		{name: "several files", args: []string{"a.ard", "b.ard"}, want: ownershipArgs{Inputs: []string{"a.ard", "b.ard"}}},
		{name: "list", args: []string{"main.ard", "--list"}, want: ownershipArgs{Inputs: []string{"main.ard"}, List: true}},
		{
			name: "rule implies list",
			args: []string{"--rule", "stored-borrow", "main.ard"},
			want: ownershipArgs{Inputs: []string{"main.ard"}, List: true, Rule: ownership.RuleStoredBorrow},
		},
		{name: "check", args: []string{"main.ard", "--check"}, want: ownershipArgs{Inputs: []string{"main.ard"}, Check: true}},
		{name: "check with list", args: []string{"main.ard", "--check", "--list"}, wantErr: "--check cannot be combined with --list or --rule"},
		{name: "rule without a name", args: []string{"main.ard", "--rule"}, wantErr: "--rule requires a rule name"},
		{name: "unknown flag", args: []string{"--json", "main.ard"}, wantErr: "unknown flag: --json"},
		{name: "no file", args: []string{"--list"}, wantErr: "expected filepath argument"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := parseOwnershipArgs(test.args)
			if test.wantErr != "" {
				if err == nil || err.Error() != test.wantErr {
					t.Fatalf("error = %v, want %q", err, test.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, test.want) {
				t.Fatalf("got %+v, want %+v", got, test.want)
			}
		})
	}
}

func TestOwnershipDiagnostics(t *testing.T) {
	lineSpan := func(row, col int) checker.SourceSpan {
		return checker.SourceSpan{FilePath: "/p/main.ard", Location: parse.Location{
			Start: parse.Point{Row: row, Col: col},
			End:   parse.Point{Row: row + 1, Col: 1},
		}}
	}
	tests := []struct {
		name string
		in   ownership.Diagnostic
		want checker.Diagnostic
	}{
		{
			name: "a message alone",
			in:   ownership.Diagnostic{File: "/p/main.ard", Pos: air.SourcePos{Line: 4, Col: 3}, Message: "moved"},
			want: checker.Diagnostic{
				Kind: checker.Error, Message: "moved", Title: "moved",
				Primary: checker.DiagnosticLabel{Span: lineSpan(4, 3)},
			},
		},
		{
			name: "help and a related position",
			in: ownership.Diagnostic{
				File: "/p/main.ard", Pos: air.SourcePos{Line: 4, Col: 3}, Message: "moved", Help: "copy it",
				Related: air.SourcePos{Line: 2, Col: 5}, RelatedNote: "moved here",
			},
			want: checker.Diagnostic{
				Kind: checker.Error, Message: "moved", Title: "moved", Text: "help: copy it",
				Primary:   checker.DiagnosticLabel{Span: lineSpan(4, 3)},
				Secondary: []checker.DiagnosticLabel{{Span: lineSpan(2, 5), Message: "moved here"}},
			},
		},
		{
			name: "a position without a column starts the line",
			in:   ownership.Diagnostic{File: "/p/main.ard", Pos: air.SourcePos{Line: 4}, Message: "moved"},
			want: checker.Diagnostic{
				Kind: checker.Error, Message: "moved", Title: "moved",
				Primary: checker.DiagnosticLabel{Span: lineSpan(4, 1)},
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := ownership.CheckerDiagnostics([]ownership.Diagnostic{test.in})
			if len(got) != 1 || !reflect.DeepEqual(got[0], test.want) {
				t.Fatalf("got %+v, want %+v", got, test.want)
			}
		})
	}
}
