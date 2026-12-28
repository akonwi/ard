package interp_test

import (
	"context"
	"testing"

	"github.com/akonwi/ard/compiler/interp"
)

// The host calls the script's functions by name, never the standard
// library's: `ard/regex` has a private `run` of its own.
func TestScriptFunctionsShadowTheStandardLibrary(t *testing.T) {
	p, err := interp.NewEngine().Compile("shadow.ard", "use ard/regex\n\nfn search() Bool {\n  regex::compile(\"a\").expect(\"pattern\").matches(\"a\")\n}\n\nfn run() Int {\n  4\n}\n")
	if err != nil {
		t.Fatal(err)
	}
	got, err := p.Call0[int](context.Background(), "run")
	if err != nil {
		t.Fatal(err)
	}
	if got != 4 {
		t.Fatalf("run() = %d, want 4", got)
	}
}
