package gotarget

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/akonwi/ard/compiler/internal/regexcases"
)

// `ard/regex`, as the Go target builds it, gives what Go's regexp gives for
// random patterns and texts. The program panics at the first difference.
func TestRegexAgreesWithGo(t *testing.T) {
	program := lowerSource(t, regexcases.Program(2, 400))
	if err := RunProgram(program, []string{"ard", "run", "sample.ard"}); err != nil {
		t.Fatalf("RunProgram error = %v", err)
	}
}

// The cases kept with the native target's programs, which run them too.
func TestRegexCases(t *testing.T) {
	source, err := os.ReadFile(filepath.Join("..", "native", "testdata", "cases", "regex.ard"))
	if err != nil {
		t.Fatal(err)
	}
	program := lowerSource(t, string(source))
	if err := RunProgram(program, []string{"ard", "run", "sample.ard"}); err != nil {
		t.Fatalf("RunProgram error = %v", err)
	}
}
