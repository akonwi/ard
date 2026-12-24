package cli

import (
	"reflect"
	"testing"

	"github.com/akonwi/ard/compiler/ownership"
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
