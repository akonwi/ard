package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/akonwi/ard/compiler/checker"
)

const fillHeader = `#include <stdint.h>
typedef void (*fill_fn)(void *context, int32_t v);
void fill(int32_t *buf, int32_t n, fill_fn cb, void *context);
`

const fillSource = `#include "fill.h"
void fill(int32_t *buf, int32_t n, fill_fn cb, void *context) {
  buf[0] = 1;
  cb(context, 7);
  for (int32_t i = 0; i < n; i++) buf[i] = 100 + i;
}
`

// A C context is a handle of the state C hands back, which the handle owns
// and an export reads through value(). C writes through a pointer it is
// given for a call to the elements of a list the handle holds, and an
// export may read the list, or delete the handle, meanwhile: the delete
// waits for the statement the list is lent to.
func TestNativeHandlesAsCContexts(t *testing.T) {
	requireNativeC(t)
	eachCollector(t, func(t *testing.T, withoutCollector bool) {
		mainPath := writeNativeCProject(t, "", withoutCollector, map[string]string{
			"ffi/fill/fill.h": fillHeader,
			"ffi/fill/fill.c": fillSource,
			"main.ard": `use ard/c
use ard/io
use c:ffi/fill

#export
fn seen(context: c::Handle<[Int32]>, value: Int32) {
  io::print("seen {context.value()[0]} {value}")
}

#export
fn gone(context: c::Handle<[Int32]>, value: Int32) {
  context.delete()
  let ys = ["churn {value}", "more"]
  io::print(ys[0])
}

fn main() {
  for i in 0..19 {
    let h = c::handle<[Int32]>([0, 0, 0, 0])
    fill::fill(&mut h.value(), 4, seen, h)
    if i == 19 {
      io::print("after {h.value()[0]} {h.value()[3]}")
    }
    h.delete()
  }
  for i in 0..19 {
    let h = c::handle<[Int32]>([0, 0, 0, 0])
    mut xs: [Int32] = [0, 0, 0, 0]
    fill::fill(&mut xs, 4, seen, h)
    fill::fill(&mut h.value(), 4, gone, h)
    if i == 19 {
      io::print("filled {xs[0]} {xs[3]}")
    }
  }
}
`,
		})
		got := runNativeCChecked(t, mainPath, withoutCollector)
		want := strings.Repeat("seen 1 7\n", 20) + "after 100 103\n" + strings.Repeat("seen 0 7\nchurn 7\n", 19) + "seen 0 7\nchurn 7\nfilled 100 103\n"
		if got != want {
			t.Fatalf("output = %q, want %q", got, want)
		}
	})
}

// A handle of a pointer to the list a C call writes into is refused
// without the collector: an export that grows the list through it frees
// the storage C is still writing to.
func TestNativeHandlesOfPointersAreRefused(t *testing.T) {
	requireNativeC(t)
	mainPath := writeNativeCProject(t, "", true, map[string]string{
		"ffi/fill/fill.h": fillHeader,
		"ffi/fill/fill.c": fillSource,
		"main.ard": `use ard/c
use ard/io
use c:ffi/fill

#export
fn grow(context: c::Handle<&mut [Int32]>, value: Int32) {
  for i in 0..64 {
    context.value().push(Int32::fit(i))
  }
}

fn main() {
  mut xs: [Int32] = [0, 0, 0, 0]
  let h = c::handle<&mut [Int32]>(&mut xs)
  fill::fill(&mut xs, 4, grow, h)
  io::print("{xs[0]} {xs.size()}")
}
`,
	})
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stderr := os.Stderr
	os.Stderr = w
	err = buildNativeBinary(mainPath, filepath.Join(t.TempDir(), "program"), checker.BuildOptions{})
	os.Stderr = stderr
	w.Close()
	out := make([]byte, 1<<16)
	n, _ := r.Read(out)
	if err == nil {
		t.Fatalf("built, want the handle refused")
	}
	if want := "a borrow cannot be stored in a `c::Handle`"; !strings.Contains(string(out[:n]), want) {
		t.Fatalf("diagnostics:\n%s\nwant %q", out[:n], want)
	}
}
