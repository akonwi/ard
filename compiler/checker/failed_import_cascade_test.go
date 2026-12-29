package checker_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/akonwi/ard/compiler/checker"
	"github.com/akonwi/ard/compiler/parse"
)

// checkProjectMain checks main.ard in a new project named demo holding
// files, and returns the errors as "title: label" lines.
func checkProjectMain(t *testing.T, files map[string]string) []string {
	t.Helper()
	projectDir := t.TempDir()
	files["ard.toml"] = "name = \"demo\"\nard = \">= 0.1.0\"\n"
	for name, content := range files {
		path := filepath.Join(projectDir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mainPath := filepath.Join(projectDir, "main.ard")
	result := parse.Parse([]byte(files["main.ard"]), mainPath)
	if len(result.Errors) > 0 {
		t.Fatalf("parse errors: %v", result.Errors)
	}
	resolver, err := checker.NewModuleResolver(projectDir)
	if err != nil {
		t.Fatal(err)
	}
	c := checker.New(mainPath, result.Program, resolver)
	c.Check()
	var errors []string
	for _, d := range c.Diagnostics() {
		if d.Kind != checker.Error {
			continue
		}
		errors = append(errors, d.Title+": "+d.Primary.Message)
	}
	return errors
}

// uses names types and functions through `gone` and `gone_style` in every
// position: aliases, struct fields, function types, closures, field access,
// calls and struct literals.
const usesOfAFailedImport = `
type Length = gone_style::Length

struct Box {
  size: Length?,
  node: &mut gone::Node,
  kids: [&mut Box],
}

fn measure() fn(gone::Input) gone::Size {
  fn(input: gone::Input) gone::Size {
    let w = input.width
    gone::Size{width: w}
  }
}

fn points(value: Float64) Length {
  gone_style::points(value)
}

fn width(b: Box) Float64 {
  b.node.local.width
}

fn main() {
  let b = Box{size: points(1.0), node: gone::new(), kids: []}
  let w = width(b)
}
`

// An import that fails is reported once, where it is imported. What the
// module refers to through it is not reported again.
func TestAFailedImportIsReportedOnlyWhereItIsImported(t *testing.T) {
	t.Run("a module that does not exist", func(t *testing.T) {
		got := checkProjectMain(t, map[string]string{
			"main.ard": "use demo/gone\nuse demo/gone/style as gone_style\n" + usesOfAFailedImport,
		})
		want := []string{
			"Failed to resolve import: could not resolve module `demo/gone`",
			"Failed to resolve import: could not resolve module `demo/gone/style`",
		}
		if !slices.Equal(got, want) {
			t.Fatalf("errors =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	})

	t.Run("a module with errors of its own", func(t *testing.T) {
		got := checkProjectMain(t, map[string]string{
			"gone.ard":       "struct Node {\n  local: Missing,\n}\n",
			"gone/style.ard": "type Length = Float64\n\nfn points(value: Float64) Length {\n  value\n}\n",
			"main.ard":       "use demo/gone\nuse demo/gone/style as gone_style\n" + usesOfAFailedImport,
		})
		want := []string{
			"Unrecognized type: type `Missing` could not be resolved",
		}
		if !slices.Equal(got, want) {
			t.Fatalf("errors =\n%s\nwant only gone.ard's error\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	})

	t.Run("errors unrelated to the import are still reported", func(t *testing.T) {
		got := checkProjectMain(t, map[string]string{
			"main.ard": "use demo/gone\n\nfn main() {\n  let n = gone::new()\n  let x: Int = \"text\"\n  let y = undefined_name\n}\n",
		})
		if len(got) != 3 || !strings.HasPrefix(got[0], "Failed to resolve import") || !strings.HasPrefix(got[1], "Type mismatch") || !strings.HasPrefix(got[2], "Undefined") {
			t.Fatalf("errors =\n%s\nwant the failed import, a type mismatch and an undefined name", strings.Join(got, "\n"))
		}
	})

	t.Run("aliases and traits through the failed import", func(t *testing.T) {
		got := checkProjectMain(t, map[string]string{
			"main.ard": `use demo/gone

type Grid = gone::Grid

struct Cell {
  value: Int,
}

impl gone::Show for Cell {
  fn show() Str {
    "cell"
  }
}

fn size(g: Grid<Int>) Int {
  0
}

// A parameter spelled like the import does not answer to gone::.
fn build(gone: Int) Int {
  gone::make(gone)
}

fn main() {}
`,
		})
		want := []string{"Failed to resolve import: could not resolve module `demo/gone`"}
		if !slices.Equal(got, want) {
			t.Fatalf("errors =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	})

	// The failed import's name may also be a name that resolves: a prelude
	// module, or a local declaration. Errors about that stay.
	t.Run("a name that still resolves keeps its errors", func(t *testing.T) {
		got := checkProjectMain(t, map[string]string{
			"main.ard": `use demo/gone as Maybe
use demo/missing as Box

struct Box {
  value: Int,
}

fn main() {
  let a = Maybe::bogus()
  let b = Box::make()
}
`,
		})
		if len(got) != 4 || !strings.Contains(got[2], "Maybe::bogus") || !strings.Contains(got[3], "`Box`") {
			t.Fatalf("errors =\n%s\nwant both failed imports, then the errors for Maybe::bogus and Box::make", strings.Join(got, "\n"))
		}
	})

	t.Run("a misspelled type is still reported", func(t *testing.T) {
		got := checkProjectMain(t, map[string]string{
			"main.ard": "struct Box {\n  size: Lenght,\n  kids: [Box],\n}\n\nfn main() {\n  let b = Box{size: 1.0, kids: []}\n  let s = b.size.value\n}\n",
		})
		if len(got) != 1 || !strings.Contains(got[0], "Lenght") {
			t.Fatalf("errors =\n%s\nwant only the misspelled type", strings.Join(got, "\n"))
		}
	})
}
