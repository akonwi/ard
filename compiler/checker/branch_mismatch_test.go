package checker_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/akonwi/ard/compiler/checker"
	"github.com/akonwi/ard/compiler/parse"
)

// branchLabels is a branch mismatch's labels as "row: message", the
// primary first, rows counted from 1.
func branchLabels(t *testing.T, source string) []string {
	t.Helper()
	result := parse.Parse([]byte(source), "main.ard")
	if len(result.Errors) > 0 {
		t.Fatalf("parse errors: %v", result.Errors)
	}
	c := checker.New("main.ard", result.Program, nil)
	c.Check()
	diagnostic := requireDiagnosticCode(t, c.Diagnostics(), checker.DiagnosticCodeBranchTypeMismatch)
	labels := []string{fmt.Sprintf("%d: %s", diagnostic.Primary.Span.Location.Start.Row, diagnostic.Primary.Message)}
	for _, label := range diagnostic.Secondary {
		labels = append(labels, fmt.Sprintf("%d: %s", label.Span.Location.Start.Row, label.Message))
	}
	return labels
}

const voidArm = `{
      5
      x = 1
    }`

// Branches whose results do not join are reported by what each produces.
// With a type the branches must produce, the first one out of line with it
// is blamed; without one, the later branch, beside what the earlier one
// produces.
func TestBranchMismatchNamesWhatEachBranchProduces(t *testing.T) {
	match := func(annotation, first, second string) string {
		return fmt.Sprintf(`fn pick(flag: Bool) {
  mut x = 0
  let v%s = match flag {
    true => %s,
    false => %s,
  }
}
`, annotation, first, second)
	}
	ifChain := func(result, first, second string) string {
		return fmt.Sprintf(`fn pick(flag: Bool) %s{
  if flag {
    %s
  } else {
    %s
  }
}
`, result, first, second)
	}
	tests := []struct {
		name, source string
		want         []string
	}{
		{
			name:   "match: a Void arm, then a value",
			source: match("", voidArm, "7"),
			want:   []string{"8: this branch produces `Int`", "4: an earlier branch produces `Void`"},
		},
		{
			name:   "match: a value, then a Void arm",
			source: match("", "7", voidArm),
			want:   []string{"5: this branch produces `Void`", "4: an earlier branch produces `Int`"},
		},
		{
			name:   "match: two values",
			source: match("", `"a"`, "7"),
			want:   []string{"5: this branch produces `Int`", "4: an earlier branch produces `Str`"},
		},
		{
			name:   "match: an expected type, and a Void arm first",
			source: match(": Int", voidArm, "7"),
			want:   []string{"4: this branch produces `Void`, but `Int` is expected"},
		},
		{
			name:   "match: an expected type, and a Void arm second",
			source: match(": Int", "7", voidArm),
			want:   []string{"5: this branch produces `Void`, but `Int` is expected"},
		},
		{
			name:   "match: an expected type, and the first arm out of line",
			source: match(": Int", `"a"`, "7"),
			want:   []string{"4: this branch produces `Str`, but `Int` is expected"},
		},
		{
			name:   "match: an expected type, and the second arm out of line",
			source: match(": Int", "7", `"a"`),
			want:   []string{"5: this branch produces `Str`, but `Int` is expected"},
		},
		{
			name:   "match: an expected type neither arm produces",
			source: match(": Int", `"a"`, "true"),
			want:   []string{"4: this branch produces `Str`, but `Int` is expected"},
		},
		{
			name: "conditional match: a Void arm, then a value",
			source: `fn pick(flag: Bool) {
  mut x = 0
  let v = match {
    flag => ` + voidArm + `,
    _ => 7,
  }
}
`,
			want: []string{"8: this branch produces `Int`", "4: an earlier branch produces `Void`"},
		},
		{
			name:   "if: an expected type, and the first branch out of line",
			source: ifChain("Int ", `"a"`, "7"),
			want:   []string{"3: this branch produces `Str`, but `Int` is expected"},
		},
		{
			name:   "if: an expected type, and the second branch out of line",
			source: ifChain("Int ", "7", `"a"`),
			want:   []string{"5: this branch produces `Str`, but `Int` is expected"},
		},
		{
			name: "if: no expected type",
			source: `fn main() {
  let pick = fn(flag: Bool) {
    if flag {
      "a"
    } else {
      7
    }
  }
}
`,
			want: []string{"6: this branch produces `Int`", "4: an earlier branch produces `Str`"},
		},
		{
			name: "if: a Void branch, then a value",
			source: `fn main() {
  mut x = 0
  let pick = fn(flag: Bool) {
    if flag {
      5
      x = 1
    } else {
      7
    }
  }
}
`,
			want: []string{"8: this branch produces `Int`", "6: an earlier branch produces `Void`"},
		},
		{
			name: "if: a value, then a Void branch",
			source: `fn main() {
  mut x = 0
  let pick = fn(flag: Bool) {
    if flag {
      7
    } else {
      5
      x = 1
    }
  }
}
`,
			want: []string{"8: this branch produces `Void`", "5: an earlier branch produces `Int`"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := branchLabels(t, tt.source)
			if strings.Join(got, "\n") != strings.Join(tt.want, "\n") {
				t.Fatalf("labels:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(tt.want, "\n"))
			}
		})
	}
}
