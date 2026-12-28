package gotarget

import (
	"debug/buildinfo"
	"debug/macho"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/akonwi/ard/compiler/air"
	"github.com/akonwi/ard/compiler/checker"
	"github.com/akonwi/ard/compiler/ctoolchain"
	"github.com/akonwi/ard/compiler/frontend"
	"github.com/akonwi/ard/compiler/platform"
)

// writeFixtureProject writes a project whose ffi/fixture package doubles a
// number, in C when withCgo is set and in Go otherwise. ardTOML is appended
// to the manifest.
func writeFixtureProject(t *testing.T, withCgo bool, ardTOML string) string {
	t.Helper()
	dir := t.TempDir()
	fixture := "package fixture\n\nfunc Twice(x int) int { return 2 * x }\n"
	if withCgo {
		fixture = "package fixture\n\n// static int twice(int x) { return 2 * x; }\nimport \"C\"\n\nfunc Twice(x int) int { return int(C.twice(C.int(x))) }\n"
	}
	files := map[string]string{
		"ard.toml":             "name = \"fixture\"\nard = \">= 0.1.0\"\n" + ardTOML,
		"go.mod":               "module fixture\n\ngo 1.27\n",
		"ffi/fixture/twice.go": fixture,
		"main.ard":             "use go:fmt\nuse go:fixture/ffi/fixture\n\nfn main() {\n  fmt::Println(fixture::Twice(21))\n}\n",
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
	return filepath.Join(dir, "main.ard")
}

// buildFixture builds the project at mainPath for target (the default
// platform when zero) and returns the binary's path.
func buildFixture(t *testing.T, mainPath string, target platform.Platform) (string, error) {
	t.Helper()
	return buildFixtureWith(t, mainPath, checker.BuildOptions{Platform: target})
}

// buildFixtureWith builds the project at mainPath with options.
func buildFixtureWith(t *testing.T, mainPath string, options checker.BuildOptions) (string, error) {
	t.Helper()
	loaded, err := frontend.LoadModuleWithOptions(mainPath, frontend.LoadOptions{Build: options})
	if err != nil {
		return "", fmt.Errorf("load: %w", err)
	}
	program, err := air.Lower(loaded.Module)
	if err != nil {
		return "", fmt.Errorf("lower: %w", err)
	}
	output := filepath.Join(t.TempDir(), "fixture")
	if _, err := BuildProgram(program, output, loaded.ProjectInfo); err != nil {
		return "", err
	}
	return output, nil
}

func cgoSetting(t *testing.T, binaryPath string) string {
	t.Helper()
	info, err := buildinfo.ReadFile(binaryPath)
	if err != nil {
		t.Fatalf("read build info: %v", err)
	}
	for _, setting := range info.Settings {
		if setting.Key == "CGO_ENABLED" {
			return setting.Value
		}
	}
	return ""
}

// machoBuildVersion returns a Mach-O binary's platform and minimum OS
// version from LC_BUILD_VERSION.
func machoBuildVersion(t *testing.T, binaryPath string) (uint32, string) {
	t.Helper()
	file, err := macho.Open(binaryPath)
	if err != nil {
		t.Fatalf("open Mach-O: %v", err)
	}
	defer file.Close()
	const lcBuildVersion = 0x32
	for _, load := range file.Loads {
		raw := load.Raw()
		if len(raw) < 16 || file.ByteOrder.Uint32(raw) != lcBuildVersion {
			continue
		}
		minos := binary.LittleEndian.Uint32(raw[12:16])
		version := fmt.Sprintf("%d.%d", minos>>16, (minos>>8)&0xff)
		if patch := minos & 0xff; patch != 0 {
			version += fmt.Sprintf(".%d", patch)
		}
		return binary.LittleEndian.Uint32(raw[8:12]), version
	}
	t.Fatalf("%s has no LC_BUILD_VERSION", binaryPath)
	return 0, ""
}

// requireXcodeSDK skips a test unless this is a Mac with the named SDK.
func requireXcodeSDK(t *testing.T, sdk string) {
	t.Helper()
	if runtime.GOOS != "darwin" {
		t.Skip("needs macOS")
	}
	if err := exec.Command("xcrun", "--sdk", sdk, "--show-sdk-path").Run(); err != nil {
		t.Skipf("needs Xcode's %s SDK", sdk)
	}
}

func TestBuildTurnsCgoOffWhenTheProgramDoesNotNeedIt(t *testing.T) {
	t.Setenv("CGO_ENABLED", "")
	os.Unsetenv("CGO_ENABLED")
	binaryPath, err := buildFixture(t, writeFixtureProject(t, false, ""), platform.Platform{})
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	if got := cgoSetting(t, binaryPath); got != "0" {
		t.Fatalf("CGO_ENABLED = %q, want 0 for a program that does not need cgo", got)
	}
}

func TestBuildTurnsCgoOnForAPackageThatUsesIt(t *testing.T) {
	if _, err := ctoolchain.Choose(ctoolchain.Request{Target: hostPlatform(), Host: hostPlatform(), Environ: os.Environ()}); err != nil {
		t.Skipf("no C compiler: %v", err)
	}
	t.Setenv("CGO_ENABLED", "")
	os.Unsetenv("CGO_ENABLED")
	binaryPath, err := buildFixture(t, writeFixtureProject(t, true, ""), platform.Platform{})
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	if got := cgoSetting(t, binaryPath); got != "1" {
		t.Fatalf("CGO_ENABLED = %q, want 1", got)
	}
	out, err := exec.Command(binaryPath).Output()
	if err != nil || strings.TrimSpace(string(out)) != "42" {
		t.Fatalf("run = %q, %v", out, err)
	}
}

func TestBuildKeepsTheUsersCgoSetting(t *testing.T) {
	if _, err := ctoolchain.Choose(ctoolchain.Request{Target: hostPlatform(), Host: hostPlatform(), Environ: os.Environ()}); err != nil {
		t.Skipf("no C compiler: %v", err)
	}
	t.Setenv("CGO_ENABLED", "1")
	binaryPath, err := buildFixture(t, writeFixtureProject(t, false, ""), platform.Platform{})
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	if got := cgoSetting(t, binaryPath); got != "1" {
		t.Fatalf("CGO_ENABLED = %q, want the user's 1", got)
	}
}

func TestBuildSetsTheMinimumMacOSVersion(t *testing.T) {
	requireXcodeSDK(t, "macosx")
	t.Setenv("CC", "")
	os.Unsetenv("CC")
	for _, tt := range []struct {
		ardTOML string
		want    string
	}{
		{"", ctoolchain.DefaultMacOSMinVersion},
		{"\n[platforms.darwin]\nmin_version = \"14.0\"\n", "14.0"},
	} {
		binaryPath, err := buildFixture(t, writeFixtureProject(t, true, tt.ardTOML), platform.Platform{})
		if err != nil {
			t.Fatalf("build: %v", err)
		}
		if _, got := machoBuildVersion(t, binaryPath); got != tt.want {
			t.Errorf("minimum macOS = %s, want %s (ard.toml %q)", got, tt.want, tt.ardTOML)
		}
	}
}

func TestBuildForTheIOSSimulator(t *testing.T) {
	requireXcodeSDK(t, "iphonesimulator")
	if testing.Short() {
		t.Skip("cross-compiles for the iOS Simulator")
	}
	t.Setenv("CC", "")
	os.Unsetenv("CC")
	// Go links every iOS program through the C compiler, so even a program
	// without cgo of its own needs it.
	binaryPath, err := buildFixture(t, writeFixtureProject(t, false, ""), platform.Platform{OS: "ios", Arch: "arm64", Simulator: true})
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	const platformIOSSimulator = 7
	machoPlatform, minos := machoBuildVersion(t, binaryPath)
	if machoPlatform != platformIOSSimulator || minos != ctoolchain.DefaultIOSMinVersion {
		t.Fatalf("LC_BUILD_VERSION platform %d minos %s, want the Simulator (7) and %s", machoPlatform, minos, ctoolchain.DefaultIOSMinVersion)
	}
}

func TestResolveToolEnvReportsAMissingCompiler(t *testing.T) {
	t.Setenv("CC", "")
	os.Unsetenv("CC")
	t.Setenv("CGO_ENABLED", "")
	os.Unsetenv("CGO_ENABLED")
	dir := t.TempDir()
	for name, content := range map[string]string{
		"go.mod":               "module app\n\ngo 1.27\n",
		"main.go":              "package main\n\nimport \"app/ffi/fixture\"\n\nfunc main() { println(fixture.Twice(1)) }\n",
		"ffi/fixture/twice.go": "package fixture\n\n// static int twice(int x) { return 2 * x; }\nimport \"C\"\n\nfunc Twice(x int) int { return int(C.twice(C.int(x))) }\n",
	} {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	windows := platform.Platform{OS: "windows", Arch: "amd64"}
	_, err := resolveToolEnv(dir, goBuildOptions{platform: windows})
	var unavailable *CgoUnavailableError
	if !errors.As(err, &unavailable) {
		t.Fatalf("resolveToolEnv error = %v, want *CgoUnavailableError", err)
	}
	if !strings.Contains(err.Error(), "app/ffi/fixture uses cgo") || !strings.Contains(err.Error(), "no C compiler for windows/amd64") {
		t.Errorf("error = %q", err)
	}
	if !strings.Contains(unavailable.Hint(), `--cc "zig cc -target x86_64-windows-gnu"`) {
		t.Errorf("hint = %q", unavailable.Hint())
	}

	// --cc provides one.
	opts, err := resolveToolEnv(dir, goBuildOptions{platform: windows, cc: "zig cc -target x86_64-windows-gnu"})
	if err != nil {
		t.Fatalf("resolveToolEnv with --cc: %v", err)
	}
	env := strings.Join(opts.env, "\n")
	for _, want := range []string{"GOOS=windows", "GOARCH=amd64", "CGO_ENABLED=1", "CC=zig cc -target x86_64-windows-gnu"} {
		if !strings.Contains(env, want) {
			t.Errorf("env is missing %s", want)
		}
	}
}

func hostPlatform() platform.Platform {
	return platform.Platform{OS: runtime.GOOS, Arch: runtime.GOARCH}
}

// writeIOSHostProject is nanotech's shape: the package's cgo lives in a file
// only iOS builds, so without cgo its functions are undefined.
func writeIOSHostProject(t *testing.T) string {
	t.Helper()
	mainPath := writeFixtureProject(t, false, "")
	dir := filepath.Dir(mainPath)
	files := map[string]string{
		"ffi/fixture/twice.go":       "package fixture\n\nfunc Twice(x int) int { return twice(x) }\n",
		"ffi/fixture/twice_ios.go":   "//go:build ios\n\npackage fixture\n\n// static int c_twice(int x) { return 2 * x; }\nimport \"C\"\n\nfunc twice(x int) int { return int(C.c_twice(C.int(x))) }\n",
		"ffi/fixture/twice_other.go": "//go:build !ios\n\npackage fixture\n\nfunc twice(x int) int { return 2 * x }\n",
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return mainPath
}

func TestCheckForTheIOSSimulatorSeesCgoFiles(t *testing.T) {
	requireXcodeSDK(t, "iphonesimulator")
	t.Setenv("CC", "")
	os.Unsetenv("CC")
	var diagnostics strings.Builder
	sim := platform.Platform{OS: "ios", Arch: "arm64", Simulator: true}
	if _, err := frontend.LoadModuleWithOptions(writeIOSHostProject(t), frontend.LoadOptions{Build: checker.BuildOptions{Platform: sim}, DiagnosticWriter: &diagnostics}); err != nil {
		t.Fatalf("check for %s: %v\n%s", sim, err, diagnostics.String())
	}
}

func TestCheckReportsAMissingCCompiler(t *testing.T) {
	t.Setenv("CC", "")
	os.Unsetenv("CC")
	t.Setenv("CGO_ENABLED", "")
	os.Unsetenv("CGO_ENABLED")
	var diagnostics strings.Builder
	windows := platform.Platform{OS: "windows", Arch: "amd64"}
	_, err := frontend.LoadModuleWithOptions(writeFixtureProject(t, true, ""), frontend.LoadOptions{Build: checker.BuildOptions{Platform: windows}, DiagnosticWriter: &diagnostics})
	if err == nil {
		t.Fatal("check for windows/amd64 succeeded without a C compiler")
	}
	text := diagnostics.String()
	for _, want := range []string{"fixture/ffi/fixture uses cgo, and Ard has no C compiler for windows/amd64", `--cc "zig cc -target x86_64-windows-gnu"`} {
		if !strings.Contains(text, want) {
			t.Errorf("diagnostics do not mention %q:\n%s", want, text)
		}
	}
}

func TestResolveToolEnvAsksForACxxCompilerToGoWithCC(t *testing.T) {
	t.Setenv("CGO_ENABLED", "")
	os.Unsetenv("CGO_ENABLED")
	dir := t.TempDir()
	for name, content := range map[string]string{
		"go.mod":               "module app\n\ngo 1.27\n",
		"main.go":              "package main\n\nimport \"app/ffi/fixture\"\n\nfunc main() { println(fixture.Twice(1)) }\n",
		"ffi/fixture/twice.go": "package fixture\n\n// int twice(int x);\nimport \"C\"\n\nfunc Twice(x int) int { return int(C.twice(C.int(x))) }\n",
		"ffi/fixture/twice.cc": "extern \"C\" int twice(int x) { return 2 * x; }\n",
	} {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// Never a host the tests run on.
	linux := platform.Platform{OS: "freebsd", Arch: "arm64"}
	_, err := resolveToolEnv(dir, goBuildOptions{platform: linux, cc: "zig cc -target aarch64-freebsd"})
	var hinted interface{ Hint() string }
	if err == nil || !errors.As(err, &hinted) {
		t.Fatalf("resolveToolEnv error = %v, want one with a hint", err)
	}
	if !strings.Contains(err.Error(), "app/ffi/fixture has C++ files") || !strings.Contains(hinted.Hint(), `--cxx "zig c++ -target aarch64-freebsd"`) {
		t.Fatalf("error = %q, hint = %q", err, hinted.Hint())
	}
	if _, err := resolveToolEnv(dir, goBuildOptions{platform: linux, cc: "zig cc -target aarch64-freebsd", cxx: "zig c++ -target aarch64-freebsd"}); err != nil {
		t.Fatalf("resolveToolEnv with --cxx: %v", err)
	}
	// On the host, the go command's C++ compiler goes with a host --cc.
	if hostCC, err := exec.LookPath("cc"); err == nil {
		if _, err := resolveToolEnv(dir, goBuildOptions{cc: hostCC}); err != nil {
			t.Fatalf("resolveToolEnv with a host --cc: %v", err)
		}
	}
}

func TestResolveToolEnvLetsCCFlagOverrideTheGoEnvFile(t *testing.T) {
	clearCgoEnv(t)
	hostCC, err := exec.LookPath("cc")
	if err != nil {
		t.Skip("no C compiler on PATH")
	}
	goenv := filepath.Join(t.TempDir(), "env")
	if err := os.WriteFile(goenv, []byte("CC=./not-a-compiler\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOENV", goenv)
	for _, withCgo := range []bool{true, false} {
		dir := t.TempDir()
		fixture := "package fixture\n\nfunc Twice(x int) int { return 2 * x }\n"
		if withCgo {
			fixture = cgoTwice
		}
		writeTree(t, dir, map[string]string{
			"go.mod":               "module app\n\ngo 1.27\n",
			"main.go":              "package main\n\nimport \"app/ffi/fixture\"\n\nfunc main() { println(fixture.Twice(1)) }\n",
			"ffi/fixture/twice.go": fixture,
		})
		opts, err := resolveToolEnv(dir, goBuildOptions{cc: hostCC})
		if err != nil {
			t.Fatalf("cgo %v: resolveToolEnv: %v", withCgo, err)
		}
		if env := strings.Join(opts.env, "\n"); !strings.Contains(env, "CC="+hostCC) {
			t.Fatalf("cgo %v: env does not set --cc: %s", withCgo, env)
		}
	}
}

// writeTree writes files into dir.
func writeTree(t *testing.T, dir string, files map[string]string) {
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

// clearCgoEnv leaves CC, CXX and CGO_ENABLED unset for a test.
func clearCgoEnv(t *testing.T) {
	t.Helper()
	for _, name := range []string{"CC", "CXX", "CGO_ENABLED"} {
		t.Setenv(name, "")
		os.Unsetenv(name)
	}
}

const cgoTwice = "package fixture\n\n// static int twice(int x) { return 2 * x; }\nimport \"C\"\n\nfunc Twice(x int) int { return int(C.twice(C.int(x))) }\n"

// writeCgoConstrainedFixture writes a package with no C whose API depends
// on cgo: Twice exists only when cgo is on.
func writeCgoConstrainedFixture(t *testing.T, dir string) {
	t.Helper()
	writeTree(t, dir, map[string]string{
		"ffi/fixture/twice.go":    "//go:build cgo\n\npackage fixture\n\nfunc Twice(x int) int { return 2 * x }\n",
		"ffi/fixture/fallback.go": "//go:build !cgo\n\npackage fixture\n\nfunc Fallback(x int) int { return x }\n",
	})
}

func TestResolveToolEnvLetsCCFlagOverrideTheEnvironment(t *testing.T) {
	clearCgoEnv(t)
	hostCC, err := exec.LookPath("cc")
	if err != nil {
		t.Skip("no C compiler on PATH")
	}
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{
		"go.mod":               "module app\n\ngo 1.27\n",
		"main.go":              "package main\n\nimport \"app/ffi/fixture\"\n\nfunc main() { println(fixture.Twice(1)) }\n",
		"ffi/fixture/twice.go": cgoTwice,
	})
	// The go command refuses a relative CC; --cc replaces it.
	t.Setenv("CC", "./not-a-compiler")
	opts, err := resolveToolEnv(dir, goBuildOptions{cc: hostCC})
	if err != nil {
		t.Fatalf("resolveToolEnv: %v", err)
	}
	env := strings.Join(opts.env, "\n")
	if !strings.Contains(env, "CGO_ENABLED=1") || !strings.Contains(env, "CC="+hostCC) || strings.Contains(env, "not-a-compiler") {
		t.Fatalf("env = %s", env)
	}
}

func TestResolveToolEnvReportsAProgramItCannotList(t *testing.T) {
	clearCgoEnv(t)
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{
		"go.mod":  "module app\n\ngo 1.27\n",
		"main.go": "package main\n\nimport \"app/missing\"\n\nfunc main() { missing.Run() }\n",
	})
	opts, err := resolveToolEnv(dir, goBuildOptions{})
	if err == nil {
		t.Fatalf("resolveToolEnv succeeded with env %v; want the go command's error, not a guess that cgo is off", opts.env)
	}
	if !strings.Contains(err.Error(), "app/missing") {
		t.Fatalf("error = %q, want the go command's", err)
	}
}

func TestResolveToolEnvListsLikeTheBuild(t *testing.T) {
	clearCgoEnv(t)
	local, dir := t.TempDir(), t.TempDir()
	writeTree(t, local, map[string]string{
		"go.mod":   "module example.com/local\n\ngo 1.27\n",
		"twice.go": strings.Replace(cgoTwice, "package fixture", "package local", 1),
	})
	// Like Ard's, this go.mod lacks the requirement -mod=mod adds.
	writeTree(t, dir, map[string]string{
		"go.mod":  "module app\n\ngo 1.27\n\nreplace example.com/local => " + local + "\n",
		"main.go": "package main\n\nimport \"example.com/local\"\n\nfunc main() { println(local.Twice(1)) }\n",
	})
	opts, err := resolveToolEnv(dir, goBuildOptions{platform: platform.Platform{OS: "windows", Arch: "amd64"}})
	var unavailable *CgoUnavailableError
	if !errors.As(err, &unavailable) || !slicesContain(unavailable.Packages, "example.com/local") {
		t.Fatalf("resolveToolEnv = %v, %v; want example.com/local to need cgo", opts.env, err)
	}
}

func TestResolveToolEnvCountsPackagesConstrainedOnCgo(t *testing.T) {
	clearCgoEnv(t)
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{
		"go.mod":  "module app\n\ngo 1.27\n",
		"main.go": "package main\n\nimport \"app/ffi/fixture\"\n\nfunc main() { println(fixture.Twice(1)) }\n",
	})
	writeCgoConstrainedFixture(t, dir)
	_, err := resolveToolEnv(dir, goBuildOptions{platform: platform.Platform{OS: "windows", Arch: "amd64"}})
	var unavailable *CgoUnavailableError
	if !errors.As(err, &unavailable) || !slicesContain(unavailable.Packages, "app/ffi/fixture") {
		t.Fatalf("resolveToolEnv error = %v; want app/ffi/fixture to need cgo", err)
	}
}

// The checker resolves Go packages with cgo on when it has a compiler, so a
// package whose API depends on cgo must build with it on too.
func TestBuildAgreesWithCheckOnAPackageConstrainedOnCgo(t *testing.T) {
	clearCgoEnv(t)
	if _, err := exec.LookPath("cc"); err != nil {
		t.Skip("no C compiler on PATH")
	}
	mainPath := writeFixtureProject(t, false, "")
	writeCgoConstrainedFixture(t, filepath.Dir(mainPath))
	binary, err := buildFixture(t, mainPath, platform.Platform{})
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	if got := cgoSetting(t, binary); got != "1" {
		t.Fatalf("CGO_ENABLED = %q, want 1", got)
	}
}

// Without a C compiler, the checker reports what the build would: a
// package that needs cgo, though its fallback would resolve without it.
func TestCheckReportsAMissingCompilerForAPackageConstrainedOnCgo(t *testing.T) {
	clearCgoEnv(t)
	mainPath := writeFixtureProject(t, false, "")
	writeCgoConstrainedFixture(t, filepath.Dir(mainPath))
	writeTree(t, filepath.Dir(mainPath), map[string]string{
		"main.ard": "use go:fmt\nuse go:fixture/ffi/fixture\n\nfn main() {\n  fmt::Println(fixture::Fallback(21))\n}\n",
	})
	var diagnostics strings.Builder
	windows := platform.Platform{OS: "windows", Arch: "amd64"}
	_, err := frontend.LoadModuleWithOptions(mainPath, frontend.LoadOptions{Build: checker.BuildOptions{Platform: windows}, DiagnosticWriter: &diagnostics})
	if err == nil {
		t.Fatal("check for windows/amd64 succeeded; the build needs a C compiler it does not have")
	}
	if text := diagnostics.String(); !strings.Contains(text, "fixture/ffi/fixture uses cgo, and Ard has no C compiler for windows/amd64") {
		t.Fatalf("diagnostics:\n%s", text)
	}
}

func slicesContain(list []string, want string) bool {
	for _, item := range list {
		if item == want {
			return true
		}
	}
	return false
}

// A race build has the files constrained on the race tag, and the checker
// resolves Go packages as that build does.
func TestCheckForARaceBuildSeesRaceFiles(t *testing.T) {
	clearCgoEnv(t)
	if runtime.GOOS != "darwin" {
		if _, err := exec.LookPath("cc"); err != nil {
			t.Skip("the race detector needs cgo, and there is no C compiler")
		}
	}
	mainPath := writeFixtureProject(t, false, "")
	dir := filepath.Dir(mainPath)
	writeTree(t, dir, map[string]string{
		"ffi/fixture/twice.go": "//go:build race\n\npackage fixture\n\nfunc Twice(x int) int { return 2 * x }\n",
		"ffi/fixture/other.go": "//go:build !race\n\npackage fixture\n\nfunc Other(x int) int { return x }\n",
	})
	var diagnostics strings.Builder
	if _, err := frontend.LoadModuleWithOptions(mainPath, frontend.LoadOptions{Build: checker.BuildOptions{Race: true}, DiagnosticWriter: &diagnostics}); err != nil {
		t.Fatalf("check for a race build: %v\n%s", err, diagnostics.String())
	}
	diagnostics.Reset()
	if _, err := frontend.LoadModuleWithOptions(mainPath, frontend.LoadOptions{DiagnosticWriter: &diagnostics}); err == nil {
		t.Fatal("check without --race found Twice, which only race builds have")
	}
}

// A cgo constraint on a file another platform's build has changes nothing
// for this one, in the check or the build.
func TestCgoConstraintsForAnotherPlatformNeedNoCompiler(t *testing.T) {
	clearCgoEnv(t)
	mainPath := writeFixtureProject(t, false, "")
	writeTree(t, filepath.Dir(mainPath), map[string]string{
		"ffi/fixture/extra_linux.go": "//go:build cgo\n\npackage fixture\n\nfunc Extra() {}\n",
	})
	windows := platform.Platform{OS: "windows", Arch: "amd64"}
	var diagnostics strings.Builder
	if _, err := frontend.LoadModuleWithOptions(mainPath, frontend.LoadOptions{Build: checker.BuildOptions{Platform: windows}, DiagnosticWriter: &diagnostics}); err != nil {
		t.Fatalf("check for windows/amd64: %v\n%s", err, diagnostics.String())
	}
	if _, err := buildFixture(t, mainPath, windows); err != nil {
		t.Fatalf("build for windows/amd64: %v", err)
	}
}

// --cc replaces a broken CC from the environment in the checker even when
// cgo is off, as it does in the build.
func TestCheckLetsCCFlagOverrideTheEnvironmentWithCgoOff(t *testing.T) {
	clearCgoEnv(t)
	hostCC, err := exec.LookPath("cc")
	if err != nil {
		t.Skip("no C compiler on PATH")
	}
	t.Setenv("CGO_ENABLED", "0")
	t.Setenv("CC", "./not-a-compiler")
	mainPath := writeFixtureProject(t, false, "")
	var diagnostics strings.Builder
	if _, err := frontend.LoadModuleWithOptions(mainPath, frontend.LoadOptions{Build: checker.BuildOptions{CC: hostCC}, DiagnosticWriter: &diagnostics}); err != nil {
		t.Fatalf("check: %v\n%s", err, diagnostics.String())
	}
	if _, err := buildFixtureWith(t, mainPath, checker.BuildOptions{CC: hostCC}); err != nil {
		t.Fatalf("build: %v", err)
	}
}

// -race in GOFLAGS asks for the race detector as --race does, so a Linux
// build turns cgo on for it.
func TestResolveToolEnvCountsRaceFromGOFLAGS(t *testing.T) {
	clearCgoEnv(t)
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{
		"go.mod":  "module app\n\ngo 1.27\n",
		"main.go": "package main\n\nfunc main() {}\n",
	})
	t.Setenv("GOFLAGS", "-race=True")
	opts, err := resolveToolEnv(dir, goBuildOptions{platform: platform.Platform{OS: "linux", Arch: "amd64"}, cc: "zig cc -target x86_64-linux-gnu"})
	if err != nil {
		t.Fatalf("resolveToolEnv: %v", err)
	}
	if env := strings.Join(opts.env, "\n"); !strings.Contains(env, "CGO_ENABLED=1") {
		t.Fatalf("env does not turn cgo on for -race in GOFLAGS:\n%s", env)
	}
}
