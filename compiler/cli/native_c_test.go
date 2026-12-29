package cli

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/akonwi/ard/compiler/checker"
	"github.com/akonwi/ard/compiler/platform"
)

// The native target calls a project's C through `use c:` (ADR 0136): the
// first slice, of numbers, strings and pointers.

func requireNativeC(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("cc"); err != nil {
		t.Skip("no C compiler")
	}
	if _, err := exec.LookPath("clang"); err != nil {
		if _, err := exec.LookPath("zig"); err != nil {
			t.Skip("no clang or zig to read headers with")
		}
	}
}

// writeNativeCProject writes a native project with files, and returns its
// main.ard. withoutCollector turns the collector off.
func writeNativeCProject(t *testing.T, manifest string, withoutCollector bool, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	text := "name = \"capp\"\nard = \">= 0.1.0\"\ntarget = \"native\"\n"
	if withoutCollector {
		text += "\n[native]\ncollector = false\n"
	}
	files["ard.toml"] = text + manifest
	for name, content := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, path, []byte(content))
	}
	return filepath.Join(root, "main.ard")
}

// runNativeCProject builds the project at mainPath and runs it, returning
// what it printed.
func runNativeCProject(t *testing.T, mainPath string) string {
	t.Helper()
	binary := filepath.Join(t.TempDir(), "program")
	if err := buildNativeBinary(mainPath, binary, checker.BuildOptions{}); err != nil {
		t.Fatalf("build: %v", err)
	}
	out, err := exec.Command(binary).CombinedOutput()
	if err != nil {
		t.Fatalf("run: %v\n%s", err, out)
	}
	return string(out)
}

// eachCollector runs a test with the collector on and off.
func eachCollector(t *testing.T, test func(t *testing.T, withoutCollector bool)) {
	t.Run("collected", func(t *testing.T) { test(t, false) })
	t.Run("without a collector", func(t *testing.T) { test(t, true) })
}

const numbersHeader = `#include <stdbool.h>
#include <stddef.h>
#include <stdint.h>
typedef enum { LOW = -2, MID, HIGH = 7 } level;
int8_t add_i8(int8_t a, int8_t b);
uint8_t add_u8(uint8_t a, uint8_t b);
int16_t add_i16(int16_t a, int16_t b);
uint16_t add_u16(uint16_t a, uint16_t b);
int add_int(int a, int b);
unsigned add_uint(unsigned a, unsigned b);
int64_t add_i64(int64_t a, int64_t b);
uint64_t add_u64(uint64_t a, uint64_t b);
long add_long(long a, long b);
size_t add_size(size_t a, size_t b);
float half(float x);
double scale(double x, double by);
bool both(bool a, bool b);
level next(level l);
void count(void);
int counted(void);
int fill(int *out);
void swap(double *a, double *b);
#define LIMIT 7
#define BIG 5000000000L
#define SHIFTED (1 << 4)
#define RATIO 2.5
#define GREETING "hello from C"
`

const numbersSource = `#include "numbers.h"
int8_t add_i8(int8_t a, int8_t b) { return a + b; }
uint8_t add_u8(uint8_t a, uint8_t b) { return a + b; }
int16_t add_i16(int16_t a, int16_t b) { return a + b; }
uint16_t add_u16(uint16_t a, uint16_t b) { return a + b; }
int add_int(int a, int b) { return a + b; }
unsigned add_uint(unsigned a, unsigned b) { return a + b; }
int64_t add_i64(int64_t a, int64_t b) { return a + b; }
uint64_t add_u64(uint64_t a, uint64_t b) { return a + b; }
long add_long(long a, long b) { return a + b; }
size_t add_size(size_t a, size_t b) { return a + b; }
float half(float x) { return x / 2; }
double scale(double x, double by) { return x * by; }
bool both(bool a, bool b) { return a && b; }
level next(level l) { return l == HIGH ? LOW : l + 1; }
static int calls;
void count(void) { calls++; }
int counted(void) { return calls; }
int fill(int *out) { *out = 42; return 1; }
void swap(double *a, double *b) { double t = *a; *a = *b; *b = t; }
`

