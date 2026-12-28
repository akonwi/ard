package cli

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/akonwi/ard/compiler/air"
	"github.com/akonwi/ard/compiler/checker"
	"github.com/akonwi/ard/compiler/diagnostics"
	"github.com/akonwi/ard/compiler/frontend"
	gotarget "github.com/akonwi/ard/compiler/go"
	"github.com/akonwi/ard/compiler/platform"
)

func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	return captureFileOutput(t, &os.Stdout, fn)
}

func captureStderr(t *testing.T, fn func()) string {
	t.Helper()
	return captureFileOutput(t, &os.Stderr, fn)
}

func captureFileOutput(t *testing.T, target **os.File, fn func()) string {
	t.Helper()
	old := *target
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("failed to create output pipe: %v", err)
	}
	*target = w
	defer func() {
		*target = old
	}()

	// The output is read while it is written. A pipe holds only so much,
	// as little as 512 bytes on a Mac with many pipes open, and a write of
	// more than that waits for a reader.
	type read struct {
		out []byte
		err error
	}
	done := make(chan read, 1)
	go func() {
		out, err := io.ReadAll(r)
		done <- read{out, err}
	}()

	fn()

	if err := w.Close(); err != nil {
		t.Fatalf("failed to close output writer: %v", err)
	}
	got := <-done
	out, err := got.out, got.err
	if err != nil {
		t.Fatalf("failed to read captured output: %v", err)
	}
	if err := r.Close(); err != nil {
		t.Fatalf("failed to close output reader: %v", err)
	}
	return string(out)
}

type testCLIHintError struct {
	message string
	hint    string
}

func (e testCLIHintError) Error() string { return e.message }
func (e testCLIHintError) Hint() string  { return e.hint }

func TestReportCLIError(t *testing.T) {
	t.Run("plain error", func(t *testing.T) {
		var output strings.Builder
		ReportError(&output, testCLIHintError{message: "project not found", hint: "run this command inside an Ard project"})
		want := "error: project not found\n\nhint: run this command inside an Ard project\n"
		if got := output.String(); got != want {
			t.Fatalf("output = %q, want %q", got, want)
		}
	})

	t.Run("already rendered", func(t *testing.T) {
		var output strings.Builder
		ReportError(&output, diagnostics.AlreadyReported(testCLIHintError{message: "type errors"}))
		if got := output.String(); got != "" {
			t.Fatalf("output = %q, want empty", got)
		}
	})

	t.Run("joined failure", func(t *testing.T) {
		var output strings.Builder
		err := errors.Join(diagnostics.AlreadyReported(errors.New("type errors")), errors.New("cleanup failed"))
		ReportError(&output, err)
		if got, want := output.String(), "error: cleanup failed\n"; got != want {
			t.Fatalf("output = %q, want %q", got, want)
		}
	})

	t.Run("wrapped joined failure", func(t *testing.T) {
		var output strings.Builder
		joined := errors.Join(
			diagnostics.AlreadyReported(errors.New("type errors")),
			testCLIHintError{message: "cleanup failed", hint: "remove the stale output"},
		)
		ReportError(&output, fmt.Errorf("load failed: %w", joined))
		want := "error: load failed: cleanup failed\n\nhint: remove the stale output\n"
		if got := output.String(); got != want {
			t.Fatalf("output = %q, want %q", got, want)
		}
	})
}

func TestCheckReturnsLoadFailures(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing.ard")
	if err := check(missing, checker.BuildOptions{}); err == nil || !strings.Contains(err.Error(), "error reading file") {
		t.Fatalf("check error = %v, want missing-file error", err)
	}
}

