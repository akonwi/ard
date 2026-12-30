package gotarget

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/akonwi/ard/compiler/checker"
	"github.com/akonwi/ard/compiler/ctoolchain"
	"github.com/akonwi/ard/compiler/diagnostics"
	"github.com/akonwi/ard/compiler/frontend"
)

func requireHostCCompiler(t *testing.T) {
	t.Helper()
	if _, err := ctoolchain.Choose(ctoolchain.Request{Target: hostPlatform(), Host: hostPlatform(), Environ: os.Environ()}); err != nil {
		t.Skipf("no C compiler: %v", err)
	}
}

// writeCProject writes files into a new project directory, with ard.toml
// naming the project and adding manifest, and returns its main.ard.
func writeCProject(t *testing.T, manifest string, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("ARD_CACHE_DIR", filepath.Join(t.TempDir(), "cache"))
	files["ard.toml"] = "name = \"capp\"\nard = \">= 0.1.0\"\n" + manifest
	for name, content := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return filepath.Join(dir, "main.ard")
}

// runCProject builds and runs the project at mainPath and returns what it
// printed.
func runCProject(t *testing.T, mainPath string) string {
	t.Helper()
	binary, err := buildFixtureWith(t, mainPath, checker.BuildOptions{})
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	out, err := exec.Command(binary).CombinedOutput()
	if err != nil {
		t.Fatalf("run: %v\n%s", err, out)
	}
	return string(out)
}

// checkCProject checks the project at mainPath and returns its diagnostics.
func checkCProject(t *testing.T, mainPath string) string {
	t.Helper()
	var out bytes.Buffer
	_, err := frontend.LoadModuleWithOptions(mainPath, frontend.LoadOptions{
		DiagnosticWriter:        &out,
		DiagnosticRenderOptions: diagnostics.RenderOptions{Color: diagnostics.ColorNever},
	})
	if err == nil {
		t.Fatalf("check passed, want errors")
	}
	return out.String()
}

const pointHeader = `typedef struct { double x, y; } pt;
pt mid(pt a, pt b);
int length(const char *s);
char *greet(const char *name);
void scale(pt *p, double by);
int fill(int *out);
#define LIMIT 7
`

const pointSource = `#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include "point.h"
pt mid(pt a, pt b) { pt r = {(a.x + b.x) / 2, (a.y + b.y) / 2}; return r; }
int length(const char *s) { return (int)strlen(s); }
char *greet(const char *name) { char *r = malloc(64); snprintf(r, 64, "hi %s", name); return r; }
void scale(pt *p, double by) { p->x *= by; p->y *= by; }
int fill(int *out) { *out = 42; return 1; }
`

func TestCImportCallsAProjectCDirectory(t *testing.T) {
	requireHostCCompiler(t)
	mainPath := writeCProject(t, "", map[string]string{
		"ffi/point/point.h": pointHeader,
		"ffi/point/point.c": pointSource,
		"main.ard": `use ard/c
use c:ffi/point
use go:fmt

fn main() {
  let m = point::mid(point::pt{x: 1.0, y: 2.0}, point::pt{x: 3.0, y: 6.0})
  fmt::Println(m.x, m.y)
  fmt::Println(point::length("four"))
  let greeting = point::greet("ard")
  fmt::Println(c::string(greeting).or("NULL"), c::string(greeting, 2).or("NULL"), point::length(greeting))
  c::free(greeting)
  mut p = point::pt{x: 2.0, y: 3.0}
  point::scale(&mut p, 2.0)
  fmt::Println(p.x, p.y)
  mut n: Int32 = 0
  let filled = point::fill(&mut n)
  fmt::Println(n, filled == 1, filled < point::LIMIT)
  fmt::Println(c::string(c::null()).or("NULL"), c::is_null(c::null()), c::is_null(greeting))
}
`,
	})
	got := runCProject(t, mainPath)
	want := "2 4\n4\nhi ard hi 6\n4 6\n42 true true\nNULL true false\n"
	if got != want {
		t.Fatalf("output =\n%s\nwant\n%s", got, want)
	}
}

