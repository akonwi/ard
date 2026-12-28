package gotarget

import (
	"os"
	"path/filepath"
	"testing"
)

// `ard/cli` is the same on every target. The program the native target
// runs to check it panics where a result is wrong, so it is run here as
// it is.
func TestCli(t *testing.T) {
	source, err := os.ReadFile(filepath.Join("..", "native", "testdata", "cases", "cli.ard"))
	if err != nil {
		t.Fatal(err)
	}
	program := lowerSource(t, string(source))
	if err := RunProgram(program, []string{"ard", "run", "sample.ard"}); err != nil {
		t.Fatalf("RunProgram error = %v", err)
	}
}
