package cli

import (
	"runtime"
	"slices"
	"strings"
	"testing"
)

// C's plain char is Int8 where it is signed and Byte where it is unsigned,
// as on arm64 Linux (ADR 0092), on the native target as on Go's
// (go/c_char_test.go). Values cross as the platform's C reads them.
func TestNativeCCharIsTheHostsSignedness(t *testing.T) {
	requireNativeC(t)
	unsigned := runtime.GOOS != "darwin" && runtime.GOOS != "windows" &&
		slices.Contains([]string{"arm", "arm64", "ppc64", "ppc64le", "s390x", "riscv64"}, runtime.GOARCH)
	charType, want := "Int8", "-56 -56 -56\n"
	if unsigned {
		charType, want = "Byte", "200 200 200\n"
	}
	mainPath := writeNativeCProject(t, "", false, map[string]string{
		"ffi/ch/ch.h": `char high(void);
int widen(char c);
struct tagged { char one; };
struct tagged tagged_make(char c);
`,
		"ffi/ch/ch.c": `#include "ch.h"
char high(void) { return (char)200; }
int widen(char c) { return (int)c; }
struct tagged tagged_make(char c) { struct tagged t = {c}; return t; }
`,
		"main.ard": strings.ReplaceAll(`use c:ffi/ch
use go:fmt

fn main() {
  let c: CHAR = ch::high()
  let one: CHAR = ch::tagged_make(c).one
  fmt::Println(c, ch::widen(c), one)
}
`, "CHAR", charType),
	})
	if got := runNativeCProject(t, mainPath); got != want {
		t.Fatalf("output = %q, want %q", got, want)
	}
}
