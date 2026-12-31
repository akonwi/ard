package cli

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"

	"github.com/akonwi/ard/compiler/air"
	"github.com/akonwi/ard/compiler/checker"
	"github.com/akonwi/ard/compiler/diagnostics"
	"github.com/akonwi/ard/compiler/frontend"
	"github.com/akonwi/ard/compiler/native"
	"github.com/akonwi/ard/compiler/ownership"
	"github.com/akonwi/ard/compiler/platform"
)

const (
	targetGo     = "go"
	targetNative = "native"
)

func parseTargetName(name string) (string, error) {
	switch name {
	case targetGo, targetNative:
		return name, nil
	}
	return "", fmt.Errorf("unknown target %q: expected go or native", name)
}

// nativeProgram is a program checked for the native target.
type nativeProgram struct {
	program *air.Program
	// noCollector is set when the program's project turns the garbage
	// collector off in ard.toml.
	noCollector bool
	// drops says what such a program frees and where.
	drops *native.DropPlan
	// cimports are its C imports, as checking it read them.
	cimports *native.CImports
}

// buildOptions returns the options the program is built with.
func (p *nativeProgram) buildOptions(options native.BuildOptions) native.BuildOptions {
	options.NoCollector = p.noCollector
	options.Drops = p.drops
	options.CImports = p.cimports
	return options
}

// nativeCheckOptions names the platform a native program is checked for when
// the command did not: the one the compiler runs on, which is what a native
// build is for. Left unnamed, the platform is the one the go tool is set to,
// and asking for that runs the Go toolchain, fetching it first if need be.
func nativeCheckOptions(buildOptions checker.BuildOptions) checker.BuildOptions {
	if buildOptions.Platform.IsZero() {
		buildOptions.Platform = platform.Of(runtime.GOOS, runtime.GOARCH)
	}
	return buildOptions
}

// nativeLoadOptions are the options a program is checked with for the native
// target: `use go:` resolves against the target's built-in host packages, and
// `ard/` modules the target implements itself are found.
// It also reads the headers of `use c:` imports for the platform the
// program is built for (ADR 0136).
func nativeLoadOptions(buildOptions checker.BuildOptions) frontend.LoadOptions {
	build := nativeCheckOptions(buildOptions)
	return frontend.LoadOptions{
		Build:         build,
		GoResolver:    native.NewHostResolverFor(build.Platform, ""),
		TargetModules: native.Modules(),
	}
}

// targetFor returns the target a command works for: the one its --target
// flag names, or else the one the project that holds inputPath names in its
// ard.toml (`target = "native"`), or else go.
func targetFor(flag string, inputPath string) string {
	if flag != "" {
		return flag
	}
	dir := inputPath
	if info, err := os.Stat(inputPath); err != nil || !info.IsDir() {
		dir = filepath.Dir(inputPath)
	}
	if projectTargetsNative(dir) {
		return targetNative
	}
	return targetGo
}

// projectTargetsNative reports whether the project that holds dir says in
// its ard.toml that it is built for the native target.
func projectTargetsNative(dir string) bool {
	resolver, err := checker.NewModuleResolverWithOptions(dir, checker.BuildOptions{})
	if err != nil {
		return false
	}
	project := resolver.GetProjectInfo()
	return project != nil && project.Target == targetNative
}

// checkNativeProgram checks a program for the native target as `ard build`
// would, without building it: what the checker finds, and then what the
// ownership rules of the program's memory model find (see nativeOwnership),
// all written to diagnosticsOut. A file need not be a program's entry.
func checkNativeProgram(diagnosticsOut io.Writer, inputPath string, buildOptions checker.BuildOptions) error {
	loaded, err := frontend.LoadModuleWithOptions(inputPath, nativeLoadOptions(buildOptions))
	if err != nil {
		return err
	}
	program, err := air.Lower(loaded.Module)
	if err != nil {
		return err
	}
	noCollector, root := false, ""
	if project := loaded.ProjectInfo; project != nil {
		noCollector, root = project.NoCollector, project.RootPath
	}
	_, err = nativeOwnership(diagnosticsOut, program, noCollector, root)
	return err
}

