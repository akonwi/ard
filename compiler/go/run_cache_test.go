package gotarget

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/akonwi/ard/compiler/air"
	"github.com/akonwi/ard/compiler/checker"
	"github.com/akonwi/ard/compiler/frontend"
	"github.com/akonwi/ard/compiler/platform"
)

func captureRunStdout(t *testing.T, fn func() error) (string, error) {
	t.Helper()
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	os.Stdout = w
	runErr := fn()
	if err := w.Close(); err != nil {
		os.Stdout = old
		t.Fatalf("close pipe writer: %v", err)
	}
	os.Stdout = old
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("read pipe: %v", err)
	}
	_ = r.Close()
	return string(out), runErr
}

func withCountedRunBuilds(t *testing.T) *int {
	t.Helper()
	var count int
	prev := runCacheBuildFunc
	runCacheBuildFunc = func(dir string, outputPath string, opts goBuildOptions) error {
		count++
		return prev(dir, outputPath, opts)
	}
	t.Cleanup(func() {
		runCacheBuildFunc = prev
	})
	return &count
}

func loadAndLowerFile(t *testing.T, mainPath string, loadOpts ...frontend.LoadOptions) (*air.Program, *checker.ProjectInfo) {
	t.Helper()
	var (
		loaded *frontend.LoadResult
		err    error
	)
	if len(loadOpts) > 0 {
		loaded, err = frontend.LoadModuleWithOptions(mainPath, loadOpts[0])
	} else {
		loaded, err = frontend.LoadModule(mainPath)
	}
	if err != nil {
		t.Fatalf("load module %s: %v", mainPath, err)
	}
	program, err := air.Lower(loaded.Module)
	if err != nil {
		t.Fatalf("lower module %s: %v", mainPath, err)
	}
	return program, loaded.ProjectInfo
}

