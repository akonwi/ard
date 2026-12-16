package interp_test

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/akonwi/ard/compiler/checker"
	"github.com/akonwi/ard/compiler/interp"
)

func TestEmbedDisableAsync(t *testing.T) {
	const script = `use ard/async as tasks
fn run() { tasks::start(fn() {}) }`
	if _, err := interp.NewEngine().Compile("async.ard", script); err != nil {
		t.Fatal(err)
	}
	e := interp.NewEngine(interp.WithAsync(false))
	p, err := e.Compile("async.ard", script)
	var diagnostics *interp.CompileError
	if p != nil || !errors.As(err, &diagnostics) || len(diagnostics.Diagnostics) == 0 || diagnostics.Diagnostics[0].Code != checker.DiagnosticCodeImportResolution || !strings.Contains(err.Error(), "disabled") {
		t.Fatalf("async opt-out: %v, %v", p, err)
	}
	if _, err := e.Compile("sync.ard", `fn run() Int { 4 }`); err != nil {
		t.Fatal(err)
	}
}

func TestEmbedStdoutIsolation(t *testing.T) {
	const script = `use go:fmt
fn run(message: Str) {
  fmt::Println(message)
  ()
}`
	var first, second bytes.Buffer
	for _, tc := range []struct {
		writer  io.Writer
		message string
	}{{&first, "first"}, {&second, "second"}, {io.Discard, "discard"}} {
		e := interp.NewEngine(interp.WithStdout(tc.writer), interp.WithStdlib("fmt"))
		p, err := e.Compile("print.ard", script)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := p.Call1[string, struct{}](t.Context(), "run", tc.message); err != nil {
			t.Fatal(err)
		}
	}
	if first.String() != "first\n" || second.String() != "second\n" {
		t.Fatalf("writer output = %q, %q", first.String(), second.String())
	}
}
