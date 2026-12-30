package cli

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/akonwi/ard/compiler/checker"
)

// The native target passes C structs, and lists as C arrays (ADR 0136):
// what ADR 0092 and ADR 0094 give the Go target.

// runNativeCChecked builds the project at mainPath and runs it, returning
// what it printed. A collected program runs with a collection at every
// allocation, so that whatever C is handed that the collector does not
// see is gone at once. One without a collector must free everything it
// made.
func runNativeCChecked(t *testing.T, mainPath string, withoutCollector bool) string {
	t.Helper()
	binary := filepath.Join(t.TempDir(), "program")
	if err := buildNativeBinary(mainPath, binary, checker.BuildOptions{}); err != nil {
		t.Fatalf("build: %v", err)
	}
	cmd := exec.Command(binary)
	if withoutCollector {
		cmd.Env = append(os.Environ(), "ARD_GC_TRACE=1")
	} else {
		cmd.Env = append(os.Environ(), "ARD_GC_STRESS=1")
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("run: %v\n%s%s", err, stdout.String(), stderr.String())
	}
	if withoutCollector {
		var collections, live int
		if _, err := fmt.Sscanf(stderr.String(), "ard: %d collections, %d objects live", &collections, &live); err != nil {
			t.Fatalf("stderr = %q: %v", stderr.String(), err)
		}
		if live != 0 {
			t.Fatalf("%d objects live at exit, want 0", live)
		}
	}
	return stdout.String()
}

const shapesHeader = `#include <stdbool.h>
#include <stdint.h>
typedef struct { double x, y; } pt;
typedef struct { pt min, max; } rect;
typedef struct { char tag; double weight; bool on; int16_t code; } mixed;
typedef struct { int32_t xs[4]; uint8_t n; int8_t grid[2][3]; } quad;
typedef struct { const int32_t id; } record;
typedef struct { void *data; const char *name; } labeled;
pt mid(pt a, pt b);
rect grow(rect r, double by);
double area(const rect *r);
void scale(pt *p, double by);
mixed flip(mixed m);
int32_t quad_sum(quad q);
quad quad_rev(quad q);
labeled make_labeled(void);
int is_labeled(labeled l);
int32_t corner(quad q);
record make_record(int32_t id);
`

const shapesSource = `#include <string.h>
#include "shapes.h"
pt mid(pt a, pt b) { pt r = {(a.x + b.x) / 2, (a.y + b.y) / 2}; return r; }
rect grow(rect r, double by) { r.min.x -= by; r.min.y -= by; r.max.x += by; r.max.y += by; return r; }
double area(const rect *r) { return (r->max.x - r->min.x) * (r->max.y - r->min.y); }
void scale(pt *p, double by) { p->x *= by; p->y *= by; }
mixed flip(mixed m) { m.tag++; m.weight *= 2; m.on = !m.on; m.code = -m.code; return m; }
int32_t quad_sum(quad q) { int32_t s = 0; for (int i = 0; i < q.n; i++) s += q.xs[i]; return s; }
quad quad_rev(quad q) { quad r = q; for (int i = 0; i < 4; i++) r.xs[i] = q.xs[3 - i]; return r; }
static int marker;
labeled make_labeled(void) { labeled l = {&marker, "marked"}; return l; }
int is_labeled(labeled l) { return l.data == &marker && strcmp(l.name, "marked") == 0; }
int32_t corner(quad q) { return q.grid[1][0] * 10 + q.grid[0][2]; }
record make_record(int32_t id) { record r = {id}; return r; }
`