func TestNativeCallsCOverNumbers(t *testing.T) {
	requireNativeC(t)
	eachCollector(t, func(t *testing.T, withoutCollector bool) {
		mainPath := writeNativeCProject(t, "", withoutCollector, map[string]string{
			"ffi/numbers/numbers.h": numbersHeader,
			"ffi/numbers/numbers.c": numbersSource,
			"main.ard": `use ard/io
use c:ffi/numbers

let start = numbers::add_int(40, 2)

fn main() {
  io::print("{numbers::add_i8(100, 27)} {numbers::add_u8(200, 55)} {numbers::add_i16(-3, 1)} {numbers::add_u16(65000, 535)}")
  io::print("{numbers::add_int(start, 1)} {numbers::add_uint(1, 2)} {numbers::add_i64(5000000000, 1)} {numbers::add_u64(1, 1)}")
  io::print("{numbers::add_long(-1, -2)} {numbers::add_size(3, 4)}")
  io::print("{numbers::half(3.0)} {numbers::scale(1.5, 4.0)}")
  io::print("{numbers::both(true, false)} {numbers::both(true, true)}")
  io::print("{numbers::next(numbers::HIGH)} {numbers::next(numbers::MID)}")
  numbers::count()
  numbers::count()
  io::print("{numbers::counted()}")
  mut n: Int32 = 0
  let filled = numbers::fill(&mut n)
  io::print("{n} {filled == 1} {filled < numbers::LIMIT}")
  mut a = 1.5
  mut b = 2.5
  numbers::swap(&mut a, &mut b)
  io::print("{a} {b}")
  let big: Int64 = numbers::BIG
  io::print("{big} {numbers::SHIFTED} {numbers::RATIO} {numbers::GREETING}")
}
`,
		})
		got := runNativeCProject(t, mainPath)
		want := "127 255 -2 65535\n43 3 5000000001 2\n-3 7\n1.5 6\nfalse true\n-2 0\n2\n42 true true\n2.5 1.5\n5000000000 16 2.5 hello from C\n"
		if got != want {
			t.Fatalf("output =\n%s\nwant\n%s", got, want)
		}
	})
}

const textHeader = `#include <stddef.h>
typedef struct store store;
int length(const char *s);
char *greet(const char *name);
const char *label(void);
store *store_open(const char *name);
const char *store_name(store *s);
void store_close(store *s);
void *thing(void);
int is_thing(void *p);
typedef struct widget widget;
widget *widget_new(void);
`

const textSource = `#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include "text.h"
struct store { char name[32]; };
int length(const char *s) { return (int)strlen(s); }
char *greet(const char *name) { char *r = malloc(64); snprintf(r, 64, "hi %s", name); return r; }
const char *label(void) { return "a label"; }
store *store_open(const char *name) { store *s = malloc(sizeof *s); snprintf(s->name, sizeof s->name, "%s", name); return s; }
const char *store_name(store *s) { return s->name; }
void store_close(store *s) { free(s); }
static int the_thing;
void *thing(void) { return &the_thing; }
int is_thing(void *p) { return p == &the_thing; }
struct widget { int size; };
widget *widget_new(void) { return malloc(sizeof(widget)); }
`

func TestNativeCallsCOverStringsAndPointers(t *testing.T) {
	requireNativeC(t)
	eachCollector(t, func(t *testing.T, withoutCollector bool) {
		mainPath := writeNativeCProject(t, "", withoutCollector, map[string]string{
			"ffi/text/text.h": textHeader,
			"ffi/text/text.c": textSource,
			"main.ard": `use ard/c
use ard/io
use c:ffi/text

fn main() {
  io::print("{text::length("four")} {text::length("")}")
  let greeting = text::greet("ard")
  io::print(c::string(greeting).or("NULL"))
  io::print(c::string(greeting, 2).or("NULL"))
  io::print("{text::length(greeting)}")
  c::free(greeting)
  io::print(c::string(text::label()).or("NULL"))
  let s = text::store_open("mine")
  io::print(c::string(text::store_name(s)).or("NULL"))
  text::store_close(s)
  let p = text::thing()
  io::print("{text::is_thing(p)} {text::is_thing(c::null())}")
  io::print("{c::is_null(c::null())} {c::is_null(p)}")
  io::print(c::string(c::null()).or("NULL"))
  let kept = [p, c::null()]
  io::print("{kept.size()}")
}
`,
		})
		got := runNativeCProject(t, mainPath)
		want := "4 0\nhi ard\nhi\n6\na label\nmine\n1 0\ntrue false\nNULL\n2\n"
		if got != want {
			t.Fatalf("output =\n%s\nwant\n%s", got, want)
		}
	})
}

