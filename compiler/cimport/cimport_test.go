package cimport

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/akonwi/ard/compiler/manifest"
	"github.com/akonwi/ard/compiler/platform"
)

const testHeader = `#include <stddef.h>
#include <stdbool.h>
typedef struct { double x, y; } nt_point;
typedef struct sqlite3 sqlite3;
typedef enum { NT_ARROW, NT_TEXT, NT_HAND } nt_cursor;
typedef void (*nt_callback)(int code, void *data);
struct nt_node { int value; struct nt_node *next; };
typedef struct { int type; char name[16]; } nt_rec;
void nt_run(const char *title, double width, double height);
nt_point nt_center(nt_point a, nt_point b);
char *nt_clipboard(void);
int sqlite3_open(const char *filename, sqlite3 **db);
bool nt_flag(unsigned char c, size_t n);
void nt_listen(nt_callback cb, void *data);
struct nt_node *nt_first(void);
int nt_printf(const char *format, ...);
extern int nt_count;
#define NT_VERSION 3
#define NT_PI 3.5
#define NT_NAME "nano"
`

func requireCC(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("cc"); err != nil {
		t.Skip("no C compiler")
	}
}

func resolveTestHeader(t *testing.T, names ...string) *Decls {
	t.Helper()
	requireCC(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "api.h"), []byte(testHeader), 0o644); err != nil {
		t.Fatal(err)
	}
	preamble, err := Preamble(Import{Name: "ffi/api", Dir: dir}, platform.Of(runtime.GOOS, runtime.GOARCH))
	if err != nil {
		t.Fatal(err)
	}
	decls, err := Resolve(context.Background(), Request{Preamble: preamble, Names: names, Env: os.Environ()})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	return decls
}

// describe spells a type compactly for comparisons.
func describe(t *Type) string {
	switch t.Kind {
	case Void:
		return "void"
	case Bool:
		return "bool"
	case Int:
		sign := "u"
		if t.Signed {
			sign = "i"
		}
		return t.Name + ":" + sign + itoa(t.Bits)
	case Float:
		return t.Name + ":f" + itoa(t.Bits)
	case Pointer:
		if t.Elem.Kind == Struct && t.Elem.Name != "" {
			return "*" + t.Elem.Name
		}
		return "*" + describe(t.Elem)
	case Array:
		return "[" + itoa(int(t.Len)) + "]" + describe(t.Elem)
	case Struct:
		var fields []string
		for _, f := range t.Fields {
			fields = append(fields, f.Name+" "+describe(f.Type))
		}
		return t.Name + "{" + strings.Join(fields, ", ") + "}"
	case Opaque:
		return "opaque " + t.Name
	case FuncPointer:
		return "fn " + t.Name
	}
	return "?"
}

// itoa pads to two digits, so i08 and i64 line up in expectations.
func itoa(n int) string {
	return fmt.Sprintf("%02d", n)
}

func TestResolveFindsFunctionsTypesConstantsAndVariables(t *testing.T) {
	decls := resolveTestHeader(t,
		"nt_run", "nt_center", "nt_clipboard", "sqlite3_open", "nt_flag", "nt_listen", "nt_first",
		"nt_point", "sqlite3", "nt_cursor", "nt_rec", "nt_callback",
		"NT_TEXT", "NT_VERSION", "NT_PI", "NT_NAME", "nt_count")
	if len(decls.Unknown) != 0 {
		t.Fatalf("Unknown = %v", decls.Unknown)
	}
	signature := func(name string) string {
		f := decls.Functions[name]
		if f == nil {
			return "missing"
		}
		var params []string
		for _, p := range f.Params {
			params = append(params, describe(p))
		}
		return "(" + strings.Join(params, ", ") + ") " + describe(f.Result)
	}
	for name, want := range map[string]string{
		"nt_run":       "(*char:i08, double:f64, double:f64) void",
		"nt_center":    "(nt_point{x double:f64, y double:f64}, nt_point{x double:f64, y double:f64}) nt_point{x double:f64, y double:f64}",
		"nt_clipboard": "() *char:i08",
		"sqlite3_open": "(*char:i08, **opaque struct sqlite3) int:i32",
		"nt_flag":      "(unsigned char:u08, size_t:u64) bool",
		"nt_listen":    "(fn , *void) void",
		"nt_first":     "() *struct nt_node",
	} {
		if runtime.GOARCH == "arm64" && runtime.GOOS == "linux" {
			// char is unsigned on Linux arm64.
			want = strings.ReplaceAll(want, "char:i08", "char:u08")
		}
		if got := signature(name); got != want {
			t.Errorf("%s = %s\n want %s", name, got, want)
		}
	}
	if next := decls.Functions["nt_first"].Result.Elem.Fields[1]; next.Name != "next" || next.Type.Elem != decls.Functions["nt_first"].Result.Elem {
		t.Errorf("a struct that points to itself should point to the same Type: %+v", next)
	}
	for name, want := range map[string]string{
		"nt_point":    "nt_point{x double:f64, y double:f64}",
		"sqlite3":     "opaque sqlite3",
		"nt_cursor":   "nt_cursor:u32",
		"nt_rec":      "nt_rec{type int:i32, name [16]char:i08}",
		"nt_callback": "fn nt_callback",
	} {
		if runtime.GOARCH == "arm64" && runtime.GOOS == "linux" {
			want = strings.ReplaceAll(want, "char:i08", "char:u08")
		}
		if got := describe(decls.Types[name]); got != want {
			t.Errorf("type %s = %s\n want %s", name, got, want)
		}
	}
	for name, want := range map[string]string{"NT_TEXT": "1", "NT_VERSION": "3", "NT_PI": "3.5", "NT_NAME": `"nano"`} {
		if got := decls.Constants[name].Value; got == nil || got.String() != want {
			t.Errorf("constant %s = %v, want %s", name, got, want)
		}
	}
	if got := decls.Functions["sqlite3_open"].Params[1].Elem.Elem.Tag; got != "struct_sqlite3" {
		t.Errorf("sqlite3_open's struct tag = %q, want struct_sqlite3", got)
	}
	if got := decls.Types["sqlite3"].Tag; got != "struct_sqlite3" {
		t.Errorf("sqlite3's struct tag = %q, want struct_sqlite3", got)
	}
	if got := decls.Variables["nt_count"]; got == nil || describe(got) != "int:i32" {
		t.Errorf("variable nt_count = %v", got)
	}
}

