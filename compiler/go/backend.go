package gotarget

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/format"
	"go/token"
	goversion "go/version"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/akonwi/ard/compiler/air"
	"github.com/akonwi/ard/compiler/ardcache"
	"github.com/akonwi/ard/compiler/checker"
	"github.com/akonwi/ard/compiler/ctoolchain"
	"github.com/akonwi/ard/compiler/gobuild"
	"github.com/akonwi/ard/compiler/platform"
	runtimesrc "github.com/akonwi/ard/compiler/runtime"
	"github.com/akonwi/ard/compiler/toolchain"
	"golang.org/x/mod/modfile"
)

type Options struct {
	PackageName  string
	ProjectInfo  *checker.ProjectInfo
	SuppressMain bool
	IncludeTests bool
	// NoSourceMap omits //line directives from generated Go so diagnostics
	// report generated Go positions instead of Ard source positions.
	NoSourceMap bool
}

type TestCase struct {
	Name        string
	DisplayName string
	Function    air.FunctionID
}

type TestOutcome struct {
	Name        string        `json:"name"`
	DisplayName string        `json:"displayName"`
	Status      string        `json:"status"`
	Message     string        `json:"message,omitempty"`
	Duration    time.Duration `json:"durationNs"`
	// Race is set under --race when the race detector reported a race while
	// this test ran. Such a test never passes.
	Race bool `json:"race,omitempty"`
}

type StageObserver func(name string, duration time.Duration, err error)

func observeStage(observer StageObserver, name string, fn func() error) error {
	if observer == nil {
		return fn()
	}
	started := time.Now()
	err := fn()
	observer(name, time.Since(started), err)
	return err
}

type artifactPurpose string

const (
	artifactPurposeRun   artifactPurpose = "run"
	artifactPurposeBuild artifactPurpose = "build"
	artifactPurposeTest  artifactPurpose = "test"
)

func GenerateSources(program *air.Program, options Options) (map[string][]byte, error) {
	generated, err := lowerProgramWithLines(program, options)
	if err != nil {
		return nil, err
	}
	out := make(map[string][]byte, len(generated)+1)
	for name, unit := range generated {
		if unit.file == nil {
			out[name] = unit.source
			continue
		}
		source, err := renderFileWithLines(unit.file, unit.lines)
		if err != nil {
			return nil, err
		}
		out[name] = source
	}
	if len(program.EmbeddedBlobs) > 0 {
		source, err := generateEmbeddedResourceSource(program)
		if err != nil {
			return nil, err
		}
		out["internal/ardembed/embed.go"] = source
	}
	return out, nil
}

func generateEmbeddedResourceSource(program *air.Program) ([]byte, error) {
	var source strings.Builder
	source.WriteString("package ardembed\n\n")
	if len(program.EmbeddedSets) > 0 {
		source.WriteString("import (\n\t\"embed\"\n\t\"fmt\"\n\t\"io/fs\"\n\t\"unicode/utf8\"\n)\n\n")
	} else {
		source.WriteString("import _ \"embed\"\n\n")
	}
	for _, blob := range program.EmbeddedBlobs {
		if !blob.Direct {
			continue
		}
		fmt.Fprintf(&source, "//go:embed data/%s\n", blob.Digest)
		fmt.Fprintf(&source, "var blob%s string\n\n", blob.Digest)
		fmt.Fprintf(&source, "func Text%s() string { return blob%s }\n\n", blob.Digest, blob.Digest)
		fmt.Fprintf(&source, "func Bytes%s() []byte { return []byte(blob%s) }\n\n", blob.Digest, blob.Digest)
	}
	for _, set := range program.EmbeddedSets {
		fmt.Fprintf(&source, "//go:embed all:sets/%s\n", set.Digest)
		fmt.Fprintf(&source, "var raw%s embed.FS\n\n", set.Digest)
		fmt.Fprintf(&source, "var set%s fs.FS = mustSub(raw%s, \"sets/%s\")\n\n", set.Digest, set.Digest, set.Digest)
		fmt.Fprintf(&source, "func FS%s() fs.FS { return set%s }\n\n", set.Digest, set.Digest)
	}
	if len(program.EmbeddedSets) > 0 {
		source.WriteString(`func mustSub(root fs.FS, path string) fs.FS {
	value, err := fs.Sub(root, path)
	if err != nil { panic(err) }
	return value
}

func ReadFile(root fs.FS, path string) ([]byte, error) {
	data, err := fs.ReadFile(root, path)
	if err != nil { return nil, err }
	return append([]byte(nil), data...), nil
}

func ReadText(root fs.FS, path string) (string, error) {
	data, err := fs.ReadFile(root, path)
	if err != nil { return "", err }
	if !utf8.Valid(data) { return "", &fs.PathError{Op: "read_text", Path: path, Err: fs.ErrInvalid} }
	return string(data), nil
}

func Sub(root fs.FS, path string) (fs.FS, error) {
	info, err := fs.Stat(root, path)
	if err != nil { return nil, err }
	if !info.IsDir() { return nil, &fs.PathError{Op: "sub", Path: path, Err: fmt.Errorf("%w: not a directory", fs.ErrInvalid)} }
	return fs.Sub(root, path)
}

`)
	}
	formatted, err := format.Source([]byte(source.String()))
	if err != nil {
		return nil, fmt.Errorf("format embedded resource package: %w", err)
	}
	return formatted, nil
}

func RunProgram(program *air.Program, args []string, projectInfo ...*checker.ProjectInfo) error {
	return RunProgramWithOptions(program, args, RunOptions{}, projectInfo...)
}

// RunOptions controls how RunProgramWithOptions compiles the generated Go
// program before running it.
type RunOptions struct {
	// Race builds the program with Go's race detector.
	Race bool
	// NoSourceMap omits //line directives from generated Go.
	NoSourceMap bool
}

// RunProgramWithOptions is RunProgram honouring options. args has the shape
// `ard run <input> [program args...]`.
func RunProgramWithOptions(program *air.Program, args []string, options RunOptions, projectInfo ...*checker.ProjectInfo) error {
	info := optionalProjectInfo(projectInfo)
	pathHint := artifactPathHint(info, inputPathFromCLIArgs(args))
	workspace, err := artifactWorkspace(pathHint, artifactPurposeRun)
	if err != nil {
		return err
	}
	workspaceDir := workspace.root
	if err := writeProgramTo(workspace, program, Options{PackageName: "main", ProjectInfo: info, NoSourceMap: options.NoSourceMap}, nil); err != nil {
		return err
	}
	if err := workspace.prune(".bin"); err != nil {
		return err
	}
	binaryPath := runBinaryPath(workspaceDir, info)
	if err := os.MkdirAll(filepath.Dir(binaryPath), 0o755); err != nil {
		return err
	}
	if err := buildOrRestoreRunBinary(workspaceDir, binaryPath, goBuildOptionsFor(info, BuildOptions{Race: options.Race, NoSourceMap: options.NoSourceMap})); err != nil {
		return err
	}
	cmd := exec.Command(binaryPath, programArgs(args)...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Stdin = os.Stdin
	if err := cmd.Run(); err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && exitErr.ExitCode() >= 0 {
			return &ProgramExitError{Code: exitErr.ExitCode()}
		}
		return err
	}
	return nil
}

// ProgramExitError reports that a program started by RunProgramWithOptions ran
// and exited with a non-zero status. Callers pass Code on as their own exit
// status; the program has already explained the failure on its own output.
type ProgramExitError struct {
	Code int
}

func (e *ProgramExitError) Error() string {
	return fmt.Sprintf("exit status %d", e.Code)
}

func BuildProgram(program *air.Program, outputPath string, projectInfo ...*checker.ProjectInfo) (string, error) {
	return BuildProgramWithOptions(program, outputPath, BuildOptions{}, nil, projectInfo...)
}

// BuildProgramWithStageObserver is BuildProgram reporting each backend stage's
// duration to observer when it is non-nil.
func BuildProgramWithStageObserver(program *air.Program, outputPath string, observer StageObserver, projectInfo ...*checker.ProjectInfo) (string, error) {
	return BuildProgramWithOptions(program, outputPath, BuildOptions{}, observer, projectInfo...)
}

// BuildOptions controls how BuildProgramWithOptions compiles the generated Go
// program.
type BuildOptions struct {
	// Release keeps DWARF and the symbol table in the output binary so external
	// tools can symbolise it. Development builds strip both for faster linking.
	Release bool
	// Race builds with Go's race detector. It is independent of Release: race
	// reports symbolise frames from pclntab, so stripped builds keep file:line.
	Race bool
	// NoSourceMap omits //line directives from generated Go.
	NoSourceMap bool
}

// BuildProgramWithOptions is BuildProgram honouring options and reporting each
// backend stage's duration to observer when it is non-nil.
func BuildProgramWithOptions(program *air.Program, outputPath string, options BuildOptions, observer StageObserver, projectInfo ...*checker.ProjectInfo) (string, error) {
	info := optionalProjectInfo(projectInfo)
	if outputPath == "" {
		outputPath = "main"
	}
	absOutput, err := filepath.Abs(outputPath)
	if err != nil {
		return "", err
	}
	pathHint := artifactPathHint(info, outputPath)
	if err := rejectManagedBuildOutput(pathHint, absOutput); err != nil {
		return "", err
	}
	workspace, err := artifactWorkspace(pathHint, artifactPurposeBuild)
	if err != nil {
		return "", err
	}
	workspaceDir := workspace.root
	if err := writeProgramTo(workspace, program, Options{PackageName: "main", ProjectInfo: info, NoSourceMap: options.NoSourceMap}, observer); err != nil {
		return "", err
	}
	if err := workspace.prune(); err != nil {
		return "", err
	}
	opts := goBuildOptionsFor(info, options)
	opts.observer = observer
	if err := observeStage(observer, "go.compile_link", func() error {
		return buildGeneratedProgram(workspaceDir, absOutput, opts)
	}); err != nil {
		return "", err
	}
	return absOutput, nil
}

