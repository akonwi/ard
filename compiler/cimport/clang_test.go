package cimport

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"testing"

	"github.com/akonwi/ard/compiler/platform"
)

func requireClang(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("clang"); err != nil {
		t.Skip("no clang")
	}
}

// clangDecls reads header, staged as api.h, with clang.
func clangDecls(t *testing.T, compiler []string, header string, names ...string) *ClangDecls {
	t.Helper()
	decls, err := ResolveClang(context.Background(), ClangRequest{
		Compiler: compiler,
		Includes: []string{`#include "api.h"`},
		Files:    map[string][]byte{"api.h": []byte(header)},
		Names:    names,
	})
	if err != nil {
		t.Fatalf("ResolveClang: %v", err)
	}
	return decls
}

// cgoDecls reads header, staged as api.h, with cgo, as main does.
func cgoDecls(t *testing.T, header string, names ...string) *Decls {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "api.h"), []byte(header), 0o644); err != nil {
		t.Fatal(err)
	}
	imp := Import{Name: "ffi/api", Dir: dir}
	preamble, err := Preamble(imp, platform.Of(runtime.GOOS, runtime.GOARCH))
	if err != nil {
		t.Fatal(err)
	}
	decls, err := Resolve(context.Background(), Request{Preamble: preamble, Files: map[string][]byte{"api.h": []byte(header)}, Names: names, Env: os.Environ(), Import: imp, Target: platform.Of(runtime.GOOS, runtime.GOARCH)})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	return decls
}

// view spells every declaration found, by name, for comparing readers.
func view(d *Decls) map[string]string {
	out := map[string]string{}
	signature := func(f *Function) string {
		var params []string
		for _, p := range f.Params {
			params = append(params, describe(p))
		}
		return "func(" + strings.Join(params, ", ") + ") " + describe(f.Result)
	}
	for name, f := range d.Functions {
		out[name] = signature(f)
	}
	for name, t := range d.Types {
		out[name] = "type " + describe(t) + fields(t)
	}
	for name, c := range d.Constants {
		out[name] = "const " + c.Value.ExactString()
	}
	for name, v := range d.Variables {
		out[name] = "var " + describe(v)
	}
	for name := range d.Unknown {
		out[name] = "unknown"
	}
	if lines := NamesView(d); lines != "\n" {
		out[" names"] = lines
	}
	for path, layout := range layouts(d) {
		out[" layout "+path] = layout
	}
	return out
}

// layouts spells the layout in Go of every struct the declarations reach,
// by the path that reaches it, such as `point_at(p0)` or `record.at`: its
// size, its alignment, and each field's offset, padding included.
func layouts(d *Decls) map[string]string {
	out := map[string]string{}
	var walk func(path string, t *Type, depth int)
	walk = func(path string, t *Type, depth int) {
		if t == nil || depth > 4 {
			return
		}
		switch t.Kind {
		case Pointer, Array:
			walk(path+"*", t.Elem, depth+1)
		case Struct:
			parts := []string{fmt.Sprintf("size %d align %d", t.Size, t.Align)}
			for _, f := range t.Fields {
				parts = append(parts, fmt.Sprintf("%s@%d", f.Name, f.Offset))
				if f.Name == "_" {
					parts[len(parts)-1] += fmt.Sprintf("[%d]", f.Type.Len)
				}
			}
			out[path] = strings.Join(parts, " ")
			for _, f := range t.Fields {
				walk(path+"."+f.Name, f.Type, depth+1)
			}
		}
	}
	for name, f := range d.Functions {
		for i, p := range f.Params {
			walk(fmt.Sprintf("%s(p%d)", name, i), p, 0)
		}
		walk(name+"()", f.Result, 0)
	}
	for name, t := range d.Types {
		walk(name, t, 0)
	}
	for name, t := range d.Variables {
		walk("var "+name, t, 0)
	}
	return out
}

// fields spells a struct's fields to a second level, which describe does
// not for pointers to structs.
func fields(t *Type) string {
	if t.Kind != Struct {
		return ""
	}
	var parts []string
	for _, f := range t.Fields {
		part := f.Name + "(" + f.Cgo + ")"
		if f.Type.Kind == Pointer && f.Type.Elem.Kind == Struct {
			part += " -> " + describe(f.Type.Elem)
		}
		parts = append(parts, part)
	}
	return " fields " + strings.Join(parts, " ")
}

