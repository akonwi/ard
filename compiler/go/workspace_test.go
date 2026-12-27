package gotarget

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/akonwi/ard/compiler/air"
	"github.com/akonwi/ard/compiler/frontend"
	runtimesrc "github.com/akonwi/ard/compiler/runtime"
)

func TestWorkspaceWriterLeavesUnchangedFilesAlone(t *testing.T) {
	root := t.TempDir()
	if err := newWorkspaceWriter(root).writeFile("pkg/a.go", []byte("package pkg\n")); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "pkg", "a.go")
	old := time.Now().Add(-time.Hour).Truncate(time.Second)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	w := newTrackingWorkspaceWriter(root)
	if err := w.writeFile("pkg/a.go", []byte("package pkg\n")); err != nil {
		t.Fatal(err)
	}
	if info, _ := os.Stat(path); !info.ModTime().Equal(old) {
		t.Fatalf("unchanged file was rewritten: mtime %v, want %v", info.ModTime(), old)
	}
	if err := w.writeFile("pkg/a.go", []byte("package pkg // changed\n")); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(path); string(data) != "package pkg // changed\n" {
		t.Fatalf("changed file = %q", data)
	}
}

func TestWorkspaceWriterPrunesWhatItDidNotWrite(t *testing.T) {
	root := t.TempDir()
	first := newTrackingWorkspaceWriter(root)
	for _, name := range []string{"main.go", "old/old.go", "keep/deep/x.go", ".bin/program", "results.json"} {
		if err := first.writeFile(name, []byte(name)); err != nil {
			t.Fatal(err)
		}
	}
	second := newTrackingWorkspaceWriter(root)
	if err := second.writeFile("main.go", []byte("main.go")); err != nil {
		t.Fatal(err)
	}
	if err := second.prune(".bin", "results.json"); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]bool{
		"main.go": true, ".bin/program": true, "results.json": true,
		"old/old.go": false, "old": false, "keep/deep/x.go": false, "keep": false,
	} {
		if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(name))); (err == nil) != want {
			t.Errorf("%s exists = %v, want %v", name, err == nil, want)
		}
	}
}

func TestWorkspaceWriterReplacesWhatIsInTheWay(t *testing.T) {
	root := t.TempDir()
	w := newTrackingWorkspaceWriter(root)
	if err := w.writeFile("pkg", []byte("a file where a package now goes")); err != nil {
		t.Fatal(err)
	}
	if err := w.writeFile("pkg/a.go", []byte("package pkg\n")); err != nil {
		t.Fatalf("file in the way of a directory: %v", err)
	}
	if err := w.writeFile("dir/x.go", []byte("package dir\n")); err != nil {
		t.Fatal(err)
	}
	if err := w.writeFile("dir", []byte("now a file")); err != nil {
		t.Fatalf("directory in the way of a file: %v", err)
	}
}

func TestWorkspaceWriterWithoutTrackingPrunesNothing(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "other"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := newWorkspaceWriter(root).prune(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "other")); err != nil {
		t.Fatal("an untracking writer removed a file")
	}
}

func TestBuildProgramRewritesOnlyChangedFilesAndRemovesStaleOnes(t *testing.T) {
	projectDir := t.TempDir()
	write := func(name, source string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(projectDir, name), []byte(source), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	build := func() {
		t.Helper()
		loaded, err := frontend.LoadModule(filepath.Join(projectDir, "main.ard"))
		if err != nil {
			t.Fatalf("load module: %v", err)
		}
		program, err := air.Lower(loaded.Module)
		if err != nil {
			t.Fatalf("lower: %v", err)
		}
		if _, err := BuildProgram(program, filepath.Join(projectDir, "app"), loaded.ProjectInfo); err != nil {
			t.Fatalf("build: %v", err)
		}
	}
	write("ard.toml", "name = \"inplace\"\nard = \">= 0.1.0\"\n")
	write("helper.ard", "fn word() Str { \"helper\" }\n")
	write("main.ard", "use inplace/helper\n\nfn main() {\n  let _ = helper::word()\n}\n")
	build()

	workspace := filepath.Join(projectDir, "ard-out", "go", "build")
	runtimeFile := filepath.Join(workspace, "internal", "ard", runtimeSourceFileForTest(t))
	old := time.Now().Add(-time.Hour).Truncate(time.Second)
	if err := os.Chtimes(runtimeFile, old, old); err != nil {
		t.Fatal(err)
	}
	helperDir := generatedPackageDir(t, workspace, "helper")

	write("main.ard", "fn main() {\n  let _ = \"no helper\"\n}\n")
	build()
	if info, err := os.Stat(runtimeFile); err != nil || !info.ModTime().Equal(old) {
		t.Fatalf("unchanged runtime file was rewritten (%v)", err)
	}
	if _, err := os.Stat(helperDir); !os.IsNotExist(err) {
		t.Fatalf("package for the removed import is still in the workspace: %v", err)
	}
}

func runtimeSourceFileForTest(t *testing.T) string {
	t.Helper()
	if len(runtimesrc.SourceFileNames) == 0 {
		t.Fatal("no runtime sources")
	}
	return runtimesrc.SourceFileNames[0]
}

// generatedPackageDir finds the workspace directory generated for the Ard
// module named name.
func generatedPackageDir(t *testing.T, workspace, name string) string {
	t.Helper()
	var found string
	filepath.WalkDir(workspace, func(path string, d os.DirEntry, err error) error {
		if err == nil && d.IsDir() && d.Name() == name && found == "" {
			found = path
		}
		return nil
	})
	if found == "" {
		t.Fatalf("no generated directory for %s in %s", name, workspace)
	}
	return found
}

func TestUseGoBuildSkipsArdsOwnBuild(t *testing.T) {
	for _, useGoBuild := range []bool{false, true} {
		t.Run(map[bool]string{false: "Ard's build", true: "go build"}[useGoBuild], func(t *testing.T) {
			t.Setenv("ARD_CACHE_DIR", t.TempDir())
			if useGoBuild {
				t.Setenv(useGoBuildEnvVar, "1")
			}
			dir := t.TempDir()
			w := newWorkspaceWriter(dir)
			w.writeFile("go.mod", []byte("module hatch\n\ngo 1.27\n"))
			w.writeFile("main.go", []byte("package main\n\nfunc main() {}\n"))
			output := filepath.Join(dir, "hatch")
			if err := buildGeneratedProgram(dir, output, goBuildOptions{}); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(output); err != nil {
				t.Fatalf("no program: %v", err)
			}
			_, err := os.Stat(BuildCacheDir())
			if usedArd := err == nil; usedArd == useGoBuild {
				t.Fatalf("Ard's build cache exists = %v with %s=%v", usedArd, useGoBuildEnvVar, useGoBuild)
			}
		})
	}
}
