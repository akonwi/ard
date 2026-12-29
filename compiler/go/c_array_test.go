package gotarget

import (
	"fmt"
	"strings"
	"testing"
)

const arrayHeader = `typedef struct { double x, y; } pt;
double sum(const double *xs, int n);
void squares(double *out, int n);
void sort_ints(int *xs, int n);
double sum_x(const pt *ps, int n);
int first_or(const int *xs, int n, int fallback);
double *make_range(int n);
void name_all(const char **out, int n);
int count_null(void **ps, int n);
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
int first_or(const int *xs, int n, int fallback) { return xs && n > 0 ? xs[0] : fallback; }
double *make_range(int n) { double *r = malloc(sizeof(double) * n); for (int i = 0; i < n; i++) r[i] = i; return r; }
static const char *names[] = {"zero", "one", "two"};
void name_all(const char **out, int n) { for (int i = 0; i < n; i++) out[i] = names[i % 3]; }
int count_null(void **ps, int n) { int k = 0; for (int i = 0; i < n; i++) k += ps[i] == NULL; return k; }
`

// A C T * parameter takes a list of T as an array (ADR 0094): a list is
// copied for the call, a &mut list is shared with C, and a single &mut T and
// c::Pointer still pass as before.
func TestListsPassToCAsArrays(t *testing.T) {
	requireHostCCompiler(t)
	mainPath := writeCProject(t, "", map[string]string{
		"ffi/arr/arr.h": arrayHeader,
		"ffi/arr/arr.c": arraySource,
		"main.ard": `use ard/c
use c:ffi/arr
use go:fmt

fn main() {
  let xs = [1.0, 2.0, 3.5]
  fmt::Println(arr::sum(xs, 3))

  mut squares: [Float64] = [5.0, 5.0, 5.0, 5.0]
  arr::squares(&mut squares, 4)
  fmt::Println(squares)

  let copied: [Int32] = [3, 1, 2]
  arr::sort_ints(copied, 3)
  mut shared: [Int32] = [3, 1, 2]
  arr::sort_ints(&mut shared, 3)
  fmt::Println(copied, shared)

  mut one = 7.0
  arr::squares(&mut one, 1)
  fmt::Println(one)

  let points = [arr::pt{x: 1.0, y: 9.0}, arr::pt{x: 2.5, y: 9.0}]
  fmt::Println(arr::sum_x(points, 2))

  let none: [Int32] = []
  fmt::Println(arr::first_or(none, 0, -1), arr::first_or(c::null(), 0, -2))
  fmt::Println(arr::first_or([4], 1, 0), arr::first_or(&mut [6], 1, 0), arr::first_or([], 0, -3), arr::sum([1.5, 2.0], 2))

  let named = &mut [c::null(), c::null()]
  arr::name_all(named, 2)
  fmt::Println(c::string(named.at(1).or(c::null())).or("NULL"), arr::count_null(named.*, 2), arr::count_null([c::null(), range_marker()], 2))

  let range = arr::make_range(4)
  fmt::Println(c::list<Float64>(range, 4), c::list<Float64>(c::null(), 0).size())
  c::free(range)
}

fn range_marker() c::Pointer {
  arr::make_range(1)
}
`,
	})
	got := runCProject(t, mainPath)
	want := "6.5\n[0 1 4 9]\n[3 1 2] [1 2 3]\n0\n3.5\n-1 -2\n4 6 -3 3.5\none 0 1\n[0 1 2 3] 0\n"
	if got != want {
		t.Fatalf("output =\n%s\nwant\n%s", got, want)
	}
}

// Only a list of the pointer's own element type passes as an array, and
// c::list reads only types C holds. A read-only reference does not pass,
// since C may write through it. The errors say so in Ard's terms.
func TestCArrayArgumentsOfOtherTypesAreRejected(t *testing.T) {
	requireHostCCompiler(t)
	floats := "expected `&mut Float64`, `[Float64]`, `&mut [Float64]` or `c::Pointer`, but found `%s`"
	cases := []struct{ name, expr, want string }{
		// A literal takes the C element type, so its own elements are wrong.
		{"strings", `arr::sum(["a"], 1)`, "expected `Float64`, but this expression has type `Str`"},
		{"another number", `arr::sum([1, 2], 2)`, "expected `Float64`, but this expression has type `Int`"},
		{"another number type", `arr::sum(ints, 2)`, fmt.Sprintf(floats, "[Int]")},
		{"one value", `arr::sum(1.0, 1)`, fmt.Sprintf(floats, "Float64")},
		{"a read-only value", `arr::squares(&one, 1)`, fmt.Sprintf(floats, "&Float64")},
		{"a read-only list", `arr::squares(&floats, 2)`, fmt.Sprintf(floats, "&[Float64]")},
		{"a read-only literal", `arr::first_or(&[4], 1, 0)`, "expected `&mut Int32`, `[Int32]`, `&mut [Int32]` or `c::Pointer`, but found `&[Int]`"},
		{"list of strings from C", `c::list<Str>(c::null(), 0)`, "expected a number, `Bool`, `c::Pointer` or a type from a C import, but found `Str`"},
		{"list of lists from C", `c::list<[Int32]>(c::null(), 0)`, "but found `[Int32]`"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mainPath := writeCProject(t, "", map[string]string{
				"ffi/arr/arr.h": arrayHeader,
				"ffi/arr/arr.c": arraySource,
				"main.ard":      "use ard/c\nuse c:ffi/arr\n\nfn main() {\n  let one = 7.0\n  let floats = [5.0, 5.0]\n  let ints = [1, 2]\n  let r = " + tc.expr + "\n}\n",
			})
			out := checkCProject(t, mainPath)
			if !strings.Contains(out, tc.want) {
				t.Fatalf("diagnostics =\n%s\nwant %q", out, tc.want)
			}
		})
	}
}
