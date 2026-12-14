package gotarget

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/akonwi/ard/compiler/interp"
)

// Keep the differential harness on the Go target side: interpreter production
// code and interpreter-only tests do not need the Go generator or toolchain.
func TestInterpretedOutputParity(t *testing.T) {
	for _, name := range []string{"fibonacci", "traits", "type-unions", "collections", "nullables", "escape-sequences", "fizzbuzz", "async"} {
		t.Run(name, func(t *testing.T) {
			file := filepath.Join("..", "samples", name+".ard")
			source, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			var output bytes.Buffer
			resolver := interp.NewHostPackageResolver()
			resolver.SetStdout(&output)
			if err := resolver.RegisterStdlib("fmt", "strings", "strconv"); err != nil {
				t.Fatal(err)
			}
			program, err := interp.CompileSource(file, string(source), resolver)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := interp.NewVM(program).RunEntry(); err != nil {
				t.Fatal(err)
			}
			want := runGoTargetSourceStdout(t, string(source))
			if got := output.String(); got != want {
				t.Fatalf("interpreted stdout:\n%s\ncompiled stdout:\n%s", got, want)
			}
		})
	}
}
