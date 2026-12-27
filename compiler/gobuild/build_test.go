package gobuild

import (
	"bytes"
	"context"
	"debug/buildinfo"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/akonwi/ard/compiler/toolchain"
)

// workspace writes a module shaped like the ones Ard generates: a main
// package and plain packages for Ard to compile, an ffi package people wrote
// with a package it imports, and a package with embedded files.
func workspace(t *testing.T, extra map[string]string) string {
	t.Helper()
	return writeWorkspace(t, t.TempDir(), extra)
}

// writeFiles writes files into dir.
func writeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func writeWorkspace(t *testing.T, dir string, extra map[string]string) string {
	t.Helper()
	files := map[string]string{
		"go.mod": "module app\n\ngo 1.27\n",
		"main.go": `package main

import (
	"fmt"

	"app/embedded"
	"app/ffi"
	"app/lib"
)

func main() {
	fmt.Println(lib.Greeting(), ffi.Shout("ffi"), embedded.Text())
}
`,
		"lib/lib.go":           "package lib\n\nimport \"app/lib/inner\"\n\nfunc Greeting() string { return \"hello \" + inner.Name }\n",
		"lib/inner/inner.go":   "package inner\n\nconst Name = \"inner\"\n",
		"ffi/ffi.go":           "package ffi\n\nimport \"app/shared\"\n\nfunc Shout(s string) string { return shared.Upper(s) + \"!\" }\n",
		"shared/shared.go":     "package shared\n\nimport \"strings\"\n\nfunc Upper(s string) string { return strings.ToUpper(s) }\n",
		"embedded/embedded.go": "package embedded\n\nimport _ \"embed\"\n\n//go:embed data.txt\nvar data string\n\nfunc Text() string { return data }\n",
		"embedded/data.txt":    "embedded",
	}
	for name, content := range extra {
		files[name] = content
	}
	for name, content := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func testOptions(t *testing.T, dir string, args ...string) Options {
	return Options{
		Dir:      dir,
		Output:   filepath.Join(dir, "bin", "app"),
		Env:      append(os.Environ(), "GOFLAGS=-mod=mod"),
		Args:     args,
		GoBuilt:  []string{"ffi"},
		CacheDir: filepath.Join(t.TempDir(), "cache"),
		Stderr:   &bytes.Buffer{},
	}
}

func goBuild(t *testing.T, opts Options) string {
	t.Helper()
	tc, err := toolchain.Current()
	if err != nil {
		t.Fatal(err)
	}
	output := filepath.Join(t.TempDir(), "app-go")
	cmd := tc.Command(opts.Dir, opts.Env, append(append([]string{"build", "-o", output}, opts.Args...), ".")...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	return output
}

func runProgram(t *testing.T, path string) string {
	t.Helper()
	out, err := exec.Command(path).CombinedOutput()
	if err != nil {
		t.Fatalf("%s: %v\n%s", path, err, out)
	}
	return string(out)
}

func mustRun(t *testing.T, opts Options) *builder {
	t.Helper()
	b, err := run(context.Background(), opts)
	if err != nil {
		t.Fatalf("build: %v\n%s", err, opts.Stderr)
	}
	return b
}

func TestBuildDividesPackagesWithTheGoCommand(t *testing.T) {
	b := mustRun(t, testOptions(t, workspace(t, nil)))
	var own []string
	for path := range b.plan.own {
		own = append(own, path)
	}
	sort.Strings(own)
	// shared is plain Go Ard could compile, but ffi imports it, and the go
	// command can only use archives it built.
	if want := []string{"app", "app/lib", "app/lib/inner"}; !slices.Equal(own, want) {
		t.Fatalf("Ard compiled %q, want %q", own, want)
	}
}

func TestBuildMatchesGoBuild(t *testing.T) {
	cross := []string{"GOOS=linux", "GOARCH=amd64", "GOAMD64=v3"}
	if runtime.GOOS == "linux" {
		cross = []string{"GOOS=windows", "GOARCH=arm64"}
	}
	for _, test := range []struct {
		name string
		args []string
		env  []string
	}{
		{"development", []string{"-ldflags=-s -w"}, nil},
		{"release", nil, nil},
		{"tags and trimmed paths", []string{"-tags=special", "-trimpath", "-gcflags=./...=-l"}, nil},
		{"another platform", []string{"-ldflags=-s -w"}, cross},
	} {
		t.Run(test.name, func(t *testing.T) {
			opts := testOptions(t, workspace(t, nil), test.args...)
			opts.Env = append(opts.Env, test.env...)
			mustRun(t, opts)
			want := goBuild(t, opts)
			if test.env == nil {
				if got, want := runProgram(t, opts.Output), runProgram(t, want); got != want {
					t.Fatalf("output = %q, want %q", got, want)
				}
			}
			gotInfo, err := buildinfo.ReadFile(opts.Output)
			if err != nil {
				t.Fatal(err)
			}
			wantInfo, err := buildinfo.ReadFile(want)
			if err != nil {
				t.Fatal(err)
			}
			if gotInfo.String() != wantInfo.String() {
				t.Fatalf("build info differs\ngot:\n%s\nwant:\n%s", gotInfo, wantInfo)
			}
		})
	}
}

func TestBuildReusesArchivesUntilTheirInputsChange(t *testing.T) {
	opts := testOptions(t, workspace(t, nil), "-ldflags=-s -w")
	if b := mustRun(t, opts); b.compiled != 3 {
		t.Fatalf("first build compiled %d packages, want 3", b.compiled)
	}
	if b := mustRun(t, opts); b.compiled != 0 || b.linked {
		t.Fatalf("unchanged build compiled %d packages and linked %v, want neither", b.compiled, b.linked)
	}
	path := filepath.Join(opts.Dir, "lib", "lib.go")
	if err := os.WriteFile(path, []byte("package lib\n\nimport \"app/lib/inner\"\n\nfunc Greeting() string { return \"hi \" + inner.Name }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if b := mustRun(t, opts); b.compiled != 2 {
		t.Fatalf("after editing lib, compiled %d packages, want lib and main", b.compiled)
	}
	if got := runProgram(t, opts.Output); !strings.HasPrefix(got, "hi inner") {
		t.Fatalf("output = %q, want the edit", got)
	}
}

func TestBuildKeepsImportersWhoseImportsKeepTheirExportData(t *testing.T) {
	lib := func(word string) map[string]string {
		return map[string]string{"lib/lib.go": "package lib\n\nimport \"app/lib/inner\"\n\n//go:noinline\nfunc Greeting() string { return \"" + word + " \" + inner.Name }\n"}
	}
	opts := testOptions(t, workspace(t, lib("hello")), "-ldflags=-s -w")
	mustRun(t, opts)
	writeWorkspace(t, opts.Dir, lib("howdy"))
	// Greeting's body is not part of lib's export data, so main, which
	// reads only that, compiles to the same archive.
	if b := mustRun(t, opts); b.compiled != 1 {
		t.Fatalf("after editing a body, compiled %d packages, want only lib", b.compiled)
	}
	if got := runProgram(t, opts.Output); !strings.HasPrefix(got, "howdy inner") {
		t.Fatalf("output = %q, want the edit", got)
	}
}

func TestBuildRelinksAnOutputThatChanged(t *testing.T) {
	opts := testOptions(t, workspace(t, nil))
	mustRun(t, opts)
	if err := os.WriteFile(opts.Output, []byte("not a program"), 0o755); err != nil {
		t.Fatal(err)
	}
	if b := mustRun(t, opts); !b.linked {
		t.Fatal("did not relink an output that was overwritten")
	}
	if err := os.Remove(opts.Output); err != nil {
		t.Fatal(err)
	}
	if b := mustRun(t, opts); !b.linked {
		t.Fatal("did not relink a removed output")
	}
	if got := runProgram(t, opts.Output); !strings.HasPrefix(got, "hello inner") {
		t.Fatalf("output = %q", got)
	}
	other := opts
	other.Output = filepath.Join(t.TempDir(), "elsewhere")
	if b := mustRun(t, other); !b.linked {
		t.Fatal("did not link a new output path")
	}
}

func TestBuildRunsTheGoCommandOnlyWhenItsInputsChange(t *testing.T) {
	opts := testOptions(t, workspace(t, nil))
	opts.Env = append(opts.Env, "GOCACHE="+t.TempDir())
	if b := mustRun(t, opts); b.ranGo != 2 {
		t.Fatalf("first build ran the go command %d times, want 2", b.ranGo)
	}
	steps := []struct {
		name  string
		edit  func()
		ranGo int
		want  string
	}{
		{"nothing changed", func() {}, 0, "hello inner FFI! embedded"},
		{"a generated function body", func() {
			writeFiles(t, opts.Dir, map[string]string{"lib/lib.go": "package lib\n\nimport \"app/lib/inner\"\n\nfunc Greeting() string { return \"hey \" + inner.Name }\n"})
		}, 0, "hey inner FFI! embedded"},
		{"code people wrote", func() {
			writeFiles(t, opts.Dir, map[string]string{"ffi/ffi.go": "package ffi\n\nimport \"app/shared\"\n\nfunc Shout(s string) string { return shared.Upper(s) + \"?\" }\n"})
		}, 1, "hey inner FFI? embedded"},
		{"an embedded file", func() {
			writeFiles(t, opts.Dir, map[string]string{"embedded/data.txt": "changed"})
		}, 1, "hey inner FFI? changed"},
		{"a generated import", func() {
			writeFiles(t, opts.Dir, map[string]string{"lib/lib.go": "package lib\n\nimport (\n\t\"app/lib/inner\"\n\t\"strings\"\n)\n\nfunc Greeting() string { return strings.Repeat(\"yo \", 1) + inner.Name }\n"})
		}, 2, "yo inner FFI? changed"},
		{"the go command's environment", func() {
			opts.Env = append(opts.Env, "GOFLAGS=-mod=mod -buildvcs=false")
		}, 2, "yo inner FFI? changed"},
		{"its cache was cleared", func() {
			opts.Env = append(opts.Env, "GOCACHE="+t.TempDir())
		}, 2, "yo inner FFI? changed"},
	}
	for _, step := range steps {
		step.edit()
		b := mustRun(t, opts)
		if b.ranGo != step.ranGo {
			t.Errorf("after %s, ran the go command %d times, want %d", step.name, b.ranGo, step.ranGo)
		}
		if got := strings.TrimSpace(runProgram(t, opts.Output)); got != step.want {
			t.Fatalf("after %s, output = %q, want %q", step.name, got, step.want)
		}
	}
}

func TestBuildWatchesLocallyReplacedModules(t *testing.T) {
	local := t.TempDir()
	writeFiles(t, local, map[string]string{
		"go.mod":   "module example.com/local\n\ngo 1.27\n",
		"local.go": "package local\n\nconst Word = \"local\"\n",
	})
	// Like Ard's, this go.mod lacks a requirement the go command adds, and
	// is written afresh before every build.
	goMod := "module app\n\ngo 1.27\n\nreplace example.com/local => " + local + "\n"
	dir := workspace(t, map[string]string{
		"go.mod":     goMod,
		"ffi/ffi.go": "package ffi\n\nimport \"example.com/local\"\n\nfunc Shout(s string) string { return local.Word }\n",
	})
	opts := testOptions(t, dir)
	opts.Env = append(opts.Env, "GOCACHE="+t.TempDir())
	mustRun(t, opts)
	if data, _ := os.ReadFile(filepath.Join(dir, "go.mod")); string(data) == goMod {
		t.Fatal("the go command did not add the requirement; the test no longer covers a go.mod it edits")
	}
	steps := []struct {
		name  string
		files map[string]string
		ranGo int
		want  string
	}{
		{"nothing changed", nil, 0, "local"},
		{"a body", map[string]string{"local.go": "package local\n\nconst Word = \"edited\"\n"}, 1, "edited"},
		{"an import", map[string]string{"local.go": "package local\n\nimport \"strings\"\n\nvar Word = strings.ToUpper(\"edited\")\n"}, 2, "EDITED"},
		{"a new file", map[string]string{"more.go": "package local\n\nfunc init() { Word += \"+\" }\n"}, 2, "EDITED+"},
	}
	for _, step := range steps {
		writeFiles(t, local, step.files)
		writeFiles(t, dir, map[string]string{"go.mod": goMod})
		b := mustRun(t, opts)
		if b.ranGo != step.ranGo {
			t.Errorf("after %s, ran the go command %d times, want %d", step.name, b.ranGo, step.ranGo)
		}
		if got := runProgram(t, opts.Output); !strings.Contains(got, step.want) {
			t.Fatalf("after %s, output = %q, want %q", step.name, got, step.want)
		}
	}
}

func TestBuildReportsCompileErrors(t *testing.T) {
	dir := workspace(t, map[string]string{"lib/lib.go": "package lib\n\nfunc Greeting() string { return 1 }\n"})
	opts := testOptions(t, dir)
	_, err := run(context.Background(), opts)
	var buildErr *BuildError
	if !errors.As(err, &buildErr) {
		t.Fatalf("err = %v, want a BuildError", err)
	}
	stderr := opts.Stderr.(*bytes.Buffer).String()
	if !strings.Contains(stderr, "# app/lib\n") || !strings.Contains(stderr, "lib.go:3") {
		t.Fatalf("stderr = %q, want the compiler's error under the package", stderr)
	}
	if _, err := os.Stat(opts.Output); !os.IsNotExist(err) {
		t.Fatalf("output exists after a failed build: %v", err)
	}
}

func TestBuildLeavesUnsupportedFlagsToTheGoCommand(t *testing.T) {
	opts := testOptions(t, workspace(t, nil))
	opts.Env = append(opts.Env, "GOFLAGS=-mod=mod -toolexec=/bin/echo")
	if err := Build(context.Background(), opts); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("err = %v, want ErrUnsupported", err)
	}
	if _, err := os.Stat(opts.Output); !os.IsNotExist(err) {
		t.Fatalf("output exists after an unsupported build: %v", err)
	}
}

func TestBuildWithRaceDetector(t *testing.T) {
	if runtime.GOOS != "darwin" && os.Getenv("CGO_ENABLED") == "0" {
		t.Skip("the race detector needs cgo here")
	}
	opts := testOptions(t, workspace(t, nil), "-race")
	mustRun(t, opts)
	info, err := buildinfo.ReadFile(opts.Output)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(info.Settings, func(s debug.BuildSetting) bool { return s.Key == "-race" && s.Value == "true" }) {
		t.Fatalf("build info has no -race setting:\n%s", info)
	}
	if got := runProgram(t, opts.Output); !strings.HasPrefix(got, "hello inner FFI!") {
		t.Fatalf("output = %q", got)
	}
}

func TestBuildLinksCgoFromTheGoCommand(t *testing.T) {
	if _, err := exec.LookPath("cc"); err != nil {
		t.Skip("no C compiler")
	}
	dir := workspace(t, map[string]string{
		"ffi/ffi.go": "package ffi\n\n// static int twice(int x) { return 2 * x; }\nimport \"C\"\n\nimport \"app/shared\"\n\nfunc Shout(s string) string { return shared.Upper(s) + string(rune('0'+C.twice(2))) }\n",
	})
	opts := testOptions(t, dir)
	opts.Env = append(opts.Env, "CGO_ENABLED=1")
	mustRun(t, opts)
	if got := runProgram(t, opts.Output); !strings.HasPrefix(got, "hello inner FFI4") {
		t.Fatalf("output = %q", got)
	}
}

func TestBuildStampsVersionControlLikeGoBuild(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	tests := []struct {
		name     string
		rootMod  string
		modified bool
	}{
		{"project without go.mod", "", false},
		{"project without go.mod, modified", "", true},
		{"project with its own go.mod", "module example.com/proj\n\ngo 1.27\n", false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			repo := t.TempDir()
			if test.rootMod != "" {
				os.WriteFile(filepath.Join(repo, "go.mod"), []byte(test.rootMod), 0o644)
			}
			os.WriteFile(filepath.Join(repo, "main.ard"), []byte("fn main() {}\n"), 0o644)
			gitCommit(t, repo)
			// Ard writes its workspace inside the project.
			dir := writeWorkspace(t, filepath.Join(repo, "ard-out", "go", "build"), nil)
			if !test.modified {
				os.WriteFile(filepath.Join(repo, ".gitignore"), []byte("ard-out/\n"), 0o644)
				gitCommit(t, repo)
			}
			opts := testOptions(t, dir)
			mustRun(t, opts)
			gotInfo, err := buildinfo.ReadFile(opts.Output)
			if err != nil {
				t.Fatal(err)
			}
			wantInfo, err := buildinfo.ReadFile(goBuild(t, opts))
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(wantInfo.String(), "vcs.revision") {
				t.Fatalf("go build stamped no revision:\n%s", wantInfo)
			}
			if gotInfo.String() != wantInfo.String() {
				t.Fatalf("build info differs\ngot:\n%s\nwant:\n%s", gotInfo, wantInfo)
			}
		})
	}
}

func TestBuildLeavesRepositoryVersionedModulesToTheGoCommand(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	dir := workspace(t, nil)
	gitCommit(t, dir)
	opts := testOptions(t, dir)
	if err := Build(context.Background(), opts); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("err = %v, want ErrUnsupported: the go command versions app from the repository", err)
	}
}

func gitCommit(t *testing.T, dir string) {
	t.Helper()
	for _, args := range [][]string{{"init", "-q"}, {"add", "."}, {"commit", "-q", "-m", "commit"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
}

func TestBuildLinksCxxWithTheCxxCompiler(t *testing.T) {
	for _, tool := range []string{"cc", "c++"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("no %s", tool)
		}
	}
	dir := workspace(t, map[string]string{
		"ffi/ffi.go":   "package ffi\n\n// #cgo LDFLAGS: -lm\n// #include <math.h>\n// int twice(int x);\nimport \"C\"\n\nimport \"app/shared\"\n\nfunc Shout(s string) string { return shared.Upper(s) + string(rune('0'+C.twice(C.int(C.sqrt(4))))) }\n",
		"ffi/twice.cc": "#include <vector>\nextern \"C\" int twice(int x) { std::vector<int> v{x, x}; return v[0] + v[1]; }\n",
	})
	opts := testOptions(t, dir)
	opts.Env = append(opts.Env, "CGO_ENABLED=1")
	mustRun(t, opts)
	if got := runProgram(t, opts.Output); !strings.HasPrefix(got, "hello inner FFI4") {
		t.Fatalf("output = %q", got)
	}
}