// loadNativeProgram checks a program for the native target, where `use go:`
// resolves against the target's built-in host packages instead of the Go
// toolchain. A project that turns the collector off is also held to the
// ownership rules of ADR 0095; violations are written to diagnosticsOut.
func loadNativeProgram(diagnosticsOut io.Writer, inputPath string, buildOptions checker.BuildOptions) (*nativeProgram, error) {
	options := nativeLoadOptions(buildOptions)
	loaded, err := frontend.LoadModuleWithOptions(inputPath, options)
	if err != nil {
		return nil, err
	}
	program, err := air.Lower(loaded.Module)
	if err != nil {
		return nil, err
	}
	if err := air.Validate(program); err != nil {
		return nil, err
	}
	if err := validateEntrypoint(nil, inputPath, program); err != nil {
		return nil, err
	}
	loadedProgram := &nativeProgram{program: program, cimports: options.GoResolver.(*native.HostResolver).CImports()}
	root := ""
	if project := loaded.ProjectInfo; project != nil {
		loadedProgram.noCollector = project.NoCollector
		root = project.RootPath
	}
	drops, err := nativeOwnership(diagnosticsOut, program, loadedProgram.noCollector, root)
	if err != nil {
		return nil, err
	}
	loadedProgram.drops = drops
	return loadedProgram, nil
}

// nativeOwnership holds a native program to the ownership rules of its
// memory model (ADR 0095), writing what breaks them to out. Without the
// collector that is every rule, and what the program frees and where is
// returned. With it, the rules are only the warning about a `mut` module
// binding that code a fiber runs uses, since two fibers that use one race
// either way, and nothing is returned.
func nativeOwnership(out io.Writer, program *air.Program, noCollector bool, root string) (*native.DropPlan, error) {
	if !noCollector {
		found := ownership.FiberWarnings(program, ownership.Options{Root: root, Include: native.FollowsOwnership})
		if len(found) == 0 {
			return nil, nil
		}
		return nil, diagnostics.Render(out, ownership.CheckerDiagnostics(found), diagnostics.FileSourceProvider())
	}
	plan, err := enforceOwnership(out, program, root)
	if err != nil {
		return nil, err
	}
	return dropPlan(plan), nil
}

// dropPlan hands the ownership check's findings to the native target.
func dropPlan(plan *ownership.Plan) *native.DropPlan {
	drops := &native.DropPlan{Functions: make(map[*air.Function]*native.FunctionDrops, len(plan.Functions)), Globals: plan.Globals}
	for fn, facts := range plan.Functions {
		drops.Functions[fn] = &native.FunctionDrops{Owners: facts.Owners, Moves: facts.Moves, Copies: facts.Copies, CaptureCopies: facts.CaptureCopies, Temporaries: facts.Temporaries, Matched: facts.Matched, Owning: facts.Owning, Unwrapped: facts.Unwrapped, Lent: facts.Lent, Emptied: facts.Emptied, Held: facts.Held, Copied: facts.Copied, Replaces: facts.Replaces, Boxes: facts.Boxes, Scoped: facts.Scoped}
	}
	return drops
}

// enforceOwnership fails when program breaks the ownership rules, after
// writing each violation to out. A program that follows them gets the plan of
// what it owns.
func enforceOwnership(out io.Writer, program *air.Program, root string) (*ownership.Plan, error) {
	found, plan := ownership.CheckWithPlan(program, ownership.Options{Root: root, Include: native.FollowsOwnership})
	if len(found) == 0 {
		return plan, nil
	}
	if err := diagnostics.Render(out, ownership.CheckerDiagnostics(found), diagnostics.FileSourceProvider()); err != nil {
		return nil, err
	}
	// Warnings are shown, and the program is built.
	if errors := ownership.Errors(found); len(errors) > 0 {
		return nil, diagnostics.AlreadyReported(fmt.Errorf("%d ownership errors", len(errors)))
	}
	return plan, nil
}

func buildNativeBinary(inputPath, outputPath string, buildOptions checker.BuildOptions) error {
	loaded, err := loadNativeProgram(os.Stderr, inputPath, buildOptions)
	if err != nil {
		return err
	}
	return native.Build(loaded.program, loaded.buildOptions(native.BuildOptions{Output: outputPath, Debug: !buildOptions.Release, Target: buildOptions.Platform}))
}

