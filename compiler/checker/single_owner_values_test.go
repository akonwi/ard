package checker_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/akonwi/ard/compiler/checker"
	"github.com/akonwi/ard/compiler/parse"
)

const singleOwnerDecls = `struct Counter {
  count: Int,
  seen: [Int],
  last: Str?,
}

impl Counter {
  fn mut bump(n: Int) {
    self.count = self.count + 1
    self.seen.push(n)
  }
}
`

// In a project that turns the native collector off, every value has one
// owner (ADR 0095), so a value may be changed in place through the `mut`
// binding that holds it. Elsewhere that takes a `&mut` pointer (ADR 0073).
func TestSingleOwnerValuesChangeInPlace(t *testing.T) {
	const pointer = "Mutating method requires a writable pointer"
	const binding = "Mutating method requires a writable binding"
	tests := []struct {
		name string
		body string
		// shared and owned are the diagnostic titles expected with the
		// collector on and off; empty means the program is accepted.
		shared string
		owned  string
	}{
		{name: "push on a mut list", body: "mut xs = [1]\n  xs.push(2)", shared: pointer},
		{name: "set on a mut map", body: "mut m: [Str: Int] = [:]\n  m.set(\"a\", 1)", shared: pointer},
		{name: "mutating method on a mut struct", body: "mut c = Counter{count: 0, seen: [], last: Maybe::new()}\n  c.bump(1)", shared: pointer},
		{name: "push on a field of a mut struct", body: "mut c = Counter{count: 0, seen: [], last: Maybe::new()}\n  c.seen.push(1)", shared: pointer},
		{name: "set on an optional field of a mut struct", body: "mut c = Counter{count: 0, seen: [], last: Maybe::new()}\n  c.last.set(\"x\")", shared: pointer},
		{name: "push inside a closure", body: "mut xs = [1]\n  let add = fn(n: Int) {\n    xs.push(n)\n  }\n  add(2)", shared: pointer},
		{name: "push through a pointer", body: "mut xs = [1]\n  let grow = &mut xs\n  grow.push(2)"},
		{name: "push on a binding that is not mut", body: "let xs = [1]\n  xs.push(2)", shared: pointer, owned: binding},
		{name: "mutating method on a binding that is not mut", body: "let c = Counter{count: 0, seen: [], last: Maybe::new()}\n  c.bump(1)", shared: pointer, owned: binding},
		{name: "push on a field of a binding that is not mut", body: "let c = Counter{count: 0, seen: [], last: Maybe::new()}\n  c.seen.push(1)", shared: pointer, owned: binding},
	}
	for _, tt := range tests {
		source := singleOwnerDecls + "\nfn main() {\n  " + tt.body + "\n}\n"
		modes := []struct {
			name  string
			owned bool
			want  string
		}{
			{name: "collector on", want: tt.shared},
			{name: "collector off", owned: true, want: tt.owned},
		}
		for _, mode := range modes {
			t.Run(tt.name+"/"+mode.name, func(t *testing.T) {
				result := parse.Parse([]byte(source), "test.ard")
				if len(result.Errors) > 0 {
					t.Fatalf("parse errors: %v", result.Errors)
				}
				resolver, err := checker.NewModuleResolver(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				c := checker.New("test.ard", result.Program, resolver, checker.CheckOptions{SingleOwnerValues: mode.owned})
				c.Check()
				diagnostics := c.Diagnostics()
				if mode.want == "" {
					if len(diagnostics) != 0 {
						t.Fatalf("unexpected diagnostics: %v", diagnostics)
					}
					return
				}
				if len(diagnostics) != 1 || diagnostics[0].Title != mode.want {
					t.Fatalf("diagnostics = %v, want one titled %q", diagnostics, mode.want)
				}
			})
		}
	}
}

// The project's ard.toml decides, without any option.
func TestSingleOwnerValuesFollowProjectSetting(t *testing.T) {
	tests := []struct {
		name     string
		manifest string
		accepted bool
	}{
		{name: "collector off", manifest: "name = \"demo\"\nard = \">= 0.1.0\"\n\n[native]\ncollector = false\n", accepted: true},
		{name: "collector on", manifest: "name = \"demo\"\nard = \">= 0.1.0\"\n\n[native]\ncollector = true\n"},
		{name: "no setting", manifest: "name = \"demo\"\nard = \">= 0.1.0\"\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "ard.toml"), []byte(tt.manifest), 0o644); err != nil {
				t.Fatal(err)
			}
			result := parse.Parse([]byte("fn main() {\n  mut xs = [1]\n  xs.push(2)\n}\n"), "main.ard")
			if len(result.Errors) > 0 {
				t.Fatalf("parse errors: %v", result.Errors)
			}
			resolver, err := checker.NewModuleResolver(dir)
			if err != nil {
				t.Fatal(err)
			}
			c := checker.New(filepath.Join(dir, "main.ard"), result.Program, resolver)
			c.Check()
			if accepted := len(c.Diagnostics()) == 0; accepted != tt.accepted {
				t.Fatalf("accepted = %v, want %v: %v", accepted, tt.accepted, c.Diagnostics())
			}
		})
	}
}
