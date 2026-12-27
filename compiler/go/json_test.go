package gotarget

import (
	"os"
	"path/filepath"
	"testing"
)

// The JSON program reads documents and writes them back, and panics where
// a result is wrong. It is kept with the native target's programs, which
// run it too: its text is full of the backticks of Ard's raw strings, which
// a Go raw string cannot hold.
func TestJSON(t *testing.T) {
	source, err := os.ReadFile(filepath.Join("..", "native", "testdata", "cases", "json.ard"))
	if err != nil {
		t.Fatal(err)
	}
	program := lowerSource(t, string(source))
	if err := RunProgram(program, []string{"ard", "run", "sample.ard"}); err != nil {
		t.Fatalf("RunProgram error = %v", err)
	}
}