// runNativeProgram builds a program into a temporary directory and runs it,
// returning the program's exit status.
func runNativeProgram(inputPath string, programArgs []string) (int, error) {
	loaded, err := loadNativeProgram(os.Stderr, inputPath, checker.BuildOptions{})
	if err != nil {
		return 1, err
	}
	dir, err := os.MkdirTemp("", "ard-native-run-")
	if err != nil {
		return 1, err
	}
	defer os.RemoveAll(dir)
	binary := filepath.Join(dir, "program")
	if err := native.Build(loaded.program, loaded.buildOptions(native.BuildOptions{Output: binary})); err != nil {
		return 1, err
	}
	cmd := exec.Command(binary, programArgs...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return exitErr.ExitCode(), nil
		}
		return 1, err
	}
	return 0, nil
}

// runNativeTests runs the tests under args.Input on the native target and
// writes what became of them to out. It returns whether every test passed.
// A project that turns the collector off has its tests held to the
// ownership rules, with what breaks them written to diagnosticsOut.
func runNativeTests(out io.Writer, diagnosticsOut io.Writer, args testArgs) (bool, error) {
	if args.Race {
		return false, fmt.Errorf("--race requires the go target")
	}
	files, err := discoverTestFiles(args.Input)
	if err != nil {
		return false, err
	}
	startDir := args.Input
	if info, err := os.Stat(args.Input); err != nil || !info.IsDir() {
		startDir = filepath.Dir(args.Input)
	}
	resolver, err := checker.NewModuleResolverWithOptions(startDir, nativeCheckOptions(checker.BuildOptions{}))
	if err != nil {
		return false, err
	}
	if err := checker.VerifyDependencies(startDir); err != nil {
		return false, err
	}
	project := resolver.GetProjectInfo()
	root := startDir
	if project != nil && project.RootPath != "" {
		root = project.RootPath
	}

	// One set of the target's modules serves every file, so a module two
	// files import is the same module to both.
	host := native.NewHostResolverFor(nativeCheckOptions(checker.BuildOptions{}).Platform, "")
	options := checker.CheckOptions{GoResolver: host, TargetModules: native.Modules()}
	var modules []checker.Module
	var tests []discoveredTest
	var collected []checker.Diagnostic
	for _, path := range files {
		parsed, err := parseTestFile(path)
		if err != nil {
			return false, err
		}
		checked := checkTestModule(path, parsed, resolver, project, options)
		collected = append(collected, checked.Diagnostics...)
		if checked.HasErrors() {
			if err := renderTestDiagnostics(collected, root); err != nil {
				return false, err
			}
			return false, diagnostics.AlreadyReported(fmt.Errorf("type errors"))
		}
		found := collectTests(checked.Module, path, args.Filter)
		if len(found) == 0 {
			continue
		}
		modules = append(modules, checked.Module)
		tests = append(tests, found...)
	}
	if err := renderTestDiagnostics(collected, root); err != nil {
		return false, err
	}
	if len(tests) == 0 {
		fmt.Fprintln(out, "No tests found")
		return true, nil
	}

	program, err := air.LowerModulesWithTests(modules)
	if err != nil {
		return false, err
	}
	if err := air.Validate(program); err != nil {
		return false, err
	}
	functions, err := testFunctionsForDiscovered(program, tests)
	if err != nil {
		return false, err
	}
	cases := make([]native.TestCase, len(tests))
	for i, test := range tests {
		cases[i] = native.TestCase{Name: test.name, Function: functions[i]}
	}
	// Tests are built the way `ard run` builds a program.
	build := native.BuildOptions{CImports: host.CImports(), NoCollector: project != nil && project.NoCollector}
	drops, err := nativeOwnership(diagnosticsOut, program, build.NoCollector, root)
	if err != nil {
		return false, err
	}
	build.Drops = drops
	ran, err := native.RunTests(program, cases, native.TestOptions{FailFast: args.FailFast, Build: build, Stdout: os.Stdout, Stderr: os.Stderr})
	if err != nil {
		return false, err
	}

	passed := true
	outcomes := make([]testOutcome, len(ran))
	for i, result := range ran {
		outcomes[i] = testOutcome{test: tests[i], message: result.Message, duration: result.Duration}
		switch result.Status {
		case native.TestPassed:
			outcomes[i].status = testPass
		case native.TestFailed:
			outcomes[i].status = testFail
		default:
			outcomes[i].status = testPanic
		}
		if outcomes[i].status != testPass {
			passed = false
		}
	}
	reportTestResults(out, outcomes, os.Getenv(testWatchSummaryEnv) == "1")
	return passed, nil
}
