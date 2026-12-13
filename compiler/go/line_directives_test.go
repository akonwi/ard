package gotarget

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/akonwi/ard/compiler/air"
	"github.com/akonwi/ard/compiler/checker"
	"github.com/akonwi/ard/compiler/frontend"
)

func TestPanicStackTraceNamesArdSourceAndLine(t *testing.T) {
	projectDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(projectDir, "ard.toml"), []byte("name = \"tracecase\"\nard = \">= 0.1.0\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	helperPath := filepath.Join(projectDir, "helper.ard")
	helperSrc := strings.Join([]string{
		"fn explode(label: Str) {",    // line 1
		"  let msg = \"boom: {label}\"", // line 2
		"  panic(msg)",                  // line 3
		"}",                             // line 4
		"",
		"fn run_closure(label: Str) {", // line 6
		"  let task = fn() {",          // line 7
		"    explode(label)",           // line 8
		"  }",                          // line 9
		"  task()",                     // line 10
		"}",                            // line 11
	}, "\n") + "\n"
	if err := os.WriteFile(helperPath, []byte(helperSrc), 0o644); err != nil {
		t.Fatal(err)
	}
	mainPath := filepath.Join(projectDir, "main.ard")
	mainSrc := strings.Join([]string{
		"use tracecase/helper",        // line 1
		"",                            // line 2
		"fn main() {",                 // line 3
		"  let tag = \"from-main\"",   // line 4
		"  helper::run_closure(tag)",  // line 5
		"}",                           // line 6
	}, "\n") + "\n"
	if err := os.WriteFile(mainPath, []byte(mainSrc), 0o644); err != nil {
		t.Fatal(err)
	}

	loaded, err := frontend.LoadModule(mainPath)
	if err != nil {
		t.Fatalf("load module: %v", err)
	}
	program, err := air.Lower(loaded.Module)
	if err != nil {
		t.Fatalf("lower program: %v", err)
	}

	binaryPath := filepath.Join(t.TempDir(), "tracecase-bin")
	if _, err := BuildProgram(program, binaryPath, loaded.ProjectInfo); err != nil {
		t.Fatalf("build program: %v", err)
	}

	out, err := exec.Command(binaryPath).CombinedOutput()
	if err == nil {
		t.Fatalf("expected compiled program to panic, but it exited 0:\n%s", out)
	}
	trace := string(out)
	for _, want := range []string{
		"panic: boom: from-main",
		"\thelper.ard:3",
		"\thelper.ard:8",
		"\thelper.ard:10",
		"\tmain.ard:5",
	} {
		if !strings.Contains(trace, want) {
			t.Errorf("panic trace missing %q:\n%s", want, trace)
		}
	}
	if strings.Contains(trace, projectDir) {
		t.Errorf("panic trace leaked build-machine path %q:\n%s", projectDir, trace)
	}
}

func TestNoSourceMapOptOut(t *testing.T) {
	projectDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(projectDir, "ard.toml"), []byte("name = \"optout\"\nard = \">= 0.1.0\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mainPath := filepath.Join(projectDir, "main.ard")
	mainSrc := "fn main() {\n  panic(\"optout-boom\")\n}\n"
	if err := os.WriteFile(mainPath, []byte(mainSrc), 0o644); err != nil {
		t.Fatal(err)
	}

	loaded, err := frontend.LoadModule(mainPath)
	if err != nil {
		t.Fatalf("load module: %v", err)
	}
	program, err := air.Lower(loaded.Module)
	if err != nil {
		t.Fatalf("lower program: %v", err)
	}

	sources, err := GenerateSources(program, Options{PackageName: "main", ProjectInfo: loaded.ProjectInfo})
	if err != nil {
		t.Fatalf("GenerateSources default: %v", err)
	}
	foundLineDirective := false
	for _, src := range sources {
		if strings.Contains(string(src), "//line ") {
			foundLineDirective = true
			break
		}
	}
	if !foundLineDirective {
		t.Fatalf("expected generated Go sources to include //line directives by default")
	}

	sourcesOptOut, err := GenerateSources(program, Options{PackageName: "main", ProjectInfo: loaded.ProjectInfo, NoSourceMap: true})
	if err != nil {
		t.Fatalf("GenerateSources NoSourceMap: %v", err)
	}
	for name, src := range sourcesOptOut {
		if strings.Contains(string(src), "//line ") {
			t.Errorf("expected Options.NoSourceMap to suppress //line in %s:\n%s", name, src)
		}
	}

	binaryPath := filepath.Join(t.TempDir(), "optout-bin")
	if _, err := BuildProgramWithOptions(program, binaryPath, BuildOptions{NoSourceMap: true}, nil, loaded.ProjectInfo); err != nil {
		t.Fatalf("build program with NoSourceMap: %v", err)
	}
	out, err := exec.Command(binaryPath).CombinedOutput()
	if err == nil {
		t.Fatalf("expected panic, got exit 0:\n%s", out)
	}
	trace := string(out)
	if strings.Contains(trace, mainPath) {
		t.Errorf("expected NoSourceMap panic trace to omit Ard path %q:\n%s", mainPath, trace)
	}
	if !strings.Contains(trace, "main.go:") {
		t.Errorf("expected NoSourceMap panic trace to name generated main.go:\n%s", trace)
	}
}

func TestRenderFileWithLinesAttributionAndReset(t *testing.T) {
	stmtA1 := &ast.ExprStmt{X: &ast.CallExpr{Fun: ast.NewIdent("a1")}}
	stmtA2 := &ast.ExprStmt{X: &ast.CallExpr{Fun: ast.NewIdent("a2")}}
	stmtB := &ast.ExprStmt{X: &ast.CallExpr{Fun: ast.NewIdent("b")}}
	userDecl := &ast.FuncDecl{
		Name: ast.NewIdent("userFn"),
		Type: &ast.FuncType{Params: &ast.FieldList{}},
		Body: &ast.BlockStmt{List: []ast.Stmt{stmtA1, stmtA2, stmtB}},
	}
	synthDecl := &ast.FuncDecl{
		Name: ast.NewIdent("synthFn"),
		Type: &ast.FuncType{Params: &ast.FieldList{}},
		Body: &ast.BlockStmt{List: []ast.Stmt{
			&ast.ExprStmt{X: &ast.CallExpr{Fun: ast.NewIdent("helper")}},
		}},
	}
	file := &ast.File{
		Name:  ast.NewIdent("demo"),
		Decls: []ast.Decl{userDecl, synthDecl},
	}
	lines := newLineTable("demo.go")
	lines.declLines[userDecl] = lineTarget{file: "/src/demo.ard", line: 10}
	lines.stmtLines[stmtA1] = lineTarget{file: "/src/demo.ard", line: 11}
	lines.stmtLines[stmtA2] = lineTarget{file: "/src/demo.ard", line: 11}
	lines.stmtLines[stmtB] = lineTarget{file: "/src/demo.ard", line: 12}

	rendered, err := renderFileWithLines(file, lines)
	if err != nil {
		t.Fatalf("renderFileWithLines error = %v", err)
	}
	fset := token.NewFileSet()
	parsed, err := parser.ParseFile(fset, "/out/demo.go", rendered, parser.SkipObjectResolution)
	if err != nil {
		t.Fatalf("rendered source failed to parse: %v\n%s", err, rendered)
	}

	userParsed := parsed.Decls[0].(*ast.FuncDecl)
	if pos := fset.Position(userParsed.Body.List[0].Pos()); pos.Filename != "/src/demo.ard" || pos.Line != 11 {
		t.Errorf("stmtA1 pos = %s:%d, want /src/demo.ard:11", pos.Filename, pos.Line)
	}
	if pos := fset.Position(userParsed.Body.List[1].Pos()); pos.Filename != "/src/demo.ard" || pos.Line != 11 {
		t.Errorf("stmtA2 pos = %s:%d, want /src/demo.ard:11", pos.Filename, pos.Line)
	}
	if pos := fset.Position(userParsed.Body.List[2].Pos()); pos.Filename != "/src/demo.ard" || pos.Line != 12 {
		t.Errorf("stmtB pos = %s:%d, want /src/demo.ard:12", pos.Filename, pos.Line)
	}
	// Sequential Ard line 12 immediately after line 11 needs no redundant directive.
	if strings.Contains(string(rendered), "//line /src/demo.ard:12") {
		t.Errorf("expected no redundant //line directive for sequential line 12:\n%s", rendered)
	}

	synthParsed := parsed.Decls[1].(*ast.FuncDecl)
	if pos := fset.Position(synthParsed.Pos()); pos.Filename != "/out/demo.go" {
		t.Errorf("synthetic decl filename = %q, want /out/demo.go\n%s", pos.Filename, rendered)
	}
}

func TestRuntimeCallerAndMultiTempAndAsyncStartMapToArdLines(t *testing.T) {
	projectDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(projectDir, "ard.toml"), []byte("name = \"callercase\"\nard = \">= 0.1.0\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projectDir, "go.mod"), []byte("module callercase\n\ngo 1.27\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(projectDir, "ffi"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projectDir, "ffi", "ffi.go"), []byte(`package ffi

import (
	"fmt"
	"runtime"
)

func CallerSite() string {
	_, file, line, ok := runtime.Caller(1)
	if !ok {
		return "unknown"
	}
	return fmt.Sprintf("%s:%d", file, line)
}

func Pair(a, b string) string {
	return a + "|" + b
}
`), 0o644); err != nil {
		t.Fatal(err)
	}

	mainPath := filepath.Join(projectDir, "main.ard")
	mainSrc := strings.Join([]string{
		"use ard/async",                                       // line 1
		"use go:callercase/ffi",                               // line 2
		"",                                                    // line 3
		"fn check_generic(x: $T) Str {",                       // line 4
		"  let _ = x",                                         // line 5
		"  ffi::CallerSite()",                                 // line 6
		"}",                                                   // line 7
		"",                                                    // line 8
		"fn main() {",                                         // line 9
		"  let pair = ffi::Pair(ffi::CallerSite(), ffi::CallerSite())", // line 10
		"  let gen = check_generic(123)",                      // line 11
		"  if not pair == \"main.ard:10|main.ard:10\" {",      // line 12
		"    panic(\"unexpected pair: {pair}\")",              // line 13
		"  }",                                                 // line 14
		"  if not gen == \"main.ard:6\" {",                    // line 15
		"    panic(\"unexpected gen: {gen}\")",                // line 16
		"  }",                                                 // line 17
		"  let ch = Chan::new<Int>(0)",                        // line 18
		"  async::start(fn() {",                               // line 19
		"    panic(\"async-boom\")",                           // line 20
		"  })",                                                // line 21
		"  let _ = ch.recv()",                                 // line 22
		"}",                                                   // line 23
	}, "\n") + "\n"
	if err := os.WriteFile(mainPath, []byte(mainSrc), 0o644); err != nil {
		t.Fatal(err)
	}

	loaded, err := frontend.LoadModule(mainPath)
	if err != nil {
		t.Fatalf("load module: %v", err)
	}
	program, err := air.Lower(loaded.Module)
	if err != nil {
		t.Fatalf("lower program: %v", err)
	}

	binaryPath := filepath.Join(t.TempDir(), "callercase-bin")
	if _, err := BuildProgram(program, binaryPath, loaded.ProjectInfo); err != nil {
		t.Fatalf("build program: %v", err)
	}

	out, err := exec.Command(binaryPath).CombinedOutput()
	if err == nil {
		t.Fatalf("expected async panic, got exit 0:\n%s", out)
	}
	trace := string(out)
	for _, want := range []string{
		"panic: async-boom",
		"\tmain.ard:20",
		"\tmain.ard:19",
	} {
		if !strings.Contains(trace, want) {
			t.Errorf("async panic trace missing %q:\n%s", want, trace)
		}
	}
	if strings.Contains(trace, projectDir) {
		t.Errorf("async panic trace leaked build-machine path %q:\n%s", projectDir, trace)
	}
}

func TestSourceMapTrimpathAndGoBuildArgs(t *testing.T) {
	info := &checker.ProjectInfo{
		RootPath:      "/work/my proj",
		RootPackageID: "root",
		Packages: map[string]checker.PackageInfo{
			"root": {ID: "root", Name: "app", RootPath: "/work/my proj"},
			"dep1": {ID: "dep1", Name: "mylib", RootPath: "/work/my proj/deps/mylib"},
		},
	}

	opts := goBuildOptionsFor(info, BuildOptions{})
	wantTrim := "/work/my proj/deps/mylib=>mylib;/work/my proj=>"
	if opts.trimpath != wantTrim {
		t.Fatalf("trimpath = %q, want %q", opts.trimpath, wantTrim)
	}

	optsDisabled := goBuildOptionsFor(info, BuildOptions{NoSourceMap: true})
	if optsDisabled.trimpath != "" {
		t.Fatalf("NoSourceMap trimpath = %q, want empty", optsDisabled.trimpath)
	}

	args := goBuildArgs("out/app", goBuildOptions{
		release:  true,
		trimpath: wantTrim,
		goflags:  "'-gcflags=./...=-N -l'",
	})
	wantArgs := []string{
		"build", "-mod=mod", "-o", "out/app",
		"-gcflags=./...=-N -l '-trimpath=/work/my proj/deps/mylib=>mylib;/work/my proj=>'",
		".",
	}
	if !reflect.DeepEqual(args, wantArgs) {
		t.Fatalf("goBuildArgs() = %q, want %q", args, wantArgs)
	}
}