func RunTests(program *air.Program, args []string, tests []TestCase, failFast bool, projectInfo ...*checker.ProjectInfo) ([]TestOutcome, error) {
	return RunTestsWithStageObserver(program, args, tests, failFast, nil, projectInfo...)
}

func RunTestsWithStageObserver(program *air.Program, args []string, tests []TestCase, failFast bool, observer StageObserver, projectInfo ...*checker.ProjectInfo) ([]TestOutcome, error) {
	return RunTestsWithOptions(program, args, tests, TestOptions{FailFast: failFast, Observer: observer}, projectInfo...)
}

// TestOptions controls how RunTestsWithOptions builds and runs the generated
// test binary.
type TestOptions struct {
	FailFast bool
	// Race builds the test binary with Go's race detector.
	Race bool
	// NoSourceMap omits //line directives from generated Go.
	NoSourceMap bool
	// Observer, when non-nil, receives each backend stage's duration.
	Observer StageObserver
}

// ErrDataRaceDetected reports that the race detector failed the test run.
// RunTestsWithOptions returns it together with the outcomes of every test that
// ran. Outcomes with Race set show which tests the races were attributed to;
// when none is set, the race was reported outside every test.
var ErrDataRaceDetected = errors.New("data race detected")

func RunTestsWithOptions(program *air.Program, args []string, tests []TestCase, options TestOptions, projectInfo ...*checker.ProjectInfo) ([]TestOutcome, error) {
	info := optionalProjectInfo(projectInfo)
	observer := options.Observer
	pathHint := artifactPathHint(info, inputPathFromCLIArgs(args))
	var workspace *workspaceWriter
	if err := observeStage(observer, "go.prepare_workspace", func() error {
		var workspaceErr error
		workspace, workspaceErr = artifactWorkspace(pathHint, artifactPurposeTest)
		return workspaceErr
	}); err != nil {
		return nil, err
	}
	workspaceDir := workspace.root
	if err := writeProgramTo(workspace, program, Options{PackageName: "main", ProjectInfo: info, SuppressMain: true, IncludeTests: true, NoSourceMap: options.NoSourceMap}, observer); err != nil {
		return nil, err
	}
	if err := observeStage(observer, "go.render_write_test_runner", func() error {
		if err := workspace.writeFile("ard_tests.go", []byte(renderTestRunner(program, tests, options, info))); err != nil {
			return err
		}
		return workspace.prune("ard-tests", "test-results.json")
	}); err != nil {
		return nil, err
	}
	binaryPath := filepath.Join(workspaceDir, "ard-tests")
	opts := goBuildOptionsFor(info, BuildOptions{Race: options.Race, NoSourceMap: options.NoSourceMap})
	opts.observer = observer
	if err := observeStage(observer, "go.compile_link", func() error {
		return buildGeneratedProgram(workspaceDir, binaryPath, opts)
	}); err != nil {
		return nil, err
	}
	resultPath := filepath.Join(workspaceDir, "test-results.json")
	if err := os.Remove(resultPath); err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	cmd := exec.Command(binaryPath, programArgs(args)...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Stdin = os.Stdin
	cmd.Env = append(os.Environ(), "ARD_TEST_RESULTS="+resultPath)
	runErr := observeStage(observer, "test.execute", cmd.Run)
	// The runner writes its results as the last step of main. A race build that
	// still exits non-zero after that has been failed by the race detector
	// (status 66 unless GORACE sets exitcode), so the outcomes stay meaningful.
	var exitErr *exec.ExitError
	raceExit := options.Race && errors.As(runErr, &exitErr) && fileExists(resultPath)
	if runErr != nil && !raceExit {
		return nil, runErr
	}
	var outcomes []TestOutcome
	if err := observeStage(observer, "test.read_decode_results", func() error {
		data, err := os.ReadFile(resultPath)
		if err != nil {
			return err
		}
		return json.Unmarshal(data, &outcomes)
	}); err != nil {
		if raceExit {
			return nil, runErr
		}
		return nil, err
	}
	if raceExit {
		return outcomes, ErrDataRaceDetected
	}
	return outcomes, nil
}

func rejectManagedBuildOutput(pathHint string, outputPath string) error {
	rootDir, err := artifactRootDir(pathHint)
	if err != nil {
		return err
	}
	ardOutRoot := filepath.Join(rootDir, "ard-out")
	managedPaths := []string{
		filepath.Join(ardOutRoot, "go"),
		filepath.Join(ardOutRoot, ".go-module-cache"),
	}
	resolvedOutput, err := resolveExistingPathAncestors(outputPath)
	if err != nil {
		return err
	}
	for _, managedPath := range managedPaths {
		resolvedManagedPath, err := resolveExistingPathAncestors(managedPath)
		if err != nil {
			return err
		}
		if pathWithin(resolvedOutput, resolvedManagedPath) {
			return fmt.Errorf("build output %q is inside backend-managed path %q", outputPath, managedPath)
		}
	}
	return nil
}

func resolveExistingPathAncestors(path string) (string, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	current := filepath.Clean(absolute)
	missing := []string{}
	for {
		resolved, err := filepath.EvalSymlinks(current)
		if err == nil {
			for i := len(missing) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, missing[i])
			}
			return filepath.Clean(resolved), nil
		}
		if !os.IsNotExist(err) {
			return "", err
		}
		parent := filepath.Dir(current)
		if parent == current {
			return "", err
		}
		missing = append(missing, filepath.Base(current))
		current = parent
	}
}

func pathWithin(path string, root string) bool {
	relative, err := filepath.Rel(root, path)
	if err != nil {
		return false
	}
	return relative == "." || relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator))
}

func writeImportSpec(b *strings.Builder, alias string, defaultAlias string, importPath string) {
	if alias == "" {
		alias = defaultAlias
	}
	if alias == defaultAlias {
		fmt.Fprintf(b, "\t%q\n", importPath)
		return
	}
	fmt.Fprintf(b, "\t%s %q\n", alias, importPath)
}

type testRunnerImports struct {
	std     map[string]string
	modules map[air.ModuleID]string
}

// testRunnerImportAliases picks import aliases for the test runner. race adds
// the runtime import and the local the race check uses; both are reserved only
// then so runners built without --race are unchanged.
func testRunnerImportAliases(program *air.Program, tests []TestCase, race bool) testRunnerImports {
	imports := testRunnerImports{std: map[string]string{}, modules: map[air.ModuleID]string{}}
	// The runner is a synthetic package main. Ard declarations live in imported
	// module packages, so they cannot collide with imports here. Reserve only the
	// runner's own declarations and locals plus the predeclared identifiers its
	// generated code uses; a package alias matching one of these would shadow or
	// be shadowed at its use site.
	used := map[string]bool{
		"append":         true,
		"ardRunTest":     true,
		"ardTestOutcome": true,
		"data":           true,
		"displayName":    true,
		"err":            true,
		"error":          true,
		"fn":             true,
		"len":            true,
		"main":           true,
		"name":           true,
		"nil":            true,
		"out":            true,
		"outcomes":       true,
		"path":           true,
		"recover":        true,
		"recovered":      true,
		"started":        true,
		"string":         true,
	}
	stdImports := []string{"json", "fmt", "os", "time"}
	if race {
		used["racesBefore"] = true
		stdImports = append(stdImports, "runtime")
	}
	for _, base := range stdImports {
		alias := base
		for i := 1; used[alias]; i++ {
			alias = fmt.Sprintf("%s_%d", base, i)
		}
		imports.std[base] = alias
		used[alias] = true
	}
	if program == nil {
		return imports
	}
	for _, test := range tests {
		if test.Function < 0 || int(test.Function) >= len(program.Functions) {
			continue
		}
		// Every module is its own package now, so the test runner (the sole
		// `package main`) imports and qualifies all test functions (ADR 0031).
		moduleID := program.Functions[test.Function].Module
		if _, ok := imports.modules[moduleID]; ok {
			continue
		}
		base := modulePackageName(program, moduleID)
		alias := base
		for i := 1; used[alias]; i++ {
			alias = fmt.Sprintf("%s_%d", base, i)
		}
		imports.modules[moduleID] = alias
		used[alias] = true
	}
	return imports
}