func TestNativePassesCStructs(t *testing.T) {
	requireNativeC(t)
	eachCollector(t, func(t *testing.T, withoutCollector bool) {
		mainPath := writeNativeCProject(t, "", withoutCollector, map[string]string{
			"ffi/shapes/shapes.h": shapesHeader,
			"ffi/shapes/shapes.c": shapesSource,
			"main.ard": `use ard/c
use ard/io
use c:ffi/shapes

fn main() {
  let m = shapes::mid(shapes::pt{x: 1.0, y: 2.0}, shapes::pt{x: 3.0, y: 6.0})
  io::print("{m.x} {m.y}")
  mut r = shapes::grow(shapes::rect{min: shapes::pt{x: 0.0, y: 0.0}, max: shapes::pt{x: 2.0, y: 3.0}}, 1.0)
  io::print("{r.min.x} {r.max.y} {shapes::area(&mut r)}")
  r.max.x = 4.0
  io::print("{shapes::area(&mut r)} {shapes::area([r])}")
  mut p = shapes::pt{x: 2.0, y: 3.0}
  shapes::scale(&mut p, 2.0)
  p.y = p.y + 1.0
  io::print("{p.x} {p.y}")
  let f = shapes::flip(shapes::mixed{tag: 65, weight: 1.5, on: false, code: -7})
  io::print("{f.tag} {f.weight} {f.on} {f.code}")
  let q = shapes::quad{xs: [1, 2, 3, 4], n: 3}
  let back = shapes::quad_rev(q)
  io::print("{shapes::quad_sum(q)} {back.xs[0]} {back.xs[3]} {back.n}")
  let l = shapes::make_labeled()
  io::print("{c::string(l.name).or("NULL")} {shapes::is_labeled(l)} {shapes::is_labeled(shapes::labeled{data: c::null(), name: l.name})}")
  let g = shapes::quad{xs: [0, 0, 0, 0], n: 0, grid: [[1, 2, 3], [4, 5, 6]]}
  let made: shapes::record = shapes::make_record(7)
  io::print("{shapes::corner(g)} {g.grid[1][2]} {made.id}")
  let copied = m
  mut changed = copied
  changed.x = 9.0
  io::print("{m.x} {copied.x} {changed.x}")
}
`,
		})
		got := runNativeCChecked(t, mainPath, withoutCollector)
		want := "2 4\n-1 4 20\n25 25\n4 7\n66 3 true 7\n6 4 1 3\nmarked 1 0\n43 6 7\n2 2 9\n"
		if got != want {
			t.Fatalf("output =\n%s\nwant\n%s", got, want)
		}
	})
}

// A C struct is a value like any other: a field of an Ard struct, a
// global, an element, a Maybe's value, and a `&mut` parameter, whose
// fields are written in place.
func TestNativeHoldsCStructsAsValues(t *testing.T) {
	requireNativeC(t)
	eachCollector(t, func(t *testing.T, withoutCollector bool) {
		mainPath := writeNativeCProject(t, "", withoutCollector, map[string]string{
			"ffi/shapes/shapes.h": shapesHeader,
			"ffi/shapes/shapes.c": shapesSource,
			"main.ard": `use ard/io
use c:ffi/shapes

struct Holder {
  at: shapes::pt,
  name: Str,
}

let origin = shapes::pt{x: 0.0, y: 0.0}

fn nudge(p: &mut shapes::pt) {
  p.x = p.x + 1.0
  shapes::scale(p, 2.0)
}

fn found(n: Int) shapes::pt? {
  match n > 0 {
    true => Maybe::new(shapes::pt{x: 1.0, y: 1.0}),
    false => Maybe::new(),
  }
}

fn main() {
  mut h = Holder{at: shapes::pt{x: 1.0, y: 2.0}, name: "h"}
  nudge(&mut h.at)
  io::print("{h.at.x} {h.at.y} {origin.x}")
  let ps = &mut List::new<shapes::pt>()
  ps.push(h.at)
  ps.push(origin)
  io::print("{ps.size()} {ps[0].x}")
  io::print("{found(1).or(origin).x} {found(0).or(origin).x}")
  let a = shapes::pt{x: 1.0}
  io::print("{a.y}")
}
`,
		})
		if got, want := runNativeCChecked(t, mainPath, withoutCollector), "4 4 0\n2 4\n1 0\n0\n"; got != want {
			t.Fatalf("output =\n%s\nwant\n%s", got, want)
		}
	})
}

