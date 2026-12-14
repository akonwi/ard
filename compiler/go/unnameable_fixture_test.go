package gotarget

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/akonwi/ard/compiler/air"
	"github.com/akonwi/ard/compiler/checker"
	"github.com/akonwi/ard/compiler/frontend"
	"github.com/akonwi/ard/compiler/parse"
)

const unnameableGoFixture = `package ffi

import "errors"

type hidden struct{ N int }
var Value = hidden{3}
func ResultMake() (hidden, error) { return Value, nil }
func Advance() (hidden, error) { Value.N++; return Value, nil }
func Count(values []hidden) int { return len(values) }
func MaybeMake() (hidden, bool) { return Value, true }
func ResultFail() (hidden, error) { return Value, errors.New("failure") }
func MaybeFail() (hidden, bool) { return Value, false }

type Generic[T any] struct { Inner T }
var G1 = Generic[hidden]{Value}
func GenericVal() Generic[hidden] { return G1 }

type Box struct{ Inner hidden }
func Use(f func(hidden) hidden) int { return f(Value).N }
`

func checkUnnameableGoProgram(t *testing.T, src, diagnostic string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "ffi"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{
		"ard.toml":   "name = \"opaque\"\nard = \">= 0.1.0\"\n",
		"go.mod":     "module opaque\n\ngo 1.27\n",
		"ffi/ffi.go": unnameableGoFixture,
		"main.ard":   "use go:opaque/ffi\n\n" + src,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(dir, "main.ard")
	if diagnostic != "" {
		parsed := parse.Parse([]byte("use go:opaque/ffi\n\n"+src), path)
		if len(parsed.Errors) != 0 {
			t.Fatalf("parse: %v", parsed.Errors)
		}
		resolver, err := checker.NewModuleResolver(dir)
		if err != nil {
			t.Fatal(err)
		}
		c := checker.New(path, parsed.Program, resolver, checker.CheckOptions{GoResolver: checker.NewGoPackagesResolver(dir, nil)})
		c.Check()
		if c.HasErrors() {
			for _, d := range c.Diagnostics() {
				if d.Kind == checker.Error && strings.Contains(d.Message, diagnostic) {
					return
				}
			}
			t.Fatalf("checker diagnostics = %v; want %q", c.Diagnostics(), diagnostic)
		}
	}
	loaded, err := frontend.LoadModule(path)
	if err != nil {
		t.Fatal(err)
	}
	program, err := air.Lower(loaded.Module)
	if err != nil {
		t.Fatal(err)
	}
	bin, err := BuildProgram(program, filepath.Join(dir, "app"), loaded.ProjectInfo)
	if err != nil {
		source, _ := os.ReadFile(filepath.Join(dir, "ard-out/go/build/main.go"))
		for _, line := range strings.Split(string(source), "\n") {
			if strings.Contains(line, "ffi.hidden") {
				t.Log(line)
			}
		}
		t.Fatalf("checker accepted the program, but Go build failed: %v", err)
	}
	if diagnostic != "" {
		t.Fatalf("checker accepted the program; want diagnostic %q", diagnostic)
	}
	if out, err := exec.Command(bin).CombinedOutput(); err != nil {
		t.Fatalf("run generated program: %v\n%s", err, out)
	}
}
