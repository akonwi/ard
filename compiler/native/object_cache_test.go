package native

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/akonwi/ard/compiler/platform"
)

const cachedProgram = `use go:fmt

fn double(n: Int) Int {
  n * 2
}

fn main() {
  fmt::Println(double(21))
}
`

// A build keeps the object of each unit it compiles, and compiles a unit
// again only when its C changes.
func TestBuildKeepsObjects(t *testing.T) {
	if _, err := exec.LookPath("cc"); err != nil {
		t.Skip("no C compiler available")
	}
	cache := t.TempDir()
	t.Setenv("ARD_CACHE_DIR", cache)
	objects := func() map[string]bool {
		entries, err := os.ReadDir(filepath.Join(cache, "native", cacheLayout, "objects"))
		if err != nil {
			t.Fatal(err)
		}
		names := map[string]bool{}
		for _, entry := range entries {
			if strings.HasPrefix(entry.Name(), "partial-") {
				t.Fatalf("%s was left behind", entry.Name())
			}
			names[entry.Name()] = true
		}
		return names
	}
	build := func(source string, debug bool) string {
		t.Helper()
		program, err := frontendForTest("main.ard", source)
		if err != nil {
			t.Fatalf("frontend: %v", err)
		}
		binary := filepath.Join(t.TempDir(), "program")
		if err := Build(program, BuildOptions{Output: binary, Debug: debug}); err != nil {
			t.Fatalf("build: %v", err)
		}
		out, err := exec.Command(binary).Output()
		if err != nil {
			t.Fatalf("run: %v", err)
		}
		return strings.TrimSpace(string(out))
	}

	if got := build(cachedProgram, true); got != "42" {
		t.Fatalf("the program printed %q", got)
	}
	first := objects()
	if len(first) < 3 {
		t.Fatalf("kept %d objects, want the runtime's, the module's and the entry's", len(first))
	}

	// The same program again compiles nothing.
	build(cachedProgram, true)
	if again := objects(); len(again) != len(first) {
		t.Fatalf("building the same program again kept %d objects, had %d", len(again), len(first))
	}

	// A change inside a function compiles the module's unit and no other:
	// the runtime's object and the entry's are the ones kept before.
	if got := build(strings.Replace(cachedProgram, "n * 2", "n * 3", 1), true); got != "63" {
		t.Fatalf("the changed program printed %q", got)
	}
	changed := objects()
	if added := len(changed) - len(first); added != 1 {
		t.Fatalf("a change inside one function compiled %d units, want 1", added)
	}

	// A release build is built another way, and shares nothing with these.
	if got := build(cachedProgram, false); got != "42" {
		t.Fatalf("the release program printed %q", got)
	}
	if release := objects(); len(release) <= len(changed) {
		t.Fatalf("a release build kept no objects of its own")
	}
}

// An object taken from the cache after it was handed to a build, as
// another build's trimming may take it, is compiled again into a directory
// of the build's own and the program linked from there: a build does not
// fail because the cache lost something. A
// compiler before cacheLayout trimmed `native/objects` with no grace while
// builds of this one were linking from it.
func TestBuildCompilesAgainWhatIsGoneBeforeTheLink(t *testing.T) {
	if _, err := exec.LookPath("cc"); err != nil {
		t.Skip("no C compiler available")
	}
	cache := t.TempDir()
	t.Setenv("ARD_CACHE_DIR", cache)
	program, err := frontendForTest("main.ard", cachedProgram)
	if err != nil {
		t.Fatalf("frontend: %v", err)
	}
	kept := filepath.Join(cache, "native", cacheLayout, "objects")
	// Kept first, so that the build below is handed objects already there.
	if err := Build(program, BuildOptions{Output: filepath.Join(t.TempDir(), "program"), Debug: true}); err != nil {
		t.Fatalf("build: %v", err)
	}
	var taken []string
	beforeLink = func(objects []string) {
		for _, object := range objects {
			if filepath.Dir(object) == kept {
				if err := os.Remove(object); err != nil {
					t.Errorf("remove %s: %v", object, err)
				}
				taken = append(taken, object)
			}
		}
	}
	defer func() { beforeLink = nil }()
	binary := filepath.Join(t.TempDir(), "program")
	if err := Build(program, BuildOptions{Output: binary, Debug: true}); err != nil {
		t.Fatalf("build with its objects taken before the link: %v", err)
	}
	if len(taken) < 3 {
		t.Fatalf("took %d objects, want the runtime's, the module's and the entry's", len(taken))
	}
	out, err := exec.Command(binary).Output()
	if err != nil || strings.TrimSpace(string(out)) != "42" {
		t.Fatalf("run printed %q: %v", out, err)
	}
	// What is being compiled is written where no trimming looks, and
	// nothing is left there.
	if left, err := os.ReadDir(filepath.Join(cache, "native", cacheLayout, "partial")); err != nil || len(left) > 0 {
		t.Errorf("left half written: %v, %v", left, err)
	}
	// A build of an older compiler trims only where it kept its own.
	for _, old := range []string{"objects", "include"} {
		if _, err := os.Stat(filepath.Join(cache, "native", old)); err == nil {
			t.Errorf("native/%s was written; a compiler before cacheLayout trims it", old)
		}
	}
}