// A struct reached only through a pointer is named by its typedef, when
// the typedef has the struct's name, though the program does not name it
// (ADR 0135).
func TestResolveNamesTypedPointersByTheirTypedefs(t *testing.T) {
	decls := resolveTestHeader(t, "sqlite3_open")
	if got := decls.Types["sqlite3"]; got == nil || got.Kind != Opaque || got.Tag != "struct_sqlite3" {
		t.Fatalf("Types[sqlite3] = %+v, want the opaque struct sqlite3", got)
	}
	if len(decls.Unknown) != 0 {
		t.Fatalf("Unknown = %v", decls.Unknown)
	}
}

func TestResolveReportsNamesItCannotUse(t *testing.T) {
	decls := resolveTestHeader(t, "nt_run", "nt_missing", "nt_printf", "NT_VERSION")
	if decls.Functions["nt_run"] == nil || decls.Constants["NT_VERSION"].Value == nil {
		t.Fatalf("the names the header declares were lost: %+v", decls)
	}
	if why := decls.Unknown["nt_missing"]; !strings.Contains(why, "do not declare") {
		t.Errorf("nt_missing: %q", why)
	}
	if why := decls.Unknown["nt_printf"]; !strings.Contains(why, "variadic") {
		t.Errorf("nt_printf: %q", why)
	}
}

func TestResolveReportsAMissingHeader(t *testing.T) {
	requireCC(t)
	preamble, err := Preamble(Import{Name: "nothere", Config: manifest.CConfig{Headers: []string{"ard_no_such_header.h"}}}, platform.Of(runtime.GOOS, runtime.GOARCH))
	if err != nil {
		t.Fatal(err)
	}
	_, err = Resolve(context.Background(), Request{Preamble: preamble, Names: []string{"f"}, Env: os.Environ()})
	if err == nil || !strings.Contains(err.Error(), "ard_no_such_header.h") {
		t.Fatalf("Resolve error = %v, want one naming the header", err)
	}
}

func TestPreambleSelectsFlagsForThePlatform(t *testing.T) {
	config := manifest.CConfig{
		PkgConfig: "sqlite3",
		Headers:   []string{"sqlite3.h"},
		Flags:     manifest.CFlags{CFlags: []string{"-DARD=1"}},
		Platforms: map[string]manifest.CFlags{
			"darwin": {LDFlags: []string{"-framework Metal"}},
			"linux":  {LDFlags: []string{"-lm"}},
		},
	}
	got, err := Preamble(Import{Name: "sqlite3", Config: config}, platform.Platform{OS: "darwin", Arch: "arm64"})
	if err != nil {
		t.Fatal(err)
	}
	want := "#cgo CFLAGS: -DARD=1\n#cgo LDFLAGS: -framework Metal\n#cgo pkg-config: sqlite3\n#include <sqlite3.h>\n"
	if got != want {
		t.Fatalf("Preamble =\n%s\nwant\n%s", got, want)
	}
}

// TestTypedPointerCorpus reads testdata/typed-pointers, the corpus that
// says how any reader of C headers names typed pointers (ADR 0135), and
// compares cgo's view with expected.txt.
func TestTypedPointerCorpus(t *testing.T) {
	requireCC(t)
	dir := filepath.Join("testdata", "typed-pointers")
	preamble, err := Preamble(Import{Name: "ffi/corpus", Dir: mustAbs(t, dir)}, platform.Of(runtime.GOOS, runtime.GOARCH))
	if err != nil {
		t.Fatal(err)
	}
	names := []string{"store_open", "store_close", "tag_id", "widget_new", "blob_free", "store_first", "store_each", "point_move", "holder_size", "store_grid", "struct_holder"}
	decls, err := Resolve(context.Background(), Request{Preamble: preamble, Names: names, Env: os.Environ()})
	if err != nil {
		t.Fatal(err)
	}
	if len(decls.Unknown) > 0 {
		t.Fatalf("Unknown = %v", decls.Unknown)
	}
	got := TypedPointerView(decls)
	want, err := os.ReadFile(filepath.Join(dir, "expected.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Fatalf("view =\n%s\nwant\n%s", got, want)
	}
}

func mustAbs(t *testing.T, path string) string {
	t.Helper()
	abs, err := filepath.Abs(path)
	if err != nil {
		t.Fatal(err)
	}
	return abs
}