// A struct is one type under each of its spellings, by the name ADR 0135
// gives it: a tag with no typedef, a typedef of another name than its tag,
// a typedef of that typedef, the typedefs of an unnamed struct, and a
// struct the program reaches only through its functions.
func TestNativeNamesCStructsAsTheBindingDoes(t *testing.T) {
	requireNativeC(t)
	eachCollector(t, func(t *testing.T, withoutCollector bool) {
		mainPath := writeNativeCProject(t, "", withoutCollector, map[string]string{
			"ffi/names/names.h": `struct pair { int a; int b; };
typedef struct _Point { int x, y; } Point;
typedef Point Point2;
typedef struct { int r; } color_t, Color;
typedef struct _Rect { int w; } Rect;
struct pair swap(struct pair p);
Point2 shift(Point p, int by);
int sum(const struct _Point *p);
Color redder(Color c);
Rect make_rect(int w);
int rect_w(struct _Rect r);
`,
			"ffi/names/names.c": `#include "names.h"
struct pair swap(struct pair p) { struct pair q = {p.b, p.a}; return q; }
Point2 shift(Point p, int by) { p.x += by; p.y += by; return p; }
int sum(const struct _Point *p) { return p->x + p->y; }
Color redder(Color c) { c.r++; return c; }
Rect make_rect(int w) { Rect r = {w}; return r; }
int rect_w(struct _Rect r) { return r.w; }
`,
			"main.ard": `use ard/io
use c:ffi/names

fn main() {
  let p = names::swap(names::struct_pair{a: 1, b: 2})
  mut q: names::Point = names::shift(names::Point{x: 1, y: 2}, 3)
  let c: names::Color = names::redder(names::Color{r: 4})
  io::print("{p.a} {p.b} {q.x} {q.y} {names::sum(&mut q)} {c.r}")
  let r = names::make_rect(6)
  io::print("{r.w} {names::rect_w(r)}")
}
`,
		})
		if got, want := runNativeCChecked(t, mainPath, withoutCollector), "2 1 4 5 9 5\n6 6\n"; got != want {
			t.Fatalf("output =\n%s\nwant\n%s", got, want)
		}
	})
}

// A struct C lays out with room Go would not leave, before a union held
// as its bytes, or with fields Go cannot place,
// as in a packed struct, is held as cgo holds it: padding named _ keeps C's
// offsets, and carries the bytes of what it hides (ADR 0136).
func TestNativeHoldsPaddedCStructs(t *testing.T) {
	requireNativeC(t)
	eachCollector(t, func(t *testing.T, withoutCollector bool) {
		mainPath := writeNativeCProject(t, "", withoutCollector, map[string]string{
			"ffi/pad/pad.h": `#include <stdint.h>
typedef union { double d; int32_t i; } value;
typedef struct { double x; int32_t kind; value v; } tagged;
typedef struct __attribute__((packed)) { char c; double x; int32_t n; } tight;
typedef struct { char c; value v; double after; } spaced;
typedef struct { int32_t n; int32_t data[]; } flexible;
tagged make_tagged(int32_t kind, double d);
double tagged_d(tagged t);
int32_t tagged_kind(tagged t);
tight make_tight(char c);
double tight_x(tight t);
spaced make_spaced(void);
int32_t spaced_sum(spaced s);
int32_t flexible_n(const flexible *f);
`,
			"ffi/pad/pad.c": `#include "pad.h"
tagged make_tagged(int32_t kind, double d) { tagged t = {0}; t.kind = kind; t.v.d = d; return t; }
double tagged_d(tagged t) { return t.v.d; }
int32_t tagged_kind(tagged t) { return t.kind; }
tight make_tight(char c) { tight t = {c, 2.5, 9}; return t; }
double tight_x(tight t) { return t.x + t.n; }
spaced make_spaced(void) { spaced s = {0}; s.c = 1; s.v.i = 20; s.after = 3; return s; }
int32_t spaced_sum(spaced s) { return s.c + s.v.i + (int32_t)s.after; }
int32_t flexible_n(const flexible *f) { return f->n; }
`,
			"main.ard": `use ard/io
use c:ffi/pad

fn main() {
  let t: pad::tagged = pad::make_tagged(7, 2.5)
  mut u = t
  u.x = 1.0
  io::print("{t.kind} {pad::tagged_kind(u)} {pad::tagged_d(u)} {u.x}")
  let p: pad::tight = pad::make_tight(65)
  io::print("{p.c} {pad::tight_x(p)}")
  let s: pad::spaced = pad::make_spaced()
  mut s2 = s
  s2.after = s2.after + 1.0
  io::print("{s.c} {s.after} {pad::spaced_sum(s2)}")
  mut f = pad::flexible{n: 3}
  io::print("{pad::flexible_n(&mut f)}")
}
`,
		})
		if got, want := runNativeCChecked(t, mainPath, withoutCollector), "7 7 2.5 1\n65 11.5\n1 3 25\n3\n"; got != want {
			t.Fatalf("output =\n%s\nwant\n%s", got, want)
		}
	})
}