func TestNativeCallsALibraryByItsHeaders(t *testing.T) {
	requireNativeC(t)
	mainPath := writeNativeCProject(t, "\n[c.libc]\nheaders = [\"stdlib.h\", \"string.h\", \"math.h\"]\nldflags = [\"-lm\"]\n", false, map[string]string{
		"main.ard": `use ard/io
use c:libc

fn main() {
  io::print("{libc::strlen("hello")} {libc::abs(-3)} {libc::sqrt(16.0)} {libc::EXIT_FAILURE}")
}
`,
	})
	if got, want := runNativeCProject(t, mainPath), "5 3 4 1\n"; got != want {
		t.Fatalf("output = %q, want %q", got, want)
	}
}

// A library pkg-config knows is found and linked with its flags.
func TestNativeCallsALibraryPkgConfigKnows(t *testing.T) {
	requireNativeC(t)
	if err := exec.Command("pkg-config", "--exists", "zlib").Run(); err != nil {
		t.Skip("no pkg-config, or no zlib for it")
	}
	eachCollector(t, func(t *testing.T, withoutCollector bool) {
		mainPath := writeNativeCProject(t, "\n[c.zlib]\npkg_config = \"zlib\"\n", withoutCollector, map[string]string{
			"main.ard": `use ard/c
use ard/io
use c:zlib

fn main() {
  let version = c::string(zlib::zlibVersion()).or("")
  io::print("{version.size() > 0} {zlib::crc32(0, c::null(), 0)}")
}
`,
		})
		if got, want := runNativeCProject(t, mainPath), "true 0\n"; got != want {
			t.Fatalf("output = %q, want %q", got, want)
		}
	})
}

// What the checker warns of on C's types (ADR 0135) reaches a native
// build, since the checker is the one both targets share.
func TestNativeBuildsWarnOfCsTypes(t *testing.T) {
	requireNativeC(t)
	mainPath := writeNativeCProject(t, "", false, map[string]string{
		"ffi/text/text.h": textHeader,
		"ffi/text/text.c": textSource,
		"main.ard": `use ard/c
use c:ffi/text

fn main() {
  let w = text::widget_new()
  text::store_close(w)
}
`,
	})
	stderr := captureStderr(t, func() {
		if err := buildNativeBinary(mainPath, filepath.Join(t.TempDir(), "program"), checker.BuildOptions{}); err != nil {
			t.Fatalf("build: %v", err)
		}
	})
	if !strings.Contains(stderr, "Pointers to different C structs") || !strings.Contains(stderr, "text::widget") {
		t.Fatalf("the build said nothing of C's types:\n%s", stderr)
	}
}

const pointHeader = `typedef struct { double x, y; } pt;
pt mid(pt a, pt b);
double sum(const double *xs, int n);
void fill(double *out, int n);
int twice(int x);
`

const pointSource = `#include "point.h"
pt mid(pt a, pt b) { pt r = {(a.x + b.x) / 2, (a.y + b.y) / 2}; return r; }
double sum(const double *xs, int n) { double s = 0; for (int i = 0; i < n; i++) s += xs[i]; return s; }
void fill(double *out, int n) { for (int i = 0; i < n; i++) out[i] = i; }
int twice(int x) { return 2 * x; }
`

// What ADR 0092 and 0094 give C that this slice does not yet is refused,
// by name, and not built wrong.
func TestNativeRefusesWhatItDoesNotCallCWithYet(t *testing.T) {
	requireNativeC(t)
	tests := []struct {
		name, main string
		files      map[string]string
		want       string
	}{
		{
			name: "a C struct",
			main: "use c:ffi/point\nuse ard/io\n\nfn main() {\n  let m = point::mid(point::pt{x: 1.0, y: 2.0}, point::pt{x: 3.0, y: 6.0})\n  io::print(\"{m.x}\")\n}\n",
			want: "C structs are not passed on the native target yet: point::pt",
		},
		{
			name: "a list for a pointer",
			main: "use c:ffi/point\n\nfn main() {\n  let total = point::sum([1.0, 2.0], 2)\n}\n",
			want: "lists are not passed to C on the native target yet (ADR 0094): point::sum",
		},
		{
			name: "a list C fills",
			main: "use c:ffi/point\n\nfn main() {\n  mut xs: [Float64] = [0.0, 0.0]\n  point::fill(&mut xs, 2)\n}\n",
			want: "lists are not passed to C on the native target yet (ADR 0094): point::fill",
		},
		{
			name: "a C function as a value",
			main: "use c:ffi/point\n\nfn main() {\n  let f = point::twice\n  let n = f(2)\n}\n",
			want: "a C function is not held as a value on the native target yet: twice",
		},
		{
			name: "a list from C",
			main: "use ard/c\n\nfn main() {\n  let xs = c::list<Float64>(c::null(), 0)\n}\n",
			want: "c::list is not available on the native target yet (ADR 0094)",
		},
		{
			name: "a handle",
			main: "use ard/c\n\nfn main() {\n  let h = c::handle<Int>(1)\n  h.delete()\n}\n",
			want: "c::Handle is not available on the native target yet",
		},
		{
			name: "a function for C to call",
			main: "use c:ffi/point\n\n#export\nfn on_code(code: Int32) {}\n\nfn main() {\n  let total = point::sum(c::null(), 0)\n}\n",
			want: "`#export` is not read on the native target yet: on_code",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			main := tt.main
			if strings.Contains(main, "c::null") && !strings.Contains(main, "use ard/c") {
				main = "use ard/c\n" + main
			}
			mainPath := writeNativeCProject(t, "", false, map[string]string{
				"ffi/point/point.h": pointHeader,
				"ffi/point/point.c": pointSource,
				"main.ard":          main,
			})
			var err error
			stderr := captureStderr(t, func() {
				err = buildNativeBinary(mainPath, filepath.Join(t.TempDir(), "program"), checker.BuildOptions{})
			})
			if err == nil || !strings.Contains(err.Error()+stderr, tt.want) {
				t.Fatalf("build: %v\n%s\nwant an error with %q", err, stderr, tt.want)
			}
		})
	}
}