func TestRunCacheKeyInvalidation(t *testing.T) {
	root := t.TempDir()
	workspace := filepath.Join(root, "workspace")
	depDir := filepath.Join(root, "localdep")
	if err := os.MkdirAll(workspace, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(depDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(depDir, "go.mod"), []byte("module example.com/localdep\n\ngo 1.27.0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	depGoPath := filepath.Join(depDir, "dep.go")
	if err := os.WriteFile(depGoPath, []byte("package localdep\n\nfunc Value() string { return \"v1\" }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	goMod := "module example.com/app\n\ngo 1.27.0\n\nrequire example.com/localdep v0.0.0\n\nreplace example.com/localdep => " + depDir + "\n"
	if err := os.WriteFile(filepath.Join(workspace, "go.mod"), []byte(goMod), 0o644); err != nil {
		t.Fatal(err)
	}
	mainGoPath := filepath.Join(workspace, "main.go")
	if err := os.WriteFile(mainGoPath, []byte("package main\nfunc main() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	baseOpts := goBuildOptions{
		tags:     []string{"alpha"},
		trimpath: "/proj=>.",
	}
	baseEnv := goBuildEnv{
		GoVersion:  "go1.27.4",
		GOOS:       "linux",
		GOARCH:     "amd64",
		CgoEnabled: "1",
	}
	baseIdentity := "ard-test-v1"

	baseKey, err := computeRunCacheKey(workspace, baseOpts, baseEnv, baseIdentity)
	if err != nil {
		t.Fatalf("computeRunCacheKey(base) error = %v", err)
	}

	// Identical inputs produce identical key.
	sameKey, err := computeRunCacheKey(workspace, baseOpts, baseEnv, baseIdentity)
	if err != nil {
		t.Fatalf("computeRunCacheKey(same) error = %v", err)
	}
	if sameKey != baseKey {
		t.Fatalf("identical inputs produced different keys: %q vs %q", sameKey, baseKey)
	}

	// Files under .bin inside workspace do not affect the key.
	if err := os.MkdirAll(filepath.Join(workspace, ".bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workspace, ".bin", "app"), []byte("binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	withBinKey, err := computeRunCacheKey(workspace, baseOpts, baseEnv, baseIdentity)
	if err != nil {
		t.Fatalf("computeRunCacheKey(with .bin) error = %v", err)
	}
	if withBinKey != baseKey {
		t.Fatalf(".bin entry should not affect cache key: %q vs %q", withBinKey, baseKey)
	}

	assertDiff := func(name string, opts goBuildOptions, env goBuildEnv, identity string) {
		t.Helper()
		t.Run(name, func(t *testing.T) {
			key, err := computeRunCacheKey(workspace, opts, env, identity)
			if err != nil {
				t.Fatalf("computeRunCacheKey error = %v", err)
			}
			if key == baseKey {
				t.Fatalf("expected different key for %s, got identical %q", name, key)
			}
		})
	}

	// Compiler identity
	assertDiff("compiler version", baseOpts, baseEnv, "ard-test-v2")

	// Build options
	raceOpts := baseOpts
	raceOpts.race = true
	assertDiff("race flag", raceOpts, baseEnv, baseIdentity)

	releaseOpts := baseOpts
	releaseOpts.release = true
	assertDiff("release flag", releaseOpts, baseEnv, baseIdentity)

	tagsOpts := baseOpts
	tagsOpts.tags = []string{"alpha", "beta"}
	assertDiff("build tags", tagsOpts, baseEnv, baseIdentity)

	noSourceMapOpts := baseOpts
	noSourceMapOpts.trimpath = ""
	assertDiff("trimpath / no-source-map", noSourceMapOpts, baseEnv, baseIdentity)

	ldflagsOpts := baseOpts
	ldflagsOpts.goflags = "-ldflags=-X main.ver=1"
	assertDiff("goflags ldflags", ldflagsOpts, baseEnv, baseIdentity)

	platOpts := baseOpts
	platOpts.platform = platform.Platform{OS: "darwin", Arch: "arm64"}
	assertDiff("explicit platform", platOpts, baseEnv, baseIdentity)

	// Go toolchain env
	goVerEnv := baseEnv
	goVerEnv.GoVersion = "go1.28.0"
	assertDiff("GOVERSION", baseOpts, goVerEnv, baseIdentity)

	goosEnv := baseEnv
	goosEnv.GOOS = "darwin"
	assertDiff("GOOS", baseOpts, goosEnv, baseIdentity)

	goarchEnv := baseEnv
	goarchEnv.GOARCH = "arm64"
	assertDiff("GOARCH", baseOpts, goarchEnv, baseIdentity)

	cgoEnv := baseEnv
	cgoEnv.CgoEnabled = "0"
	assertDiff("CGO_ENABLED", baseOpts, cgoEnv, baseIdentity)

	expEnv := baseEnv
	expEnv.GoExperiment = "rangefunc"
	assertDiff("GOEXPERIMENT", baseOpts, expEnv, baseIdentity)

	cgoFlagsEnv := baseEnv
	cgoFlagsEnv.CgoLDFLAGS = "-lm"
	assertDiff("CGO_LDFLAGS", baseOpts, cgoFlagsEnv, baseIdentity)

	// Workspace source change and revert
	t.Run("workspace source edit and revert", func(t *testing.T) {
		if err := os.WriteFile(mainGoPath, []byte("package main\nfunc main() { println(1) }\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		editedKey, err := computeRunCacheKey(workspace, baseOpts, baseEnv, baseIdentity)
		if err != nil {
			t.Fatal(err)
		}
		if editedKey == baseKey {
			t.Fatalf("expected different key after editing main.go")
		}
		if err := os.WriteFile(mainGoPath, []byte("package main\nfunc main() {}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		revertedKey, err := computeRunCacheKey(workspace, baseOpts, baseEnv, baseIdentity)
		if err != nil {
			t.Fatal(err)
		}
		if revertedKey != baseKey {
			t.Fatalf("expected original key after reverting main.go: %q vs %q", revertedKey, baseKey)
		}
	})

	// Local replaced Go dependency edit and revert (without touching workspace)
	t.Run("local replace dependency edit and revert", func(t *testing.T) {
		if err := os.WriteFile(depGoPath, []byte("package localdep\n\nfunc Value() string { return \"v2\" }\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		depEditedKey, err := computeRunCacheKey(workspace, baseOpts, baseEnv, baseIdentity)
		if err != nil {
			t.Fatal(err)
		}
		if depEditedKey == baseKey {
			t.Fatalf("expected different key after editing local replaced Go dependency")
		}
		if err := os.WriteFile(depGoPath, []byte("package localdep\n\nfunc Value() string { return \"v1\" }\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		depRevertedKey, err := computeRunCacheKey(workspace, baseOpts, baseEnv, baseIdentity)
		if err != nil {
			t.Fatal(err)
		}
		if depRevertedKey != baseKey {
			t.Fatalf("expected original key after reverting local dependency: %q vs %q", depRevertedKey, baseKey)
		}
	})
}

func TestRunProgramCachesUnchangedAndRebuildsOnEditThenHitsOnRevert(t *testing.T) {
	t.Setenv("ARD_CACHE_DIR", t.TempDir())
	builds := withCountedRunBuilds(t)

	projectDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(projectDir, "ard.toml"), []byte("name = \"cached-app\"\nard = \">= 0.1.0\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mainPath := filepath.Join(projectDir, "main.ard")
	v1 := "use go:fmt\n\nfn main() {\n  fmt::Println(\"version-1\")\n}\n"
	v2 := "use go:fmt\n\nfn main() {\n  fmt::Println(\"version-2\")\n}\n"

	runOnce := func(src string) string {
		t.Helper()
		if err := os.WriteFile(mainPath, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
		program, info := loadAndLowerFile(t, mainPath)
		out, err := captureRunStdout(t, func() error {
			return RunProgramWithOptions(program, []string{"ard", "run", mainPath}, RunOptions{}, info)
		})
		if err != nil {
			t.Fatalf("RunProgramWithOptions error = %v", err)
		}
		return strings.TrimSpace(out)
	}

	// First run: miss -> builds = 1
	if got := runOnce(v1); got != "version-1" {
		t.Fatalf("run 1 output = %q, want version-1", got)
	}
	if *builds != 1 {
		t.Fatalf("builds after first run = %d, want 1", *builds)
	}

	// Second run unchanged: hit -> builds stays 1
	if got := runOnce(v1); got != "version-1" {
		t.Fatalf("run 2 output = %q, want version-1", got)
	}
	if *builds != 1 {
		t.Fatalf("builds after second unchanged run = %d, want 1 (expected cache hit)", *builds)
	}

	// Binary still placed under ard-out/go/run/.bin/<projectName>
	binPath := filepath.Join(projectDir, "ard-out", "go", "run", ".bin", "cached-app")
	if info, err := os.Stat(binPath); err != nil || info.IsDir() {
		t.Fatalf("expected binary at %s after cache hit: err=%v", binPath, err)
	}

	// Third run after edit: miss -> builds = 2
	if got := runOnce(v2); got != "version-2" {
		t.Fatalf("run 3 output = %q, want version-2", got)
	}
	if *builds != 2 {
		t.Fatalf("builds after edit = %d, want 2", *builds)
	}

	// Fourth run after revert to v1: hit -> builds stays 2
	if got := runOnce(v1); got != "version-1" {
		t.Fatalf("run 4 output = %q, want version-1", got)
	}
	if *builds != 2 {
		t.Fatalf("builds after revert = %d, want 2 (expected cache hit)", *builds)
	}
}

func TestRunProgramRebuildsOnBuildValueAndFlagsAndDependencyChanges(t *testing.T) {
	t.Run("build value override", func(t *testing.T) {
		t.Setenv("ARD_CACHE_DIR", t.TempDir())
		builds := withCountedRunBuilds(t)

		projectDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(projectDir, "ard.toml"), []byte("name = \"bv-app\"\nard = \">= 0.1.0\"\n\n[build.values]\ntag = { type = \"Str\", default = \"default-tag\" }\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		mainPath := filepath.Join(projectDir, "main.ard")
		if err := os.WriteFile(mainPath, []byte("use ard/build\nuse go:fmt\n\nfn main() {\n  fmt::Println(build::tag)\n}\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		runWithTag := func(tag string) string {
			t.Helper()
			var opts frontend.LoadOptions
			if tag != "" {
				opts.Build = checker.BuildOptions{
					Overrides: []checker.BuildOverride{{Name: "tag", Value: tag}},
				}
			}
			program, info := loadAndLowerFile(t, mainPath, opts)
			out, err := captureRunStdout(t, func() error {
				return RunProgramWithOptions(program, []string{"ard", "run", mainPath}, RunOptions{}, info)
			})
			if err != nil {
				t.Fatalf("RunProgramWithOptions error = %v", err)
			}
			return strings.TrimSpace(out)
		}

		if got := runWithTag("alpha"); got != "alpha" {
			t.Fatalf("got %q, want alpha", got)
		}
		if *builds != 1 {
			t.Fatalf("builds = %d, want 1", *builds)
		}
		if got := runWithTag("beta"); got != "beta" {
			t.Fatalf("got %q, want beta", got)
		}
		if *builds != 2 {
			t.Fatalf("builds = %d, want 2", *builds)
		}
		if got := runWithTag("alpha"); got != "alpha" {
			t.Fatalf("got %q, want alpha", got)
		}
		if *builds != 2 {
			t.Fatalf("builds = %d, want 2 (expected cache hit)", *builds)
		}
	})

	t.Run("no-source-map flag", func(t *testing.T) {
		t.Setenv("ARD_CACHE_DIR", t.TempDir())
		builds := withCountedRunBuilds(t)

		projectDir := t.TempDir()
		mainPath := filepath.Join(projectDir, "main.ard")
		if err := os.WriteFile(mainPath, []byte("use go:fmt\n\nfn main() {\n  fmt::Println(\"ok\")\n}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		program, info := loadAndLowerFile(t, mainPath)

		for _, tc := range []struct {
			noSourceMap bool
			wantBuilds  int
		}{
			{false, 1},
			{false, 1},
			{true, 2},
			{true, 2},
			{false, 2},
		} {
			if _, err := captureRunStdout(t, func() error {
				return RunProgramWithOptions(program, []string{"ard", "run", mainPath}, RunOptions{NoSourceMap: tc.noSourceMap}, info)
			}); err != nil {
				t.Fatalf("RunProgramWithOptions(NoSourceMap=%v) error = %v", tc.noSourceMap, err)
			}
			if *builds != tc.wantBuilds {
				t.Fatalf("NoSourceMap=%v: builds = %d, want %d", tc.noSourceMap, *builds, tc.wantBuilds)
			}
		}
	})

	t.Run("race flag", func(t *testing.T) {
		t.Setenv("ARD_CACHE_DIR", t.TempDir())
		builds := withCountedRunBuilds(t)

		projectDir := t.TempDir()
		mainPath := filepath.Join(projectDir, "main.ard")
		if err := os.WriteFile(mainPath, []byte("use go:fmt\n\nfn main() {\n  fmt::Println(\"ok\")\n}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		program, info := loadAndLowerFile(t, mainPath)

		if _, err := captureRunStdout(t, func() error {
			return RunProgramWithOptions(program, []string{"ard", "run", mainPath}, RunOptions{Race: false}, info)
		}); err != nil {
			t.Fatalf("non-race run error = %v", err)
		}
		if *builds != 1 {
			t.Fatalf("builds = %d, want 1", *builds)
		}

		_, raceErr := captureRunStdout(t, func() error {
			return RunProgramWithOptions(program, []string{"ard", "run", mainPath}, RunOptions{Race: true}, info)
		})
		var raceUnavailable *RaceUnavailableError
		if errors.As(raceErr, &raceUnavailable) {
			t.Skipf("race detector unavailable in this environment: %v", raceErr)
		}
		if raceErr != nil {
			t.Fatalf("race run error = %v", raceErr)
		}
		if *builds != 2 {
			t.Fatalf("builds after flipping --race = %d, want 2", *builds)
		}

		// Second --race run hits cache.
		if _, err := captureRunStdout(t, func() error {
			return RunProgramWithOptions(program, []string{"ard", "run", mainPath}, RunOptions{Race: true}, info)
		}); err != nil {
			t.Fatalf("second race run error = %v", err)
		}
		if *builds != 2 {
			t.Fatalf("builds after second --race run = %d, want 2", *builds)
		}
	})

	t.Run("local Go dependency edit without Ard edit", func(t *testing.T) {
		t.Setenv("ARD_CACHE_DIR", t.TempDir())
		builds := withCountedRunBuilds(t)

		root := t.TempDir()
		depDir := filepath.Join(root, "greeter")
		if err := os.MkdirAll(depDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(depDir, "go.mod"), []byte("module example.com/greeter\n\ngo 1.27.0\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		depGo := filepath.Join(depDir, "greeter.go")
		if err := os.WriteFile(depGo, []byte("package greeter\n\nfunc Hello() string { return \"from-go-v1\" }\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		appDir := filepath.Join(root, "app")
		if err := os.MkdirAll(appDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(appDir, "ard.toml"), []byte("name = \"dep-app\"\nard = \">= 0.1.0\"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(appDir, "go.mod"), []byte("module example.com/depapp\n\ngo 1.27.0\n\nrequire example.com/greeter v0.0.0\n\nreplace example.com/greeter => ../greeter\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		mainPath := filepath.Join(appDir, "main.ard")
		if err := os.WriteFile(mainPath, []byte("use go:fmt\nuse go:example.com/greeter\n\nfn main() {\n  fmt::Println(greeter::Hello())\n}\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		runApp := func() string {
			t.Helper()
			program, info := loadAndLowerFile(t, mainPath)
			out, err := captureRunStdout(t, func() error {
				return RunProgramWithOptions(program, []string{"ard", "run", mainPath}, RunOptions{}, info)
			})
			if err != nil {
				t.Fatalf("RunProgramWithOptions error = %v", err)
			}
			return strings.TrimSpace(out)
		}

		if got := runApp(); got != "from-go-v1" {
			t.Fatalf("run 1 = %q, want from-go-v1", got)
		}
		if *builds != 1 {
			t.Fatalf("builds = %d, want 1", *builds)
		}

		// Edit Go dependency ONLY (Ard file untouched).
		if err := os.WriteFile(depGo, []byte("package greeter\n\nfunc Hello() string { return \"from-go-v2\" }\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if got := runApp(); got != "from-go-v2" {
			t.Fatalf("run 2 after Go dep edit = %q, want from-go-v2", got)
		}
		if *builds != 2 {
			t.Fatalf("builds after Go dep edit = %d, want 2", *builds)
		}
	})
}

func TestRunProgramCachePreservesArgsExitCodeAndIO(t *testing.T) {
	t.Setenv("ARD_CACHE_DIR", t.TempDir())
	builds := withCountedRunBuilds(t)

	projectDir := t.TempDir()
	mainPath := filepath.Join(projectDir, "main.ard")
	src := `use go:fmt
use go:os

fn main() {
  let cwd = os::Getwd().expect("cwd")
  let envVal = os::Getenv("ARD_TEST_ENV")
  fmt::Println("args:", os::Args.size(), "env:", envVal, "cwd:", cwd)
  os::Exit(7)
}
`
	if err := os.WriteFile(mainPath, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	program, info := loadAndLowerFile(t, mainPath)
	t.Setenv("ARD_TEST_ENV", "hello-env")

	for run := 1; run <= 2; run++ {
		out, err := captureRunStdout(t, func() error {
			return RunProgramWithOptions(program, []string{"ard", "run", mainPath, "arg1", "arg2"}, RunOptions{}, info)
		})
		var exitErr *ProgramExitError
		if !errors.As(err, &exitErr) || exitErr.Code != 7 {
			t.Fatalf("run %d: err = %v, want ProgramExitError{Code: 7}", run, err)
		}
		if !strings.Contains(out, "args: 3") || !strings.Contains(out, "env: hello-env") {
			t.Fatalf("run %d: unexpected output %q", run, out)
		}
	}
	if *builds != 1 {
		t.Fatalf("builds = %d, want 1 (second run should hit cache)", *builds)
	}
}

func TestRunCacheEviction(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 4, 1, 12, 0, 0, 0, time.UTC)

	writeEntry := func(name string, size int, modTime time.Time) string {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, make([]byte, size), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, modTime, modTime); err != nil {
			t.Fatal(err)
		}
		return p
	}

	// Size-based LRU eviction: maxBytes = 250, 3 entries of 100 bytes each.
	e1 := writeEntry("entry1", 100, now.Add(-3*time.Minute))
	e2 := writeEntry("entry2", 100, now.Add(-2*time.Minute))
	e3 := writeEntry("entry3", 100, now.Add(-1*time.Minute))
	// Stale temp file older than 1 hour.
	staleTmp := writeEntry(".tmp-old", 50, now.Add(-2*time.Hour))

	// Touch e1 so e2 becomes the least recently used.
	if err := os.Chtimes(e1, now, now); err != nil {
		t.Fatal(err)
	}

	if err := pruneRunCache(dir, "entry3", 250, 30*24*time.Hour, now); err != nil {
		t.Fatalf("pruneRunCache error = %v", err)
	}

	if _, err := os.Stat(e1); err != nil {
		t.Fatalf("expected recently touched e1 to remain, err=%v", err)
	}
	if _, err := os.Stat(e2); !os.IsNotExist(err) {
		t.Fatalf("expected LRU e2 to be evicted, err=%v", err)
	}
	if _, err := os.Stat(e3); err != nil {
		t.Fatalf("expected protected e3 to remain, err=%v", err)
	}
	if _, err := os.Stat(staleTmp); !os.IsNotExist(err) {
		t.Fatalf("expected stale temp file to be removed, err=%v", err)
	}

	// Age-based eviction: entry older than maxAge is removed even if under maxBytes.
	ancient := writeEntry("ancient", 10, now.Add(-31*24*time.Hour))
	if err := pruneRunCache(dir, "entry3", 10*1024, 30*24*time.Hour, now); err != nil {
		t.Fatalf("pruneRunCache age error = %v", err)
	}
	if _, err := os.Stat(ancient); !os.IsNotExist(err) {
		t.Fatalf("expected ancient entry to be evicted, err=%v", err)
	}
}

func TestCleanRunCache(t *testing.T) {
	cacheRoot := t.TempDir()
	t.Setenv("ARD_CACHE_DIR", cacheRoot)

	runDir := RunCacheDir()
	gitDir := filepath.Join(cacheRoot, "git", "abc", "commit1")
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(gitDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(runDir, "deadbeef"), []byte("bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(gitDir, "ard.toml"), []byte("name = \"dep\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := CleanRunCache(); err != nil {
		t.Fatalf("CleanRunCache error = %v", err)
	}
	if _, err := os.Stat(runDir); !os.IsNotExist(err) {
		t.Fatalf("expected run cache dir to be removed, stat err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(gitDir, "ard.toml")); err != nil {
		t.Fatalf("expected git cache to remain intact, stat err = %v", err)
	}
}

func TestRunCacheKeyFollowsTheCompilerBehindTheCommand(t *testing.T) {
	workspace := t.TempDir()
	if err := os.WriteFile(filepath.Join(workspace, "main.go"), []byte("package main\nfunc main() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	t.Setenv("PATH", bin)
	writeCC := func(body string) {
		t.Helper()
		path := filepath.Join(bin, "mycc")
		if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		// Make the modification time differ even on a coarse clock.
		later := time.Now().Add(time.Duration(len(body)) * time.Second)
		if err := os.Chtimes(path, later, later); err != nil {
			t.Fatal(err)
		}
	}
	env := goBuildEnv{GoVersion: "go1.27.4", GOOS: "linux", GOARCH: "amd64", CgoEnabled: "1", CC: "mycc"}
	writeCC("exec clang \"$@\"")
	before, err := computeRunCacheKey(workspace, goBuildOptions{}, env, "id")
	if err != nil {
		t.Fatal(err)
	}
	writeCC("exec gcc-14 \"$@\" # another")
	after, err := computeRunCacheKey(workspace, goBuildOptions{}, env, "id")
	if err != nil {
		t.Fatal(err)
	}
	if before == after {
		t.Fatal("the key did not change when the program CC names did")
	}
}

func TestRunCacheKeyFollowsAnAlternateModfile(t *testing.T) {
	root := t.TempDir()
	workspace := filepath.Join(root, "workspace")
	v1, v2 := filepath.Join(root, "v1"), filepath.Join(root, "v2")
	for dir, files := range map[string]map[string]string{
		workspace: {"main.go": "package main\nfunc main() {}\n"},
		v1:        {"go.mod": "module example.com/dep\n", "dep.go": "package dep\nconst V = 1\n"},
		v2:        {"go.mod": "module example.com/dep\n", "dep.go": "package dep\nconst V = 2\n"},
	} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		for name, content := range files {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	alt := filepath.Join(root, "alt dir", "alt.mod")
	if err := os.MkdirAll(filepath.Dir(alt), 0o755); err != nil {
		t.Fatal(err)
	}
	writeAlt := func(dep string) {
		t.Helper()
		content := "module example.com/app\n\ngo 1.27.0\n\nrequire example.com/dep v0.0.0\n\nreplace example.com/dep => " + dep + "\n"
		if err := os.WriteFile(alt, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// Quoted as the go command splits GOFLAGS; the path has a space.
	env := goBuildEnv{GoVersion: "go1.27.4", GOOS: "linux", GOARCH: "amd64", GoFlags: "-mod=mod '-modfile=" + alt + "'"}
	key := func() string {
		t.Helper()
		k, err := computeRunCacheKey(workspace, goBuildOptions{}, env, "id")
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	writeAlt(v1)
	base := key()
	if err := os.WriteFile(filepath.Join(v1, "dep.go"), []byte("package dep\nconst V = 10\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if key() == base {
		t.Fatal("the key did not change when a directory the alternate modfile replaces with did")
	}
	edited := key()
	writeAlt(v2)
	if key() == edited {
		t.Fatal("the key did not change when the alternate modfile did")
	}
}

func TestRunCacheKeyFollowsOverlaidFiles(t *testing.T) {
	workspace := t.TempDir()
	if err := os.WriteFile(filepath.Join(workspace, "main.go"), []byte("package main\nfunc main() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	replacement := filepath.Join(t.TempDir(), "main.go")
	if err := os.WriteFile(replacement, []byte("package main\nfunc main() { println(1) }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	overlay := filepath.Join(t.TempDir(), "overlay.json")
	data := `{"Replace": {"` + filepath.Join(workspace, "main.go") + `": "` + replacement + `"}}`
	if err := os.WriteFile(overlay, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
	env := goBuildEnv{GoVersion: "go1.27.4", GOOS: "linux", GOARCH: "amd64", GoFlags: "-overlay=" + overlay}
	before, err := computeRunCacheKey(workspace, goBuildOptions{}, env, "id")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(replacement, []byte("package main\nfunc main() { println(2) }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	after, err := computeRunCacheKey(workspace, goBuildOptions{}, env, "id")
	if err != nil {
		t.Fatal(err)
	}
	if before == after {
		t.Fatal("the key did not change when an overlaid file did")
	}
}