const arrayHeader = `typedef struct { double x, y; } pt;
double sum(const double *xs, int n);
void squares(double *out, int n);
void sort_ints(int *xs, int n);
double sum_x(const pt *ps, int n);
void shift_x(pt *ps, int n, double by);
int first_or(const int *xs, int n, int fallback);
double *make_range(int n);
pt *make_points(int n);
void name_all(const char **out, int n);
int count_null(void **ps, int n);
int alias(int *a, int *b);
`

const arraySource = `#include <stdlib.h>
#include "arr.h"
double sum(const double *xs, int n) { double s = 0; for (int i = 0; i < n; i++) s += xs[i]; return s; }
void squares(double *out, int n) { for (int i = 0; i < n; i++) out[i] = (double)(i * i); }
void sort_ints(int *xs, int n) {
  for (int i = 1; i < n; i++)
    for (int j = i; j > 0 && xs[j - 1] > xs[j]; j--) { int t = xs[j]; xs[j] = xs[j - 1]; xs[j - 1] = t; }
}
double sum_x(const pt *ps, int n) { double s = 0; for (int i = 0; i < n; i++) s += ps[i].x; return s; }
void shift_x(pt *ps, int n, double by) { for (int i = 0; i < n; i++) ps[i].x += by; }
int first_or(const int *xs, int n, int fallback) { return xs && n > 0 ? xs[0] : fallback; }
double *make_range(int n) { double *r = malloc(sizeof(double) * n); for (int i = 0; i < n; i++) r[i] = i; return r; }
pt *make_points(int n) { pt *r = malloc(sizeof(pt) * n); for (int i = 0; i < n; i++) { r[i].x = i; r[i].y = -i; } return r; }
static const char *names[] = {"zero", "one", "two"};
void name_all(const char **out, int n) { for (int i = 0; i < n; i++) out[i] = names[i % 3]; }
int count_null(void **ps, int n) { int k = 0; for (int i = 0; i < n; i++) k += ps[i] == NULL; return k; }
int alias(int *a, int *b) { *a = 3; return *b; }
`