func renderTestRunner(program *air.Program, tests []TestCase, options TestOptions, projectInfo *checker.ProjectInfo) string {
	failFast := options.FailFast
	imports := testRunnerImportAliases(program, tests, options.Race)
	aliases := imports.std
	var b strings.Builder
	b.WriteString("package main\n\n")
	b.WriteString("import (\n")
	writeImportSpec(&b, aliases["json"], "json", "encoding/json")
	writeImportSpec(&b, aliases["fmt"], "fmt", "fmt")
	writeImportSpec(&b, aliases["os"], "os", "os")
	writeImportSpec(&b, aliases["time"], "time", "time")
	if options.Race {
		writeImportSpec(&b, aliases["runtime"], "runtime", "runtime")
	}
	moduleIDs := make([]int, 0, len(imports.modules))
	for moduleID := range imports.modules {
		moduleIDs = append(moduleIDs, int(moduleID))
	}
	sort.Ints(moduleIDs)
	for _, moduleID := range moduleIDs {
		id := air.ModuleID(moduleID)
		projectName := ""
		if projectInfo != nil {
			projectName = projectInfo.ProjectName
		}
		writeImportSpec(&b, imports.modules[id], modulePackageName(program, id), moduleImportPathForProject(program, id, generatedModulePath(projectInfo), projectName))
	}
	// Modules that export to C or have #init functions run their Go init
	// functions though no test calls into them (ADRs 0092, 0093).
	blank := map[air.ModuleID]bool{}
	for _, fn := range program.Functions {
		if (fn.Export != nil || fn.Init) && !blank[fn.Module] {
			if _, imported := imports.modules[fn.Module]; !imported {
				blank[fn.Module] = true
			}
		}
	}
	blankIDs := make([]int, 0, len(blank))
	for id := range blank {
		blankIDs = append(blankIDs, int(id))
	}
	sort.Ints(blankIDs)
	for _, moduleID := range blankIDs {
		projectName := ""
		if projectInfo != nil {
			projectName = projectInfo.ProjectName
		}
		fmt.Fprintf(&b, "\t_ %q\n", moduleImportPathForProject(program, air.ModuleID(moduleID), generatedModulePath(projectInfo), projectName))
	}
	b.WriteString(")\n\n")
	b.WriteString("type ardTestOutcome struct {\n")
	b.WriteString("\tName string `json:\"name\"`\n")
	b.WriteString("\tDisplayName string `json:\"displayName\"`\n")
	b.WriteString("\tStatus string `json:\"status\"`\n")
	b.WriteString("\tMessage string `json:\"message,omitempty\"`\n")
	fmt.Fprintf(&b, "\tDuration %s.Duration `json:\"durationNs\"`\n", aliases["time"])
	if options.Race {
		b.WriteString("\tRace bool `json:\"race,omitempty\"`\n")
	}
	b.WriteString("}\n\n")
	b.WriteString("func ardRunTest(name string, displayName string, fn func() error) (out ardTestOutcome) {\n")
	b.WriteString("\tout = ardTestOutcome{Name: name, DisplayName: displayName, Status: \"panic\"}\n")
	if options.Race {
		// runtime.RaceErrors is the race detector's public report count, the
		// signal Go's testing package uses for the same purpose. A race counts
		// against the test running when the detector reports it, so a goroutine
		// that outlives its test can fail a later one, as in `go test -race`.
		// The check runs after recover in the same deferred call: a passing test
		// that raced fails, and a failure or panic keeps its status and message
		// with the race noted.
		fmt.Fprintf(&b, "\tracesBefore := %s.RaceErrors()\n", aliases["runtime"])
	}
	fmt.Fprintf(&b, "\tstarted := %s.Now()\n", aliases["time"])
	b.WriteString("\tdefer func() {\n")
	fmt.Fprintf(&b, "\t\tout.Duration = %s.Since(started)\n", aliases["time"])
	fmt.Fprintf(&b, "\t\tif recovered := recover(); recovered != nil { out.Status = \"panic\"; out.Message = %s.Sprint(recovered) }\n", aliases["fmt"])
	if options.Race {
		fmt.Fprintf(&b, "\t\tif %s.RaceErrors() > racesBefore {\n", aliases["runtime"])
		b.WriteString("\t\t\tout.Race = true\n")
		b.WriteString("\t\t\tif out.Status == \"pass\" { out.Status = \"fail\"; out.Message = \"data race detected\" } else { out.Message += \" (data race detected)\" }\n")
		b.WriteString("\t\t}\n")
	}
	b.WriteString("\t}()\n")
	b.WriteString("\terr := fn()\n")
	b.WriteString("\tif err == nil { out.Status = \"pass\"; out.Message = \"\" } else { out.Status = \"fail\"; out.Message = err.Error() }\n")
	b.WriteString("\treturn out\n")
	b.WriteString("}\n\n")
	b.WriteString("func main() {\n")
	b.WriteString("\toutcomes := []ardTestOutcome{}\n")
	for _, test := range tests {
		if test.Function < 0 || int(test.Function) >= len(program.Functions) {
			continue
		}
		fn := program.Functions[test.Function]
		fnName := functionName(program, fn)
		if alias := imports.modules[fn.Module]; alias != "" {
			fnName = alias + "." + fnName
		}
		fmt.Fprintf(&b, "\toutcomes = append(outcomes, ardRunTest(%s, %s, %s))\n", strconv.Quote(test.Name), strconv.Quote(test.DisplayName), fnName)
		if failFast {
			b.WriteString("\tif outcomes[len(outcomes)-1].Status != \"pass\" { goto done }\n")
		}
	}
	if failFast {
		b.WriteString("done:\n")
	}
	fmt.Fprintf(&b, "\tdata, err := %s.Marshal(outcomes)\n", aliases["json"])
	fmt.Fprintf(&b, "\tif err != nil { %s.Fprintln(%s.Stderr, err); %s.Exit(1) }\n", aliases["fmt"], aliases["os"], aliases["os"])
	fmt.Fprintf(&b, "\tif path := %s.Getenv(\"ARD_TEST_RESULTS\"); path != \"\" {\n", aliases["os"])
	fmt.Fprintf(&b, "\t\tif err := %s.WriteFile(path, data, 0o644); err != nil { %s.Fprintln(%s.Stderr, err); %s.Exit(1) }\n", aliases["os"], aliases["fmt"], aliases["os"], aliases["os"])
	b.WriteString("\t\treturn\n")
	b.WriteString("\t}\n")
	fmt.Fprintf(&b, "\t_, _ = %s.Stdout.Write(data)\n", aliases["os"])
	b.WriteString("}\n")
	return b.String()
}

func writeProgram(dir string, program *air.Program, options Options) error {
	return writeProgramTo(newWorkspaceWriter(dir), program, options, nil)
}

func writeProgramWithStageObserver(dir string, program *air.Program, options Options, observer StageObserver) error {
	return writeProgramTo(newWorkspaceWriter(dir), program, options, observer)
}

