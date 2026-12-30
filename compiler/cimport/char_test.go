package cimport

import (
	"os/exec"
	"runtime"
	"slices"
	"testing"

	"github.com/akonwi/ard/compiler/platform"
)

// charHeader declares plain char where both readers see it: a result, a
// parameter and a struct field.
const charHeader = `char first(const char *s);
int widen(char c);
signed char low(void);
unsigned char high(void);
struct tagged { char tag[4]; char one; };
struct tagged tagged_make(char c);
`

// charUnsigned reports whether C's plain char is unsigned on a platform:
// on Linux and Android for ARM, PowerPC, s390x and RISC-V, and nowhere on
// Apple's or Windows' platforms.
func charUnsigned(target platform.Platform) bool {
	if target.OS == "darwin" || target.OS == "ios" || target.OS == "windows" {
		return false
	}
	return slices.Contains([]string{"arm", "arm64", "ppc64", "ppc64le", "s390x", "riscv64"}, target.Arch)
}

// checkCharTypes checks that plain char is an 8-bit integer signed as the
// platform's C char is (ADR 0092), wherever it appears, and that signed
// and unsigned char are what they say.
func checkCharTypes(t *testing.T, reader string, decls *Decls, unsigned bool) {
	t.Helper()
	isChar := func(where string, ty *Type, signed bool) {
		t.Helper()
		if ty == nil || ty.Kind != Int || ty.Bits != 8 || ty.Signed != signed {
			t.Errorf("%s: %s = %+v, want an 8-bit integer, signed %v", reader, where, ty, signed)
		}
	}
	plain := !unsigned
	isChar("first's result", decls.Functions["first"].Result, plain)
	isChar("widen's parameter", decls.Functions["widen"].Params[0], plain)
	isChar("low's result", decls.Functions["low"].Result, true)
	isChar("high's result", decls.Functions["high"].Result, false)
	tagged := decls.Functions["tagged_make"].Result
	for _, field := range tagged.Fields {
		switch field.Name {
		case "tag":
			isChar("tag's element", field.Type.Elem, plain)
		case "one":
			isChar("one", field.Type, plain)
		}
	}
}

var charNames = []string{"first", "widen", "low", "high", "tagged_make"}

// Plain char is signed or unsigned as the platform's C char is: Int8 on
// x86 and Apple's platforms, Byte on arm64 Linux (ADR 0092). Both readers
// say so on the platform that runs the test.
func TestCharFollowsThePlatform(t *testing.T) {
	requireCC(t)
	host := platform.Of(runtime.GOOS, runtime.GOARCH)
	checkCharTypes(t, "cgo", cgoDecls(t, charHeader, charNames...), charUnsigned(host))
	if _, err := exec.LookPath("clang"); err == nil {
		checkCharTypes(t, "clang", clangDecls(t, []string{"clang"}, charHeader, charNames...).Decls, charUnsigned(host))
	}
}

// And clang's reader for a platform of each signedness, through zig. The
// cgo reader's unsigned char is checked on a platform where it is.
func TestClangCharFollowsTheTarget(t *testing.T) {
	if _, err := exec.LookPath("zig"); err != nil {
		t.Skip("no zig")
	}
	for zigTarget, target := range map[string]platform.Platform{
		"x86_64-linux-musl":  {OS: "linux", Arch: "amd64"},
		"aarch64-linux-musl": {OS: "linux", Arch: "arm64"},
		"aarch64-macos":      {OS: "darwin", Arch: "arm64"},
	} {
		decls := clangDecls(t, []string{"zig", "cc", "-target", zigTarget}, charHeader, charNames...).Decls
		checkCharTypes(t, "clang for "+zigTarget, decls, charUnsigned(target))
	}
}