func TestCheckDoesNotRepeatRenderedDiagnostics(t *testing.T) {
	projectDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(projectDir, "ard.toml"), []byte("name = \"example\"\nard = \">= 0.27.0\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mainPath := filepath.Join(projectDir, "main.ard")
	if err := os.WriteFile(mainPath, []byte("let name: Str = 42\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	output := captureStderr(t, func() {
		err := check(mainPath, checker.BuildOptions{})
		if err == nil {
			t.Fatal("check succeeded; expected type error")
		}
		ReportError(os.Stderr, err)
	})
	if strings.Count(output, "error:") != 1 || strings.Contains(output, "error: type errors") {
		t.Fatalf("unexpected duplicate diagnostics:\n%s", output)
	}
}

func TestRunTestsReportsDiscoveryFailures(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing")
	output := captureStderr(t, func() {
		if runTests(missing, "", false) {
			t.Fatal("runTests succeeded for a missing path")
		}
	})
	if !strings.Contains(output, "error: error reading path") {
		t.Fatalf("stderr missing discovery error:\n%s", output)
	}
}

func TestCLIHelperProcess(t *testing.T) {
	if os.Getenv("ARD_TEST_CLI_HELPER") != "1" {
		return
	}
	separator := -1
	for i, arg := range os.Args {
		if arg == "--" {
			separator = i
			break
		}
	}
	if separator < 0 {
		fmt.Fprintln(os.Stderr, "missing CLI helper separator")
		os.Exit(2)
	}
	argv := append([]string{"ard"}, os.Args[separator+1:]...)
	os.Exit(WithCPUProfile(func() int { return Run(argv) }))
}

func runCLIForTest(t *testing.T, args ...string) (string, string, error) {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	commandArgs := append([]string{"-test.run=^TestCLIHelperProcess$", "--"}, args...)
	cmd := exec.Command(executable, commandArgs...)
	cmd.Env = append(os.Environ(), "ARD_TEST_CLI_HELPER=1")
	var stdout strings.Builder
	var stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err = cmd.Run()
	return stdout.String(), stderr.String(), err
}

func TestCLIFailureOutput(t *testing.T) {
	t.Run("missing command", func(t *testing.T) {
		stdout, stderr, err := runCLIForTest(t)
		if err == nil {
			t.Fatal("CLI succeeded; expected failure")
		}
		if stdout != "" {
			t.Fatalf("stdout = %q, want empty", stdout)
		}
		for _, want := range []string{"error: expected a command", "Usage: ard <command> [args]"} {
			if !strings.Contains(stderr, want) {
				t.Fatalf("stderr missing %q:\n%s", want, stderr)
			}
		}
	})

	t.Run("unknown command", func(t *testing.T) {
		stdout, stderr, err := runCLIForTest(t, "unknown")
		if err == nil {
			t.Fatal("CLI succeeded; expected failure")
		}
		if stdout != "" {
			t.Fatalf("stdout = %q, want empty", stdout)
		}
		for _, want := range []string{"error: unknown command \"unknown\"", "Usage: ard <command> [args]"} {
			if !strings.Contains(stderr, want) {
				t.Fatalf("stderr missing %q:\n%s", want, stderr)
			}
		}
	})

	t.Run("missing check input", func(t *testing.T) {
		stdout, stderr, err := runCLIForTest(t, "check", filepath.Join(t.TempDir(), "missing.ard"))
		if err == nil {
			t.Fatal("check succeeded; expected failure")
		}
		if stdout != "" {
			t.Fatalf("stdout = %q, want empty", stdout)
		}
		if !strings.Contains(stderr, "error: error reading file") {
			t.Fatalf("stderr missing useful error:\n%s", stderr)
		}
	})

	// `main` is a program's only entry point (#533).
	t.Run("run without main", func(t *testing.T) {
		projectDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(projectDir, "ard.toml"), []byte("name = \"example\"\nard = \">= 0.27.0\"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		libPath := filepath.Join(projectDir, "lib.ard")
		if err := os.WriteFile(libPath, []byte("fn helper() Int { 1 }\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		_, stderr, err := runCLIForTest(t, "run", libPath)
		if err == nil {
			t.Fatal("run succeeded; expected failure")
		}
		if !strings.Contains(stderr, "lib.ard has no `main` function") {
			t.Fatalf("stderr missing missing-main error:\n%s", stderr)
		}
	})

	t.Run("rendered parse diagnostic", func(t *testing.T) {
		projectDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(projectDir, "ard.toml"), []byte("name = \"example\"\nard = \">= 0.27.0\"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		mainPath := filepath.Join(projectDir, "main.ard")
		if err := os.WriteFile(mainPath, []byte("let name =\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		stdout, stderr, err := runCLIForTest(t, "check", mainPath)
		if err == nil {
			t.Fatal("check succeeded; expected failure")
		}
		if stdout != "" {
			t.Fatalf("stdout = %q, want empty", stdout)
		}
		for _, want := range []string{"error: Parse error", "let name =", "Unexpected token"} {
			if !strings.Contains(stderr, want) {
				t.Fatalf("stderr missing %q:\n%s", want, stderr)
			}
		}
		if strings.Contains(stderr, "error: parse errors") {
			t.Fatalf("stderr repeats parse sentinel:\n%s", stderr)
		}
	})

	t.Run("rendered type diagnostic", func(t *testing.T) {
		projectDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(projectDir, "ard.toml"), []byte("name = \"example\"\nard = \">= 0.27.0\"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		mainPath := filepath.Join(projectDir, "main.ard")
		if err := os.WriteFile(mainPath, []byte("let name: Str = 42\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		stdout, stderr, err := runCLIForTest(t, "check", mainPath)
		if err == nil {
			t.Fatal("check succeeded; expected failure")
		}
		if stdout != "" {
			t.Fatalf("stdout = %q, want empty", stdout)
		}
		if strings.Count(stderr, "error:") != 1 || strings.Contains(stderr, "error: type errors") {
			t.Fatalf("unexpected rendered diagnostics:\n%s", stderr)
		}
	})

	t.Run("invalid project configuration", func(t *testing.T) {
		projectDir := t.TempDir()
		manifest := "name = \"example\"\nard = \">= 0.27.0\"\n\n[go]\nbuild_tags = [\"bad tag\"]\n"
		if err := os.WriteFile(filepath.Join(projectDir, "ard.toml"), []byte(manifest), 0o644); err != nil {
			t.Fatal(err)
		}
		mainPath := filepath.Join(projectDir, "main.ard")
		if err := os.WriteFile(mainPath, []byte("let value = 1\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		stdout, stderr, err := runCLIForTest(t, "check", mainPath)
		if err == nil {
			t.Fatal("check succeeded; expected configuration failure")
		}
		if stdout != "" {
			t.Fatalf("stdout = %q, want empty", stdout)
		}
		if !strings.Contains(stderr, "error: error initializing module resolver") || !strings.Contains(stderr, "invalid Go build tag") {
			t.Fatalf("stderr missing configuration failure:\n%s", stderr)
		}
	})

	t.Run("dependency verification failure", func(t *testing.T) {
		projectDir := t.TempDir()
		manifest := `name = "example"
ard = ">= 0.27.0"

[dependencies]
helper = { git = "https://github.com/example/helper.git", commit = "deadbeef" }
`
		if err := os.WriteFile(filepath.Join(projectDir, "ard.toml"), []byte(manifest), 0o644); err != nil {
			t.Fatal(err)
		}
		mainPath := filepath.Join(projectDir, "main.ard")
		if err := os.WriteFile(mainPath, []byte("let value = 1\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		stdout, stderr, err := runCLIForTest(t, "check", mainPath)
		if err == nil {
			t.Fatal("check succeeded; expected dependency failure")
		}
		if stdout != "" {
			t.Fatalf("stdout = %q, want empty", stdout)
		}
		if !strings.Contains(stderr, "error:") || !strings.Contains(stderr, "not locked") {
			t.Fatalf("stderr missing dependency failure:\n%s", stderr)
		}
	})

	t.Run("failing Ard test", func(t *testing.T) {
		projectDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(projectDir, "ard.toml"), []byte("name = \"example\"\nard = \">= 0.27.0\"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		testPath := filepath.Join(projectDir, "failure_test.ard")
		source := "use ard/testing\n\ntest fn failure() Void!Str {\n  testing::fail(\"nope\")\n}\n"
		if err := os.WriteFile(testPath, []byte(source), 0o644); err != nil {
			t.Fatal(err)
		}
		stdout, stderr, err := runCLIForTest(t, "test", projectDir)
		if err == nil {
			t.Fatal("test command succeeded; expected failure")
		}
		if !strings.Contains(stdout, "0 passed; 1 failed; 0 panicked") {
			t.Fatalf("stdout missing test summary:\n%s", stdout)
		}
		if stderr != "" {
			t.Fatalf("unexpected stderr:\n%s", stderr)
		}
	})

	t.Run("runtime failure", func(t *testing.T) {
		projectDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(projectDir, "ard.toml"), []byte("name = \"example\"\nard = \">= 0.27.0\"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		mainPath := filepath.Join(projectDir, "main.ard")
		source := "fn main() {\n  let missing: Int? = Maybe::new()\n  missing.expect(\"boom\")\n}\n"
		if err := os.WriteFile(mainPath, []byte(source), 0o644); err != nil {
			t.Fatal(err)
		}
		stdout, stderr, err := runCLIForTest(t, "run", mainPath)
		// ard run exits with the program's status: 2 for an unrecovered Go panic.
		if code := cliExitCode(t, err); code != 2 {
			t.Fatalf("run exit = %d, want 2\nstderr:\n%s", code, stderr)
		}
		if stdout != "" {
			t.Fatalf("stdout = %q, want empty", stdout)
		}
		if !strings.Contains(stderr, "panic: boom") {
			t.Fatalf("stderr missing runtime failure details:\n%s", stderr)
		}
		if strings.Contains(stderr, "error: exit status") {
			t.Fatalf("stderr repeats the exit status after the panic:\n%s", stderr)
		}
	})

	t.Run("missing test path", func(t *testing.T) {
		stdout, stderr, err := runCLIForTest(t, "test", filepath.Join(t.TempDir(), "missing"))
		if err == nil {
			t.Fatal("test succeeded; expected failure")
		}
		if stdout != "" {
			t.Fatalf("stdout = %q, want empty", stdout)
		}
		if !strings.Contains(stderr, "error: error reading path") {
			t.Fatalf("stderr missing useful error:\n%s", stderr)
		}
	})
}

func TestRunFailureDoesNotPrintPipelineProfile(t *testing.T) {
	t.Setenv(pipelineProfileEnvVar, "1")
	path := filepath.Join(t.TempDir(), "missing.ard")
	stdout, stderr, err := runCLIForTest(t, "run", path)
	if code := cliExitCode(t, err); code != 1 || stdout != "" || !strings.Contains(stderr, "error reading file") || strings.Contains(stderr, "pipeline profile") {
		t.Fatalf("run exit = %d, stdout = %q, stderr = %q", code, stdout, stderr)
	}
}

func TestTestCommandReportsPipelineProfile(t *testing.T) {
	projectDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(projectDir, "ard.toml"), []byte("name = \"profiletest\"\nard = \">= 0.27.0\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	testPath := filepath.Join(projectDir, "profile_test.ard")
	if err := os.WriteFile(testPath, []byte(`use ard/testing

test fn passes() Void!Str {
  testing::pass()
}

test fn fails() Void!Str {
  testing::fail("nope")
}
`), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv(pipelineProfileEnvVar, "1")

	t.Run("success", func(t *testing.T) {
		stdout, stderr, err := runCLIForTest(t, "test", projectDir, "--filter", "passes")
		if err != nil {
			t.Fatalf("test command failed: %v\nstdout:\n%s\nstderr:\n%s", err, stdout, stderr)
		}
		if !strings.Contains(stdout, "1 passed; 0 failed; 0 panicked") {
			t.Fatalf("stdout missing test summary:\n%s", stdout)
		}
		assertTestPipelineProfile(t, stderr)
	})

	t.Run("test failure", func(t *testing.T) {
		stdout, stderr, err := runCLIForTest(t, "test", projectDir, "--filter", "fails")
		if err == nil {
			t.Fatal("test command succeeded; expected failure")
		}
		if !strings.Contains(stdout, "0 passed; 1 failed; 0 panicked") {
			t.Fatalf("stdout missing test summary:\n%s", stdout)
		}
		assertTestPipelineProfile(t, stderr)
	})
}

func assertTestPipelineProfile(t *testing.T, stderr string) {
	t.Helper()
	expectedStages := []string{
		"test.discover_files",
		"test.init_resolver",
		"test.verify_dependencies",
		"frontend.init_go_resolver",
		"frontend.parse_discovered_files",
		"frontend.collect_go_imports",
		"frontend.load_go_packages",
		"frontend.check_discovered_modules",
		"air.lower_and_validate",
		"air.revalidate",
		"test.resolve_cases",
		"go.prepare_workspace",
		"go.validate_lower_render",
		"go.write_sources",
		"go.write_embedded_resources",
		"go.copy_ffi",
		"go.write_runtime",
		"go.write_module",
		"go.render_write_test_runner",
		"gobuild.plan",
		"gobuild.export",
		"gobuild.compile",
		"gobuild.link",
		"go.compile_link",
		"test.execute",
		"test.read_decode_results",
		"test.report",
	}
	const header = "[ard pipeline profile: test go]"
	start := strings.Index(stderr, header)
	if start < 0 {
		t.Fatalf("stderr missing profile header:\n%s", stderr)
	}
	lines := strings.Split(strings.TrimSpace(stderr[start:]), "\n")
	if got, want := len(lines), len(expectedStages)+2; got != want {
		t.Fatalf("profile line count = %d, want %d:\n%s", got, want, stderr[start:])
	}
	if lines[0] != header {
		t.Fatalf("profile header = %q, want %q", lines[0], header)
	}
	if !strings.HasPrefix(lines[1], "total=") {
		t.Fatalf("profile missing total duration: %q", lines[1])
	}
	if _, err := time.ParseDuration(strings.TrimPrefix(lines[1], "total=")); err != nil {
		t.Fatalf("invalid total duration %q: %v", lines[1], err)
	}
	for i, expected := range expectedStages {
		name, duration, ok := strings.Cut(lines[i+2], "=")
		if !ok {
			t.Fatalf("malformed profile stage line %q", lines[i+2])
		}
		if name != expected {
			t.Fatalf("profile stage %d = %q, want %q\n%s", i, name, expected, stderr[start:])
		}
		if _, err := time.ParseDuration(duration); err != nil {
			t.Fatalf("invalid duration for %s: %q: %v", name, duration, err)
		}
	}
}

func TestParseRunArgs(t *testing.T) {
	tests := []struct {
		name        string
		args        []string
		path        string
		race        bool
		noSourceMap bool
		programArgs []string
		expectErr   bool
		errMessage  string
	}{
		{
			name: "input only",
			args: []string{"samples/main.ard"},
			path: "samples/main.ard",
		},
		{
			name:        "race flag before input",
			args:        []string{"--race", "samples/main.ard", "extra"},
			path:        "samples/main.ard",
			race:        true,
			programArgs: []string{"extra"},
		},
		{
			name:        "no-source-map and race flags before input",
			args:        []string{"--no-source-map", "--race", "samples/main.ard", "extra"},
			path:        "samples/main.ard",
			race:        true,
			noSourceMap: true,
			programArgs: []string{"extra"},
		},
		{
			name:        "no-source-map after input is forwarded to the program",
			args:        []string{"samples/main.ard", "--no-source-map"},
			path:        "samples/main.ard",
			programArgs: []string{"--no-source-map"},
		},
		{
			// Like every argument after the input, --race there belongs to the
			// program.
			name:        "race flag after input is forwarded to the program",
			args:        []string{"samples/main.ard", "--race"},
			path:        "samples/main.ard",
			programArgs: []string{"--race"},
		},
		{
			name:       "race flag without input",
			args:       []string{"--race"},
			expectErr:  true,
			errMessage: "expected filepath argument",
		},
		{
			name: "explicit go target",
			args: []string{"--target", "go", "samples/main.ard"},
			path: "samples/main.ard",
		},
		{
			name:       "unknown flag",
			args:       []string{"--watch", "samples/main.ard"},
			expectErr:  true,
			errMessage: "unknown flag: --watch",
		},
		{
			name:        "program args after input",
			args:        []string{"samples/main.ard", "extra"},
			path:        "samples/main.ard",
			programArgs: []string{"extra"},
		},
		{
			// Flags after the input file belong to the program and are forwarded
			// verbatim, not parsed as run flags.
			name:        "program flags after input are forwarded",
			args:        []string{"samples/main.ard", "create", "x", "--dir", "y"},
			path:        "samples/main.ard",
			programArgs: []string{"create", "x", "--dir", "y"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseRunArgs(tt.args)
			if tt.expectErr {
				if err == nil {
					t.Fatalf("expected error %q, got nil", tt.errMessage)
				}
				if err.Error() != tt.errMessage {
					t.Fatalf("expected error %q, got %q", tt.errMessage, err.Error())
				}
				return
			}

			if err != nil {
				t.Fatalf("did not expect error: %v", err)
			}
			if got.Input != tt.path {
				t.Fatalf("expected path %q, got %q", tt.path, got.Input)
			}
			if got.Race != tt.race {
				t.Fatalf("expected race %t, got %t", tt.race, got.Race)
			}
			if got.NoSourceMap != tt.noSourceMap {
				t.Fatalf("expected noSourceMap %t, got %t", tt.noSourceMap, got.NoSourceMap)
			}
			if fmt.Sprint(got.ProgramArgs) != fmt.Sprint(tt.programArgs) {
				t.Fatalf("expected program args %q, got %q", tt.programArgs, got.ProgramArgs)
			}
		})
	}
}
func TestLoadModuleRendersStructuredTypeMismatch(t *testing.T) {
	projectDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(projectDir, "ard.toml"), []byte("name = \"example\"\nard = \">= 0.27.0\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mainPath := filepath.Join(projectDir, "main.ard")
	if err := os.WriteFile(mainPath, []byte("let name: Str = 42\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	output := captureStderr(t, func() {
		if _, err := frontend.LoadModule(mainPath); err == nil {
			t.Fatal("expected type error")
		}
	})
	for _, want := range []string{
		"error: Type mismatch",
		"let name: Str = 42",
		"this expression has type `Int`",
		"this annotation requires `Str`",
	} {
		if !strings.Contains(output, want) {
			t.Fatalf("output missing %q:\n%s", want, output)
		}
	}
}

func TestRunGoProgram(t *testing.T) {
	tempDir := t.TempDir()
	sourcePath := filepath.Join(tempDir, "main.ard")
	source := `
		fn add(a: Int, b: Int) Int {
			a + b
		}

		fn main() Int {
			add(2, 3)
		}
	`
	if err := os.WriteFile(sourcePath, []byte(source), 0o644); err != nil {
		t.Fatalf("write source: %v", err)
	}

	module, err := loadModule(sourcePath)
	if err != nil {
		t.Fatalf("load module: %v", err)
	}
	program, err := air.Lower(module)
	if err != nil {
		t.Fatalf("lower AIR: %v", err)
	}
	if err := gotarget.RunProgram(program, []string{"ard", "run", sourcePath}); err != nil {
		t.Fatalf("run go backend: %v", err)
	}
}
func TestRunGoTargetVariablesSample(t *testing.T) {
	sourcePath := filepath.Join("..", "samples", "variables.ard")
	module, err := loadModule(sourcePath)
	if err != nil {
		t.Fatalf("load module: %v", err)
	}
	program, err := air.Lower(module)
	if err != nil {
		t.Fatalf("lower AIR: %v", err)
	}
	if err := gotarget.RunProgram(program, []string{"ard", "run", sourcePath}); err != nil {
		t.Fatalf("run go variables sample: %v", err)
	}
}
func TestRunGoTargetNullablesSample(t *testing.T) {
	sourcePath := filepath.Join("..", "samples", "nullables.ard")
	module, err := loadModule(sourcePath)
	if err != nil {
		t.Fatalf("load module: %v", err)
	}
	program, err := air.Lower(module)
	if err != nil {
		t.Fatalf("lower AIR: %v", err)
	}
	if err := gotarget.RunProgram(program, []string{"ard", "run", sourcePath}); err != nil {
		t.Fatalf("run go nullables sample: %v", err)
	}
}
func TestRunGoTargetTraitsSample(t *testing.T) {
	sourcePath := filepath.Join("..", "samples", "traits.ard")
	module, err := loadModule(sourcePath)
	if err != nil {
		t.Fatalf("load module: %v", err)
	}
	program, err := air.Lower(module)
	if err != nil {
		t.Fatalf("lower AIR: %v", err)
	}
	if err := gotarget.RunProgram(program, []string{"ard", "run", sourcePath}); err != nil {
		t.Fatalf("run go traits sample: %v", err)
	}
}
func TestRunGoTargetAsyncSample(t *testing.T) {
	output := runGoSampleBinary(t, filepath.Join("..", "samples", "async.ard"), "")
	// async::start fires a goroutine and the program coordinates completion over
	// a channel, so both lines must be present and in order.
	for _, want := range []string{"working in a goroutine", "done"} {
		if !strings.Contains(output, want) {
			t.Fatalf("async sample output missing %q:\n%s", want, output)
		}
	}
}
func TestRunGoTargetTypeUnionsSample(t *testing.T) {
	sourcePath := filepath.Join("..", "samples", "type-unions.ard")
	module, err := loadModule(sourcePath)
	if err != nil {
		t.Fatalf("load module: %v", err)
	}
	program, err := air.Lower(module)
	if err != nil {
		t.Fatalf("lower AIR: %v", err)
	}
	if err := gotarget.RunProgram(program, []string{"ard", "run", sourcePath}); err != nil {
		t.Fatalf("run go type-unions sample: %v", err)
	}
}
func TestRunGoTargetTemperaturesSample(t *testing.T) {
	sourcePath := filepath.Join("..", "samples", "temperatures.ard")
	module, err := loadModule(sourcePath)
	if err != nil {
		t.Fatalf("load module: %v", err)
	}
	program, err := air.Lower(module)
	if err != nil {
		t.Fatalf("lower AIR: %v", err)
	}
	if err := gotarget.RunProgram(program, []string{"ard", "run", sourcePath}); err != nil {
		t.Fatalf("run go temperatures sample: %v", err)
	}
}
func TestRunGoTargetLightsSample(t *testing.T) {
	sourcePath := filepath.Join("..", "samples", "lights.ard")
	module, err := loadModule(sourcePath)
	if err != nil {
		t.Fatalf("load module: %v", err)
	}
	program, err := air.Lower(module)
	if err != nil {
		t.Fatalf("lower AIR: %v", err)
	}
	if err := gotarget.RunProgram(program, []string{"ard", "run", sourcePath}); err != nil {
		t.Fatalf("run go lights sample: %v", err)
	}
}
func TestRunGoTargetSampleStdoutConformance(t *testing.T) {
	tests := []struct {
		name   string
		path   string
		stdin  string
		stdout string
	}{
		{
			name: "fizzbuzz",
			path: filepath.Join("..", "samples", "fizzbuzz.ard"),
			stdout: strings.Join([]string{
				"1", "2", "Fizz", "4", "Buzz", "Fizz", "7", "8", "Fizz", "Buzz", "",
			}, "\n"),
		},
		{
			name: "loops",
			path: filepath.Join("..", "samples", "loops.ard"),
			stdout: strings.Join([]string{
				"1", "2", "3", "4", "5", "6", "7", "8", "9", "10", "counting from 1 to 3", "1", "2", "3", "",
			}, "\n"),
		},
		{
			name: "collections",
			path: filepath.Join("..", "samples", "collections.ard"),
			stdout: strings.Join([]string{
				"numbers.size = 0", "adding numbers from 0 to 10", "numbers.size = 11", "0", "1", "2", "3", "4", "5", "6", "7", "8", "9", "10", "7th element = 6", "",
			}, "\n"),
		},
		{
			name: "maps",
			path: filepath.Join("..", "samples", "maps.ard"),
			stdout: strings.Join([]string{
				"size is 1", "entries:", "1 = one", "2 = 2", "3 = 3", "4 = 4", "5 = 5", "there is an entry for 2", "2 is not found", "entries:", "1 = one", "3 = 3", "4 = 4", "5 = 5", "",
			}, "\n"),
		},
		{
			name:   "word_frequency",
			path:   filepath.Join("..", "samples", "word_frequency.ard"),
			stdin:  "ard ard lang\n",
			stdout: "Enter some text to analyze:\n\nWord Frequency Analysis:\n------------------------\nTotal words: 3\nUnique words: 2\n\nMost frequent words:\n1. ard: 2\n2. lang: 1\n",
		},
		{
			name:  "guess_scripted_stdin",
			path:  filepath.Join("..", "samples", "guess.ard"),
			stdin: "50\n40\n47\n",
			stdout: strings.Join([]string{
				"Guess the number!",
				"Please input your guess:",
				"You guessed: 50",
				"Too high",
				"Please input your guess:",
				"You guessed: 40",
				"Too low",
				"Please input your guess:",
				"You guessed: 47",
				"Correct!",
				"",
			}, "\n"),
		},
		{
			name:  "todo_list_scripted_stdin",
			path:  filepath.Join("..", "samples", "todo-list.ard"),
			stdin: "Write tests\nShip\n\n",
			stdout: strings.Join([]string{
				"Todo List:",
				"[x] Buy milk",
				"What's your next todo?",
				"------",
				"Todo List:",
				"[x] Buy milk",
				"[ ] Write tests",
				"What's your next todo?",
				"------",
				"Todo List:",
				"[x] Buy milk",
				"[ ] Write tests",
				"[ ] Ship",
				"What's your next todo?",
				"",
			}, "\n"),
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := runGoSampleBinary(t, tc.path, tc.stdin)
			if got != tc.stdout {
				t.Fatalf("stdout mismatch for %s\ngot:\n%q\nwant:\n%q", tc.path, got, tc.stdout)
			}
		})
	}
}

func copyFileForTest(t *testing.T, src string, dst string) {
	t.Helper()
	data, err := os.ReadFile(src)
	if err != nil {
		t.Fatalf("read %s: %v", src, err)
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(dst), err)
	}
	if err := os.WriteFile(dst, data, 0o644); err != nil {
		t.Fatalf("write %s: %v", dst, err)
	}
}

func buildGoSampleBinary(t *testing.T, sourcePath string) string {
	t.Helper()
	loaded, err := frontend.LoadModule(sourcePath)
	if err != nil {
		t.Fatalf("load module %s: %v", sourcePath, err)
	}
	program, err := air.Lower(loaded.Module)
	if err != nil {
		t.Fatalf("lower AIR %s: %v", sourcePath, err)
	}
	outputPath := filepath.Join(t.TempDir(), filepath.Base(strings.TrimSuffix(sourcePath, filepath.Ext(sourcePath))))
	if _, err := gotarget.BuildProgram(program, outputPath, loaded.ProjectInfo); err != nil {
		t.Fatalf("build go sample %s: %v", sourcePath, err)
	}
	if _, err := os.Stat(outputPath); err != nil {
		t.Fatalf("stat built sample binary %s: %v", outputPath, err)
	}
	return outputPath
}

func runGoSampleBinary(t *testing.T, sourcePath, stdin string) string {
	t.Helper()
	binaryPath := buildGoSampleBinary(t, sourcePath)
	cmd := exec.Command(binaryPath)
	cmd.Stdin = strings.NewReader(stdin)
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("run go sample %s: %v\nstderr:\n%s", sourcePath, err, stderr.String())
	}
	if stderr.Len() > 0 {
		t.Fatalf("run go sample %s wrote stderr:\n%s", sourcePath, stderr.String())
	}
	return stdout.String()
}
func TestRunGoTargetModulesSample(t *testing.T) {
	sourcePath := filepath.Join("..", "samples", "modules.ard")
	module, err := loadModule(sourcePath)
	if err != nil {
		t.Fatalf("load module: %v", err)
	}
	program, err := air.Lower(module)
	if err != nil {
		t.Fatalf("lower AIR: %v", err)
	}
	if err := gotarget.RunProgram(program, []string{"ard", "run", sourcePath}); err != nil {
		t.Fatalf("run go modules sample: %v", err)
	}
}
func TestBuildRejectsInvalidMainEntrypointSignature(t *testing.T) {
	tests := []struct {
		name    string
		source  string
		wantErr string
	}{
		{
			name: "main with args",
			source: `fn main(name: Str) Void {
			}`,
			wantErr: "main entrypoint cannot have parameters",
		},
		{
			name: "main with non-Void return",
			source: `fn main() Int {
			  1
			}`,
			wantErr: "main entrypoint must return Void, got Int",
		},
		{
			name:    "missing main",
			source:  `fn helper() Int { 1 }`,
			wantErr: "main.ard has no `main` function",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tempDir := t.TempDir()
			sourcePath := filepath.Join(tempDir, "main.ard")
			if err := os.WriteFile(sourcePath, []byte(tt.source), 0o644); err != nil {
				t.Fatalf("write source: %v", err)
			}
			_, err := buildGoBinary(sourcePath, filepath.Join(tempDir, "main-bin"))
			if err == nil {
				t.Fatalf("buildGoBinary succeeded, want error containing %q", tt.wantErr)
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("error = %q, want substring %q", err.Error(), tt.wantErr)
			}
		})
	}
}
func TestBuildGoBinary(t *testing.T) {
	tempDir := t.TempDir()
	sourcePath := filepath.Join(tempDir, "main.ard")
	outputPath := filepath.Join(tempDir, "main-bin")
	source := `
		fn main() Void {
			()
		}
	`
	if err := os.WriteFile(sourcePath, []byte(source), 0o644); err != nil {
		t.Fatalf("write source: %v", err)
	}

	builtPath, err := buildGoBinary(sourcePath, outputPath)
	if err != nil {
		t.Fatalf("build go backend: %v", err)
	}
	if builtPath != outputPath {
		t.Fatalf("built path = %q, want %q", builtPath, outputPath)
	}
	if _, err := os.Stat(outputPath); err != nil {
		t.Fatalf("stat built binary: %v", err)
	}
}
func TestBuildGoBinaryEmbedsBuildValueOverrides(t *testing.T) {
	tempDir := t.TempDir()
	manifest := `name = "buildmeta"
ard = ">= 0.40.0"

[build.values]
version = { type = "Str", default = "dev", release = true }
build_number = { type = "Int", default = 0 }
experimental = { type = "Bool", default = false }
`
	if err := os.WriteFile(filepath.Join(tempDir, "ard.toml"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	sourcePath := filepath.Join(tempDir, "main.ard")
	source := `use ard/build
use go:fmt

fn main() {
  fmt::Printf("%s:%d:%t", build::version, build::build_number, build::experimental)
}
`
	if err := os.WriteFile(sourcePath, []byte(source), 0o644); err != nil {
		t.Fatal(err)
	}
	outputPath := filepath.Join(tempDir, "buildmeta")
	_, err := buildGoBinaryWithOptions(sourcePath, outputPath, checker.BuildOptions{
		Release: true,
		Overrides: []checker.BuildOverride{
			{Name: "version", Value: "v1=final"},
			{Name: "build_number", Value: "42"},
			{Name: "experimental", Value: "true"},
		},
	}, false, false)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	output, err := exec.Command(outputPath).CombinedOutput()
	if err != nil {
		t.Fatalf("run: %v: %s", err, output)
	}
	if got, want := string(output), "v1=final:42:true"; got != want {
		t.Fatalf("output = %q, want %q", got, want)
	}
}

func TestParseTestArgs(t *testing.T) {
	tests := []struct {
		name        string
		args        []string
		path        string
		filter      string
		failFast    bool
		race        bool
		noSourceMap bool
		expectErr   bool
		errMessage  string
	}{
		{
			name:     "defaults to current directory",
			args:     []string{},
			path:     ".",
			filter:   "",
			failFast: false,
		},
		{
			name:     "path and flags",
			args:     []string{"samples", "--filter", "math", "--fail-fast"},
			path:     "samples",
			filter:   "math",
			failFast: true,
		},
		{
			name:   "race flag in any position",
			args:   []string{"--race", "samples", "--filter", "math"},
			path:   "samples",
			filter: "math",
			race:   true,
		},
		{
			name:        "no-source-map flag in any position",
			args:        []string{"samples", "--no-source-map", "--race"},
			path:        "samples",
			race:        true,
			noSourceMap: true,
		},
		{
			name:       "missing filter value",
			args:       []string{"--filter"},
			expectErr:  true,
			errMessage: "--filter requires a value",
		},
		{
			name:       "unknown flag",
			args:       []string{"--list"},
			expectErr:  true,
			errMessage: "unknown flag: --list",
		},
		{
			name:       "unexpected extra argument",
			args:       []string{"a.ard", "b.ard"},
			expectErr:  true,
			errMessage: "unexpected argument: b.ard",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseTestArgs(tt.args)
			if tt.expectErr {
				if err == nil {
					t.Fatalf("expected error %q, got nil", tt.errMessage)
				}
				if err.Error() != tt.errMessage {
					t.Fatalf("expected error %q, got %q", tt.errMessage, err.Error())
				}
				return
			}

			if err != nil {
				t.Fatalf("did not expect error: %v", err)
			}
			if got.Input != tt.path {
				t.Fatalf("expected path %q, got %q", tt.path, got.Input)
			}
			if got.Filter != tt.filter {
				t.Fatalf("expected filter %q, got %q", tt.filter, got.Filter)
			}
			if got.FailFast != tt.failFast {
				t.Fatalf("expected failFast %t, got %t", tt.failFast, got.FailFast)
			}
			if got.Race != tt.race {
				t.Fatalf("expected race %t, got %t", tt.race, got.Race)
			}
			if got.NoSourceMap != tt.noSourceMap {
				t.Fatalf("expected noSourceMap %t, got %t", tt.noSourceMap, got.NoSourceMap)
			}
		})
	}
}
func TestParseBuildArgs(t *testing.T) {
	tests := []struct {
		name        string
		args        []string
		path        string
		out         string
		release     bool
		race        bool
		noSourceMap bool
		overrides   []checker.BuildOverride
		platform    platform.Platform
		expectErr   bool
		errMessage  string
	}{
		{name: "input only", args: []string{"demo.ard"}, path: "demo.ard", out: "demo"},
		{name: "platform", args: []string{"demo.ard", "--platform", "linux/arm64"}, path: "demo.ard", out: "demo", platform: platform.Platform{OS: "linux", Arch: "arm64"}},
		{name: "windows platform names an exe", args: []string{"--platform", "windows/amd64", "demo.ard"}, path: "demo.ard", out: "demo.exe", platform: platform.Platform{OS: "windows", Arch: "amd64"}},
		{name: "windows platform keeps explicit output", args: []string{"--platform", "windows/amd64", "demo.ard", "--out", "demo"}, path: "demo.ard", out: "demo", platform: platform.Platform{OS: "windows", Arch: "amd64"}},
		{name: "unknown platform", args: []string{"demo.ard", "--platform", "linux/wasm"}, expectErr: true, errMessage: "unknown platform \"linux/wasm\"; run `go tool dist list` for supported platforms"},
		{name: "missing platform", args: []string{"demo.ard", "--platform"}, expectErr: true, errMessage: "--platform requires <os>/<arch>"},
		{name: "duplicate platform", args: []string{"demo.ard", "--platform", "linux/amd64", "--platform", "linux/arm64"}, expectErr: true, errMessage: "--platform may be provided only once"},
		{name: "nested input defaults to file basename", args: []string{"samples/main.ard"}, path: "samples/main.ard", out: "main"},
		{name: "explicit output", args: []string{"samples/main.ard", "--out", "demo"}, path: "samples/main.ard", out: "demo"},
		{
			name:      "release with definitions",
			args:      []string{"samples/main.ard", "--release", "--define", "version=v1=final", "--define", "channel="},
			path:      "samples/main.ard",
			out:       "main",
			release:   true,
			overrides: []checker.BuildOverride{{Name: "version", Value: "v1=final"}, {Name: "channel", Value: ""}},
		},
		{name: "race", args: []string{"--race", "samples/main.ard"}, path: "samples/main.ard", out: "main", race: true},
		{name: "race with release", args: []string{"samples/main.ard", "--release", "--race"}, path: "samples/main.ard", out: "main", release: true, race: true},
		{name: "duplicate race", args: []string{"samples/main.ard", "--race", "--race"}, expectErr: true, errMessage: "--race may be provided only once"},
		{name: "no-source-map", args: []string{"samples/main.ard", "--no-source-map"}, path: "samples/main.ard", out: "main", noSourceMap: true},
		{name: "no-source-map with release and race", args: []string{"--no-source-map", "samples/main.ard", "--release", "--race"}, path: "samples/main.ard", out: "main", release: true, race: true, noSourceMap: true},
		{name: "duplicate no-source-map", args: []string{"samples/main.ard", "--no-source-map", "--no-source-map"}, expectErr: true, errMessage: "--no-source-map may be provided only once"},
		{name: "missing output before flag", args: []string{"samples/main.ard", "--out", "--release"}, expectErr: true, errMessage: "--out requires a path"},
		{name: "explicit go target", args: []string{"samples/main.ard", "--target", "go"}, path: "samples/main.ard", out: "main"},
		{name: "unknown flag", args: []string{"samples/main.ard", "--wat"}, expectErr: true, errMessage: "unknown flag: --wat"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseBuildArgs(tt.args)
			if tt.expectErr {
				if err == nil {
					t.Fatalf("expected error %q, got nil", tt.errMessage)
				}
				if err.Error() != tt.errMessage {
					t.Fatalf("expected error %q, got %q", tt.errMessage, err.Error())
				}
				return
			}
			if err != nil {
				t.Fatalf("did not expect error: %v", err)
			}
			if got.Input != tt.path || got.Output != tt.out {
				t.Fatalf("paths = input %q output %q, want input %q output %q", got.Input, got.Output, tt.path, tt.out)
			}
			if got.Release != tt.release || got.Race != tt.race || got.NoSourceMap != tt.noSourceMap || fmt.Sprint(got.Overrides) != fmt.Sprint(tt.overrides) {
				t.Fatalf("build options = %#v, want release=%t race=%t noSourceMap=%t overrides=%#v", got, tt.release, tt.race, tt.noSourceMap, tt.overrides)
			}
			if got.Platform != tt.platform {
				t.Fatalf("platform = %v, want %v", got.Platform, tt.platform)
			}
		})
	}
}

func TestParseCheckArgs(t *testing.T) {
	tests := []struct {
		name       string
		args       []string
		want       checkArgs
		errMessage string
	}{
		{name: "input only", args: []string{"main.ard"}, want: checkArgs{Input: "main.ard"}},
		{name: "platform", args: []string{"--platform", "windows/arm64", "main.ard"}, want: checkArgs{Input: "main.ard", Platform: platform.Platform{OS: "windows", Arch: "arm64"}}},
		{name: "all platforms", args: []string{"main.ard", "--all-platforms"}, want: checkArgs{Input: "main.ard", AllPlatforms: true}},
		{name: "both", args: []string{"main.ard", "--all-platforms", "--platform", "linux/amd64"}, errMessage: "--platform and --all-platforms cannot be combined"},
		{name: "invalid platform", args: []string{"main.ard", "--platform", "windows"}, errMessage: "invalid platform \"windows\": expected <os>/<arch>, such as linux/amd64"},
		{name: "missing input", args: []string{"--all-platforms"}, errMessage: "expected filepath argument"},
		{name: "unknown flag", args: []string{"main.ard", "--wat"}, errMessage: "unknown flag: --wat"},
		{name: "extra argument", args: []string{"main.ard", "other.ard"}, errMessage: "unexpected argument: other.ard"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseCheckArgs(tt.args)
			if tt.errMessage != "" {
				if err == nil || err.Error() != tt.errMessage {
					t.Fatalf("error = %v, want %q", err, tt.errMessage)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got != tt.want {
				t.Fatalf("parseCheckArgs = %#v, want %#v", got, tt.want)
			}
		})
	}
}
func TestParseFormatArgs(t *testing.T) {
	tests := []struct {
		name       string
		args       []string
		path       string
		checkOnly  bool
		expectErr  bool
		errMessage string
	}{
		{
			name:      "single file path",
			args:      []string{"samples/hello.ard"},
			path:      "samples/hello.ard",
			checkOnly: false,
		},
		{
			name:      "check mode",
			args:      []string{"--check", "samples/hello.ard"},
			path:      "samples/hello.ard",
			checkOnly: true,
		},
		{
			name:       "unknown flag",
			args:       []string{"--watch", "samples/hello.ard"},
			expectErr:  true,
			errMessage: "unknown flag: --watch",
		},
		{
			name:       "missing filepath",
			args:       []string{"--check"},
			expectErr:  true,
			errMessage: "expected filepath argument",
		},
		{
			name:       "unexpected extra argument",
			args:       []string{"a.ard", "b.ard"},
			expectErr:  true,
			errMessage: "unexpected argument: b.ard",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path, checkOnly, err := parseFormatArgs(tt.args)
			if tt.expectErr {
				if err == nil {
					t.Fatalf("expected error %q, got nil", tt.errMessage)
				}
				if err.Error() != tt.errMessage {
					t.Fatalf("expected error %q, got %q", tt.errMessage, err.Error())
				}
				return
			}

			if err != nil {
				t.Fatalf("did not expect error: %v", err)
			}
			if path != tt.path {
				t.Fatalf("expected path %q, got %q", tt.path, path)
			}
			if checkOnly != tt.checkOnly {
				t.Fatalf("expected checkOnly %t, got %t", tt.checkOnly, checkOnly)
			}
		})
	}
}
func TestFormatFile(t *testing.T) {
	t.Run("writes formatted source", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "example.ard")
		if err := os.WriteFile(path, []byte("let x = 1  \n"), 0o644); err != nil {
			t.Fatalf("failed to seed test file: %v", err)
		}

		changed, err := formatFile(path, false)
		if err != nil {
			t.Fatalf("did not expect error: %v", err)
		}
		if !changed {
			t.Fatalf("expected file to change")
		}

		out, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("failed to read formatted file: %v", err)
		}
		if string(out) != "let x = 1\n" {
			t.Fatalf("expected formatted content, got %q", string(out))
		}
	})

	t.Run("check mode does not write file", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "example.ard")
		original := "let x = 1  \n"
		if err := os.WriteFile(path, []byte(original), 0o644); err != nil {
			t.Fatalf("failed to seed test file: %v", err)
		}

		changed, err := formatFile(path, true)
		if err != nil {
			t.Fatalf("did not expect error: %v", err)
		}
		if !changed {
			t.Fatalf("expected check mode to report changes")
		}

		out, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("failed to read source file: %v", err)
		}
		if string(out) != original {
			t.Fatalf("expected file to stay unchanged, got %q", string(out))
		}
	})
}
func TestFormatPath(t *testing.T) {
	t.Run("formats directories recursively", func(t *testing.T) {
		dir := t.TempDir()
		nestedDir := filepath.Join(dir, "nested")
		if err := os.MkdirAll(nestedDir, 0o755); err != nil {
			t.Fatalf("failed to create nested dir: %v", err)
		}

		first := filepath.Join(dir, "first.ard")
		second := filepath.Join(nestedDir, "second.ard")
		if err := os.WriteFile(first, []byte("let x = 1  \n"), 0o644); err != nil {
			t.Fatalf("failed to seed first file: %v", err)
		}
		if err := os.WriteFile(second, []byte("let y = 2\n"), 0o644); err != nil {
			t.Fatalf("failed to seed second file: %v", err)
		}

		changedPaths, err := formatPath(dir, false)
		if err != nil {
			t.Fatalf("did not expect error: %v", err)
		}
		if len(changedPaths) != 1 {
			t.Fatalf("expected one changed path, got %d", len(changedPaths))
		}
		if changedPaths[0] != first && changedPaths[0] != second {
			t.Fatalf("unexpected changed path %q", changedPaths[0])
		}
	})
}
func TestTestReportSummaryStyle(t *testing.T) {
	outcomes := []testOutcome{{status: testPass}, {status: testFail}, {status: testPanic}}
	for _, tc := range []struct {
		name  string
		boxed bool
		want  string
	}{
		{"plain", false, "1 passed; 1 failed; 1 panicked"},
		{"boxed", true, "[ 1 passed │ 1 failed │ 1 panicked ]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out strings.Builder
			reportTestResults(&out, outcomes, tc.boxed)
			if _, got, _ := strings.Cut(strings.TrimSuffix(out.String(), "\n"), "\n\n"); got != tc.want {
				t.Fatalf("summary = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestTestCommandGroupedReport(t *testing.T) {
	dir := t.TempDir()
	writeTestFile(t, filepath.Join(dir, "ard.toml"), []byte("name = \"report\"\nard = \">= 0.1.0\"\n"))
	writeTestFile(t, filepath.Join(dir, "a.ard"), []byte(`use go:fmt
use go:os
use go:time

test fn passes() Void!Str {
  fmt::Println("child stdout")
  fmt::Fprintln(os::Stderr, "child stderr")
  time::Sleep(time::Millisecond * 10)
  Result::ok(())
}

test fn fails() Void!Str {
  time::Sleep(time::Millisecond)
  Result::err("first line\nsecond line")
}
`))
	writeTestFile(t, filepath.Join(dir, "b.ard"), []byte(`use go:time

test fn panics() Void!Str {
  time::Sleep(time::Millisecond)
  panic("boom")
}
`))

	stdout, stderr, err := runCLIForTest(t, "test", dir)
	if code := cliExitCode(t, err); code != 1 || stderr != "child stderr\n" {
		t.Fatalf("exit = %d; stderr = %q; stdout:\n%s", code, stderr, stdout)
	}
	a, b := filepath.Join(dir, "a"), filepath.Join(dir, "b")
	lines := strings.Split(stdout, "\n")
	if len(lines) != 13 || lines[0] != "child stdout" || lines[1] != a || lines[4] != "    first line" || lines[5] != "    second line" || lines[6] != "" || lines[7] != b || lines[9] != "    boom" || lines[10] != "" || lines[11] != "1 passed; 1 failed; 1 panicked" || strings.Contains(stdout, "\x1b") {
		t.Fatalf("unexpected report:\n%s", stdout)
	}
	for _, tt := range []struct {
		line    int
		prefix  string
		minimum time.Duration
	}{
		{2, "  ✓  " + a + "::passes (", 10 * time.Millisecond},
		{3, "  ✗  " + a + "::fails (", time.Millisecond},
		{8, "  !  " + b + "::panics (", time.Millisecond},
	} {
		line := lines[tt.line]
		duration, ok := strings.CutPrefix(line, tt.prefix)
		if !ok || !strings.HasSuffix(duration, ")") {
			t.Fatalf("missing timed result on line %d: %q", tt.line, line)
		}
		elapsed, err := time.ParseDuration(strings.TrimSuffix(duration, ")"))
		if err != nil || elapsed < tt.minimum {
			t.Fatalf("invalid elapsed time on %q: %v", line, err)
		}
	}
}

func TestTestCommand(t *testing.T) {
	dir := t.TempDir()
	projectDir := filepath.Join(dir, "project")
	if err := os.MkdirAll(filepath.Join(projectDir, "test"), 0o755); err != nil {
		t.Fatalf("failed to create project dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(projectDir, "ard.toml"), []byte("name = \"demo\"\nard = \">= 0.1.0\"\n"), 0o644); err != nil {
		t.Fatalf("failed to write ard.toml: %v", err)
	}
	mainSource := `use ard/testing

test fn passes() Void!Str {
  try testing::assert(true, "true should pass")
  try testing::assert(1 + 1 == 2, "math should hold")
  testing::pass()
}
`
	if err := os.WriteFile(filepath.Join(projectDir, "main.ard"), []byte(mainSource), 0o644); err != nil {
		t.Fatalf("failed to write main source: %v", err)
	}
	failureSource := `use ard/testing

test fn fails() Void!Str {
  testing::fail("nope")
}

test fn panics() Void!Str {
  panic("boom")
}
`
	if err := os.WriteFile(filepath.Join(projectDir, "test", "failures.ard"), []byte(failureSource), 0o644); err != nil {
		t.Fatalf("failed to write test source: %v", err)
	}

	t.Run("passing filter", func(t *testing.T) {
		var ok bool
		output := captureStdout(t, func() {
			ok = runTests(projectDir, "passes", false)
		})
		if !ok {
			t.Fatalf("expected tests to pass\n%s", output)
		}
		if !strings.Contains(output, "✓") || !strings.Contains(output, "1 passed; 0 failed; 0 panicked") {
			t.Fatalf("unexpected output:\n%s", output)
		}
	})

	t.Run("fail and panic classification", func(t *testing.T) {
		var ok bool
		output := captureStdout(t, func() {
			ok = runTests(projectDir, "failures", false)
		})
		if ok {
			t.Fatalf("expected failing test command behavior\n%s", output)
		}
		if !strings.Contains(output, "✗") || !strings.Contains(output, "  !  ") || !strings.Contains(output, "0 passed; 1 failed; 1 panicked") {
			t.Fatalf("unexpected output:\n%s", output)
		}
	})

	t.Run("fail fast stops after first failure", func(t *testing.T) {
		var ok bool
		output := captureStdout(t, func() {
			ok = runTests(projectDir, "failures", true)
		})
		if ok {
			t.Fatalf("expected failing test command behavior\n%s", output)
		}
		if strings.Contains(output, "  !  ") || !strings.Contains(output, "0 passed; 1 failed; 0 panicked") {
			t.Fatalf("unexpected output:\n%s", output)
		}
	})
}
func TestDiscoverTestFilesSkipsNestedProjects(t *testing.T) {
	projectDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(projectDir, "ard.toml"), []byte("name = \"root\"\nard = \">= 0.1.0\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rootTest := filepath.Join(projectDir, "test", "root_test.ard")
	if err := os.MkdirAll(filepath.Dir(rootTest), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rootTest, []byte("test fn root_test() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	nestedDir := filepath.Join(projectDir, "examples", "hello")
	if err := os.MkdirAll(nestedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nestedDir, "ard.toml"), []byte("name = \"hello\"\nard = \">= 0.1.0\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nestedDir, "main.ard"), []byte("fn main() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	files, err := discoverTestFiles(projectDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 || files[0] != rootTest {
		t.Fatalf("discovered files = %v, want [%s]", files, rootTest)
	}
}

func TestTestCommandDisambiguatesSameNamedTestsInSingleRun(t *testing.T) {
	dir := t.TempDir()
	projectDir := filepath.Join(dir, "project")
	if err := os.MkdirAll(filepath.Join(projectDir, "test", "a"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(projectDir, "test", "b"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projectDir, "ard.toml"), []byte("name = \"demo\"\nard = \">= 0.1.0\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projectDir, "test", "a", "case.ard"), []byte(`use ard/testing

test fn same() Void!Str {
  testing::pass()
}
`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projectDir, "test", "b", "case.ard"), []byte(`use ard/testing

test fn same() Void!Str {
  testing::fail("from b")
}
`), 0o644); err != nil {
		t.Fatal(err)
	}

	var ok bool
	output := captureStdout(t, func() {
		ok = runTests(projectDir, "same", false)
	})
	if ok {
		t.Fatalf("expected one same-named test to fail\n%s", output)
	}
	if !strings.Contains(output, "1 passed; 1 failed; 0 panicked") {
		t.Fatalf("unexpected output:\n%s", output)
	}
	if !strings.Contains(output, filepath.Join(projectDir, "test", "a", "case")+"::same") || !strings.Contains(output, filepath.Join(projectDir, "test", "b", "case")+"::same") {
		t.Fatalf("output missing same-named test display paths:\n%s", output)
	}
}

// `ard test` checks each test file separately against a shared module cache,
// so an imported module's warnings attach to whichever test file imports it
// first. The dependency-warning summary must still cover the whole run in a
// single line, as it does for `ard check`. (#529)
func TestTestCommandSummarizesCollapsedWarningsOncePerRun(t *testing.T) {
	const warningLet = "let signal: Void? = Maybe::new()\n"
	workspace := t.TempDir()
	app := filepath.Join(workspace, "app")
	files := map[string]string{
		filepath.Join(workspace, "alpha-src", "ard.toml"):  "name = \"alpha\"\nard = \">= 0.1.0\"\n",
		filepath.Join(workspace, "alpha-src", "alpha.ard"): warningLet + "let other: Void? = Maybe::new()\n\nfn answer() Int { 1 }\n",
		filepath.Join(workspace, "beta-src", "ard.toml"):   "name = \"beta\"\nard = \">= 0.1.0\"\n",
		filepath.Join(workspace, "beta-src", "beta.ard"):   warningLet + "\nfn answer() Int { 2 }\n",
		filepath.Join(app, "ard.toml"):                     "name = \"app\"\nard = \">= 0.1.0\"\n\n[dependencies]\nalpha = { path = \"../alpha-src\" }\nbeta = { path = \"../beta-src\" }\n",
		filepath.Join(app, "one.ard"):                      warningLet,
		filepath.Join(app, "two.ard"):                      "fn two() Int { 2 }\n",
		filepath.Join(app, "test", "a.ard"): `use ard/testing
use alpha
use app/one

test fn uses_alpha() Void!Str {
  testing::assert(alpha::answer() == 1, "alpha")
}
`,
		filepath.Join(app, "test", "b.ard"): `use ard/testing
use app
use beta
use app/two

test fn uses_beta() Void!Str {
  testing::assert(beta::answer() + app::helper() == 5, "beta")
}
`,
		// The package's root module is both a test entry and imported as
		// `use app`; its own tests must still run.
		filepath.Join(app, "app.ard"): `use ard/testing

fn helper() Int { 3 }

test fn in_root() Void!Str {
  testing::assert(helper() == 3, "root")
}
`,
	}
	for path, contents := range files {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(contents), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	var ok bool
	var stdout string
	stderr := captureStderr(t, func() {
		stdout = captureStdout(t, func() {
			ok = runTests(app, "", false)
		})
	})
	if !ok || !strings.Contains(stdout, "3 passed; 0 failed; 0 panicked") {
		t.Fatalf("expected all tests to pass\nstdout:\n%s\nstderr:\n%s", stdout, stderr)
	}
	if got := strings.Count(stderr, "from dependencies not shown"); got != 1 {
		t.Fatalf("dependency summary lines = %d, want 1:\n%s", got, stderr)
	}
	if !strings.Contains(stderr, "warning: 3 warnings from dependencies not shown: alpha (2), beta (1)\n") {
		t.Fatalf("dependency summary should cover the whole run:\n%s", stderr)
	}
	// one.ard is a test entry and also imported by a test file; its
	// diagnostics must be rendered once.
	if got := strings.Count(stderr, "one.ard:1:"); got != 1 {
		t.Fatalf("project warning rendered %d times, want 1:\n%s", got, stderr)
	}
}

func TestTestCommandSupportsImportedHelperWithCollidingGeneratedModuleName(t *testing.T) {
	dir := t.TempDir()
	projectDir := filepath.Join(dir, "project")
	if err := os.MkdirAll(filepath.Join(projectDir, "ui"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projectDir, "ard.toml"), []byte("name = \"demo\"\nard = \">= 0.1.0\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projectDir, "ui", "test.ard"), []byte(`
struct App { value: Int }

fn app() App { App{value: 1} }

impl App {
  fn contains() Bool { self.value == 1 }
}
`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projectDir, "ui_test.ard"), []byte(`use ard/testing
use demo/ui/test as uitest

test fn helper_module() Void!Str {
  let app = uitest::app()
  testing::assert(app.contains(), "helper should be callable")
}
`), 0o644); err != nil {
		t.Fatal(err)
	}

	var ok bool
	output := captureStdout(t, func() {
		ok = runTests(projectDir, "helper_module", false)
	})
	if !ok {
		t.Fatalf("expected colliding generated module names to pass\n%s", output)
	}
	if !strings.Contains(output, "1 passed; 0 failed; 0 panicked") {
		t.Fatalf("unexpected output:\n%s", output)
	}
}
func TestTestCommandRespectsPrivateAccessInTestDir(t *testing.T) {
	dir := t.TempDir()
	projectDir := filepath.Join(dir, "project")
	if err := os.MkdirAll(filepath.Join(projectDir, "test"), 0o755); err != nil {
		t.Fatalf("failed to create project dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(projectDir, "ard.toml"), []byte("name = \"demo\"\nard = \">= 0.1.0\"\n"), 0o644); err != nil {
		t.Fatalf("failed to write ard.toml: %v", err)
	}
	utilsSource := `private fn private_helper() Int {
  42
}

fn public_helper() Int {
  7
}
`
	if err := os.WriteFile(filepath.Join(projectDir, "utils.ard"), []byte(utilsSource), 0o644); err != nil {
		t.Fatalf("failed to write utils source: %v", err)
	}
	privateAccessSource := `use demo/utils

test fn private_access() Void!Str {
  utils::private_helper()
  Result::ok(())
}
`
	if err := os.WriteFile(filepath.Join(projectDir, "test", "private_access.ard"), []byte(privateAccessSource), 0o644); err != nil {
		t.Fatalf("failed to write private access test: %v", err)
	}

	var ok bool
	output := captureStderr(t, func() {
		ok = runTests(projectDir, "", false)
	})
	if ok {
		t.Fatalf("expected private access test behavior to fail\n%s", output)
	}
	if !strings.Contains(output, "Undefined qualified member") || !strings.Contains(output, "`utils::private_helper` could not be resolved") {
		t.Fatalf("unexpected output:\n%s", output)
	}
}
func TestDependencyFromAddSpecGitHubCommit(t *testing.T) {
	dep, err := dependencyFromAddSpec("github.com/akonwi/cooper@76f7c1b")
	if err != nil {
		t.Fatalf("dependencyFromAddSpec: %v", err)
	}
	if dep.Alias != "cooper" {
		t.Fatalf("alias = %q, want cooper", dep.Alias)
	}
	if dep.Git != "https://github.com/akonwi/cooper.git" {
		t.Fatalf("git = %q", dep.Git)
	}
	if dep.Commit != "76f7c1b" || dep.Tag != "" {
		t.Fatalf("commit/tag = %q/%q", dep.Commit, dep.Tag)
	}
}
func TestDependencyFromAddSpecSSHTransport(t *testing.T) {
	dep, err := dependencyFromAddSpec("git@github.com:akonwi/cooper.git@76f7c1b")
	if err != nil {
		t.Fatalf("dependencyFromAddSpec: %v", err)
	}
	if dep.Alias != "cooper" || dep.Git != "git@github.com:akonwi/cooper.git" || dep.Commit != "76f7c1b" {
		t.Fatalf("dep = %#v", dep)
	}
	dep, err = dependencyFromAddSpec("ssh://git@github.com/akonwi/cooper.git@v1")
	if err != nil {
		t.Fatalf("dependencyFromAddSpec ssh url: %v", err)
	}
	if dep.Alias != "cooper" || dep.Git != "ssh://git@github.com/akonwi/cooper.git" || dep.Tag != "v1" {
		t.Fatalf("dep = %#v", dep)
	}
}
func TestDependencyFromAddSpecGitHubHyphenShorthand(t *testing.T) {
	dep, err := dependencyFromAddSpec("github.com/akonwi-cooper@76f7c1b")
	if err != nil {
		t.Fatalf("dependencyFromAddSpec: %v", err)
	}
	if dep.Alias != "cooper" || dep.Git != "https://github.com/akonwi/cooper.git" {
		t.Fatalf("dep = %#v", dep)
	}
}
func TestParseManifestName(t *testing.T) {
	dir := t.TempDir()
	manifest := filepath.Join(dir, "ard.toml")
	if err := os.WriteFile(manifest, []byte("name = \"vaxis\"\nard = \">= 0.1.0\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	name, ok := parseManifestName(manifest)
	if !ok || name != "vaxis" {
		t.Fatalf("parseManifestName = %q, %v", name, ok)
	}
}
func gitRun(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// TestRunUpdateCommandUpdatesGitDependency exercises `ard update <alias>`
// end-to-end against a local git repo: it must advance the manifest and lock to
// the latest commit, then report the dependency as up to date on a second run.
func TestRunUpdateCommandUpdatesGitDependency(t *testing.T) {
	t.Setenv("ARD_CACHE_DIR", t.TempDir())
	workspace := t.TempDir()

	repo := filepath.Join(workspace, "helper")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(repo, "ard.toml"), []byte("name = \"helper\"\nard = \">= 0.1.0\"\n"), 0o644)
	os.WriteFile(filepath.Join(repo, "helper.ard"), []byte("fn value() Int { 1 }\n"), 0o644)
	gitRun(t, repo, "init")
	gitRun(t, repo, "add", ".")
	gitRun(t, repo, "-c", "user.email=t@e.com", "-c", "user.name=T", "commit", "-m", "one")
	c1 := gitRun(t, repo, "rev-parse", "HEAD")

	root := filepath.Join(workspace, "app")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := "name = \"app\"\nard = \">= 0.1.0\"\n\n[dependencies]\nhelper = { git = \"" + repo + "\", commit = \"" + c1 + "\" }\n"
	os.WriteFile(filepath.Join(root, "ard.toml"), []byte(manifest), 0o644)
	lock, err := checker.LockDependencyGraph(root, "app", "helper", checker.DependencyInfo{Alias: "helper", Name: "helper", Git: repo, Commit: c1}, "helper", c1)
	if err != nil {
		t.Fatalf("initial lock: %v", err)
	}
	if err := checker.WriteDependencyLock(root, lock); err != nil {
		t.Fatal(err)
	}

	os.WriteFile(filepath.Join(repo, "helper.ard"), []byte("fn value() Int { 2 }\n"), 0o644)
	gitRun(t, repo, "add", ".")
	gitRun(t, repo, "-c", "user.email=t@e.com", "-c", "user.name=T", "commit", "-m", "two")
	c2 := gitRun(t, repo, "rev-parse", "HEAD")
	if c1 == c2 {
		t.Fatal("expected a distinct second commit")
	}

	t.Chdir(root)
	stdout, stderr, err := runCLIForTest(t, "update", "helper")
	if want := "~ helper  " + c1[:7] + " -> " + c2[:7] + "\n"; err != nil || stderr != "" || stdout != want {
		t.Fatalf("update: stdout=%q stderr=%q err=%v; want %q", stdout, stderr, err, want)
	}

	data, _ := os.ReadFile(filepath.Join(root, "ard.toml"))
	if !strings.Contains(string(data), c2) {
		t.Fatalf("manifest not updated to %s:\n%s", c2, data)
	}
	if strings.Contains(string(data), c1) {
		t.Fatalf("manifest still pins old commit %s:\n%s", c1, data)
	}
	lockData, _ := os.ReadFile(filepath.Join(root, "ard.lock"))
	if !strings.Contains(string(lockData), c2) || strings.Contains(string(lockData), c1) {
		t.Fatalf("lock not updated to new commit:\n%s", lockData)
	}

	// Second run is a no-op: the dependency is already at the latest commit.
	stdout, stderr, err = runCLIForTest(t, "update", "helper")
	if err != nil || stderr != "" || stdout != "No lock changes\n" {
		t.Fatalf("no-op update: stdout=%q stderr=%q err=%v", stdout, stderr, err)
	}
	if data2, _ := os.ReadFile(filepath.Join(root, "ard.toml")); !strings.Contains(string(data2), c2) {
		t.Fatalf("second update disturbed the manifest:\n%s", data2)
	}
}

// Switching a locked Git dependency to a path is re-locked by `ard update`,
// after which `ard deps verify` passes and builds use the path (#542).
func TestRunUpdateCommandRelocksPathDependencyReplacingGitLock(t *testing.T) {
	t.Setenv("ARD_CACHE_DIR", t.TempDir())
	workspace := t.TempDir()

	repo := filepath.Join(workspace, "helper")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(repo, "ard.toml"), []byte("name = \"helper\"\nard = \">= 0.1.0\"\n"))
	writeTestFile(t, filepath.Join(repo, "helper.ard"), []byte("fn value() Int { 1 }\n"))
	gitRun(t, repo, "init")
	gitRun(t, repo, "add", ".")
	gitRun(t, repo, "-c", "user.email=t@e.com", "-c", "user.name=T", "commit", "-m", "one")
	commit := gitRun(t, repo, "rev-parse", "HEAD")

	root := filepath.Join(workspace, "app")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(root, "ard.toml"), []byte("name = \"app\"\nard = \">= 0.1.0\"\n\n[dependencies]\nhelper = { git = \""+repo+"\", commit = \""+commit+"\" }\n"))
	lock, err := checker.LockDependencyGraph(root, "app", "helper", checker.DependencyInfo{Alias: "helper", Name: "helper", Git: repo, Commit: commit}, "helper", commit)
	if err != nil {
		t.Fatalf("initial lock: %v", err)
	}
	if err := checker.WriteDependencyLock(root, lock); err != nil {
		t.Fatal(err)
	}

	local := filepath.Join(workspace, "helper-local")
	if err := os.MkdirAll(local, 0o755); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(local, "ard.toml"), []byte("name = \"helper\"\nard = \">= 0.1.0\"\n"))
	writeTestFile(t, filepath.Join(local, "helper.ard"), []byte("fn value() Int { 2 }\n"))
	writeTestFile(t, filepath.Join(root, "ard.toml"), []byte("name = \"app\"\nard = \">= 0.1.0\"\n\n[dependencies]\nhelper = { path = \"../helper-local\" }\n"))

	if err := checker.VerifyLockMatchesManifest(root); err == nil {
		t.Fatal("lock verification passed before the path was locked")
	}

	t.Chdir(root)
	if err := runUpdateCommand([]string{"helper"}); err != nil {
		t.Fatalf("runUpdateCommand: %v", err)
	}
	lockData, _ := os.ReadFile(filepath.Join(root, "ard.lock"))
	if strings.Contains(string(lockData), commit) || !strings.Contains(string(lockData), "helper-local") {
		t.Fatalf("lock still pins the Git commit instead of the path:\n%s", lockData)
	}
	if err := checker.VerifyLockMatchesManifest(root); err != nil {
		t.Fatalf("verify lock after re-locking: %v", err)
	}
	if err := checker.VerifyDependencies(root); err != nil {
		t.Fatalf("verify after re-locking: %v", err)
	}
	project, err := checker.FindProjectRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	if dep := project.Dependencies["helper"]; dep.RootPath != local || dep.LockDrift != "" {
		t.Fatalf("helper root = %q (drift %q), want the locked path %q", dep.RootPath, dep.LockDrift, local)
	}

	// With nothing left to re-lock, a second update reports no work.
	if err := runUpdateCommand(nil); err != nil {
		t.Fatalf("runUpdateCommand (second): %v", err)
	}
}

// lockedHelperProject locks a Git `helper` dependency at its first commit and
// returns the workspace, project root, helper repo, and locked commit.
func lockedHelperProject(t *testing.T) (string, string, string, string) {
	t.Helper()
	t.Setenv("ARD_CACHE_DIR", t.TempDir())
	workspace := t.TempDir()
	repo := filepath.Join(workspace, "helper")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(repo, "ard.toml"), []byte("name = \"helper\"\nard = \">= 0.1.0\"\n"))
	writeTestFile(t, filepath.Join(repo, "helper.ard"), []byte("fn value() Int { 1 }\n"))
	gitRun(t, repo, "init")
	gitRun(t, repo, "add", ".")
	gitRun(t, repo, "-c", "user.email=t@e.com", "-c", "user.name=T", "commit", "-m", "one")
	commit := gitRun(t, repo, "rev-parse", "HEAD")

	root := filepath.Join(workspace, "app")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(root, "ard.toml"), []byte("name = \"app\"\nard = \">= 0.1.0\"\n\n[dependencies]\nhelper = { git = \""+repo+"\", commit = \""+commit+"\" }\n"))
	lock, err := checker.LockDependencyGraph(root, "app", "helper", checker.DependencyInfo{Alias: "helper", Name: "helper", Git: repo, Commit: commit}, "helper", commit)
	if err != nil {
		t.Fatalf("initial lock: %v", err)
	}
	if err := checker.WriteDependencyLock(root, lock); err != nil {
		t.Fatal(err)
	}
	return workspace, root, repo, commit
}

// A hand-edited Git commit that is already the latest commit still needs
// locking; `ard update` must not report it as up to date (#542).
func TestRunUpdateCommandRelocksHandEditedGitCommit(t *testing.T) {
	_, root, repo, c1 := lockedHelperProject(t)
	writeTestFile(t, filepath.Join(repo, "helper.ard"), []byte("fn value() Int { 2 }\n"))
	gitRun(t, repo, "add", ".")
	gitRun(t, repo, "-c", "user.email=t@e.com", "-c", "user.name=T", "commit", "-m", "two")
	c2 := gitRun(t, repo, "rev-parse", "HEAD")
	writeTestFile(t, filepath.Join(root, "ard.toml"), []byte("name = \"app\"\nard = \">= 0.1.0\"\n\n[dependencies]\nhelper = { git = \""+repo+"\", commit = \""+c2+"\" }\n"))
	if err := checker.VerifyDependencies(root); err == nil {
		t.Fatal("verify passed although ard.lock still pins the old commit")
	}

	t.Chdir(root)
	if err := runUpdateCommand([]string{"helper"}); err != nil {
		t.Fatalf("runUpdateCommand: %v", err)
	}
	lockData, _ := os.ReadFile(filepath.Join(root, "ard.lock"))
	if !strings.Contains(string(lockData), c2) || strings.Contains(string(lockData), c1) {
		t.Fatalf("lock not moved to the edited commit:\n%s", lockData)
	}
	if err := checker.VerifyDependencies(root); err != nil {
		t.Fatalf("verify after update: %v", err)
	}
}

// Re-locking a path dependency leaves other Git pins alone and does not need
// to reach their sources (#542).
func TestRunUpdateCommandRelocksOnlyThePathDependency(t *testing.T) {
	workspace, root, repo, commit := lockedHelperProject(t)
	if _, err := checker.FetchDependency(root, "helper"); err != nil {
		t.Fatalf("fetch helper: %v", err)
	}
	sharedRepo := filepath.Join(workspace, "shared-repo")
	if err := os.MkdirAll(sharedRepo, 0o755); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(sharedRepo, "ard.toml"), []byte("name = \"shared\"\nard = \">= 0.1.0\"\n"))
	writeTestFile(t, filepath.Join(sharedRepo, "shared.ard"), []byte("fn value() Int { 0 }\n"))
	gitRun(t, sharedRepo, "init")
	gitRun(t, sharedRepo, "add", ".")
	gitRun(t, sharedRepo, "-c", "user.email=t@e.com", "-c", "user.name=T", "commit", "-m", "one")
	sharedCommit := gitRun(t, sharedRepo, "rev-parse", "HEAD")
	writeTestFile(t, filepath.Join(root, "ard.toml"), []byte("name = \"app\"\nard = \">= 0.1.0\"\n\n[dependencies]\nhelper = { git = \""+repo+"\", commit = \""+commit+"\" }\nshared = { git = \""+sharedRepo+"\", commit = \""+sharedCommit+"\" }\n"))
	lock, err := checker.LockDependencyGraph(root, "app", "shared", checker.DependencyInfo{Alias: "shared", Name: "shared", Git: sharedRepo, Commit: sharedCommit}, "shared", sharedCommit)
	if err != nil {
		t.Fatalf("lock shared: %v", err)
	}
	if err := checker.WriteDependencyLock(root, lock); err != nil {
		t.Fatal(err)
	}

	shared := filepath.Join(workspace, "shared")
	if err := os.MkdirAll(shared, 0o755); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(shared, "ard.toml"), []byte("name = \"shared\"\nard = \">= 0.1.0\"\n"))
	writeTestFile(t, filepath.Join(shared, "shared.ard"), []byte("fn value() Int { 1 }\n"))
	writeTestFile(t, filepath.Join(root, "ard.toml"), []byte("name = \"app\"\nard = \">= 0.1.0\"\n\n[dependencies]\nhelper = { git = \""+repo+"\", commit = \""+commit+"\" }\nshared = { path = \"../shared\" }\n"))
	// The helper source becomes unreachable: re-resolving it would fail.
	if err := os.RemoveAll(repo); err != nil {
		t.Fatal(err)
	}

	t.Chdir(root)
	if err := runUpdateCommand([]string{"shared"}); err != nil {
		t.Fatalf("runUpdateCommand: %v", err)
	}
	lockData, _ := os.ReadFile(filepath.Join(root, "ard.lock"))
	if !strings.Contains(string(lockData), commit) {
		t.Fatalf("helper pin was dropped:\n%s", lockData)
	}
	if strings.Contains(string(lockData), sharedCommit) {
		t.Fatalf("shared still pinned to its Git commit:\n%s", lockData)
	}
	if err := checker.VerifyLockMatchesManifest(root); err != nil {
		t.Fatalf("verify lock after update: %v", err)
	}
	if err := checker.VerifyDependencies(root); err != nil {
		t.Fatalf("verify after update: %v", err)
	}
}

func writeTestFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestAddDependencyToManifest(t *testing.T) {
	dir := t.TempDir()
	manifest := filepath.Join(dir, "ard.toml")
	if err := os.WriteFile(manifest, []byte("name = \"demo\"\nard = \">= 0.1.0\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	dep := checker.DependencyInfo{Alias: "vaxis", Git: "https://github.com/akonwi/cooper.git", Commit: "76f7c1b"}
	if err := addDependencyToManifest(manifest, dep); err != nil {
		t.Fatalf("addDependencyToManifest: %v", err)
	}
	data, err := os.ReadFile(manifest)
	if err != nil {
		t.Fatal(err)
	}
	got := string(data)
	if !strings.Contains(got, "[dependencies]") || !strings.Contains(got, `vaxis = { git = "https://github.com/akonwi/cooper.git", commit = "76f7c1b" }`) {
		t.Fatalf("manifest missing dependency:\n%s", got)
	}
}
func TestReplaceDependencyInManifestRemovesOldAlias(t *testing.T) {
	dir := t.TempDir()
	manifest := filepath.Join(dir, "ard.toml")
	input := "name = \"demo\"\nard = \">= 0.1.0\"\n\n[dependencies]\nold_vaxis = { git = \"https://github.com/akonwi/cooper\", commit = \"old\" }\nother = { path = \"../other\" }\n"
	if err := os.WriteFile(manifest, []byte(input), 0o644); err != nil {
		t.Fatal(err)
	}
	dep := checker.DependencyInfo{Alias: "vaxis", Git: "https://github.com/akonwi/cooper.git", Commit: "new"}
	if err := replaceDependencyInManifest(manifest, []string{"old_vaxis"}, dep); err != nil {
		t.Fatalf("replaceDependencyInManifest: %v", err)
	}
	data, err := os.ReadFile(manifest)
	if err != nil {
		t.Fatal(err)
	}
	got := string(data)
	if strings.Contains(got, "old_vaxis =") {
		t.Fatalf("manifest still has old alias:\n%s", got)
	}
	if !strings.Contains(got, `vaxis = { git = "https://github.com/akonwi/cooper.git", commit = "new" }`) || !strings.Contains(got, "other =") {
		t.Fatalf("manifest missing replacement or existing dependency:\n%s", got)
	}
}
func TestReplaceDependencyInManifestRejectsMultilineDeclaration(t *testing.T) {
	dir := t.TempDir()
	manifestPath := filepath.Join(dir, "ard.toml")
	input := "name = \"demo\"\nard = \">= 0.1.0\"\n\n[dependencies.vaxis]\ngit = \"https://github.com/akonwi/cooper.git\"\ncommit = \"old\"\n"
	if err := os.WriteFile(manifestPath, []byte(input), 0o644); err != nil {
		t.Fatal(err)
	}
	dep := checker.DependencyInfo{Alias: "vaxis", Git: "https://github.com/akonwi/cooper.git", Commit: "new"}
	err := replaceDependencyInManifest(manifestPath, nil, dep)
	if err == nil || !strings.Contains(err.Error(), "cannot be edited safely") {
		t.Fatalf("error = %v, want safe-edit diagnostic", err)
	}
	if data, readErr := os.ReadFile(manifestPath); readErr != nil || string(data) != input {
		t.Fatalf("manifest changed after rejection: %v\n%s", readErr, data)
	}
}

func TestDependencyAliasesForGitInManifestCanonicalizesRawEntries(t *testing.T) {
	dir := t.TempDir()
	manifest := filepath.Join(dir, "ard.toml")
	input := "name = \"demo\"\nard = \">= 0.1.0\"\n\n[dependencies]\nold = { git = \"git@github.com:akonwi/cooper.git\", commit = \"old\" }\nother = { git = \"https://github.com/akonwi/other.git\", commit = \"other\" }\n"
	if err := os.WriteFile(manifest, []byte(input), 0o644); err != nil {
		t.Fatal(err)
	}
	aliases, err := dependencyAliasesForGitInManifest(manifest, "https://github.com/akonwi/cooper", "vaxis")
	if err != nil {
		t.Fatal(err)
	}
	if len(aliases) != 1 || aliases[0] != "old" {
		t.Fatalf("aliases = %#v, want [old]", aliases)
	}
}
func TestDependencyAliasesForGitCanonicalizesSource(t *testing.T) {
	deps := map[string]checker.DependencyInfo{
		"old":   {Alias: "old", Git: "https://github.com/akonwi/cooper"},
		"other": {Alias: "other", Git: "https://github.com/akonwi/other.git"},
	}
	aliases := dependencyAliasesForGit(deps, "git@github.com:akonwi/cooper.git", "vaxis")
	if len(aliases) != 1 || aliases[0] != "old" {
		t.Fatalf("aliases = %#v, want [old]", aliases)
	}
}
func TestRemoveDependencyFromManifest(t *testing.T) {
	dir := t.TempDir()
	manifest := filepath.Join(dir, "ard.toml")
	input := "name = \"demo\"\nard = \">= 0.1.0\"\n\n[dependencies]\nvaxis = { git = \"https://github.com/akonwi/cooper.git\", commit = \"76f7c1b\" }\nother = { path = \"../other\" }\n"
	if err := os.WriteFile(manifest, []byte(input), 0o644); err != nil {
		t.Fatal(err)
	}
	removed, err := removeDependencyFromManifest(manifest, "vaxis")
	if err != nil {
		t.Fatalf("removeDependencyFromManifest: %v", err)
	}
	if !removed {
		t.Fatal("expected dependency to be removed")
	}
	data, err := os.ReadFile(manifest)
	if err != nil {
		t.Fatal(err)
	}
	got := string(data)
	if strings.Contains(got, "vaxis =") {
		t.Fatalf("manifest still contains removed dependency:\n%s", got)
	}
	if !strings.Contains(got, "other =") || !strings.Contains(got, "[dependencies]") {
		t.Fatalf("manifest lost remaining dependencies:\n%s", got)
	}
}
func TestRemoveDependencyFromManifestRejectsNestedTable(t *testing.T) {
	dir := t.TempDir()
	manifestPath := filepath.Join(dir, "ard.toml")
	input := "name = \"demo\"\nard = \">= 0.1.0\"\n\n[dependencies.vaxis]\ngit = \"https://github.com/akonwi/cooper.git\"\ncommit = \"old\"\n"
	if err := os.WriteFile(manifestPath, []byte(input), 0o644); err != nil {
		t.Fatal(err)
	}
	removed, err := removeDependencyFromManifest(manifestPath, "vaxis")
	if err == nil || !strings.Contains(err.Error(), "cannot be edited safely") || removed {
		t.Fatalf("removed = %t, error = %v, want safe-edit rejection", removed, err)
	}
}

func TestRemoveDependencyFromManifestMissing(t *testing.T) {
	dir := t.TempDir()
	manifest := filepath.Join(dir, "ard.toml")
	input := "name = \"demo\"\nard = \">= 0.1.0\"\n\n[dependencies]\nother = { path = \"../other\" }\n"
	if err := os.WriteFile(manifest, []byte(input), 0o644); err != nil {
		t.Fatal(err)
	}
	removed, err := removeDependencyFromManifest(manifest, "vaxis")
	if err != nil {
		t.Fatalf("removeDependencyFromManifest: %v", err)
	}
	if removed {
		t.Fatal("expected missing dependency to report removed=false")
	}
	data, err := os.ReadFile(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != input {
		t.Fatalf("manifest changed unexpectedly:\n%s", data)
	}
}

func TestEmbeddedFilesystemWorksAcrossRunBuildAndTest(t *testing.T) {
	root := t.TempDir()
	for path, content := range map[string]string{
		filepath.Join(root, "ard.toml"):            "name = \"embedded_workflows\"\nard = \">= 0.1.0\"\n",
		filepath.Join(root, "assets", "value.txt"): "captured",
		filepath.Join(root, "main.ard"): `use ard/embed
use ard/testing

let files = embed::fs(["assets"])

fn embedded_value() Str {
  files.read_text("assets/value.txt").expect("embedded value")
}

fn main() {
  if embedded_value() != "captured" { panic("run/build lost embedded filesystem") }
}

test fn embeds_in_tests() Void!Str {
  try testing::assert(embedded_value() == "captured", "test lost embedded filesystem")
  testing::pass()
}
`,
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mainPath := filepath.Join(root, "main.ard")
	loaded, err := frontend.LoadModule(mainPath)
	if err != nil {
		t.Fatalf("load run module: %v", err)
	}
	program, err := air.Lower(loaded.Module)
	if err != nil {
		t.Fatalf("lower run module: %v", err)
	}
	if err := gotarget.RunProgram(program, []string{"ard", "run", mainPath}, loaded.ProjectInfo); err != nil {
		t.Fatalf("run embedded program: %v", err)
	}

	binaryPath := filepath.Join(t.TempDir(), "embedded-workflows")
	built, err := buildGoBinary(mainPath, binaryPath)
	if err != nil {
		t.Fatalf("build embedded program: %v", err)
	}
	if output, err := exec.Command(built).CombinedOutput(); err != nil {
		t.Fatalf("built embedded program failed: %v\n%s", err, output)
	}

	var testsPassed bool
	output := captureStdout(t, func() {
		testsPassed = runTests(root, "embeds_in_tests", false)
	})
	if !testsPassed || !strings.Contains(output, "1 passed; 0 failed; 0 panicked") {
		t.Fatalf("embedded test workflow failed:\n%s", output)
	}
}

func TestRunCacheCommand(t *testing.T) {
	t.Run("clean clears run cache and preserves git cache", func(t *testing.T) {
		cacheRoot := t.TempDir()
		t.Setenv("ARD_CACHE_DIR", cacheRoot)

		runDir := gotarget.RunCacheDir()
		gitFile := filepath.Join(cacheRoot, "git", "repo", "commit", "ard.toml")
		if err := os.MkdirAll(runDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(gitFile), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(runDir, "cached-bin"), []byte("bin"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(gitFile, []byte("name = \"dep\"\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		out := captureStdout(t, func() {
			if err := runCacheCommand([]string{"clean"}); err != nil {
				t.Fatalf("runCacheCommand(clean): %v", err)
			}
		})
		if !strings.Contains(out, runDir) {
			t.Fatalf("expected output to mention %s, got %q", runDir, out)
		}
		if _, err := os.Stat(runDir); !os.IsNotExist(err) {
			t.Fatalf("expected run cache dir removed, err=%v", err)
		}
		if _, err := os.Stat(gitFile); err != nil {
			t.Fatalf("expected git cache preserved, err=%v", err)
		}
	})

	t.Run("clean --all clears entire cache dir", func(t *testing.T) {
		cacheRoot := t.TempDir()
		t.Setenv("ARD_CACHE_DIR", cacheRoot)

		runDir := gotarget.RunCacheDir()
		gitFile := filepath.Join(cacheRoot, "git", "repo", "commit", "ard.toml")
		if err := os.MkdirAll(runDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(gitFile), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(runDir, "cached-bin"), []byte("bin"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(gitFile, []byte("name = \"dep\"\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		if err := runCacheCommand([]string{"clean", "--all"}); err != nil {
			t.Fatalf("runCacheCommand(clean --all): %v", err)
		}
		if _, err := os.Stat(runDir); !os.IsNotExist(err) {
			t.Fatalf("expected run cache removed, err=%v", err)
		}
		if _, err := os.Stat(gitFile); !os.IsNotExist(err) {
			t.Fatalf("expected git cache removed, err=%v", err)
		}
	})

	t.Run("usage errors", func(t *testing.T) {
		for _, args := range [][]string{nil, {"unknown"}, {"clean", "--bogus"}} {
			if err := runCacheCommand(args); err == nil {
				t.Fatalf("runCacheCommand(%v) = nil, want error", args)
			}
		}
	})
}

func TestParseCompilerFlags(t *testing.T) {
	zig := "zig cc -target x86_64-linux-gnu"
	zigxx := "zig c++ -target x86_64-linux-gnu"

	build, err := parseBuildArgs([]string{"main.ard", "--platform", "linux/amd64", "--cc", zig, "--cxx", zigxx})
	if err != nil || build.CC != zig || build.CXX != zigxx {
		t.Fatalf("build = %#v, %v", build, err)
	}
	check, err := parseCheckArgs([]string{"--cc", zig, "--platform", "linux/amd64", "main.ard"})
	if err != nil || check.CC != zig || check.CXX != "" {
		t.Fatalf("check = %#v, %v", check, err)
	}
	run, err := parseRunArgs([]string{"--cc", "clang", "main.ard", "--cc", "for-the-program"})
	if err != nil || run.CC != "clang" || run.Input != "main.ard" || fmt.Sprint(run.ProgramArgs) != "[--cc for-the-program]" {
		t.Fatalf("run = %#v, %v", run, err)
	}
	test, err := parseTestArgs([]string{"--cxx", "clang++", "pkg"})
	if err != nil || test.CXX != "clang++" || test.Input != "pkg" {
		t.Fatalf("test = %#v, %v", test, err)
	}

	for _, tt := range []struct {
		name  string
		parse func() error
		want  string
	}{
		{"missing value", func() error { _, err := parseBuildArgs([]string{"main.ard", "--cc"}); return err }, "--cc requires a command"},
		{"flag as value", func() error { _, err := parseBuildArgs([]string{"main.ard", "--cxx", "--release"}); return err }, "--cxx requires a command"},
		{"duplicate", func() error { _, err := parseCheckArgs([]string{"main.ard", "--cc", "a", "--cc", "b"}); return err }, "--cc may be provided only once"},
		{"with every platform", func() error {
			_, err := parseCheckArgs([]string{"main.ard", "--all-platforms", "--cc", zig})
			return err
		}, "--cc cannot be combined with --all-platforms: one C compiler cannot build for every platform"},
		{"run missing value", func() error { _, err := parseRunArgs([]string{"--cc"}); return err }, "--cc requires a command"},
		{"test duplicate", func() error { _, err := parseTestArgs([]string{"--cxx", "a", "--cxx", "b"}); return err }, "--cxx may be provided only once"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if err := tt.parse(); err == nil || err.Error() != tt.want {
				t.Fatalf("error = %v, want %q", err, tt.want)
			}
		})
	}
}

func TestTestCommandRunsInitFunctionsOfImportedModules(t *testing.T) {
	projectDir := filepath.Join(t.TempDir(), "project")
	files := map[string]string{
		"ard.toml": "name = \"demo\"\nard = \">= 0.1.0\"\n",
		"state.ard": `mut ready = false

fn mark() {
  ready = true
}

fn is_ready() Bool { ready }
`,
		"starter.ard": `use demo/state

#init
fn start() {
  state::mark()
}
`,
		"state_test.ard": `use ard/testing
use demo/starter
use demo/state

test fn init_ran() Void!Str {
  testing::assert(state::is_ready(), "#init should run before tests")
}
`,
	}
	for name, content := range files {
		path := filepath.Join(projectDir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var ok bool
	output := captureStdout(t, func() {
		ok = runTests(projectDir, "init_ran", false)
	})
	if !ok || !strings.Contains(output, "1 passed; 0 failed; 0 panicked") {
		t.Fatalf("unexpected output:\n%s", output)
	}
}

func writeTestProject(t *testing.T, files map[string]string) string {
	t.Helper()
	projectDir := filepath.Join(t.TempDir(), "project")
	t.Setenv("ARD_CACHE_DIR", filepath.Join(t.TempDir(), "cache"))
	files["ard.toml"] = "name = \"demo\"\nard = \">= 0.1.0\"\n"
	for name, content := range files {
		path := filepath.Join(projectDir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return projectDir
}

func TestTestCommandRejectsExportsSharingACNameAcrossFiles(t *testing.T) {
	projectDir := writeTestProject(t, map[string]string{
		"a_test.ard": "use ard/testing\n\n#export(\"on_event\")\nfn a() {}\n\ntest fn a_runs() Void!Str {\n  testing::assert(true, \"a\")\n}\n",
		"b_test.ard": "use ard/testing\n\n#export(\"on_event\")\nfn b() {}\n\ntest fn b_runs() Void!Str {\n  testing::assert(true, \"b\")\n}\n",
	})
	var ok bool
	stderr := captureStderr(t, func() {
		captureStdout(t, func() {
			ok = runTests(projectDir, "", false)
		})
	})
	if ok || !strings.Contains(stderr, "Two functions are exported to C as on_event") {
		t.Fatalf("ok = %v, stderr:\n%s", ok, stderr)
	}
}

func TestTestCommandLinksExportsOfFilesWithoutTests(t *testing.T) {
	if _, err := exec.LookPath("cc"); err != nil {
		t.Skip("no C compiler")
	}
	projectDir := writeTestProject(t, map[string]string{
		"ffi/events/events.h": "#include <stdint.h>\nint32_t fire(int32_t code);\n",
		"ffi/events/events.c": "#include \"events.h\"\n#include \"ard_export.h\"\nint32_t fire(int32_t code) { return on_code(code); }\n",
		"handlers.ard": "#export\nfn on_code(code: Int32) Int32 {\n  code + code\n}\n",
		"events_test.ard": `use ard/testing
use c:ffi/events

test fn fires() Void!Str {
  let doubled = events::fire(21)
  testing::assert(doubled == 42, "C calls on_code")
}
`,
	})
	var ok bool
	output := captureStdout(t, func() {
		ok = runTests(projectDir, "fires", false)
	})
	if !ok || !strings.Contains(output, "1 passed; 0 failed; 0 panicked") {
		t.Fatalf("unexpected output:\n%s", output)
	}
}