func writeProgramTo(w *workspaceWriter, program *air.Program, options Options, observer StageObserver) error {
	dir := w.root
	var sources map[string][]byte
	if err := observeStage(observer, "go.validate_lower_render", func() error {
		var generateErr error
		sources, generateErr = GenerateSources(program, options)
		return generateErr
	}); err != nil {
		return err
	}
	if err := observeStage(observer, "go.write_sources", func() error {
		for name, source := range sources {
			if err := w.writeFile(filepath.ToSlash(name), source); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return err
	}
	if err := observeStage(observer, "go.write_embedded_resources", func() error {
		return writeEmbeddedResources(w, program)
	}); err != nil {
		return err
	}
	if err := observeStage(observer, "go.copy_ffi", func() error {
		return copyProjectFFIDir(w, options.ProjectInfo)
	}); err != nil {
		return err
	}
	if err := observeStage(observer, "go.write_runtime", func() error {
		return writeGeneratedRuntimePackage(w)
	}); err != nil {
		return err
	}
	if err := observeStage(observer, "go.write_module", func() error {
		goMod, err := generatedGoMod(dir, program, options.ProjectInfo)
		if err != nil {
			return err
		}
		if err := w.writeFile("go.mod", []byte(goMod)); err != nil {
			return err
		}
		return mergeGoSum(w, program, options.ProjectInfo)
	}); err != nil {
		return err
	}
	return nil
}

func generatedGoMod(dir string, program *air.Program, projectInfo *checker.ProjectInfo) (string, error) {
	goMod, err := generatedGoModBase(projectInfo)
	if err != nil {
		return "", err
	}
	dependencies := sortedDependencyGoModPackages(program, projectInfo)
	goMod, err = dropSelectedDependencyReplaces(goMod, dependencies)
	if err != nil {
		return "", err
	}
	requireSeen := requireKeys(goMod)
	requires := make([]string, 0)
	addDependencyGoModRequirements(&requires, requireSeen, program, projectInfo)
	sort.Strings(requires)
	goMod += formatRequireBlock(requires)

	replaceSeen := replaceKeys(goMod)
	replaces := make([]string, 0)
	addDependencyGoModRootReplaces(&replaces, replaceSeen, program, projectInfo)
	addDependencyGoModReplaces(&replaces, replaceSeen, program, projectInfo)
	sort.Strings(replaces)
	goMod += formatReplaceBlock(replaces)
	return goMod, nil
}

func dropSelectedDependencyReplaces(goMod string, dependencies []dependencyGoModPackage) (string, error) {
	if len(dependencies) == 0 {
		return goMod, nil
	}
	file, err := modfile.Parse("go.mod", []byte(goMod), nil)
	if err != nil {
		return "", err
	}
	selected := make(map[string]bool, len(dependencies))
	for _, dependency := range dependencies {
		selected[dependency.modulePath] = true
	}
	changed := false
	for _, replace := range append([]*modfile.Replace(nil), file.Replace...) {
		if !selected[replace.Old.Path] {
			continue
		}
		if err := file.DropReplace(replace.Old.Path, replace.Old.Version); err != nil {
			return "", err
		}
		changed = true
	}
	if !changed {
		return goMod, nil
	}
	file.Cleanup()
	formatted, err := file.Format()
	if err != nil {
		return "", err
	}
	return string(formatted), nil
}

// addDependencyGoModRootReplaces redirects each dependency's Go module to the
// root backing its Ard source: a locked checkout for Git dependencies (#353)
// or the declared source root for path dependencies (#437). This mirrors the
// checker's resolution, keeping type-checking and the build in agreement.
func addDependencyGoModRootReplaces(out *[]string, seen map[string]bool, program *air.Program, projectInfo *checker.ProjectInfo) {
	for _, dependency := range sortedDependencyGoModPackages(program, projectInfo) {
		abs, err := filepath.Abs(dependency.root)
		if err != nil {
			continue
		}
		addGoModReplace(out, seen, fmt.Sprintf("%s => %s", dependency.modulePath, modfile.AutoQuote(abs)))
	}
}

func generatedModulePath(projectInfo *checker.ProjectInfo) string {
	if module := projectGoModuleName(projectInfo); module != "" {
		return module
	}
	preferred := "generated"
	if projectInfo != nil && strings.TrimSpace(projectInfo.ProjectName) != "" {
		preferred = projectInfo.ProjectName
	}
	dependencyPaths := generatedDependencyModulePaths(projectInfo)
	conflicts := func(candidate string) bool {
		for modulePath := range dependencyPaths {
			if checker.GoModulePathsOverlap(candidate, modulePath) {
				return true
			}
		}
		return false
	}
	if !conflicts(preferred) {
		return preferred
	}
	for suffix := 0; ; suffix++ {
		root := "ard-generated"
		if suffix > 0 {
			root += fmt.Sprintf("-%d", suffix)
		}
		candidate := root + ".invalid/project"
		if !conflicts(candidate) {
			return candidate
		}
	}
}

func generatedDependencyModulePaths(projectInfo *checker.ProjectInfo) map[string]bool {
	roots := checker.DependencyGoModuleRoots(projectInfo)
	paths := make(map[string]bool, len(roots))
	for modulePath, root := range roots {
		paths[modulePath] = true
		data, err := os.ReadFile(filepath.Join(root, "go.mod"))
		if err != nil {
			continue
		}
		file, err := modfile.Parse("go.mod", data, nil)
		if err != nil {
			continue
		}
		for _, require := range file.Require {
			paths[require.Mod.Path] = true
		}
	}
	return paths
}

func generatedGoModBase(projectInfo *checker.ProjectInfo) (string, error) {
	if projectInfo != nil && strings.TrimSpace(projectInfo.RootPath) != "" {
		goModPath := filepath.Join(projectInfo.RootPath, "go.mod")
		data, err := os.ReadFile(goModPath)
		if err == nil {
			rewritten, err := rewriteRelativeReplaces(data, projectInfo.RootPath)
			if err != nil {
				return "", err
			}
			return string(rewritten), nil
		}
		if !os.IsNotExist(err) {
			return "", err
		}
	}
	return fmt.Sprintf("module %s\n\ngo 1.27.0\n", generatedModulePath(projectInfo)), nil
}

func rewriteRelativeReplaces(data []byte, projectRoot string) ([]byte, error) {
	file, err := modfile.Parse("go.mod", data, nil)
	if err != nil {
		return nil, err
	}
	if file.Go == nil || goversion.Compare("go"+file.Go.Version, "go1.27.0") < 0 {
		if err := file.AddGoStmt("1.27.0"); err != nil {
			return nil, err
		}
	}
	if file.Toolchain != nil && file.Toolchain.Name != "default" && goversion.Compare(file.Toolchain.Name, "go1.27.0") < 0 {
		if err := file.AddToolchainStmt("go1.27.0"); err != nil {
			return nil, err
		}
	}
	type replacementRewrite struct {
		oldPath    string
		oldVersion string
		newPath    string
	}
	rewrites := []replacementRewrite{}
	for _, replace := range file.Replace {
		if replace.New.Version != "" || !modfile.IsDirectoryPath(replace.New.Path) || filepath.IsAbs(filepath.FromSlash(replace.New.Path)) {
			continue
		}
		abs, err := checker.ResolveLocalGoModulePath(projectRoot, replace.New.Path)
		if err != nil {
			return nil, err
		}
		rewrites = append(rewrites, replacementRewrite{oldPath: replace.Old.Path, oldVersion: replace.Old.Version, newPath: abs})
	}
	for _, rewrite := range rewrites {
		if err := file.DropReplace(rewrite.oldPath, rewrite.oldVersion); err != nil {
			return nil, err
		}
		if err := file.AddReplace(rewrite.oldPath, rewrite.oldVersion, rewrite.newPath, ""); err != nil {
			return nil, err
		}
	}
	return file.Format()
}

func addDependencyGoModRequirements(out *[]string, seen map[string]bool, program *air.Program, projectInfo *checker.ProjectInfo) {
	dependencies := sortedDependencyGoModPackages(program, projectInfo)
	for _, dependency := range dependencies {
		addGoModRequirementsFromFile(out, seen, filepath.Join(dependency.root, "go.mod"))
	}
	for _, dependency := range dependencies {
		if !seen[dependency.modulePath] {
			seen[dependency.modulePath] = true
			*out = append(*out, dependency.modulePath+" "+checker.DependencyGoModuleVersion(dependency.modulePath))
		}
	}
}

func addProjectGoModRequirements(out *[]string, seen map[string]bool, projectInfo *checker.ProjectInfo) {
	if projectInfo == nil || strings.TrimSpace(projectInfo.RootPath) == "" {
		return
	}
	addGoModRequirementsFromFile(out, seen, filepath.Join(projectInfo.RootPath, "go.mod"))
}

func addGoModRequirementsFromFile(out *[]string, seen map[string]bool, path string) {
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	addGoModRequirements(out, seen, string(data))
}

func addGoModRequirements(out *[]string, seen map[string]bool, goMod string) {
	for _, req := range extractRequireLines(goMod) {
		key := requirementKey(req)
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		*out = append(*out, req)
	}
}

func requireKeys(goMod string) map[string]bool {
	seen := map[string]bool{}
	for _, req := range extractRequireLines(goMod) {
		if key := requirementKey(req); key != "" {
			seen[key] = true
		}
	}
	return seen
}

func requirementKey(req string) string {
	fields := strings.Fields(req)
	if len(fields) == 0 {
		return ""
	}
	return fields[0]
}

func formatRequireBlock(requires []string) string {
	if len(requires) == 0 {
		return ""
	}
	var out strings.Builder
	out.WriteString("\nrequire (\n")
	for _, req := range requires {
		out.WriteString("\t" + req + "\n")
	}
	out.WriteString(")\n")
	return out.String()
}

func extractRequireLines(goMod string) []string {
	lines := []string{}
	inBlock := false
	for _, line := range strings.Split(goMod, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "//") {
			continue
		}
		if inBlock {
			if trimmed == ")" {
				inBlock = false
				continue
			}
			lines = append(lines, trimmed)
			continue
		}
		if trimmed == "require (" {
			inBlock = true
			continue
		}
		if strings.HasPrefix(trimmed, "require ") {
			lines = append(lines, strings.TrimSpace(strings.TrimPrefix(trimmed, "require ")))
		}
	}
	return lines
}

// projectGoModuleName returns the module path declared in the project's go.mod,
// or "" if the project has no Go module. This is the module that owns the
func projectGoModuleName(projectInfo *checker.ProjectInfo) string {
	if projectInfo == nil || strings.TrimSpace(projectInfo.RootPath) == "" {
		return ""
	}
	data, err := os.ReadFile(filepath.Join(projectInfo.RootPath, "go.mod"))
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if rest, ok := strings.CutPrefix(line, "module "); ok {
			return strings.TrimSpace(rest)
		}
	}
	return ""
}

func addDependencyGoModReplaces(out *[]string, seen map[string]bool, program *air.Program, projectInfo *checker.ProjectInfo) {
	dependencies := sortedDependencyGoModPackages(program, projectInfo)
	selected := make(map[string]bool, len(dependencies))
	for _, dependency := range dependencies {
		selected[dependency.modulePath] = true
	}
	wildcardReplaced := map[string]bool{}
	for key := range seen {
		if fields := strings.Fields(key); len(fields) == 1 {
			wildcardReplaced[fields[0]] = true
		}
	}
	for _, dependency := range dependencies {
		data, err := os.ReadFile(filepath.Join(dependency.root, "go.mod"))
		if err != nil {
			continue
		}
		file, err := modfile.Parse("go.mod", data, nil)
		if err != nil {
			continue
		}
		sourceWildcards := map[string]bool{}
		for _, replace := range file.Replace {
			if selected[replace.Old.Path] || wildcardReplaced[replace.Old.Path] {
				continue
			}
			normalized, err := formatDependencyGoModReplace(replace, dependency.root)
			if err != nil {
				continue
			}
			addGoModReplace(out, seen, normalized)
			if replace.Old.Version == "" {
				sourceWildcards[replace.Old.Path] = true
			}
		}
		for modulePath := range sourceWildcards {
			wildcardReplaced[modulePath] = true
		}
	}
}

