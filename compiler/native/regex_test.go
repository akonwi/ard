package native

import (
	"strings"
	"testing"

	"github.com/akonwi/ard/compiler/internal/regexcases"
)

// `ard/regex` gives what Go's regexp gives for random patterns and texts:
// every match and group, the replacement, and the split.
func TestRegexAgreesWithGo(t *testing.T) {
	t.Parallel()
	got := runNative(t, regexcases.Program(1, 400))
	if want := "400 patterns agree with Go\n"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	if strings.Contains(got, "panic") {
		t.Fatal(got)
	}
}