// A C T * parameter takes a list of T as an array (ADR 0094): a list is
// copied for the call, a &mut list is shared with C, and a single &mut T and
// c::Pointer still pass as before. c::list copies a C array into a list.
func TestNativePassesListsToCAsArrays(t *testing.T) {
	requireNativeC(t)
	eachCollector(t, func(t *testing.T, withoutCollector bool) {
		mainPath := writeNativeCProject(t, "", withoutCollector, map[string]string{
			"ffi/arr/arr.h": arrayHeader,
			"ffi/arr/arr.c": arraySource,
			"main.ard": `use ard/c
use ard/io
use c:ffi/arr

fn floats(xs: [Float64]) Str {
  mut out = ""
  for x in xs {
    out = out + " {x}"
  }
  out
}

fn ints(xs: [Int32]) Str {
  mut out = ""
  for x in xs {
    out = out + " {x}"
  }
  out
}

fn main() {
  let xs = [1.0, 2.0, 3.5]
  io::print("{arr::sum(xs, 3)}")

  mut squares: [Float64] = [5.0, 5.0, 5.0, 5.0]
  arr::squares(&mut squares, 4)
  io::print(floats(squares))

  let copied: [Int32] = [3, 1, 2]
  arr::sort_ints(copied, 3)
  mut shared: [Int32] = [3, 1, 2]
  arr::sort_ints(&mut shared, 3)
  io::print("{ints(copied)} |{ints(shared)}")

  mut one = 7.0
  arr::squares(&mut one, 1)
  io::print("{one}")
  mut same: Int32 = 1
  let seen = arr::alias(&mut same, &mut same)
  io::print("{seen} {same}")

  mut points = [arr::pt{x: 1.0, y: 9.0}, arr::pt{x: 2.5, y: 9.0}]
  io::print("{arr::sum_x(points, 2)}")
  arr::shift_x(&mut points, 2, 10.0)
  io::print("{points[0].x} {points[1].x} {points[1].y}")

  let none: [Int32] = []
  io::print("{arr::first_or(none, 0, -1)} {arr::first_or(c::null(), 0, -2)}")
  io::print("{arr::first_or([4], 1, 0)} {arr::first_or(&mut [6], 1, 0)} {arr::first_or([], 0, -3)} {arr::sum([1.5, 2.0], 2)}")

  let named = &mut [c::null(), c::null()]
  arr::name_all(named, 2)
  let marker = arr::make_range(1)
  io::print("{c::string(named.at(1).or(c::null())).or("NULL")} {arr::count_null(named.*, 2)} {arr::count_null([c::null(), marker], 2)}")
  c::free(marker)

  let range = arr::make_range(4)
  io::print("{floats(c::list<Float64>(range, 4))} {c::list<Float64>(c::null(), 0).size()}")
  c::free(range)

  let made = arr::make_points(3)
  let read = c::list<arr::pt>(made, 3)
  io::print("{read.size()} {read[2].x} {read[2].y}")
  c::free(made)
}
`,
		})
		got := runNativeCChecked(t, mainPath, withoutCollector)
		want := "6.5\n 0 1 4 9\n 3 1 2 | 1 2 3\n0\n3 3\n3.5\n11 12.5 9\n-1 -2\n4 6 -3 3.5\none 0 1\n 0 1 2 3 0\n3 2 -2\n"
		if got != want {
			t.Fatalf("output =\n%s\nwant\n%s", got, want)
		}
	})
}

// c::list checks its count as the Go target's does.
func TestNativeCListPanicsOnABadCount(t *testing.T) {
	requireNativeC(t)
	tests := []struct{ name, call, want string }{
		{"negative", "c::list<Float64>(c::null(), -1)", "c::list with a negative count"},
		{"NULL", "c::list<Float64>(c::null(), 2)", "c::list of NULL with a count other than zero"},
		{"too many", "c::list<Float64>(c::null(), 2305843009213693952)", "c::list of more elements than memory holds"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mainPath := writeNativeCProject(t, "", false, map[string]string{
				"main.ard": "use ard/c\nuse ard/io\n\nfn main() {\n  let xs = " + tt.call + "\n  io::print(\"{xs.size()}\")\n}\n",
			})
			binary := filepath.Join(t.TempDir(), "program")
			if err := buildNativeBinary(mainPath, binary, checker.BuildOptions{}); err != nil {
				t.Fatalf("build: %v", err)
			}
			stdout, stderr, code := runBinary(t, binary)
			if code == 0 || !strings.Contains(stderr, tt.want) {
				t.Fatalf("run exited %d\n%s%s\nwant a panic with %q", code, stdout, stderr, tt.want)
			}
		})
	}
}