// declaredNames are the names a corpus header declares that a program
// could use: every identifier at the start of a declaration or #define, and
// those a `// names:` line lists, for headers that include others.
func declaredNames(header string) []string {
	seen := map[string]bool{}
	var names []string
	add := func(name string) {
		name = strings.Trim(name, "*();,")
		if i := strings.IndexAny(name, "([;"); i >= 0 {
			name = name[:i]
		}
		if name != "" && !seen[name] {
			seen[name] = true
			names = append(names, name)
		}
	}
	header = regexp.MustCompile(`(?s)/\*.*?\*/`).ReplaceAllString(header, "")
	for _, line := range strings.Split(header, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case (strings.HasPrefix(line, "struct ") || strings.HasPrefix(line, "union ")) && strings.HasSuffix(line, ";") && len(strings.Fields(line)) == 2:
			fields := strings.Fields(strings.TrimSuffix(line, ";"))
			add(fields[0] + "_" + fields[1])
		case strings.HasPrefix(line, "// names: "):
			for _, name := range strings.Fields(strings.TrimPrefix(line, "// names: ")) {
				add(name)
			}
		case strings.HasPrefix(line, "#define "):
			add(strings.Fields(line)[1])
		case strings.HasPrefix(line, "//"), strings.HasPrefix(line, "#"), line == "":
		case strings.HasPrefix(line, "typedef"):
			fields := strings.Fields(strings.TrimSuffix(line, ";"))
			last := fields[len(fields)-1]
			if strings.Contains(line, "(*") {
				last = line[strings.Index(line, "(*")+2 : strings.Index(line, ")")]
			}
			add(last)
		case strings.HasPrefix(line, "struct ") && strings.Contains(line, "{"):
			add("struct_" + strings.Fields(line)[1])
		case strings.HasPrefix(line, "enum ") && strings.Contains(line, "{"):
			add("enum_" + strings.Fields(line)[1])
			inner := line[strings.Index(line, "{")+1 : strings.Index(line, "}")]
			for _, part := range strings.Split(inner, ",") {
				add(strings.Fields(part)[0])
			}
		default:
			if i := strings.Index(line, "("); i >= 0 {
				before := strings.Fields(line[:i])
				add(before[len(before)-1])
			} else {
				fields := strings.Fields(strings.TrimSuffix(line, ";"))
				add(fields[len(fields)-1])
			}
		}
		if strings.Contains(line, "enum {") {
			inner := line[strings.Index(line, "{")+1 : strings.Index(line, "}")]
			for _, part := range strings.Split(inner, ",") {
				add(strings.Fields(part)[0])
			}
		}
	}
	sort.Strings(names)
	return names
}

// TestClangReadsWhatCgoReads holds the clang reader to cgo's: for each
// header in the corpus, and every name it declares, the two find the same
// declarations, and they give the same reasons for the names Ard cannot use.
func TestClangReadsWhatCgoReads(t *testing.T) {
	requireCC(t)
	requireClang(t)
	headers := map[string]string{"cimport_test.go testHeader": testHeader}
	entries, err := filepath.Glob(filepath.Join("testdata", "clang", "*.h"))
	if err != nil {
		t.Fatal(err)
	}
	entries = append(entries, filepath.Join("testdata", "c-names", "c_names.h"))
	for _, path := range entries {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		headers[filepath.Base(path)] = string(data)
	}
	for name, header := range headers {
		all := declaredNames(header)
		if name == "cimport_test.go testHeader" {
			all = append(all, "nt_missing")
		}
		// A program that names only functions, as most do, sees the types
		// they take as cgo shows them unnamed.
		var functions []string
		for _, n := range all {
			if regexp.MustCompile(`\b` + n + `\(`).MatchString(header) {
				functions = append(functions, n)
			}
		}
		for mode, names := range map[string][]string{"every name": all, "functions": functions} {
			t.Run(name+"/"+mode, func(t *testing.T) {
				fromCgo := cgoDecls(t, header, names...)
				fromClang := clangDecls(t, []string{"clang"}, header, names...)
				want, got := view(fromCgo), view(fromClang.Decls)
				keys := append(names, " names")
				for k := range want {
					if strings.HasPrefix(k, " layout ") {
						keys = append(keys, k)
					}
				}
				for k := range got {
					if _, ok := want[k]; !ok && strings.HasPrefix(k, " layout ") {
						keys = append(keys, k)
					}
				}
				for _, n := range keys {
					if want[n] != got[n] {
						t.Errorf("%s\n  cgo:   %s\n  clang: %s", n, want[n], got[n])
					}
					if why := fromCgo.Unknown[n]; why != "" && strings.Contains(why, "variadic") != strings.Contains(fromClang.Unknown[n], "variadic") {
						t.Errorf("%s: cgo says %q, clang %q", n, why, fromClang.Unknown[n])
					}
				}
			})
		}
	}
}

