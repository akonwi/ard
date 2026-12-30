package gotarget

import (
	"strings"
	"testing"
)

// shapesHeader declares structs and unions under every kind of name the
// naming rule settles (ADR 0135).
const shapesHeader = `typedef struct _Widget Widget;
Widget *widget_new(void);
void widget_free(Widget *w);
typedef Widget Widget2;
Widget2 *widget_clone(struct _Widget *w);

typedef struct ticket { int id; } ticket;
ticket ticket_make(int id);
int ticket_id(ticket t);

typedef struct _Point { int x, y; } Point;
typedef Point Point2;
Point point_make(int x, int y);
void point_move(Point *p, int dx);
struct _Point *point_ref(void);

typedef struct { int r; } color_t, Color;
Color color_of(int r);
int color_r(color_t c);

typedef struct node node_t;
typedef struct node Node;
Node *node_new(int id);
int node_id(node_t *n);

struct pair { int a; };
struct pair pair_make(int a);

typedef struct cursor *cursor_ref;
cursor_ref cursor_new(void);
int cursor_ok(struct cursor *c);

typedef union _Blob Blob;
Blob *blob_new(void);
int blob_ok(union _Blob *b);
`

const shapesSource = `#include <stdlib.h>
#include "shapes.h"
struct _Widget { int n; };
struct node { int id; };
struct cursor { int ok; };
union _Blob { int i; float f; };
static Point shared = {4, 5};
Widget *widget_new(void) { Widget *w = malloc(sizeof *w); w->n = 1; return w; }
void widget_free(Widget *w) { free(w); }
Widget2 *widget_clone(struct _Widget *w) { Widget *c = malloc(sizeof *c); c->n = w->n + 1; return c; }
ticket ticket_make(int id) { ticket t = {id}; return t; }
int ticket_id(ticket t) { return t.id; }
Point point_make(int x, int y) { Point p = {x, y}; return p; }
void point_move(Point *p, int dx) { p->x += dx; }
struct _Point *point_ref(void) { return &shared; }
Color color_of(int r) { Color c = {r}; return c; }
int color_r(color_t c) { return c.r; }
Node *node_new(int id) { Node *n = malloc(sizeof *n); n->id = id; return n; }
int node_id(node_t *n) { return n->id; }
struct pair pair_make(int a) { struct pair p = {a}; return p; }
cursor_ref cursor_new(void) { struct cursor *c = malloc(sizeof *c); c->ok = 1; return c; }
int cursor_ok(struct cursor *c) { return c->ok; }
Blob *blob_new(void) { Blob *b = malloc(sizeof *b); b->i = 1; return b; }
int blob_ok(union _Blob *b) { return b->i; }
`

func shapesProject(t *testing.T, main string) string {
	t.Helper()
	return writeCProject(t, "", map[string]string{
		"ffi/shapes/shapes.h": shapesHeader,
		"ffi/shapes/shapes.c": shapesSource,
		"main.ard":            main,
	})
}

// A typedef and the struct it names are one type, under every spelling,
// complete or not, by value or through a pointer (ADR 0135).
func TestCStructsAreOneTypeUnderEverySpelling(t *testing.T) {
	requireHostCCompiler(t)
	mainPath := shapesProject(t, `use ard/c
use c:ffi/shapes
use go:fmt

fn main() {
  fmt::Println(shapes::ticket_id(shapes::ticket{id: 7}), shapes::ticket_id(shapes::struct_ticket{id: 8}))
  let made: shapes::struct_ticket = shapes::ticket_make(3)
  let same: shapes::ticket = made
  fmt::Println(shapes::ticket_id(same))
  mut p = shapes::Point{x: 1, y: 2}
  shapes::point_move(&mut p, 3)
  mut tagged = shapes::struct__Point{x: 10, y: 20}
  shapes::point_move(&mut tagged, 1)
  let q: shapes::Point2 = shapes::point_make(5, 6)
  let r: shapes::struct__Point = q
  fmt::Println(p.x, tagged.x, q.y, r.x)
  let shared: c::Pointer = shapes::point_ref()
  fmt::Println(c::is_null(shared))
  let color: shapes::color_t = shapes::color_of(9)
  fmt::Println(shapes::color_r(color), shapes::color_r(shapes::Color{r: 2}))
  let w: shapes::Widget = shapes::widget_new()
  let copy: shapes::Widget2 = shapes::widget_clone(w)
  let tag: shapes::struct__Widget = copy
  shapes::widget_free(tag)
  shapes::widget_free(w)
  let n: shapes::node_t = shapes::node_new(4)
  let again: shapes::Node = n
  fmt::Println(shapes::node_id(again))
  fmt::Println(shapes::pair_make(6).a)
  let cur = shapes::cursor_new()
  let named: shapes::struct_cursor = cur
  fmt::Println(shapes::cursor_ok(named))
  let blob: shapes::Blob = shapes::blob_new()
  fmt::Println(shapes::blob_ok(blob))
}
`)
	got := runCProject(t, mainPath)
	want := "7 8\n3\n4 11 6 5\nfalse\n9 2\n4\n6\n1\n1\n"
	if got != want {
		t.Fatalf("output =\n%s\nwant\n%s", got, want)
	}
}

