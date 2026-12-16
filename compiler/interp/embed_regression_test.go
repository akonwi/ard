package interp_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/akonwi/ard/compiler/checker"
	"github.com/akonwi/ard/compiler/interp"
)

func TestEmbedReadHostError(t *testing.T) {
	e := interp.NewEngine()
	failure := errors.New("document not found")
	if err := e.RegisterPackage("host/tools", interp.Package{Funcs: map[string]any{
		"Read": func() (string, error) { return "", failure },
	}}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, expr, want string }{
		{"method", `problem.error()`, "document not found"},
		{"interpolation", `"read failed: {problem}"`, "read failed: document not found"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, err := e.Compile("read.ard", `use go:host/tools
fn read() Str {
  match tools::Read() {
    ok(value) => value,
    err(problem) => `+tc.expr+`,
  }
}`)
			if err != nil {
				t.Fatal(err)
			}
			got, err := p.Call0[string](context.Background(), "read")
			if err != nil || got != tc.want {
				t.Fatalf("read() = %q, %v; want %q", got, err, tc.want)
			}
		})
	}
	p, err := e.Compile("read.ard", `use go:host/tools
fn read() Str!Error { tools::Read() }`)
	if err != nil {
		t.Fatal(err)
	}
	got, err := p.Call0[interp.Result[string, error]](context.Background(), "read")
	if err != nil || got.Ok || got.Err != failure {
		t.Fatalf("read() = %+v, %v; want original error", got, err)
	}
}

func TestEmbedRejectsUnresolvedUserImport(t *testing.T) {
	e := interp.NewEngine()
	calls := 0
	if err := e.RegisterPackage("host/tools", interp.Package{Funcs: map[string]any{
		"Record": func() { calls++ },
	}}); err != nil {
		t.Fatal(err)
	}
	p, err := e.Compile("script.ard", `use go:host/tools
use helpers
fn main() { tools::Record() }`)
	if p != nil || err == nil || !strings.Contains(err.Error(), "helpers") || calls != 0 {
		t.Fatalf("Compile = %p, %v; %d host calls", p, err, calls)
	}
}

func TestEmbedCompileDiagnostics(t *testing.T) {
	e := interp.NewEngine()
	calls := 0
	if err := e.RegisterPackage("host/tools", interp.Package{Funcs: map[string]any{
		"Record": func(int) { calls++ },
	}}); err != nil {
		t.Fatal(err)
	}
	p, err := e.Compile("script.ard", `use go:host/tools
fn main() {
  tools::Record(1)
  tools::Record("wrong")
  tools::Missing()
}`)
	var compileErr *interp.CompileError
	if p != nil || !errors.As(err, &compileErr) || calls != 0 {
		t.Fatalf("Compile = %p, %v; %d host calls", p, err, calls)
	}
	if !strings.HasPrefix(err.Error(), "check error at script.ard:4:") {
		t.Fatalf("legacy summary: %v", err)
	}
	if len(compileErr.Diagnostics) != 2 {
		t.Fatalf("diagnostics: %+v", compileErr.Diagnostics)
	}
	for i, d := range compileErr.Diagnostics {
		if d.Code == "" || d.Kind != checker.Error || d.FilePath() != "script.ard" || d.Location().Start.Row != 4+i || d.Primary.Message == "" {
			t.Fatalf("diagnostic %d = %+v", i, d)
		}
	}
	_, err = e.Compile("parse.ard", "fn main( {")
	if !errors.As(err, &compileErr) || len(compileErr.Diagnostics) == 0 || compileErr.Diagnostics[0].Code != checker.DiagnosticCodeParseError || compileErr.Diagnostics[0].Location().Start.Row != 1 || !strings.HasPrefix(err.Error(), "parse error at parse.ard:1:") {
		t.Fatalf("parse diagnostic: %v", err)
	}
}

func TestEmbedStringCompare(t *testing.T) {
	e := interp.NewEngine(interp.WithStdlib("strings"))
	p, err := e.Compile("sort.ard", `use go:strings
fn cmp(a: Str, b: Str) Int { strings::Compare(a, b) }`)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		a, b string
		want int
	}{{"A", "a", -1}, {"same", "same", 0}, {"aa", "a", 1}} {
		got, err := p.Call2[string, string, int](context.Background(), "cmp", tc.a, tc.b)
		if got != tc.want || err != nil {
			t.Fatalf("cmp(%q, %q) = %d, %v; want %d", tc.a, tc.b, got, err, tc.want)
		}
	}
}
