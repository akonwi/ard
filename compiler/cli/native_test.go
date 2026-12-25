package cli

import (
	"bytes"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/akonwi/ard/compiler/checker"
	"github.com/akonwi/ard/compiler/diagnostics"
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

const keepProgram = `use go:fmt

fn keep(own xs: [Int]) Int {
  xs.size()
}

fn main() {
  let xs = [1, 2]
  fmt::Println(keep(move xs))
}
`

// The same program, using xs after giving it up.
const useAfterMoveProgram = `use go:fmt

fn keep(own xs: [Int]) Int {
  xs.size()
}

fn main() {
  let xs = [1, 2]
  fmt::Println(keep(move xs))
  fmt::Println(xs.size())
}
`

func TestNativeProjectWithoutCollector(t *testing.T) {
	const manifest = "name = \"demo\"\nard = \">= 0.1.0\"\n"
	const withoutCollector = manifest + "\n[native]\ncollector = false\n"
	tests := []struct {
		name        string
		manifest    string
		source      string
		noCollector bool
		wantErr     string
	}{
		{name: "a collected project is not held to the rules", manifest: manifest, source: useAfterMoveProgram},
		{name: "a project without a collector that follows the rules", manifest: withoutCollector, source: keepProgram, noCollector: true},
		{name: "a project without a collector that breaks them", manifest: withoutCollector, source: useAfterMoveProgram, wantErr: "`xs` is used after it was moved"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			writeTestFile(t, filepath.Join(root, "ard.toml"), []byte(tt.manifest))
			input := filepath.Join(root, "main.ard")
			writeTestFile(t, input, []byte(tt.source))
			var reported bytes.Buffer
			loaded, err := loadNativeProgram(&reported, input, checker.BuildOptions{})
			if tt.wantErr != "" {
				if err == nil || !diagnostics.IsAlreadyReported(err) {
					t.Fatalf("error = %v, want reported ownership errors", err)
				}
				if !strings.Contains(reported.String(), tt.wantErr) {
					t.Fatalf("reported:\n%s\nwant it to contain %q", reported.String(), tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("load: %v\n%s", err, reported.String())
			}
			if loaded.noCollector != tt.noCollector || reported.Len() != 0 {
				t.Fatalf("noCollector = %v, reported %q", loaded.noCollector, reported.String())
			}
		})
	}
}