// What an import needs that this slice does not build is refused at the
// `use` line, by name.
func TestNativeRefusesCImportsItCannotBuild(t *testing.T) {
	requireNativeC(t)
	tests := []struct {
		name     string
		manifest string
		files    map[string]string
		build    checker.BuildOptions
		want     string
	}{
		{
			name:  "C++ sources",
			files: map[string]string{"ffi/point/point.h": pointHeader, "ffi/point/point.cc": "extern \"C\" int f() { return 1; }\n"},
			want:  "the native target builds only C sources so far, not ffi/point/point.cc",
		},
		{
			name:     "pkg-config for another system",
			manifest: "\n[c.zlib]\npkg_config = \"zlib\"\n",
			files:    map[string]string{},
			build:    checker.BuildOptions{Platform: otherPlatform()},
			want:     "pkg_config gives the flags of zlib for the system doing the build",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.files["main.ard"] = "use c:" + map[bool]string{true: "zlib", false: "ffi/point"}[tt.manifest != ""] + "\n\nfn main() {}\n"
			mainPath := writeNativeCProject(t, tt.manifest, false, tt.files)
			stderr := captureStderr(t, func() {
				_, _ = loadNativeProgram(os.Stderr, mainPath, tt.build)
			})
			if !strings.Contains(stderr, tt.want) {
				t.Fatalf("diagnostics:\n%s\nwant %q", stderr, tt.want)
			}
		})
	}
}