// A struct C lays out differently from its fields in order, such as an
// over-aligned or a packed one, is refused by name, not built wrong.
func TestNativeRefusesStructsItCannotLayOut(t *testing.T) {
	requireNativeC(t)
	tests := []struct{ name, header, main, want string }{
		{
			name:   "over-aligned",
			header: "typedef struct { double x; } __attribute__((aligned(32))) wide;\nvoid use(wide w);\n",
			main:   "use c:ffi/layout\n\nfn main() {\n  layout::use(layout::wide{x: 1.0})\n}\n",
			want:   "Ard cannot lay out C's wide",
		},
		{
			name:   "packed",
			header: "typedef struct __attribute__((packed)) { double x; char c; } tight;\nvoid use(tight t);\n",
			main:   "use c:ffi/layout\n\nfn main() {\n  layout::use(layout::tight{x: 1.0, c: 1})\n}\n",
			want:   "Ard cannot lay out C's tight",
		},
		{
			name:   "an over-aligned element",
			header: "typedef int wide __attribute__((aligned(64)));\nint read_wide(wide *p);\n",
			main:   "use c:ffi/layout\n\nfn main() {\n  mut x: Int32 = 1\n  let n = layout::read_wide(&mut x)\n}\n",
			want:   "Ard cannot lay out C's wide",
		},
		{
			name:   "a pack the header leaves in force",
			header: "#pragma pack(1)\ntypedef struct { double x; char c; } tight;\nvoid use(tight t);\n",
			main:   "use c:ffi/layout\n\nfn main() {\n  layout::use(layout::tight{x: 1.0, c: 1})\n}\n",
			want:   "Ard cannot lay out C's tight",
		},
		{
			// Ard reads an enum as an int, as cgo does.
			name:   "a field narrower than Ard holds it",
			header: "#include <stdint.h>\ntypedef enum __attribute__((packed)) { A, B } small;\ntypedef struct { small s; int32_t n; } holder;\nvoid use(holder h);\n",
			main:   "use c:ffi/layout\n\nfn main() {\n  layout::use(layout::holder{n: 1})\n}\n",
			want:   "Ard cannot lay out C's holder",
		},
		{
			name:   "elements narrower than Ard holds them",
			header: "typedef enum __attribute__((packed)) { A, B } small;\nvoid count(small *xs, int n);\n",
			main:   "use c:ffi/layout\n\nfn main() {\n  layout::count([layout::A, layout::B], 2)\n}\n",
			want:   "Ard cannot lay out C's small",
		},
		{
			// Ard holds a union as its bytes, as cgo does, which are not
			// aligned as the union is.
			name:   "a union",
			header: "typedef union { double d; int i; } value;\ntypedef struct { int kind; value v; } tagged;\nint kind_of(tagged t);\n",
			main:   "use c:ffi/layout\n\nfn main() {\n  let k = layout::kind_of(layout::tagged{kind: 1})\n}\n",
			want:   "Ard cannot lay out C's tagged",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mainPath := writeNativeCProject(t, "", false, map[string]string{
				"ffi/layout/layout.h": tt.header,
				"ffi/layout/layout.c": "#include \"layout.h\"\n",
				"main.ard":            tt.main,
			})
			var err error
			stderr := captureStderr(t, func() {
				err = buildNativeBinary(mainPath, filepath.Join(t.TempDir(), "program"), checker.BuildOptions{})
			})
			if err == nil || !strings.Contains(err.Error()+stderr, tt.want) {
				t.Fatalf("build: %v\n%s\nwant an error with %q", err, stderr, tt.want)
			}
			if strings.Contains(err.Error(), "_Static_assert") {
				t.Fatalf("the error is the C compiler's, not Ard's:\n%v", err)
			}
		})
	}
}
