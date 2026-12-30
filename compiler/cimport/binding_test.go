package cimport

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/akonwi/ard/compiler/platform"
	"github.com/akonwi/ard/compiler/toolchain"
)

const bindingHeader = `#include <stdbool.h>
#include <stddef.h>
typedef struct { double x, y; } pt;
typedef struct handle handle;
typedef enum { RED, GREEN } color;
struct pair { int a; pt p; char tag[4]; };
pt mid(pt a, pt b);
int length(const char *s);
char *greet(const char *name);
void scale(pt *p, double by);
int count_into(int *out);
int open_handle(const char *name, handle **out);
const char *handle_name(handle *h);
bool is_green(color c);
size_t sum_pair(struct pair p);
#define LIMIT 7
`

const bindingSource = `#include <stdlib.h>
#include <string.h>
#include <stdio.h>
#include "api.h"
struct handle { char name[32]; };
pt mid(pt a, pt b) { pt r = {(a.x + b.x) / 2, (a.y + b.y) / 2}; return r; }
int length(const char *s) { return (int)strlen(s); }
char *greet(const char *name) { char *r = malloc(64); snprintf(r, 64, "hi %s", name); return r; }
void scale(pt *p, double by) { p->x *= by; p->y *= by; }
int count_into(int *out) { *out = 42; return 1; }
int open_handle(const char *name, handle **out) { handle *h = malloc(sizeof *h); strncpy(h->name, name, 31); *out = h; return 0; }
const char *handle_name(handle *h) { return h->name; }
bool is_green(color c) { return c == GREEN; }
size_t sum_pair(struct pair p) { return (size_t)(p.a + p.p.x + p.p.y + p.tag[0]); }
`

const bindingMain = `package main

import (
	"fmt"

	ardc "ard-c.invalid/c"
	"ard-c.invalid/test/api"
)

func main() {
	m := api.C_mid(api.C_pt{C_x: 1, C_y: 2}, api.C_pt{C_x: 3, C_y: 6})
	fmt.Println(m.C_x, m.C_y)
	fmt.Println(api.C_length("four"))
	g := api.C_greet("ard")
	s, _ := ardc.C_string(g)
	fmt.Println(s, api.C_length(g))
	ardc.C_free(g)
	p := api.C_pt{C_x: 2, C_y: 3}
	api.C_scale(&p, 2)
	fmt.Println(p.C_x, p.C_y)
	var n int32
	api.C_count_into(&n)
	fmt.Println(n)
	var h ardc.C_Pointer
	api.C_open_handle("db", &h)
	name, _ := ardc.C_string(api.C_handle_name(h))
	fmt.Println(name)
	fmt.Println(api.C_is_green(api.C_GREEN), api.C_is_green(api.C_RED), api.C_LIMIT)
	// C's char is signed or unsigned by platform, and so is the tag's
	// element type: the constant fits either.
	pair := api.C_struct_pair{C_a: 1, C_p: api.C_pt{C_x: 2, C_y: 3}}
	pair.C_tag[0] = 4
	fmt.Println(api.C_sum_pair(pair))
	_, ok := ardc.C_string(ardc.C_null())
	fmt.Println(ok)
}
`

func TestGeneratedBindingCallsC(t *testing.T) {
	requireCC(t)
	root := t.TempDir()
	cdir := filepath.Join(root, "csrc")
	writeFiles(t, cdir, map[string]string{"api.h": bindingHeader})
	imp := Import{Name: "ffi/api", Dir: cdir}
	preamble, err := Preamble(imp, platform.Of(runtime.GOOS, runtime.GOARCH))
	if err != nil {
		t.Fatal(err)
	}
	names := []string{"mid", "length", "greet", "scale", "count_into", "open_handle", "handle_name", "is_green", "sum_pair", "pt", "color", "RED", "GREEN", "LIMIT"}
	decls, err := Resolve(context.Background(), Request{Preamble: preamble, Names: names, Env: os.Environ(), Import: imp, Target: platform.Of(runtime.GOOS, runtime.GOARCH)})
	if err != nil {
		t.Fatal(err)
	}
	binding, err := GenerateBinding("api", preamble, decls)
	if err != nil {
		t.Fatal(err)
	}
	if len(binding.Unsupported) > 0 {
		t.Fatalf("Unsupported = %v", binding.Unsupported)
	}
	// A pointer to a struct C does not complete is a typed pointer, an
	// alias of ard/c's Opaque under the struct's name, its typedef
	// (ADR 0135).
	for _, want := range []string{
		"type C_handle = ardc.Opaque\n",
		"func C_handle_name(p0 C_handle)",
		"func C_open_handle[T0 ardc.Chars, T1 ardc.Array[C_handle]]",
	} {
		if !strings.Contains(string(binding.Source), want) {
			t.Errorf("binding does not declare %q:\n%s", want, binding.Source)
		}
	}

	writeFiles(t, filepath.Join(root, "runtime"), map[string]string{
		"go.mod": "module " + RuntimeModulePath + "\n\ngo 1.27\n",
		"c.go":   string(RuntimeSource()),
	})
	writeFiles(t, filepath.Join(root, "api"), map[string]string{
		"go.mod": "module ard-c.invalid/test/api\n\ngo 1.27\n\nrequire " + RuntimeModulePath + " v0.0.0\n\nreplace " + RuntimeModulePath + " => ../runtime\n",
		"api.go": string(binding.Source),
		"api.c":  bindingSource,
		"api.h":  bindingHeader,
	})
	writeFiles(t, filepath.Join(root, "main"), map[string]string{
		"go.mod":  "module main\n\ngo 1.27\n\nrequire (\n\t" + RuntimeModulePath + " v0.0.0\n\tard-c.invalid/test/api v0.0.0\n)\n\nreplace " + RuntimeModulePath + " => ../runtime\n\nreplace ard-c.invalid/test/api => ../api\n",
		"main.go": bindingMain,
	})
	tc, err := toolchain.Current()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "main")
	cmd := tc.Command(dir, append(os.Environ(), "CGO_ENABLED=1"), "run", ".")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go run: %v\n%s\nbinding:\n%s", err, out, binding.Source)
	}
	want := strings.Join([]string{"2 4", "4", "hi ard 6", "4 6", "42", "db", "true false 7", "10", "false"}, "\n") + "\n"
	if string(out) != want {
		t.Fatalf("output =\n%s\nwant\n%s\nbinding:\n%s", out, want, binding.Source)
	}
}

func writeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}
