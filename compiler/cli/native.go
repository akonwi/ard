package cli

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/akonwi/ard/compiler/air"
	"github.com/akonwi/ard/compiler/checker"
	"github.com/akonwi/ard/compiler/diagnostics"
	"github.com/akonwi/ard/compiler/frontend"
	"github.com/akonwi/ard/compiler/native"
	"github.com/akonwi/ard/compiler/ownership"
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
}

// loadNativeProgram checks a program for the native target, where `use go:`
// resolves against the target's built-in host packages instead of the Go
// toolchain. A project that turns the collector off is also held to the
// ownership rules of ADR 0090; violations are written to diagnosticsOut.
func loadNativeProgram(diagnosticsOut io.Writer, inputPath string, buildOptions checker.BuildOptions) (*nativeProgram, error) {
	loaded, err := frontend.LoadModuleWithOptions(inputPath, frontend.LoadOptions{
		Build:      buildOptions,
		GoResolver: native.NewHostResolver(),
	})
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
	loadedProgram := &nativeProgram{program: program}
	if project := loaded.ProjectInfo; project != nil && project.NoCollector {
		loadedProgram.noCollector = true
		if err := enforceOwnership(diagnosticsOut, program, project.RootPath); err != nil {
			return nil, err
		}
	}
	return loadedProgram, nil
}

// enforceOwnership fails when program breaks the ownership rules, after
// writing each violation to out. Only the move rules are checked so far.
func enforceOwnership(out io.Writer, program *air.Program, root string) error {
	found := ownership.Check(program, ownership.Options{Root: root})
	if len(found) == 0 {
		return nil
	}
	if err := diagnostics.Render(out, ownershipDiagnostics(found), diagnostics.FileSourceProvider()); err != nil {
		return err
	}
	return diagnostics.AlreadyReported(fmt.Errorf("%d ownership errors", len(found)))
}

func buildNativeBinary(inputPath, outputPath string, buildOptions checker.BuildOptions) error {
	if !buildOptions.Platform.IsZero() {
		return fmt.Errorf("--platform is not supported by the native target yet")
	}
	loaded, err := loadNativeProgram(os.Stderr, inputPath, buildOptions)
	if err != nil {
		return err
	}
	return native.Build(loaded.program, native.BuildOptions{Output: outputPath, Debug: !buildOptions.Release, NoCollector: loaded.noCollector})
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
	if err := native.Build(loaded.program, native.BuildOptions{Output: binary, NoCollector: loaded.noCollector}); err != nil {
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
