package cli

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/akonwi/ard/compiler/air"
	"github.com/akonwi/ard/compiler/checker"
	"github.com/akonwi/ard/compiler/frontend"
	"github.com/akonwi/ard/compiler/native"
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

// loadNativeProgram checks a program for the native target, where `use go:`
// resolves against the target's built-in host packages instead of the Go
// toolchain.
func loadNativeProgram(inputPath string, buildOptions checker.BuildOptions) (*air.Program, error) {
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
	return program, nil
}

func buildNativeBinary(inputPath, outputPath string, buildOptions checker.BuildOptions) error {
	if !buildOptions.Platform.IsZero() {
		return fmt.Errorf("--platform is not supported by the native target yet")
	}
	program, err := loadNativeProgram(inputPath, buildOptions)
	if err != nil {
		return err
	}
	return native.Build(program, native.BuildOptions{Output: outputPath, Debug: !buildOptions.Release})
}

// runNativeProgram builds a program into a temporary directory and runs it,
// returning the program's exit status.
func runNativeProgram(inputPath string, programArgs []string) (int, error) {
	program, err := loadNativeProgram(inputPath, checker.BuildOptions{})
	if err != nil {
		return 1, err
	}
	dir, err := os.MkdirTemp("", "ard-native-run-")
	if err != nil {
		return 1, err
	}
	defer os.RemoveAll(dir)
	binary := filepath.Join(dir, "program")
	if err := native.Build(program, native.BuildOptions{Output: binary}); err != nil {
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
