package native

import (
	"fmt"
	"strings"
	"testing"
)

// A list or map written out with thousands of constants is data in the
// generated program, not thousands of statements. A C compiler takes many
// seconds over a function of that size, which made a debug build of a
// program with a large table slower than its release build.
func TestLargeConstantsAreData(t *testing.T) {
	t.Parallel()
	const entries = 4000
	var source strings.Builder
	source.WriteString("use go:fmt\n\nlet names: [Str: Str] = [\n")
	for i := range entries {
		fmt.Fprintf(&source, "  \"key%d\": \"value%d\",\n", i, i)
	}
	source.WriteString("]\n\nlet numbers: [Int] = [\n")
	for i := range entries {
		fmt.Fprintf(&source, "  %d,\n", i)
	}
	source.WriteString("]\n\nfn main() {\n  fmt::Println(names.size(), numbers.size())\n}\n")

	program, err := frontendForTest("main.ard", source.String())
	if err != nil {
		t.Fatalf("frontend: %v", err)
	}
	sources, err := GenerateSources(program)
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	longest, name, start := 0, "", 0
	lines := strings.Split(string(sources["main.c"]), "\n")
	for i, line := range lines {
		switch {
		case strings.HasSuffix(line, ") {") && !strings.HasPrefix(line, " "):
			name, start = line, i
		case line == "}" && name != "":
			if i-start > longest {
				longest = i - start
			}
			name = ""
		}
	}
	// Three tables of 4,000 items take 1,500 lines at eight to a line.
	if longest > 200 || len(lines) > 4000 {
		t.Fatalf("the generated program has %d lines and a function of %d: its constants were not kept as data", len(lines), longest)
	}
}