func TestCImportCallsALibraryByItsHeaders(t *testing.T) {
	requireHostCCompiler(t)
	mainPath := writeCProject(t, "\n[c.libc]\nheaders = [\"stdlib.h\", \"string.h\"]\n", map[string]string{
		"main.ard": `use c:libc
use go:fmt

fn main() {
  fmt::Println(libc::strlen("hello"), libc::abs(-3))
}
`,
	})
	if got, want := runCProject(t, mainPath), "5 3\n"; got != want {
		t.Fatalf("output = %q, want %q", got, want)
	}
}

func TestCImportReportsWhatItCannotFind(t *testing.T) {
	requireHostCCompiler(t)
	mainPath := writeCProject(t, "", map[string]string{
		"ffi/point/point.h": pointHeader,
		"main.ard": `use c:ffi/point
use c:sqlite3

fn main() {
  point::nowhere()
}
`,
	})
	got := checkCProject(t, mainPath)
	for _, want := range []string{
		"C library sqlite3 is not declared; add a [c.sqlite3] table to ard.toml",
		"point::nowhere",
		"the headers do not declare it",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("diagnostics do not mention %q:\n%s", want, got)
		}
	}
}

const eventsHeader = `#include <stdint.h>
void fire(int32_t code);
double measure(void);
void listen(uintptr_t context);
void emit(int32_t code);
const char *label(void);
`

const eventsSource = `#include "events.h"
#include "ard_export.h"
static uintptr_t saved;
void fire(int32_t code) { on_code(code); }
double measure(void) { double width = 0; int32_t n = ardMeasure(&width); return width * n; }
void listen(uintptr_t context) { saved = context; }
void emit(int32_t code) { on_event(code, (void *)saved); }
const char *label(void) { return ard_label(); }
`

func TestCCallsExportedArdFunctions(t *testing.T) {
	requireHostCCompiler(t)
	mainPath := writeCProject(t, "", map[string]string{
		"ffi/events/events.h": eventsHeader,
		"ffi/events/events.c": eventsSource,
		"labels.ard": `use ard/c
use c:ffi/libc

let text = libc::strdup("from ard")

#export
fn ard_label() c::Pointer {
  text
}
`,
		"main.ard": `use ard/c
use c:ffi/events
use go:fmt
use capp/labels

#export
fn on_code(code: Int32) {
  fmt::Println("code", code)
}

#export("ardMeasure")
fn measure(width: &mut Float64) Int32 {
  width.* = 2.5
  let n: Int32 = 4
  n
}

#export
private fn on_event(code: Int32, context: c::Handle<fn(Int32)>) {
  context.value()(code)
}

fn main() {
  events::fire(7)
  fmt::Println("measure", events::measure())
  let handle = c::handle<fn(Int32)>(fn(code: Int32) {
    fmt::Println("handled", code)
  })
  events::listen(handle)
  events::emit(9)
  handle.delete()
  fmt::Println(c::string(events::label()).or("NULL"))
}
`,
		"ffi/libc/libc.h": "#include <string.h>\n",
	})
	got := runCProject(t, mainPath)
	want := "code 7\nmeasure 10\nhandled 9\nfrom ard\n"
	if got != want {
		t.Fatalf("output =\n%s\nwant\n%s", got, want)
	}
}