func formatDependencyGoModReplace(replace *modfile.Replace, baseDir string) (string, error) {
	newPath := replace.New.Path
	if replace.New.Version == "" && modfile.IsDirectoryPath(newPath) {
		var err error
		newPath, err = checker.ResolveLocalGoModulePath(baseDir, newPath)
		if err != nil {
			return "", err
		}
	}
	oldSide := modfile.AutoQuote(replace.Old.Path)
	if replace.Old.Version != "" {
		oldSide += " " + replace.Old.Version
	}
	newSide := modfile.AutoQuote(newPath)
	if replace.New.Version != "" {
		newSide += " " + replace.New.Version
	}
	return oldSide + " => " + newSide, nil
}

func addGoModReplace(out *[]string, seen map[string]bool, replace string) {
	key := replaceKey(replace)
	if key == "" || seen[key] {
		return
	}
	seen[key] = true
	*out = append(*out, replace)
}

func replaceKeys(goMod string) map[string]bool {
	seen := map[string]bool{}
	for _, replace := range extractReplaceLines(goMod) {
		if key := replaceKey(replace); key != "" {
			seen[key] = true
		}
	}
	return seen
}

func extractReplaceLines(goMod string) []string {
	lines := []string{}
	inBlock := false
	for _, line := range strings.Split(goMod, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "//") {
			continue
		}
		if inBlock {
			if trimmed == ")" {
				inBlock = false
				continue
			}
			lines = append(lines, trimmed)
			continue
		}
		if trimmed == "replace (" {
			inBlock = true
			continue
		}
		if strings.HasPrefix(trimmed, "replace ") {
			lines = append(lines, strings.TrimSpace(strings.TrimPrefix(trimmed, "replace ")))
		}
	}
	return lines
}

func replaceKey(replace string) string {
	parts := strings.SplitN(replace, "=>", 2)
	if len(parts) != 2 {
		return ""
	}
	return strings.TrimSpace(parts[0])
}

func formatReplaceBlock(replaces []string) string {
	if len(replaces) == 0 {
		return ""
	}
	var out strings.Builder
	out.WriteString("\nreplace (\n")
	for _, replace := range replaces {
		out.WriteString("\t" + replace + "\n")
	}
	out.WriteString(")\n")
	return out.String()
}

// mergeGoSum retains checksums verified in prior generated builds and supplied
// by the consumer module. Dependency go.sum files are not main-module trust
// roots; missing checksums are verified by Go in the generated module.
func mergeGoSum(w *workspaceWriter, program *air.Program, projectInfo *checker.ProjectInfo) error {
	goSumPath := w.path("go.sum")
	lines := make([]string, 0)
	seen := map[string]bool{}
	addGoSumLines(&lines, seen, goSumPath)
	if projectInfo != nil && strings.TrimSpace(projectInfo.RootPath) != "" {
		addGoSumLines(&lines, seen, filepath.Join(projectInfo.RootPath, "go.sum"))
	}
	if len(lines) == 0 {
		return nil
	}
	sort.Strings(lines)
	return w.writeFile("go.sum", []byte(strings.Join(lines, "\n")+"\n"))
}

func addGoSumLines(out *[]string, seen map[string]bool, path string) {
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	for _, line := range strings.Split(string(data), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || seen[trimmed] {
			continue
		}
		seen[trimmed] = true
		*out = append(*out, trimmed)
	}
}

func optionalProjectInfo(projectInfo []*checker.ProjectInfo) *checker.ProjectInfo {
	if len(projectInfo) == 0 {
		return nil
	}
	return projectInfo[0]
}

func dependencyRootPath(dep checker.DependencyInfo) string {
	if dep.RootPath != "" {
		return dep.RootPath
	}
	return dep.SourcePath
}

func runBinaryPath(workspaceDir string, projectInfo *checker.ProjectInfo) string {
	return filepath.Join(workspaceDir, ".bin", runBinaryName(projectInfo))
}

func runBinaryName(projectInfo *checker.ProjectInfo) string {
	const fallback = "ard-program"
	if projectInfo == nil {
		return fallback
	}
	name := sanitizeRunBinaryName(projectInfo.ProjectName)
	if name == "" {
		return fallback
	}
	if isWindowsReservedFileName(name) {
		return "ard-" + name
	}
	return name
}

func sanitizeRunBinaryName(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	var out strings.Builder
	hasNameChar := false
	for _, r := range raw {
		if r < 32 || r == 127 || strings.ContainsRune(`<>:"/\\|?*`, r) {
			out.WriteByte('_')
			continue
		}
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			hasNameChar = true
		}
		out.WriteRune(r)
	}
	name := strings.Trim(out.String(), " .")
	if !hasNameChar || name == "" {
		return ""
	}
	return name
}

func isWindowsReservedFileName(name string) bool {
	base := strings.TrimRight(name, " .")
	if i := strings.IndexByte(base, '.'); i >= 0 {
		base = base[:i]
	}
	base = strings.ToUpper(base)
	switch base {
	case "CON", "PRN", "AUX", "NUL", "CONIN$", "CONOUT$":
		return true
	}
	if len(base) == 4 && (strings.HasPrefix(base, "COM") || strings.HasPrefix(base, "LPT")) && base[3] >= '1' && base[3] <= '9' {
		return true
	}
	return false
}

func inputPathFromCLIArgs(args []string) string {
	if len(args) >= 3 && strings.TrimSpace(args[2]) != "" {
		return args[2]
	}
	return "."
}

func artifactPathHint(projectInfo *checker.ProjectInfo, fallback string) string {
	if projectInfo != nil && strings.TrimSpace(projectInfo.RootPath) != "" {
		return projectInfo.RootPath
	}
	return fallback
}

// artifactWorkspace returns a writer for the workspace of purpose, which is
// written in place: files an earlier build wrote stay until prune removes
// those this build did not write (ADR 0090).
func artifactWorkspace(pathHint string, purpose artifactPurpose) (*workspaceWriter, error) {
	rootDir, err := artifactRootDir(pathHint)
	if err != nil {
		return nil, err
	}
	ardOutRoot := filepath.Join(rootDir, "ard-out")
	artifactRoot := filepath.Join(ardOutRoot, "go")
	moduleCacheRoot := filepath.Join(ardOutRoot, ".go-module-cache")
	workspace := filepath.Join(artifactRoot, string(purpose))
	if err := cacheArtifactGoModuleFiles(artifactRoot, moduleCacheRoot); err != nil {
		return nil, err
	}
	preserved, err := readGoModuleFiles(workspace)
	if err != nil {
		return nil, err
	}
	cached, err := readGoModuleFiles(filepath.Join(moduleCacheRoot, string(purpose)))
	if err != nil {
		return nil, err
	}
	preserved.fillMissing(cached)
	// Only the workspace for this purpose is kept; the others' go.mod and
	// go.sum were saved above.
	entries, err := os.ReadDir(artifactRoot)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	for _, entry := range entries {
		if entry.Name() != string(purpose) {
			if err := os.RemoveAll(filepath.Join(artifactRoot, entry.Name())); err != nil {
				return nil, err
			}
		}
	}
	if err := os.MkdirAll(workspace, 0o755); err != nil {
		return nil, err
	}
	w := newTrackingWorkspaceWriter(workspace)
	if err := preserved.writeTo(w); err != nil {
		return nil, err
	}
	return w, nil
}

func cacheArtifactGoModuleFiles(artifactRoot string, cacheRoot string) error {
	for _, purpose := range []artifactPurpose{artifactPurposeRun, artifactPurposeBuild, artifactPurposeTest} {
		files, err := readGoModuleFiles(filepath.Join(artifactRoot, string(purpose)))
		if err != nil {
			return err
		}
		if files.goMod == nil && files.goSum == nil {
			continue
		}
		cacheDir := filepath.Join(cacheRoot, string(purpose))
		if err := os.MkdirAll(cacheDir, 0o755); err != nil {
			return err
		}
		if err := files.write(cacheDir); err != nil {
			return err
		}
	}
	return nil
}

type goModuleFiles struct {
	goMod []byte
	goSum []byte
}

func (files *goModuleFiles) fillMissing(cached goModuleFiles) {
	if files.goMod == nil {
		files.goMod = cached.goMod
	}
	if files.goSum == nil {
		files.goSum = cached.goSum
	}
}

func readGoModuleFiles(dir string) (goModuleFiles, error) {
	var files goModuleFiles
	var err error
	files.goMod, err = readOptionalFile(filepath.Join(dir, "go.mod"))
	if err != nil {
		return files, err
	}
	files.goSum, err = readOptionalFile(filepath.Join(dir, "go.sum"))
	if err != nil {
		return files, err
	}
	return files, nil
}

func readOptionalFile(path string) ([]byte, error) {
	data, err := os.ReadFile(path)
	if err == nil {
		return data, nil
	}
	if os.IsNotExist(err) {
		return nil, nil
	}
	return nil, err
}

// writeTo writes the files that are present.
func (files goModuleFiles) writeTo(w *workspaceWriter) error {
	if files.goMod != nil {
		if err := w.writeFile("go.mod", files.goMod); err != nil {
			return err
		}
	}
	if files.goSum != nil {
		if err := w.writeFile("go.sum", files.goSum); err != nil {
			return err
		}
	}
	return nil
}

