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
  fmt::Println(c::string(greeting).or("NULL"), point::length(greeting))
  c::free(greeting)
  mut p = point::pt{x: 2.0, y: 3.0}
  point::scale(&mut p, 2.0)
  fmt::Println(p.x, p.y)
  mut n: Int32 = 0
  let filled = point::fill(&mut n)
  fmt::Println(n, filled == 1, filled < point::LIMIT)
  fmt::Println(c::string(c::Pointer{}).or("NULL"))
}
`,
	})
	got := runCProject(t, mainPath)
	want := "2 4\n4\nhi ard 6\n4 6\n42 true true\nNULL\n"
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
