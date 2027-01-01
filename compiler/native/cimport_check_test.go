package native

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/akonwi/ard/compiler/diagnostics"
	"github.com/akonwi/ard/compiler/frontend"
)

// writeCProject writes a project with files, and ard.toml naming it and
// adding manifest, and returns its main.ard.
func writeCProject(t *testing.T, manifest string, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	all := map[string]string{"ard.toml": "name = \"capp\"\nard = \">= 0.1.0\"\n" + manifest}
	for name, content := range files {
		all[name] = content
	}
	for name, content := range all {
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

// checkCProject checks the project at mainPath with resolver, nil for
// main's Go target, and returns what the checker said, or "ok".
func checkCProject(t *testing.T, mainPath string, resolver *HostResolver) string {
	t.Helper()
	var out bytes.Buffer
	options := frontend.LoadOptions{
		DiagnosticWriter:        &out,
		DiagnosticRenderOptions: diagnostics.RenderOptions{Color: diagnostics.ColorNever},
	}
	if resolver != nil {
		options.GoResolver = resolver
		options.TargetModules = Modules()
	}
	if _, err := frontend.LoadModuleWithOptions(mainPath, options); err != nil {
		if out.Len() == 0 {
			return "error: " + err.Error()
		}
		return out.String()
	}
	return "ok"
}

func requireClangForC(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("clang"); err != nil {
		t.Skip("no clang")
	}
}

// The programs of main's go/c_import_test.go and go/c_array_test.go that
// say most about how the checker sees C, with `use go:fmt`, which the
// native target's host packages answer.
var cCheckPrograms = []struct {
	name, manifest string
	files          map[string]string
}{
	{"project directory", "", map[string]string{
		"ffi/point/point.h": `typedef struct { double x, y; } pt;
pt mid(pt a, pt b);
int length(const char *s);
char *greet(const char *name);
void scale(pt *p, double by);
int fill(int *out);
#define LIMIT 7
`,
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
`}},
	{"library by headers", "\n[c.libc]\nheaders = [\"stdlib.h\", \"string.h\"]\n", map[string]string{
		"main.ard": "use c:libc\nuse go:fmt\n\nfn main() {\n  fmt::Println(libc::strlen(\"hello\"), libc::abs(-3))\n}\n",
	}},
	{"a name Ard cannot use", "", map[string]string{
		"ffi/point/point.h": "#define DONE ((void (*)(void *))-1)\n",
		"main.ard":          "use c:ffi/point\n\nfn main() {\n  let done = point::DONE\n}\n",
	}},
	{"what it cannot find", "", map[string]string{
		"ffi/point/point.h": "int length(const char *s);\n",
		"main.ard":          "use c:ffi/point\nuse c:sqlite3\n\nfn main() {\n  point::nowhere()\n}\n",
	}},
	{"exports and handles", "", map[string]string{
		"ffi/events/events.h": "#include <stdint.h>\nvoid fire(int32_t code);\ndouble measure(void);\nvoid listen(uintptr_t context);\nvoid emit(int32_t code);\nconst char *label(void);\n",
		"main.ard": `use ard/c
use c:ffi/events
use go:fmt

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
`}},
	{"function pointers", "", map[string]string{
		"ffi/callback/callback.h": "typedef void (*visit_fn)(void *context, int value);\nvoid sort_values(int (*compare)(const void *, const void *));\nvoid each_value(visit_fn visit, void *context);\nint read_int(const void *p);\n",
		"main.ard": `use ard/c
use c:ffi/callback

fn unexported(a: c::Pointer, b: c::Pointer) Int32 {
  callback::read_int(a) - callback::read_int(b)
}

#export
fn exported(a: c::Pointer, b: c::Pointer) Int32 {
  callback::read_int(a) - callback::read_int(b)
}

#export
fn visit(context: c::Handle<fn(Int32)>, value: Int32) {
  context.value()(value)
}

fn main() {
  callback::sort_values(exported)
  callback::sort_values(unexported)
  let held = exported
  callback::sort_values(held)
  let h = c::handle<fn(Int32)>(fn(value: Int32) {})
  callback::each_value(visit, h)
}
`}},
}

const cArrayHeader = `typedef struct { double x, y; } pt;
double sum(const double *xs, int n);
void squares(double *out, int n);
void sort_ints(int *xs, int n);
double sum_x(const pt *ps, int n);
int first_or(const int *xs, int n, int fallback);
double *make_range(int n);
void name_all(const char **out, int n);
int count_null(void **ps, int n);
`

func init() {
	cCheckPrograms = append(cCheckPrograms, struct {
		name, manifest string
		files          map[string]string
	}{"arrays", "", map[string]string{"ffi/arr/arr.h": cArrayHeader, "main.ard": `use ard/c
use c:ffi/arr
use go:fmt

fn main() {
  let xs = [1.0, 2.0, 3.5]
  fmt::Println(arr::sum(xs, 3))
  mut squares: [Float64] = [5.0, 5.0, 5.0, 5.0]
  arr::squares(&mut squares, 4)
  let copied: [Int32] = [3, 1, 2]
  arr::sort_ints(copied, 3)
  mut one = 7.0
  arr::squares(&mut one, 1)
  let points = [arr::pt{x: 1.0, y: 9.0}, arr::pt{x: 2.5, y: 9.0}]
  fmt::Println(arr::sum_x(points, 2))
  fmt::Println(arr::first_or([4], 1, 0), arr::first_or(&mut [6], 1, 0), arr::first_or([], 0, -3), arr::sum([1.5, 2.0], 2))
  let named = &mut [c::null(), c::null()]
  arr::name_all(named, 2)
  let range = arr::make_range(4)
  fmt::Println(c::list<Float64>(range, 4))
}
`}})
	for _, expr := range []string{
		`arr::sum(["a"], 1)`, `arr::sum([1, 2], 2)`, `arr::sum(ints, 2)`, `arr::sum(1.0, 1)`,
		`arr::squares(&one, 1)`, `arr::squares(&floats, 2)`, `arr::first_or(&[4], 1, 0)`,
		`c::list<Str>(c::null(), 0)`, `c::list<[Int32]>(c::null(), 0)`,
	} {
		cCheckPrograms = append(cCheckPrograms, struct {
			name, manifest string
			files          map[string]string
		}{"rejects " + expr, "", map[string]string{"ffi/arr/arr.h": cArrayHeader,
			"main.ard": "use ard/c\nuse c:ffi/arr\n\nfn main() {\n  let one = 7.0\n  let floats = [5.0, 5.0]\n  let ints = [1, 2]\n  let r = " + expr + "\n}\n"}})
	}
}

// The checker sees a C import on the native target as it does on the Go
// target: what clang reads is what cgo reads, through the same Go binding,
// so each program gets the same diagnostics, word for word, or none.
func TestCImportsCheckAsOnTheGoTarget(t *testing.T) {
	requireClangForC(t)
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("the Go target's check needs the go command")
	}
	t.Setenv("ARD_CACHE_DIR", filepath.Join(t.TempDir(), "cache"))
	for _, program := range cCheckPrograms {
		// cgo takes only a plain path for a project's C directory.
		name := strings.Map(func(r rune) rune {
			if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == ' ' || r == '_' {
				return r
			}
			return -1
		}, program.name)
		t.Run(name, func(t *testing.T) {
			mainPath := writeCProject(t, program.manifest, program.files)
			native := checkCProject(t, mainPath, NewHostResolver())
			goTarget := checkCProject(t, mainPath, nil)
			if program.name == "a name Ard cannot use" {
				// A name a C import cannot give Ard is C's, not Go's:
				// `sqlite3::SQLITE_TRANSIENT`, a macro that casts -1 to a
				// function pointer, was "Go function
				// `sqlite3::SQLITE_TRANSIENT` cannot be represented in
				// Ard". Why differs: clang reads the macro's value on the
				// native target, and cgo says nothing of it on the Go one.
				for _, out := range []string{native, goTarget} {
					if !strings.Contains(out, "C name `point::DONE` cannot be represented in Ard") || strings.Contains(out, "Unsupported Go") {
						t.Fatalf("native:\n%s\nGo target:\n%s", native, goTarget)
					}
				}
				return
			}
			if native != goTarget {
				t.Fatalf("native:\n%s\nGo target:\n%s", native, goTarget)
			}
		})
	}
}