func (files goModuleFiles) write(dir string) error {
	if files.goMod != nil {
		if err := os.WriteFile(filepath.Join(dir, "go.mod"), files.goMod, 0o644); err != nil {
			return err
		}
	}
	if files.goSum != nil {
		if err := os.WriteFile(filepath.Join(dir, "go.sum"), files.goSum, 0o644); err != nil {
			return err
		}
	}
	return nil
}

func artifactRootDir(pathHint string) (string, error) {
	if strings.TrimSpace(pathHint) == "" {
		return os.Getwd()
	}
	pathHint = filepath.Clean(pathHint)
	absPath, err := filepath.Abs(pathHint)
	if err != nil {
		return "", err
	}
	candidate := absPath
	if info, statErr := os.Stat(absPath); statErr == nil && !info.IsDir() {
		candidate = filepath.Dir(absPath)
	} else if statErr != nil {
		candidate = filepath.Dir(absPath)
	}
	if project, err := checker.FindProjectRoot(candidate); err == nil && strings.TrimSpace(project.RootPath) != "" {
		return project.RootPath, nil
	}
	return candidate, nil
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func dependencyGoModPackages(program *air.Program, projectInfo *checker.ProjectInfo) map[string]string {
	return checker.DependencyGoModuleRoots(projectInfo)
}

type dependencyGoModPackage struct {
	modulePath string
	root       string
}

func sortedDependencyGoModPackages(program *air.Program, projectInfo *checker.ProjectInfo) []dependencyGoModPackage {
	packages := dependencyGoModPackages(program, projectInfo)
	ordered := make([]dependencyGoModPackage, 0, len(packages))
	for modulePath, root := range packages {
		ordered = append(ordered, dependencyGoModPackage{modulePath: modulePath, root: root})
	}
	sort.Slice(ordered, func(i, j int) bool {
		if ordered[i].modulePath == ordered[j].modulePath {
			return ordered[i].root < ordered[j].root
		}
		return ordered[i].modulePath < ordered[j].modulePath
	})
	return ordered
}

func dependencyAliasForModulePath(modulePath string, projectInfo *checker.ProjectInfo) (string, bool) {
	key, _, ok := dependencyPackageForModulePath(modulePath, projectInfo)
	return key, ok
}

func dependencyPackageForModulePath(modulePath string, projectInfo *checker.ProjectInfo) (string, string, bool) {
	if projectInfo == nil || modulePath == "" {
		return "", "", false
	}
	first := strings.Split(modulePath, "/")[0]
	dependencyAliases := make([]string, 0, len(projectInfo.Dependencies))
	for alias := range projectInfo.Dependencies {
		dependencyAliases = append(dependencyAliases, alias)
	}
	sort.Strings(dependencyAliases)
	for _, alias := range dependencyAliases {
		dep := projectInfo.Dependencies[alias]
		packageID := dep.PackageID
		if packageID == "" {
			packageID = dep.Alias
		}
		key := checker.PackageModulePrefix(packageID)
		if first == key || first == dep.Alias {
			return key, dependencyRootPath(dep), true
		}
	}
	packageIDs := make([]string, 0, len(projectInfo.Packages))
	for packageID := range projectInfo.Packages {
		packageIDs = append(packageIDs, packageID)
	}
	sort.Strings(packageIDs)
	for _, packageID := range packageIDs {
		if packageID == projectInfo.RootPackageID || packageID == "" {
			continue
		}
		key := checker.PackageModulePrefix(packageID)
		if first == key {
			return key, projectInfo.Packages[packageID].RootPath, true
		}
	}
	return "", "", false
}

func writeEmbeddedResources(w *workspaceWriter, program *air.Program) error {
	if program == nil {
		return nil
	}
	for _, blob := range program.EmbeddedBlobs {
		if !blob.Direct {
			continue
		}
		if err := w.writeFile("internal/ardembed/data/"+blob.Digest, blob.Data); err != nil {
			return fmt.Errorf("write embedded resource %s: %w", blob.Digest, err)
		}
	}
	for _, set := range program.EmbeddedSets {
		setRoot := filepath.Join(w.root, "internal", "ardembed", "sets", set.Digest)
		for _, entry := range set.Entries {
			if entry.Blob < 0 || int(entry.Blob) >= len(program.EmbeddedBlobs) {
				return fmt.Errorf("embedded set %s references invalid blob %d", set.Digest, entry.Blob)
			}
			resourcePath := filepath.Join(setRoot, filepath.FromSlash(entry.Path))
			rel, err := filepath.Rel(setRoot, resourcePath)
			if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
				return fmt.Errorf("embedded set resource escapes staging root: %q", entry.Path)
			}
			workspaceRel, err := filepath.Rel(w.root, resourcePath)
			if err != nil {
				return err
			}
			if err := w.writeFile(filepath.ToSlash(workspaceRel), program.EmbeddedBlobs[entry.Blob].Data); err != nil {
				return fmt.Errorf("write embedded set resource %s: %w", entry.Path, err)
			}
		}
	}
	return nil
}

func copyProjectFFIDir(w *workspaceWriter, projectInfo *checker.ProjectInfo) error {
	if projectInfo == nil || strings.TrimSpace(projectInfo.RootPath) == "" {
		return nil
	}
	source := filepath.Join(projectInfo.RootPath, "ffi")
	info, err := os.Stat(source)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("project ffi path is not a directory: %s", source)
	}
	return copyDir(w, source, "ffi")
}

