package gotarget

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/akonwi/ard/compiler/air"
	"github.com/akonwi/ard/compiler/frontend"
)

func TestModulePackageFileNameAvoidsGoIgnoredNames(t *testing.T) {
	tests := []struct {
		path string
		want string
	}{
		{path: "001.ard", want: "ard_001.go"},
		{path: "_helper.ard", want: "ard_helper.go"},
		{path: "001_test.ard", want: "ard_001_test_ard.go"},
		{path: "foo_test.ard", want: "foo_test_ard.go"},
		{path: "accounts/foo_bar.ard", want: "foo_bar.go"},
	}

	for _, tc := range tests {
		t.Run(tc.path, func(t *testing.T) {
			program := &air.Program{Modules: []air.Module{{ID: 0, Path: tc.path}}}
			if got := modulePackageFileName(program, 0); got != tc.want {
				t.Fatalf("modulePackageFileName(%q) = %q, want %q", tc.path, got, tc.want)
			}
			if got := moduleFileName(program, program.Modules[0]); got == "_"+tc.path {
				t.Fatalf("moduleFileName(%q) produced Go-ignored filename %q", tc.path, got)
			}
		})
	}
}

func TestRunProgramSupportsDigitAndUnderscorePrefixedModules(t *testing.T) {
	projectDir := t.TempDir()
	writeTestFile(t, filepath.Join(projectDir, "ard.toml"), "name = \"bug2\"\nversion = \"0.1.0\"\nard = \">= 0.13.0\"\n")
	writeTestFile(t, filepath.Join(projectDir, "_helper.ard"), `fn value() Int {
  42
}
`)
	entryPath := filepath.Join(projectDir, "001.ard")
	writeTestFile(t, entryPath, `use bug2/_helper

fn main() {
  if _helper::value() != 42 {
    panic("unexpected helper value")
  }
}
`)

	loaded, err := frontend.LoadModule(entryPath)
	if err != nil {
		t.Fatalf("load module: %v", err)
	}
	program, err := air.Lower(loaded.Module)
	if err != nil {
		t.Fatalf("lower: %v", err)
	}
	if err := RunProgram(program, []string{"ard", "run", entryPath}, loaded.ProjectInfo); err != nil {
		t.Fatalf("RunProgram(001.ard) failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(projectDir, "ard-out", "go", "run", "_001", "ard_001.go")); err != nil {
		t.Fatalf("expected non-underscore Go file for _001 package: %v", err)
	}
}