// The clang reader names structs and unions as the corpus every reader of
// headers is held to says (ADR 0135).
func TestClangReadsTheCNamesCorpus(t *testing.T) {
	requireClang(t)
	dir := filepath.Join("testdata", "c-names")
	header, err := os.ReadFile(filepath.Join(dir, "c_names.h"))
	if err != nil {
		t.Fatal(err)
	}
	decls := clangDecls(t, []string{"clang"}, string(header), cNamesCorpusNames...)
	if len(decls.Unknown) > 0 {
		t.Fatalf("Unknown = %v", decls.Unknown)
	}
	want, err := os.ReadFile(filepath.Join(dir, "expected.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if got := NamesView(decls.Decls); got != string(want) {
		t.Fatalf("view =\n%s\nwant\n%s", got, want)
	}
	checkCNamesStructs(t, decls.Decls)
}

func TestClangReadsHeadersForTheTarget(t *testing.T) {
	if _, err := exec.LookPath("zig"); err != nil {
		t.Skip("no zig")
	}
	header := "long width(unsigned long x);\nchar first(const char *s);\n#define LIMIT 9\n"
	for target, want := range map[string]string{
		"x86_64-linux-musl":  "func(unsigned long:u64) long:i64 | func(*char:i08) char:i08 | const 9",
		"x86_64-windows-gnu": "func(unsigned long:u32) long:i32 | func(*char:i08) char:i08 | const 9",
		"aarch64-linux-musl": "func(unsigned long:u64) long:i64 | func(*char:u08) char:u08 | const 9",
	} {
		v := view(clangDecls(t, []string{"zig", "cc", "-target", target}, header, "width", "first", "LIMIT").Decls)
		if got := v["width"] + " | " + v["first"] + " | " + v["LIMIT"]; got != want {
			t.Errorf("%s: %s\n want %s", target, got, want)
		}
	}
}

func TestClangKeepsTheHeadersSpellings(t *testing.T) {
	requireClang(t)
	decls := clangDecls(t, []string{"clang"}, "typedef int (*cmp)(const void *, const void *);\nvoid sort(cmp c, const char *const *names, unsigned n);\n", "sort")
	want := []string{"cmp", "const char *const *", "unsigned int"}
	if got := decls.Params["sort"]; fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("spellings = %q, want %q", got, want)
	}
}

func TestClangReportsAMissingHeader(t *testing.T) {
	requireClang(t)
	_, err := ResolveClang(context.Background(), ClangRequest{Compiler: []string{"clang"}, Includes: []string{"#include <ard_no_such_header.h>"}, Names: []string{"f"}})
	var compiler *CompilerError
	if !errors.As(err, &compiler) || !strings.Contains(err.Error(), "ard_no_such_header.h") {
		t.Fatalf("error = %v, want the compiler's, naming the header", err)
	}
}

func TestClangReportsACompilerThatIsNotClang(t *testing.T) {
	// A compiler that preprocesses but prints no AST, as gcc does not.
	dir := t.TempDir()
	fake := filepath.Join(dir, "fakecc")
	if err := os.WriteFile(fake, []byte("#!/bin/sh\ncase \"$*\" in *-E*) exit 0;; esac\necho 'cc: unrecognized option -ast-dump=json' >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	_, err := ResolveClang(context.Background(), ClangRequest{Compiler: []string{fake}, Includes: []string{"#include <stdio.h>"}, Names: []string{"puts"}})
	if !errors.Is(err, ErrNotClang) {
		t.Fatalf("error = %v, want ErrNotClang", err)
	}
}