// copyDir copies the source tree to dest, a slash-separated path in the
// workspace, leaving out dot directories, symbolic links and tests.
func copyDir(w *workspaceWriter, source string, dest string) error {
	return filepath.WalkDir(source, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(source, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if entry.IsDir() {
			if strings.HasPrefix(entry.Name(), ".") {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(entry.Name(), "_test.go") {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return w.writeFile(dest+"/"+filepath.ToSlash(rel), data)
	})
}

func writeGeneratedRuntimePackage(w *workspaceWriter) error {
	for _, name := range runtimesrc.SourceFileNames {
		content, err := runtimesrc.SourceFiles.ReadFile(name)
		if err != nil {
			return err
		}
		content = bytes.Replace(content, []byte("package runtime"), []byte("package ard"), 1)
		if err := w.writeFile("internal/ard/"+name, content); err != nil {
			return err
		}
	}
	return nil
}

// goBuildOptions controls how the generated Go workspace is compiled and linked.
type goBuildOptions struct {
	tags []string
	// release keeps DWARF and the symbol table in the output binary. Development
	// builds strip both: Go's own runtime tables (pclntab) still give panics,
	// runtime.Caller and pprof full file:line information, and the only thing lost
	// is source-level debugging of the generated Go, which is an intermediate
	// artifact nobody debugs directly. Dropping them cuts link time by more than
	// half on large programs because the linker no longer has to merge and
	// compress every package's DWARF.
	release bool
	// race builds with Go's race detector. It leaves the debug-section policy
	// alone: the race runtime symbolises Go frames from pclntab, so reports keep
	// file:line positions in stripped binaries.
	race bool
	// goflags is the effective GOFLAGS value the go tool would apply. An explicit
	// -ldflags on the command line replaces, rather than extends, one from
	// GOFLAGS, so any linker flags found here are carried into ours.
	goflags      string
	goflagsKnown bool
	// platform is the explicit target platform (ADR 0082). When unset, the
	// go tool builds for its default platform.
	platform platform.Platform
	// cc and cxx are the compilers from --cc and --cxx, and minVersions the
	// minimum OS versions from ard.toml (ADR 0091).
	cc, cxx     string
	minVersions map[string]string
	// env, once envResolved, is the go command's environment, with the cgo
	// decision and the C compiler (resolveToolEnv).
	env         []string
	envResolved bool
	// observer, when set, receives the duration of each step of the build.
	observer StageObserver
	// trimpath is a semicolon-separated list of Go compiler `-trimpath` rules
	// (`dir=>replacement`) applied to generated packages (`./...`) so `//line`
	// directives report project-relative (and dependency-relative) Ard paths
	// without exposing build-machine directories.
	trimpath string
}

// goToolEnv is the environment for go tool commands that build for opts:
// the one resolveToolEnv chose, or else nil, inheriting the compiler's
// environment, unless a platform is set.
func goToolEnv(opts goBuildOptions) []string {
	if opts.envResolved {
		return opts.env
	}
	if opts.platform.IsZero() {
		return nil
	}
	return opts.platform.Env(os.Environ())
}

// CgoUnavailableError reports that a build needs cgo and Ard has no C
// compiler for its platform.
type CgoUnavailableError struct {
	// Packages are the packages that use cgo, if the platform does not
	// require it of every program.
	Packages []string
	// Reason says why cgo is needed when no package does.
	Reason  string
	Missing *ctoolchain.MissingError
}

func (e *CgoUnavailableError) Error() string {
	needs := e.Reason
	if len(e.Packages) > 0 {
		needs = ctoolchain.DescribeCgoUse(e.Packages)
	}
	return needs + ", and " + e.Missing.Error()
}

func (e *CgoUnavailableError) Hint() string  { return e.Missing.Hint() }
func (e *CgoUnavailableError) Unwrap() error { return e.Missing }

// resolveToolEnv decides whether the build in dir uses cgo and chooses its C
// compiler (ADR 0091), and records the go command's environment in opts.
// cgo is on when the user's CGO_ENABLED says so, or, without one, when the
// platform links only through a C compiler, the race detector needs cgo, or a
// package outside Go's standard library has cgo files or files built only
// with or without cgo.
func resolveToolEnv(dir string, opts goBuildOptions) (goBuildOptions, error) {
	base := os.Environ()
	target := opts.platform
	if target.IsZero() {
		target = platform.Detect(dir)
	}
	// use is asked for once, when the decision or a check needs it.
	var use *gobuild.CgoUse
	needs := func() (gobuild.CgoUse, error) {
		if use == nil {
			found, err := probeCgoUse(dir, target, base, opts)
			if err != nil {
				return gobuild.CgoUse{}, err
			}
			use = &found
		}
		return *use, nil
	}

	cgo, userSet := ctoolchain.UserCgo(base)
	// --race, or -race in GOFLAGS, which the go command applies too.
	race := opts.race || gobuild.RaceFlag(ctoolchain.GoSetting(base, "GOFLAGS"), nil)
	reason := ""
	switch {
	case userSet:
		if cgo {
			reason = "CGO_ENABLED=1 turns cgo on"
		}
	case ctoolchain.PlatformRequiresCgo(target):
		cgo, reason = true, "Go links every program for "+target.String()+" through a C compiler"
	case race && ctoolchain.RaceRequiresCgo(target):
		// A platform without a race detector is the problem to report,
		// not a missing C compiler.
		if err := checkRaceDetector(dir, ctoolchain.Env(base, target, true, ctoolchain.Compiler{})); err != nil {
			return opts, err
		}
		cgo, reason = true, "the race detector needs cgo on "+target.String()
	default:
		found, err := needs()
		if err != nil {
			return opts, err
		}
		cgo = found.Needed()
	}

	var compiler ctoolchain.Compiler
	if cgo {
		chosen, err := ctoolchain.Choose(ctoolchain.Request{
			Target:      target,
			Host:        platform.Platform{OS: runtime.GOOS, Arch: runtime.GOARCH},
			CC:          opts.cc,
			CXX:         opts.cxx,
			MinVersions: opts.minVersions,
			Environ:     base,
		})
		var missing *ctoolchain.MissingError
		if errors.As(err, &missing) {
			unavailable := &CgoUnavailableError{Reason: reason, Missing: missing}
			if reason == "" {
				found, _ := needs()
				unavailable.Packages = cgoPackages(found)
			}
			return opts, unavailable
		}
		if err != nil {
			return opts, err
		}
		// A C compiler from --cc for another platform needs a C++
		// compiler to match, if the program has C++ to build. On the host
		// the go command's own C++ compiler goes with it.
		host := platform.Of(runtime.GOOS, runtime.GOARCH)
		if chosen.FromFlag && !chosen.HasCXX(base) && target != host {
			found, err := needs()
			if err != nil {
				return opts, err
			}
			if len(found.CXX) > 0 {
				return opts, cxxCompilerNeeded(found.CXX, opts.cc, target)
			}
		}
		compiler = chosen
	} else {
		// --cc and --cxx replace the environment's compilers even when the
		// build does not use them, as they do for checking, so a broken
		// CC there cannot fail one and not the other.
		compiler = flagCompilers(opts)
	}
	opts.env = ctoolchain.Env(base, target, cgo, compiler)
	opts.envResolved = true
	return opts, nil
}

// probeCgoUse asks which packages of the build in dir need cgo. It lists
// the packages as the build does, with the compilers from --cc and --cxx in
// place of the environment's. A package graph the go command cannot list is
// reported as the build would report it.
func probeCgoUse(dir string, target platform.Platform, base []string, opts goBuildOptions) (gobuild.CgoUse, error) {
	cacheDir := BuildCacheDir()
	if os.Getenv(useGoBuildEnvVar) == "1" {
		// The escape hatch leaves Ard's build cache alone.
		cacheDir = ""
	}
	// The compilers from --cc and --cxx, as the build will have them.
	env := ctoolchain.Env(base, target, true, flagCompilers(opts))
	var stderr bytes.Buffer
	use, err := gobuild.NeedsCgo(context.Background(), gobuild.Options{
		Dir:      dir,
		Env:      env,
		Args:     cgoQueryArgs(opts),
		GoBuilt:  []string{"ffi"},
		CacheDir: cacheDir,
		Stderr:   &stderr,
	})
	if err != nil {
		if detail := strings.TrimSpace(stderr.String()); detail != "" {
			return gobuild.CgoUse{}, fmt.Errorf("%s", detail)
		}
		return gobuild.CgoUse{}, fmt.Errorf("listing the program's Go packages: %w", err)
	}
	return use, nil
}

// flagCompilers are the compilers from --cc and --cxx, to replace the
// environment's.
func flagCompilers(opts goBuildOptions) ctoolchain.Compiler {
	return ctoolchain.Compiler{CC: opts.cc, SetCC: opts.cc != "", CXX: opts.cxx, SetCXX: opts.cxx != ""}
}

// cgoPackages are the packages a CgoUse names as needing cgo.
func cgoPackages(use gobuild.CgoUse) []string {
	packages := append(append([]string(nil), use.Packages...), use.Constrained...)
	sort.Strings(packages)
	return packages
}

// cxxCompilerNeeded reports that packages with C++ files need --cxx to go
// with --cc: C++ objects link with the C++ compiler, and the host's would not
// match the C compiler named for the platform.
func cxxCompilerNeeded(packages []string, cc string, target platform.Platform) error {
	subject := packages[0] + " has C++ files"
	if len(packages) > 1 {
		subject = ctoolchain.DescribeCgoUse(packages)
		subject = strings.TrimSuffix(subject, " use cgo") + " have C++ files"
	}
	hint := "pass --cxx with the C++ compiler that goes with --cc for " + target.String()
	if fields := strings.Fields(cc); len(fields) >= 2 && filepath.Base(fields[0]) == "zig" && fields[1] == "cc" {
		fields[1] = "c++"
		hint += fmt.Sprintf(", such as --cxx %q", strings.Join(fields, " "))
	}
	return &hintedError{message: subject + ", and --cc names only a C compiler", hint: hint}
}

type hintedError struct{ message, hint string }

func (e *hintedError) Error() string { return e.message }
func (e *hintedError) Hint() string  { return e.hint }

// cgoQueryArgs are the build flags that change which packages and files a
// build has, for asking which packages use cgo: the ones goBuildArgs passes.
func cgoQueryArgs(opts goBuildOptions) []string {
	args := []string{"-mod=mod"}
	if opts.race {
		args = append(args, "-race")
	}
	if len(opts.tags) > 0 {
		args = append(args, "-tags="+strings.Join(opts.tags, ","))
	}
	return args
}

const stripDebugLinkFlags = "-s -w"

// goBuildArgs is the argument list passed to the go tool for opts.
func goBuildArgs(outputPath string, opts goBuildOptions) []string {
	args := []string{"build", "-mod=mod", "-o", outputPath}
	if opts.race {
		args = append(args, "-race")
	}
	if len(opts.tags) > 0 {
		args = append(args, "-tags="+strings.Join(opts.tags, ","))
	}
	if opts.trimpath != "" {
		trimArg, ok := quoteGoToolArg("-trimpath=" + opts.trimpath)
		if ok {
			gcflags := trimArg
			if inherited := goflagsAllGeneratedGCFlags(opts.goflags); inherited != "" {
				gcflags = inherited + " " + trimArg
			}
			args = append(args, "-gcflags=./...="+gcflags)
		}
	}
	if !opts.release {
		ldflags := stripDebugLinkFlags
		if inherited := goflagsLinkerFlags(opts.goflags); inherited != "" {
			ldflags = inherited + " " + ldflags
		}
		args = append(args, "-ldflags="+ldflags)
	}
	return append(args, ".")
}

// goBuildFlags is goBuildArgs without the command, the output and the
// package: the build flags themselves.
func goBuildFlags(outputPath string, opts goBuildOptions) []string {
	args := goBuildArgs(outputPath, opts)
	var flags []string
	for i := 1; i < len(args)-1; i++ {
		if args[i] == "-o" {
			i++
			continue
		}
		flags = append(flags, args[i])
	}
	return flags
}

// goflagsAllGeneratedGCFlags returns the value of the last `-gcflags=./...=...`
// entry in a GOFLAGS string, or "" when there is none.
func goflagsAllGeneratedGCFlags(goflags string) string {
	fields := splitGoflags(goflags)
	value := ""
	for i := 0; i < len(fields); i++ {
		field := fields[i]
		var raw string
		switch {
		case strings.HasPrefix(field, "-gcflags="):
			raw = strings.TrimPrefix(field, "-gcflags=")
		case field == "-gcflags" && i+1 < len(fields):
			i++
			raw = fields[i]
		default:
			continue
		}
		if rest, ok := strings.CutPrefix(raw, "./...="); ok {
			value = rest
		}
	}
	return value
}

func quoteGoToolArg(arg string) (string, bool) {
	if !strings.ContainsAny(arg, " \t\n\r'\"") {
		return arg, true
	}
	if !strings.ContainsRune(arg, '\'') {
		return "'" + arg + "'", true
	}
	if !strings.ContainsRune(arg, '"') {
		return "\"" + arg + "\"", true
	}
	return "", false
}

// goflagsLinkerFlags returns the value of the last -ldflags entry in a GOFLAGS
// string, or "" when there is none.
func goflagsLinkerFlags(goflags string) string {
	fields := splitGoflags(goflags)
	value := ""
	for i := 0; i < len(fields); i++ {
		field := fields[i]
		switch {
		case strings.HasPrefix(field, "-ldflags="):
			value = strings.TrimPrefix(field, "-ldflags=")
		case field == "-ldflags" && i+1 < len(fields):
			i++
			value = fields[i]
		}
	}
	return value
}

// splitGoflags splits a GOFLAGS value the way the go tool does: fields are
// separated by whitespace, and a field starting with a single or double quote
// extends to the matching quote with no escape sequences.
func splitGoflags(goflags string) []string {
	var fields []string
	rest := goflags
	for {
		rest = strings.TrimLeft(rest, " \t\n\r")
		if rest == "" {
			return fields
		}
		if quote := rest[0]; quote == '\'' || quote == '"' {
			end := strings.IndexByte(rest[1:], quote)
			if end < 0 {
				return append(fields, rest[1:])
			}
			fields = append(fields, rest[1:1+end])
			rest = rest[2+end:]
			continue
		}
		end := strings.IndexAny(rest, " \t\n\r")
		if end < 0 {
			return append(fields, rest)
		}
		fields = append(fields, rest[:end])
		rest = rest[end:]
	}
}

func buildGeneratedProgram(dir string, outputPath string, opts goBuildOptions) error {
	if !opts.envResolved {
		resolved, err := resolveToolEnv(dir, opts)
		if err != nil {
			return err
		}
		opts = resolved
	}
	if opts.race {
		if err := checkRaceDetector(dir, goToolEnv(opts)); err != nil {
			return err
		}
	}
	if (!opts.release || opts.trimpath != "") && !opts.goflagsKnown {
		goflags, err := effectiveGoflags(dir, goToolEnv(opts))
		if err != nil {
			return err
		}
		opts.goflags = goflags
	}
	if os.Getenv(useGoBuildEnvVar) == "1" {
		return goBuildGeneratedProgram(dir, outputPath, opts)
	}
	err := gobuild.Build(context.Background(), gobuild.Options{
		Dir:      dir,
		Output:   outputPath,
		Env:      goToolEnv(opts),
		Args:     goBuildFlags(outputPath, opts),
		GoBuilt:  []string{"ffi"},
		CacheDir: BuildCacheDir(),
		Stderr:   os.Stderr,
		Observe: func(step string, elapsed time.Duration) {
			if opts.observer != nil {
				opts.observer(step, elapsed, nil)
			}
		},
	})
	if !errors.Is(err, gobuild.ErrUnsupported) {
		return err
	}
	return goBuildGeneratedProgram(dir, outputPath, opts)
}

// useGoBuildEnvVar, set to 1, makes Ard build generated programs with
// `go build` instead of compiling and linking them itself: an escape hatch
// while Ard's own build is new (ADR 0090).
const useGoBuildEnvVar = "ARD_USE_GO_BUILD"

// goBuildGeneratedProgram builds the program in dir with `go build`.
func goBuildGeneratedProgram(dir string, outputPath string, opts goBuildOptions) error {
	cmd, err := toolchain.GoCommand(dir, goToolEnv(opts), goBuildArgs(outputPath, opts)...)
	if err != nil {
		return err
	}
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

// BuildCacheDir holds the archives Ard compiles for generated Go packages
// (ADR 0090).
func BuildCacheDir() string {
	return filepath.Join(ardcache.Dir(), "build")
}

// CleanBuildCache removes the archives Ard compiled.
func CleanBuildCache() error {
	return os.RemoveAll(BuildCacheDir())
}

// effectiveGoflags asks the go tool for the GOFLAGS it will apply, which
// combines the environment with any value stored by `go env -w`.
func effectiveGoflags(dir string, env []string) (string, error) {
	cmd, err := toolchain.GoCommand(dir, env, "env", "GOFLAGS")
	if err != nil {
		return "", err
	}
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("read GOFLAGS: %w", err)
	}
	return strings.TrimSpace(string(out)), nil
}

// RaceUnavailableError reports that the Go toolchain cannot build with the race
// detector in the current configuration.
type RaceUnavailableError struct {
	// Reason is the go tool's explanation, such as "-race requires cgo".
	Reason string
}

func (e *RaceUnavailableError) Error() string {
	return "--race is unavailable: " + e.Reason
}

func (e *RaceUnavailableError) Hint() string {
	return "Go's race detector supports only some GOOS/GOARCH pairs and, outside macOS, needs cgo (CGO_ENABLED=1 and a C compiler); see https://go.dev/doc/articles/race_detector#Requirements"
}

// CheckRaceDetector reports a *RaceUnavailableError when Go has no race
// detector for target, or for the go command's default platform when target
// is zero, so a --race command can say so before checking the program, which
// resolves Go packages as the race build does.
func CheckRaceDetector(dir string, target platform.Platform) error {
	if target.IsZero() {
		target = platform.Detect(dir)
	}
	return checkRaceDetector(dir, ctoolchain.Env(os.Environ(), target, true, ctoolchain.Compiler{}))
}

// checkRaceDetector asks the go tool whether -race is usable for the current
// GOOS, GOARCH and cgo settings. `go list -race` applies the same validation as
// `go build -race` in a few milliseconds, so the answer always matches the
// installed toolchain. Failures that do not concern -race are left for the
// build itself to report.
func checkRaceDetector(dir string, env []string) error {
	cmd, err := toolchain.GoCommand(dir, env, "list", "-race", "runtime")
	if err != nil {
		return err
	}
	out, err := cmd.CombinedOutput()
	if err == nil {
		return nil
	}
	reason := strings.TrimSpace(string(out))
	if !strings.Contains(reason, "-race") {
		return nil
	}
	if line, _, found := strings.Cut(reason, "\n"); found {
		reason = line
	}
	return &RaceUnavailableError{Reason: strings.TrimPrefix(reason, "go: ")}
}

func goBuildOptionsFor(projectInfo *checker.ProjectInfo, options BuildOptions) goBuildOptions {
	opts := goBuildOptions{release: options.Release, race: options.Race}
	if projectInfo != nil && len(projectInfo.Go.BuildTags) > 0 {
		opts.tags = append([]string(nil), projectInfo.Go.BuildTags...)
	}
	if projectInfo != nil {
		opts.platform = projectInfo.Platform
		opts.cc, opts.cxx = projectInfo.CC, projectInfo.CXX
		if len(projectInfo.Platforms) > 0 {
			opts.minVersions = map[string]string{}
			for osName, config := range projectInfo.Platforms {
				opts.minVersions[osName] = config.MinVersion
			}
		}
		if !options.NoSourceMap {
			opts.trimpath = sourceMapTrimpath(projectInfo)
		}
	}
	return opts
}

type trimpathRule struct {
	from string
	to   string
}

func sourceMapTrimpath(projectInfo *checker.ProjectInfo) string {
	if projectInfo == nil {
		return ""
	}
	byFrom := map[string]string{}
	addRule := func(rootPath, replacement string) {
		if rootPath == "" {
			return
		}
		clean := filepath.Clean(rootPath)
		if strings.ContainsAny(clean, ";\r\n") || strings.ContainsAny(replacement, ";\r\n") {
			return
		}
		if _, exists := byFrom[clean]; !exists {
			byFrom[clean] = replacement
		}
	}
	for id, pkg := range projectInfo.Packages {
		if id == projectInfo.RootPackageID || pkg.RootPath == "" {
			continue
		}
		addRule(pkg.RootPath, pkg.Name)
	}
	for alias, dep := range projectInfo.Dependencies {
		if dep.RootPath == "" {
			continue
		}
		name := dep.Name
		if name == "" {
			name = alias
		}
		addRule(dep.RootPath, name)
	}
	if projectInfo.RootPath != "" {
		addRule(projectInfo.RootPath, "")
	}
	if len(byFrom) == 0 {
		return ""
	}
	rules := make([]trimpathRule, 0, len(byFrom))
	for from, to := range byFrom {
		rules = append(rules, trimpathRule{from: from, to: to})
	}
	// Apply longer prefixes first so dependencies nested inside the project
	// root rewrite to their package name rather than a project-relative path.
	sort.Slice(rules, func(i, j int) bool {
		if len(rules[i].from) != len(rules[j].from) {
			return len(rules[i].from) > len(rules[j].from)
		}
		return rules[i].from < rules[j].from
	})
	parts := make([]string, len(rules))
	for i, rule := range rules {
		parts[i] = rule.from + "=>" + rule.to
	}
	return strings.Join(parts, ";")
}

func programArgs(args []string) []string {
	if len(args) <= 3 {
		return nil
	}
	return append([]string(nil), args[3:]...)
}

func defaultPackageName(name string) string {
	if name == "" {
		return "main"
	}
	sanitized := sanitizeGoIdentifier(name)
	if sanitized == "" || sanitized == "_" {
		return "main"
	}
	if token.Lookup(sanitized) != token.IDENT {
		return sanitized + "_"
	}
	return sanitized
}

func rootFunction(program *air.Program) (air.FunctionID, error) {
	if rootID, ok := findRootFunction(program); ok {
		return rootID, nil
	}
	return air.NoFunction, fmt.Errorf("AIR program has no entry function")
}

func findRootFunction(program *air.Program) (air.FunctionID, bool) {
	if program == nil {
		return air.NoFunction, false
	}
	if program.Entry != air.NoFunction {
		return program.Entry, true
	}
	return air.NoFunction, false
}