// C sources that call an export from a module outside the program, such as
// one that imports the C import's own module, are told which module exports
// it rather than shown the C compiler's undeclared-function errors.
func TestCCallingAnExportOutsideTheProgramNamesItsModule(t *testing.T) {
	requireHostCCompiler(t)
	mainPath := writeCProject(t, "", map[string]string{
		"ffi/host/host.h": "#include <stdint.h>\nvoid fire(int32_t code);\n",
		"ffi/host/host.c": "#include \"host.h\"\n#include \"ard_export.h\"\nvoid fire(int32_t code) { on_code(code); on_close(); }\n",
		"host.ard":        "use c:ffi/host\n\nfn fire() {\n  host::fire(1)\n}\n",
		"handlers.ard":    "use capp/host\n\n#export\nfn on_code(code: Int32) {}\n\n#export\nfn on_close() {}\n",
		"main.ard":        "use capp/host\n\nfn main() {\n  host::fire()\n}\n",
	})
	got := checkCProject(t, mainPath)
	for _, want := range []string{
		"C code in ffi/host calls on_close and on_code, which handlers.ard exports",
		"handlers.ard is not part of this program",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("diagnostics do not mention %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "undeclared function") || strings.Contains(got, "implicit declaration") {
		t.Errorf("diagnostics show the C compiler's errors:\n%s", got)
	}
}

func TestExportsAcrossModulesShareOneCNamespace(t *testing.T) {
	mainPath := writeCProject(t, "", map[string]string{
		"events.ard": "#export\nfn on_event() {}\n\nfn ready() {}\n",
		"main.ard":   "use capp/events\n\n#export(\"on_event\")\nfn handle() {}\n\nfn main() {\n  events::ready()\n}\n",
	})
	got := checkCProject(t, mainPath)
	for _, want := range []string{"Two functions are exported to C as on_event", "events.ard", "main.ard"} {
		if !strings.Contains(got, want) {
			t.Errorf("diagnostics do not mention %q:\n%s", want, got)
		}
	}
}

func TestCPointersPassAsGoUnsafePointers(t *testing.T) {
	requireHostCCompiler(t)
	mainPath := writeCProject(t, "", map[string]string{
		"go.mod":            "module capp\n\ngo 1.27\n",
		"ffi/layer/layer.h": "void *layer(void);\nint is_layer(void *p);\n",
		"ffi/layer/layer.c": "#include \"layer.h\"\nstatic int the_layer;\nvoid *layer(void) { return &the_layer; }\nint is_layer(void *p) { return p == &the_layer; }\n",
		"ffi/gpu/gpu.go": `package gpu

import "unsafe"

type Descriptor struct{ Layer unsafe.Pointer }

func Surface(d Descriptor) unsafe.Pointer { return d.Layer }
`,
		"main.ard": `use ard/c
use c:ffi/layer
use go:capp/ffi/gpu
use go:fmt

fn main() {
  let surface = gpu::Surface(gpu::Descriptor{Layer: layer::layer()})
  fmt::Println(layer::is_layer(surface), layer::is_layer(c::null()))
}
`,
	})
	if got, want := runCProject(t, mainPath), "1 0\n"; got != want {
		t.Fatalf("output = %q, want %q", got, want)
	}
}

const callbackHeader = `typedef void (*visit_fn)(void *context, int value);
void sort_values(int (*compare)(const void *, const void *));
void each_value(visit_fn visit, void *context);
int read_int(const void *p);
`

const callbackSource = `#include <stdlib.h>
#include "callback.h"
static int values[] = {3, 1, 4, 2};
void sort_values(int (*compare)(const void *, const void *)) {
  qsort(values, 4, sizeof(int), compare);
}
void each_value(visit_fn visit, void *context) {
  for (int i = 0; i < 4; i++) visit(context, values[i]);
}
int read_int(const void *p) { return *(const int *)p; }
`

func TestCCallsExportsThroughFunctionPointers(t *testing.T) {
	requireHostCCompiler(t)
	mainPath := writeCProject(t, "", map[string]string{
		"ffi/callback/callback.h": callbackHeader,
		"ffi/callback/callback.c": callbackSource,
		"order.ard": `use ard/c
use c:ffi/callback

#export("ard_compare")
fn compare(a: c::Pointer, b: c::Pointer) Int32 {
  callback::read_int(a) - callback::read_int(b)
}
`,
		"main.ard": `use ard/c
use c:ffi/callback
use capp/order
use go:fmt

fn main() {
  callback::sort_values(order::compare)
  let print = c::handle<fn(Int32)>(fn(value: Int32) {
    fmt::Println("visit", value)
  })
  callback::each_value(visit, print)
  print.delete()
}

#export
fn visit(context: c::Handle<fn(Int32)>, value: Int32) {
  context.value()(value)
}
`,
	})
	got := runCProject(t, mainPath)
	want := "visit 1\nvisit 2\nvisit 3\nvisit 4\n"
	if got != want {
		t.Fatalf("output =\n%s\nwant\n%s", got, want)
	}
}

func TestOnlyExportedFunctionsPassAsCFunctionPointers(t *testing.T) {
	requireHostCCompiler(t)
	mainPath := writeCProject(t, "", map[string]string{
		"ffi/callback/callback.h": callbackHeader,
		"ffi/callback/callback.c": callbackSource,
		"main.ard": `use ard/c
use c:ffi/callback

fn unexported(a: c::Pointer, b: c::Pointer) Int32 {
  callback::read_int(a) - callback::read_int(b)
}

#export
fn exported(a: c::Pointer, b: c::Pointer) Int32 {
  callback::read_int(a) - callback::read_int(b)
}

fn main() {
  callback::sort_values(unexported)
  let held = exported
  callback::sort_values(held)
}
`,
	})
	got := checkCProject(t, mainPath)
	for _, want := range []string{"main.ard:14:", "main.ard:16:"} {
		if !strings.Contains(got, want) {
			t.Errorf("diagnostics do not report %s:\n%s", want, got)
		}
	}
}

func TestExportsUseTheCTypesTheirHeaderDeclares(t *testing.T) {
	requireHostCCompiler(t)
	mainPath := writeCProject(t, "", map[string]string{
		"ffi/types/types.h": "#include <stdbool.h>\n#include <stdint.h>\nvoid run(void);\n",
		"ffi/types/types.c": `#include <stdio.h>
#include "types.h"
#include "ard_export.h"
typedef bool (*mix_fn)(bool, int64_t, uint8_t, bool *, float);
void run(void) {
  bool flag = false;
  mix_fn mix = ard_mix;
  bool result = mix(true, -5000000000, 200, &flag, 1.5f);
  printf("%d %d\n", result, flag);
  fflush(stdout);
}
`,
		"main.ard": `use c:ffi/types
use go:fmt

#export
fn ard_mix(on: Bool, big: Int64, small: Uint8, out: &mut Bool, scale: Float32) Bool {
  fmt::Println(on, big, small, scale)
  out.* = true
  big < 0
}

fn main() {
  types::run()
}
`,
	})
	if got, want := runCProject(t, mainPath), "true -5000000000 200 1.5\n1 1\n"; got != want {
		t.Fatalf("output = %q, want %q", got, want)
	}
}

func TestDeletedHandlesStayInvalid(t *testing.T) {
	requireHostCCompiler(t)
	mainPath := writeCProject(t, "", map[string]string{
		"main.ard": `use ard/c
use go:fmt

fn main() {
  mut count = 0
  for i in 1..1000 {
    let first = c::handle<Int>(1)
    first.delete()
    let second = c::handle<Int>(2)
    match unsafe { first.value() } {
      ok(value) => fmt::Println("stale handle read", value)
      err(message) => {
        count = count + 1
      }
    }
    second.delete()
  }
  fmt::Println(count)
}
`,
	})
	if got, want := runCProject(t, mainPath), "1000\n"; got != want {
		t.Fatalf("output = %q, want %q", got, want)
	}
}

func TestProjectHeadersAndCPlusPlusSourcesUseExports(t *testing.T) {
	requireHostCCompiler(t)
	mainPath := writeCProject(t, "", map[string]string{
		"ffi/host/host.h": `#include "ard_export.h"
static inline void notify(int32_t code) { on_code(code); }
#ifdef __cplusplus
extern "C"
#endif
void run(void);
`,
		"ffi/host/host.cc": `#include "host.h"
void run(void) { notify(4); }
`,
		"main.ard": `use c:ffi/host
use go:fmt

#export
fn on_code(code: Int32) {
  fmt::Println("code", code)
}

fn main() {
  host::run()
}
`,
	})
	if got, want := runCProject(t, mainPath), "code 4\n"; got != want {
		t.Fatalf("output = %q, want %q", got, want)
	}
}

func TestOverAlignedStructsAreRejected(t *testing.T) {
	requireHostCCompiler(t)
	mainPath := writeCProject(t, "", map[string]string{
		"ffi/layout/layout.h": "typedef struct { double x; } __attribute__((aligned(32))) wide;\nvoid use(wide w);\n",
		"main.ard":            "use c:ffi/layout\n\nfn main() {\n  layout::use(layout::wide{x: 1.0})\n}\n",
	})
	if got := checkCProject(t, mainPath); !strings.Contains(got, "Ard cannot lay out C's wide") {
		t.Fatalf("diagnostics do not explain the layout:\n%s", got)
	}
}

func TestPointerTypedefsAreDataPointers(t *testing.T) {
	requireHostCCompiler(t)
	mainPath := writeCProject(t, "", map[string]string{
		"ffi/ptr/ptr.h": "typedef int *intp;\nvoid set(intp p);\n",
		"ffi/ptr/ptr.c": "#include \"ptr.h\"\nvoid set(intp p) { *p = 9; }\n",
		"main.ard": `use c:ffi/ptr
use go:fmt

fn main() {
  mut n: Int32 = 0
  ptr::set(&mut n)
  fmt::Println(n)
}
`,
	})
	if got, want := runCProject(t, mainPath), "9\n"; got != want {
		t.Fatalf("output = %q, want %q", got, want)
	}
}

func TestNestedHeaderChangesRebuild(t *testing.T) {
	requireHostCCompiler(t)
	mainPath := writeCProject(t, "", map[string]string{
		"ffi/v/v.h":             "#include \"include/value.h\"\nstatic inline int value(void) { return VALUE; }\n",
		"ffi/v/include/value.h": "#define VALUE 1\n",
		"main.ard":              "use c:ffi/v\nuse go:fmt\n\nfn main() {\n  fmt::Println(v::value())\n}\n",
	})
	if got := runCProject(t, mainPath); got != "1\n" {
		t.Fatalf("output = %q, want 1", got)
	}
	nested := filepath.Join(filepath.Dir(mainPath), "ffi/v/include/value.h")
	if err := os.WriteFile(nested, []byte("#define VALUE 2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := runCProject(t, mainPath); got != "2\n" {
		t.Fatalf("after editing a nested header, output = %q, want 2", got)
	}
}

// A type from a failed import, as the type argument of a Go generic type
// such as c::Handle, is reported once, where the import is, rather than
// panicking on a parameter with no type.
func TestAFailedImportAsAGoTypeArgumentIsReportedOnce(t *testing.T) {
	requireHostCCompiler(t)
	mainPath := writeCProject(t, "", map[string]string{
		"main.ard": "use ard/c\nuse capp/gone\n\nfn keep(h: c::Handle<gone::Thing>) {}\n\nfn main() {}\n",
	})
	out := checkCProject(t, mainPath)
	if got := strings.Count(out, "error:"); got != 1 || !strings.Contains(out, "could not resolve module `capp/gone`") {
		t.Fatalf("diagnostics =\n%s\nwant only the failed import", out)
	}
}

// A C import that fails is reported as one, with what the C compiler said
// about the error, not the Go packages Ard generates for it or the probes it
// compiles, and without the compiler's warnings (ADR 0092).
func TestCImportFailuresShowTheCCompilersErrors(t *testing.T) {
	requireHostCCompiler(t)
	framing := []string{"Go import", "Go package", "ard-c.invalid", "probe.go", "cgo:", "no metadata", "# "}
	cases := []struct {
		name  string
		files map[string]string
		want  []string
		not   []string
	}{
		{
			name: "an error in a header",
			files: map[string]string{
				"ffi/m/m.h": "#warning \"only a warning\"\n#error \"m needs FOO: set it in ard.toml\"\nint twice(int x);\n",
				"ffi/m/m.c": "int twice(int x) { return x * 2; }\n",
				"main.ard":  "use c:ffi/m\n\nfn main() {\n  let x = m::twice(2)\n}\n",
			},
			want: []string{"could not resolve C import `ffi/m`", "ffi/m/m.h:2:2: error:", "m needs FOO: set it in ard.toml"},
			not:  []string{"only a warning"},
		},
		{
			name: "an error in a source",
			files: map[string]string{
				"ffi/m/m.h": "int twice(int x);\n",
				"ffi/m/m.c": "int twice(int x) { return x * ; }\n",
				"main.ard":  "use c:ffi/m\n\nfn main() {\n  let x = m::twice(2)\n}\n",
			},
			want: []string{"could not resolve C import `ffi/m`", "ffi/m/m.c:1:31: error: expected expression"},
		},
		{
			name: "no such directory",
			files: map[string]string{
				"main.ard": "use c:ffi/nothere\n\nfn main() {\n  let x = nothere::f()\n}\n",
			},
			want: []string{"could not resolve C import `ffi/nothere`", "no C directory ffi/nothere"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out := checkCProject(t, writeCProject(t, "", tc.files))
			if got := strings.Count(out, "\nerror: ") + strings.Count(out[:min(len(out), 7)], "error: "); got != 1 {
				t.Errorf("want one error, got %d", got)
			}
			if !strings.HasPrefix(out, "error: Failed to resolve C import") {
				t.Errorf("want a failed C import first")
			}
			for _, want := range tc.want {
				if !strings.Contains(out, want) {
					t.Errorf("missing %q", want)
				}
			}
			for _, not := range append(framing, tc.not...) {
				if strings.Contains(out, not) {
					t.Errorf("mentions %q", not)
				}
			}
			if t.Failed() {
				t.Logf("diagnostics:\n%s", out)
			}
		})
	}
}

// A module whose C import fails is reported once however many modules import
// it, and a dependency's C files are shown in full.
func TestAFailingCImportInADependencyIsReportedOnce(t *testing.T) {
	requireHostCCompiler(t)
	dep := t.TempDir()
	for name, content := range map[string]string{
		"ard.toml":  "name = \"dep\"\nard = \">= 0.1.0\"\n",
		"ffi/m/m.h": "#error \"m needs FOO\"\nint twice(int x);\n",
		"ffi/m/m.c": "int twice(int x) { return x * 2; }\n",
		"host.ard":  "use c:ffi/m\n\nfn twice(x: Int32) Int32 {\n  m::twice(x)\n}\n",
		"left.ard":  "use dep/host\n\nfn left() Int32 {\n  host::twice(1)\n}\n",
		"right.ard": "use dep/host\n\nfn right() Int32 {\n  host::twice(2)\n}\n",
	} {
		path := filepath.Join(dep, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mainPath := writeCProject(t, "\n[dependencies]\ndep = { path = \""+filepath.ToSlash(dep)+"\" }\n", map[string]string{
		"main.ard": "use dep/left\nuse dep/right\n\nfn main() {\n  let n = left::left() + right::right()\n}\n",
	})
	out := checkCProject(t, mainPath)
	if got := strings.Count(out, "error: Failed to resolve C import"); got != 1 || strings.Count(out, "\nerror: ") > 0 {
		t.Fatalf("want one error, the failed C import:\n%s", out)
	}
	if want := filepath.Join(dep, "ffi", "m", "m.h") + ":1:2: error:"; !strings.Contains(out, want) {
		t.Fatalf("want the header in full, %q:\n%s", want, out)
	}
}

// What a handle's value() gives is the handle's own value, and changing it
// takes a copy. A program that the native target also builds without the
// collector prints the same on it, with the collector and without
// (cli's TestNativeHandlesMeanTheSameOnEveryTarget, ADR 0137).
func TestHandlesMeanTheSameOnEveryTarget(t *testing.T) {
	requireHostCCompiler(t)
	mainPath := writeCProject(t, "", map[string]string{
		"main.ard": `use ard/c
use go:fmt

struct Counter {
  n: Int,
  seen: [Int],
}

fn main() {
  // What value() lends is the handle's own value; changing it takes a
  // copy, on every target.
  let lh = c::handle<[Int]>([1, 2, 3])
  mut xs = lh.value().copy()
  let items = &mut xs
  items.set(0, 9)
  items.push(4)
  fmt::Println("list: {lh.value().at(0).or(-1)} {lh.value().size()} {xs.size()}")
  lh.delete()

  let mh = c::handle<[Str:Int]>(["a": 1])
  mut m = mh.value().copy()
  let entries = &mut m
  entries.set("b", 2)
  fmt::Println("map: {mh.value().size()} {m.size()}")
  mh.delete()

  let sh = c::handle<Counter>(Counter{n: 0, seen: []})
  mut s = sh.value().copy()
  s.n = 5
  let seen = &mut s.seen
  seen.push(1)
  fmt::Println("struct: {sh.value().n} {sh.value().seen.size()} {s.n}")
  sh.delete()

  // A function is called where it is lent, and its captures are its own.
  mut count = 0
  let fh = c::handle<fn()>(fn() {
    count = count + 1
    fmt::Println("closure: {count}")
  })
  fh.value()()
  fh.value()()
  fh.delete()
}
`,
	})
	if got, want := runCProject(t, mainPath), "list: 1 3 4\nmap: 1 2\nstruct: 0 0 5\nclosure: 1\nclosure: 2\n"; got != want {
		t.Fatalf("output = %q, want %q", got, want)
	}
}