// A machine with neither clang nor zig is told what to install.
func TestNativeCImportsNameWhatReadsHeaders(t *testing.T) {
	if _, err := exec.LookPath("cc"); err != nil {
		t.Skip("no C compiler")
	}
	// A compiler that is not clang, and a PATH with no clang or zig on it.
	bin := t.TempDir()
	writeTestFile(t, filepath.Join(bin, "gcc"), []byte("#!/bin/sh\necho 'gcc (GCC) 14.1.0'\n"))
	if err := os.Chmod(filepath.Join(bin, "gcc"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	t.Setenv("CC", "gcc")
	mainPath := writeNativeCProject(t, "", false, map[string]string{
		"ffi/point/point.h": pointHeader,
		"main.ard":          "use c:ffi/point\n\nfn main() {\n  let total = point::sum(c::null(), 0)\n}\n",
	})
	stderr := captureStderr(t, func() {
		_, _ = loadNativeProgram(os.Stderr, mainPath, checker.BuildOptions{})
	})
	if !strings.Contains(stderr, "reading the headers of a C import needs clang or zig, and neither was found: install clang, or zig, or set CC to a clang") {
		t.Fatalf("diagnostics:\n%s", stderr)
	}
}

// otherPlatform is a platform other than the one running the tests.
func otherPlatform() platform.Platform {
	if runtime.GOOS == "linux" {
		return platform.Platform{OS: "darwin", Arch: "arm64"}
	}
	return platform.Platform{OS: "linux", Arch: "amd64"}
}

// A program built for another system with zig (ADR 0129) has its headers
// read for that system: C's long is 32 bits on Windows, so the Int32 below
// checks there, and not on a 64-bit Linux or macOS.
func TestNativeCrossBuildsReadHeadersForTheTarget(t *testing.T) {
	requireNativeC(t)
	if _, err := exec.LookPath("zig"); err != nil {
		t.Skip("no zig")
	}
	t.Setenv("CC", "")
	files := map[string]string{
		"ffi/sizes/sizes.h": "long twice(long x);\n",
		"ffi/sizes/sizes.c": "#include \"sizes.h\"\nlong twice(long x) { return 2 * x; }\n",
		"main.ard":          "use ard/io\nuse c:ffi/sizes\n\nfn main() {\n  let n: Int32 = sizes::twice(21)\n  io::print(\"{n}\")\n}\n",
	}
	mainPath := writeNativeCProject(t, "", false, files)
	output := filepath.Join(t.TempDir(), "program.exe")
	if err := buildNativeBinary(mainPath, output, checker.BuildOptions{Platform: platform.Platform{OS: "windows", Arch: "amd64"}}); err != nil {
		t.Fatalf("build for windows/amd64: %v", err)
	}
	if data, err := os.ReadFile(output); err != nil || !bytes.HasPrefix(data, []byte("MZ")) {
		t.Fatalf("not a Windows program: %v", err)
	}
	stderr := captureStderr(t, func() {
		err := buildNativeBinary(mainPath, filepath.Join(t.TempDir(), "program"), checker.BuildOptions{Platform: platform.Platform{OS: "linux", Arch: "amd64"}})
		if err == nil {
			t.Error("a build for linux/amd64 should not check: long is Int64 there")
		}
	})
	if !strings.Contains(stderr, "Int64") {
		t.Fatalf("diagnostics for linux/amd64:\n%s", stderr)
	}
}

// A C file is compiled again when a header it includes from a
// subdirectory of its import changes, and not otherwise.
func TestNativeCImportsRebuildWhenANestedHeaderChanges(t *testing.T) {
	requireNativeC(t)
	t.Setenv("ARD_CACHE_DIR", t.TempDir())
	mainPath := writeNativeCProject(t, "", false, map[string]string{
		"ffi/value/value.h":        "int value(void);\n",
		"ffi/value/value.c":        "#include \"value.h\"\n#include \"inner/answer.h\"\nint value(void) { return ANSWER; }\n",
		"ffi/value/inner/answer.h": "#define ANSWER 1\n",
		"main.ard":                 "use ard/io\nuse c:ffi/value\n\nfn main() {\n  io::print(\"{value::value()}\")\n}\n",
	})
	if got := runNativeCProject(t, mainPath); got != "1\n" {
		t.Fatalf("first build printed %q", got)
	}
	writeTestFile(t, filepath.Join(filepath.Dir(mainPath), "ffi", "value", "inner", "answer.h"), []byte("#define ANSWER 2\n"))
	if got := runNativeCProject(t, mainPath); got != "2\n" {
		t.Fatalf("after the nested header changed, the program printed %q", got)
	}
}

// A fiber in a C call keeps its worker, but the collector does not wait
// for it: here C waits for a flag that another fiber sets only after
// allocating enough for the collector to run many times. If the collector
// waited for the call, neither would ever finish.
func TestNativeCCallsLetTheCollectorRun(t *testing.T) {
	requireNativeC(t)
	mainPath := writeNativeCProject(t, "", false, map[string]string{
		"ffi/flag/flag.h": "void wait_flag(void);\nvoid set_flag(void);\n",
		"ffi/flag/flag.c": "#include <stdatomic.h>\n#include <unistd.h>\n#include \"flag.h\"\nstatic _Atomic int flag;\nvoid wait_flag(void) { while (!atomic_load(&flag)) usleep(1000); }\nvoid set_flag(void) { atomic_store(&flag, 1); }\n",
		"main.ard": `use ard/async
use ard/io
use c:ffi/flag

fn main() {
  async::start(fn() {
    mut kept: [Str] = []
    for i in 1..400000 {
      let items = &mut kept
      items.push("item-{i}")
      if items.size() > 1000 {
        kept = []
      }
    }
    flag::set_flag()
  })
  flag::wait_flag()
  io::print("done")
}
`,
	})
	binary := filepath.Join(t.TempDir(), "program")
	if err := buildNativeBinary(mainPath, binary, checker.BuildOptions{}); err != nil {
		t.Fatalf("build: %v", err)
	}
	cmd := exec.Command(binary)
	cmd.Env = append(os.Environ(), "ARD_THREADS=2")
	done := make(chan error, 1)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err != nil || out.String() != "done\n" {
			t.Fatalf("run: %v\n%s", err, out.String())
		}
	case <-time.After(20 * time.Second):
		cmd.Process.Kill()
		t.Fatal("the program did not finish: the collector waited for C")
	}
}
