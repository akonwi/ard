package gotarget

import (
	"os"
	"path/filepath"
	"testing"
)

// The decode program reads typed values out of JSON, and panics where a
// result is wrong. It is kept with the native target's programs, which run
// it too.
func TestDecode(t *testing.T) {
	source, err := os.ReadFile(filepath.Join("..", "native", "testdata", "cases", "decode.ard"))
	if err != nil {
		t.Fatal(err)
	}
	program := lowerSource(t, string(source))
	if err := RunProgram(program, []string{"ard", "run", "sample.ard"}); err != nil {
		t.Fatalf("RunProgram error = %v", err)
	}
}

// The same for values of any type, through the encoders and decoders the
// compiler writes for them.
func TestJSONValues(t *testing.T) {
	source, err := os.ReadFile(filepath.Join("..", "native", "testdata", "cases", "json_values.ard"))
	if err != nil {
		t.Fatal(err)
	}
	program := lowerSource(t, string(source))
	if err := RunProgram(program, []string{"ard", "run", "sample.ard"}); err != nil {
		t.Fatalf("RunProgram error = %v", err)
	}
}
