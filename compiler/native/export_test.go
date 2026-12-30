package native

import (
	"strings"
	"testing"
)

// A function C calls is lowered to a C function of the program's own, with
// the C types ard_export.h declares for it (ADR 0137).
func TestLowersFunctionsForCToCall(t *testing.T) {
	program, err := frontendForTest("main.ard", "#export(\"ard_twice\")\nfn twice(code: Int32, out: &mut Float64) Int32 {\n  out.* = 1.5\n  code * 2\n}\n\nfn main() {}\n")
	if err != nil {
		t.Fatalf("frontend: %v", err)
	}
	lowered, err := Lower(program)
	if err != nil {
		t.Fatalf("Lower: %v", err)
	}
	if len(lowered.Exports) != 1 {
		t.Fatalf("exports = %d, want 1", len(lowered.Exports))
	}
	x := lowered.Exports[0]
	if got, want := exportPrototype(x), "int32_t ard_twice(int32_t a0, double *a1)"; got != want {
		t.Fatalf("prototype = %q, want %q", got, want)
	}
	source, err := EmitC(lowered)
	if err != nil {
		t.Fatalf("EmitC: %v", err)
	}
	if !strings.Contains(string(source), "ard_export_call("+x.Body+", &ard_x, \"ard_twice\")") {
		t.Fatalf("the export does not call its body through the runtime:\n%s", source)
	}
}

// C has one namespace for the program's exports and the runtime's
// functions, so an export may not take a runtime function's name.
func TestRefusesExportsNamedForTheRuntime(t *testing.T) {
	program, err := frontendForTest("main.ard", "#export(\"ard_sleep\")\nfn nap() {}\n\nfn main() {}\n")
	if err != nil {
		t.Fatalf("frontend: %v", err)
	}
	want := "export ard_sleep: ard_sleep is the name of a function of the native runtime"
	if _, err := Lower(program); err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("Lower: %v, want an error with %q", err, want)
	}
	if names := runtimeNames(); !names["ard_c_call"] || !names["ard_alloc"] || names["mark_range"] {
		t.Fatalf("runtime names are not read right: ard_c_call %v, ard_alloc %v, mark_range %v", names["ard_c_call"], names["ard_alloc"], names["mark_range"])
	}
}