// Builds made while the cache's objects are taken away over and over, as
// often as every 10 ms, all succeed: the second attempt at the link does
// not read the cache.
func TestBuildSucceedsWhileTheCacheIsEmptiedOverAndOver(t *testing.T) {
	if _, err := exec.LookPath("cc"); err != nil {
		t.Skip("no C compiler available")
	}
	cache := t.TempDir()
	t.Setenv("ARD_CACHE_DIR", cache)
	kept := filepath.Join(cache, "native", cacheLayout, "objects")
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			case <-time.After(10 * time.Millisecond):
			}
			entries, _ := os.ReadDir(kept)
			for _, entry := range entries {
				os.Remove(filepath.Join(kept, entry.Name()))
			}
		}
	}()
	defer func() {
		close(stop)
		<-done
	}()
	for i := 0; i < 6; i++ {
		source := strings.Replace(cachedProgram, "n * 2", fmt.Sprintf("n * 2 + %d", i), 1)
		program, err := frontendForTest("main.ard", source)
		if err != nil {
			t.Fatalf("frontend: %v", err)
		}
		binary := filepath.Join(t.TempDir(), "program")
		if err := Build(program, BuildOptions{Output: binary, Debug: i%2 == 0}); err != nil {
			t.Fatalf("build %d with the cache emptied every 10 ms: %v", i, err)
		}
		out, err := exec.Command(binary).Output()
		if want := fmt.Sprint(42 + i); err != nil || strings.TrimSpace(string(out)) != want {
			t.Fatalf("build %d printed %q, want %s: %v", i, out, want, err)
		}
	}
	// A build for another system is linked by zig, which takes seconds:
	// the widest window for an object to go.
	if _, err := exec.LookPath("zig"); err != nil || os.Getenv("CC") != "" {
		return
	}
	for i, target := range []platform.Platform{{OS: "linux", Arch: "arm64"}, {OS: "windows", Arch: "amd64"}, {OS: "linux", Arch: "amd64"}} {
		source := strings.Replace(cachedProgram, "n * 2", fmt.Sprintf("n * 3 + %d", i), 1)
		program, err := frontendForTest("main.ard", source)
		if err != nil {
			t.Fatalf("frontend: %v", err)
		}
		binary := filepath.Join(t.TempDir(), "program")
		if err := Build(program, BuildOptions{Output: binary, Target: target}); err != nil {
			t.Fatalf("build for %s with the cache emptied every 10 ms: %v", target, err)
		}
		if info, err := os.Stat(binary); err != nil || info.Size() == 0 {
			t.Fatalf("build for %s wrote no program: %v", target, err)
		}
	}
}

// Without the cache every unit is compiled where the build is, and the
// program is the same.
func TestBuildWithoutObjectCache(t *testing.T) {
	if _, err := exec.LookPath("cc"); err != nil {
		t.Skip("no C compiler available")
	}
	cache := t.TempDir()
	t.Setenv("ARD_CACHE_DIR", cache)
	t.Setenv("ARD_NATIVE_CACHE", "off")
	program, err := frontendForTest("main.ard", cachedProgram)
	if err != nil {
		t.Fatalf("frontend: %v", err)
	}
	for _, debug := range []bool{true, false} {
		binary := filepath.Join(t.TempDir(), "program")
		if err := Build(program, BuildOptions{Output: binary, Debug: debug}); err != nil {
			t.Fatalf("build: %v", err)
		}
		out, err := exec.Command(binary).Output()
		if err != nil || strings.TrimSpace(string(out)) != "42" {
			t.Fatalf("run printed %q: %v", out, err)
		}
	}
	if _, err := os.Stat(filepath.Join(cache, "native")); err == nil {
		t.Fatalf("objects were kept with the cache off")
	}
}

// A program is built into a directory that is not there yet, which is made.
func TestBuildMakesTheDirectoryOfItsOutput(t *testing.T) {
	if _, err := exec.LookPath("cc"); err != nil {
		t.Skip("no C compiler available")
	}
	program, err := frontendForTest("main.ard", "use ard/io\n\nfn main() {\n  io::print(\"built\")\n}\n")
	if err != nil {
		t.Fatalf("frontend: %v", err)
	}
	binary := filepath.Join(t.TempDir(), "out", "bin", "program")
	if err := Build(program, BuildOptions{Output: binary}); err != nil {
		t.Fatalf("build: %v", err)
	}
	out, err := exec.Command(binary).Output()
	if err != nil || strings.TrimSpace(string(out)) != "built" {
		t.Fatalf("run: %q, %v", out, err)
	}
}

// Trimming the cache leaves what was used within trimGrace, even past the
// limit: another build may be compiling or linking with it, as the native
// tests and a build run at the same time over one cache do.
func TestTrimLeavesWhatWasUsedLately(t *testing.T) {
	dir := t.TempDir()
	old := time.Now().Add(-2 * trimGrace)
	for i := 0; i < 8; i++ {
		path := filepath.Join(dir, fmt.Sprintf("old-%d", i))
		if err := os.Mkdir(path, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 8; i++ {
		if err := os.Mkdir(filepath.Join(dir, fmt.Sprintf("new-%d", i)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	trimCache(dir, 4, time.Now().Add(-trimGrace))
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	left := map[string]bool{}
	for _, entry := range entries {
		left[entry.Name()] = true
	}
	for i := 0; i < 8; i++ {
		if !left[fmt.Sprintf("new-%d", i)] {
			t.Errorf("new-%d, used lately, was removed", i)
		}
		if left[fmt.Sprintf("old-%d", i)] {
			t.Errorf("old-%d, used long ago, was left", i)
		}
	}
}