// Messages name a struct as C programs do: by its typedef, the one with
// the tag's own name, or else the first in byte order, or else its tag.
func TestCStructsAreNamedByTheirTypedefs(t *testing.T) {
	requireHostCCompiler(t)
	mainPath := shapesProject(t, `use ard/c
use c:ffi/shapes

fn main() {
  shapes::widget_free(shapes::node_new(1))
  shapes::cursor_ok(shapes::blob_new())
}
`)
	sameWarnings(t, cWarnings(t, mainPath), []string{
		"5: Pointers to different C structs: this points to `shapes::Node`, not `shapes::Widget`",
		"6: Pointers to different C structs: this points to `shapes::Blob`, not `shapes::struct_cursor`",
	})

	mainPath = shapesProject(t, `use ard/c
use c:ffi/shapes

fn main() {
  let w: shapes::Widget = shapes::node_new(1)
  shapes::ticket_id(shapes::point_make(1, 2))
  let c: shapes::color_t = shapes::pair_make(1)
}
`)
	got := checkCProject(t, mainPath)
	for _, want := range []string{
		"`shapes::Widget`", "`shapes::Node`",
		"`shapes::ticket`", "`shapes::Point`",
		"`shapes::Color`", "`shapes::struct_pair`",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("diagnostics do not mention %s:\n%s", want, got)
		}
	}
	for _, spelling := range []string{"struct__Widget", "struct_ticket", "struct__Point", "color_t", "node_t"} {
		if strings.Contains(got, "shapes::"+spelling+"`") {
			t.Errorf("diagnostics name a struct by %s:\n%s", spelling, got)
		}
	}
}

// The one program that compiled before every spelling of a C struct was
// one type, and does not now (ADR 0135): a union listing two spellings of
// one struct and matching on each. The two members are one type, as an
// Ard struct and its alias are, so each pattern is ambiguous.
func TestAUnionOfTwoSpellingsOfOneCStructCannotMatchOnThem(t *testing.T) {
	requireHostCCompiler(t)
	mainPath := shapesProject(t, `use c:ffi/shapes

type Either = shapes::ticket | shapes::struct_ticket

fn describe(e: Either) Str {
  match e {
    shapes::ticket => "typedef",
    shapes::struct_ticket => "tag",
  }
}

fn main() {
  describe(shapes::ticket{id: 1})
}
`)
	got := checkCProject(t, mainPath)
	for _, want := range []string{
		"error: Invalid match pattern",
		"main.ard:7:5",
		"main.ard:8:5",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("diagnostics do not say %q:\n%s", want, got)
		}
	}
	if n := strings.Count(got, "qualify the union member type"); n != 2 {
		t.Errorf("want each pattern ambiguous, got %d:\n%s", n, got)
	}
}

// Names never meet: a typedef named like a tag is not a name, since cgo
// reads C.struct_x as `struct x`; the Go declarations that check a
// struct's layout cannot share a name with another struct's; and a
// typedef the import also exports as a value does not name its struct.
func TestDistinctCStructsKeepDistinctNames(t *testing.T) {
	requireHostCCompiler(t)
	mainPath := writeCProject(t, "", map[string]string{
		"ffi/odd/odd.h": `struct X { int x; };
typedef struct Y { double y; } struct_X;
struct X x_make(void);
struct_X y_make(void);
typedef struct A { int x; } T;
typedef struct B { int y; } T_c;
T t_make(void);
T_c tc_make(void);
typedef struct tag { int n; } Widget;
struct tag tag_make(void);
#define Widget 123
typedef struct gauge { int g; } uint;
struct gauge gauge_make(void);
typedef struct { int k; } Knob;
typedef Knob Dial;
Dial dial_make(void);
#define Knob 9
`,
		"ffi/odd/odd.c": `#include "odd.h"
struct X x_make(void) { struct X v = {1}; return v; }
struct_X y_make(void) { struct_X v = {2.5}; return v; }
struct tag tag_make(void) { struct tag v = {5}; return v; }
struct gauge gauge_make(void) { struct gauge v = {6}; return v; }
Dial dial_make(void) { Dial v = {7}; return v; }
T t_make(void) { T v = {3}; return v; }
T_c tc_make(void) { T_c v = {4}; return v; }
`,
		"main.ard": `use c:ffi/odd
use go:fmt

fn main() {
  fmt::Println(odd::x_make().x, odd::y_make().y, odd::t_make().x, odd::tc_make().y)
  fmt::Println(odd::tag_make().n, odd::Widget)
  let u: odd::uint = 8
  let d: odd::Dial = odd::dial_make()
  fmt::Println(odd::gauge_make().g, d.k, odd::Knob, u)
}
`,
	})
	if got, want := runCProject(t, mainPath), "1 2.5 3 4\n5 123\n6 7 9 8\n"; got != want {
		t.Fatalf("output = %q, want %q", got, want)
	}
}
