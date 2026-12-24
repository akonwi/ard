package cli

import (
	"reflect"
	"testing"
)

func TestParseTargetFlag(t *testing.T) {
	t.Run("run", func(t *testing.T) {
		tests := []struct {
			name    string
			args    []string
			want    runArgs
			wantErr string
		}{
			{name: "defaults to go", args: []string{"main.ard"}, want: runArgs{Input: "main.ard", ProgramArgs: []string{}}},
			{name: "native", args: []string{"--target", "native", "main.ard", "--flag"}, want: runArgs{Input: "main.ard", Target: targetNative, ProgramArgs: []string{"--flag"}}},
			{name: "unknown target", args: []string{"--target", "wasm", "main.ard"}, wantErr: `unknown target "wasm": expected go or native`},
			{name: "missing value", args: []string{"--target"}, wantErr: "--target requires go or native"},
		}
		for _, test := range tests {
			t.Run(test.name, func(t *testing.T) {
				got, err := parseRunArgs(test.args)
				if test.wantErr != "" {
					if err == nil || err.Error() != test.wantErr {
						t.Fatalf("error = %v, want %q", err, test.wantErr)
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				if got.ProgramArgs == nil {
					got.ProgramArgs = []string{}
				}
				if !reflect.DeepEqual(got, test.want) {
					t.Fatalf("got %+v, want %+v", got, test.want)
				}
			})
		}
	})
	t.Run("build", func(t *testing.T) {
		got, err := parseBuildArgs([]string{"main.ard", "--target", "native", "--out", "app"})
		if err != nil {
			t.Fatal(err)
		}
		if got.Target != targetNative || got.Output != "app" || got.Input != "main.ard" {
			t.Fatalf("got %+v", got)
		}
		if _, err := parseBuildArgs([]string{"main.ard", "--target", "wasm"}); err == nil {
			t.Fatal("want an error for an unknown target")
		}
	})
}
