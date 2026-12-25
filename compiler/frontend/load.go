package frontend

import (
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/akonwi/ard/compiler/checker"
	"github.com/akonwi/ard/compiler/diagnostics"
	"github.com/akonwi/ard/compiler/parse"
)

type LoadResult struct {
	Module      checker.Module
	ProjectInfo *checker.ProjectInfo
}

type LoadOptions struct {
	Build checker.BuildOptions
	// DiagnosticWriter receives parse and checker diagnostics. A nil writer uses os.Stderr.
	DiagnosticWriter io.Writer
	// DiagnosticRenderOptions configures diagnostic rendering. The zero value uses automatic color and summarizes dependency warnings.
	DiagnosticRenderOptions diagnostics.RenderOptions
	// GoResolver answers `use go:` imports. A nil resolver loads Go packages
	// with the Go toolchain; a target that has no Go toolchain supplies its
	// own.
	GoResolver checker.GoPackageResolver
	// TargetModules are the `ard/` modules the target implements itself.
	TargetModules *checker.TargetModules
}

func LoadModule(inputPath string) (*LoadResult, error) {
	return LoadModuleWithOptions(inputPath, LoadOptions{})
}

func LoadModuleWithOptions(inputPath string, options LoadOptions) (*LoadResult, error) {
	sourceCode, err := os.ReadFile(inputPath)
	if err != nil {
		return nil, fmt.Errorf("error reading file %s - %v", inputPath, err)
	}

	writer := options.DiagnosticWriter
	if writer == nil {
		writer = os.Stderr
	}

	result := parse.Parse(sourceCode, inputPath)
	if len(result.Errors) > 0 {
		if err := diagnostics.RenderWithOptions(writer, diagnostics.ParseErrors(inputPath, result.Errors), diagnostics.FileSourceProvider(), options.DiagnosticRenderOptions); err != nil {
			return nil, fmt.Errorf("render parse diagnostics: %w", err)
		}
		return nil, diagnostics.AlreadyReported(fmt.Errorf("parse errors"))
	}
	program := result.Program

	workingDir := filepath.Dir(inputPath)
	moduleResolver, err := checker.NewModuleResolverWithOptions(workingDir, options.Build)
	if err != nil {
		return nil, fmt.Errorf("error initializing module resolver: %w", err)
	}
	if err := checker.VerifyDependencies(workingDir); err != nil {
		return nil, err
	}

	projectInfo := moduleResolver.GetProjectInfo()
	relPath := inputPath
	if absInput, absErr := filepath.Abs(inputPath); absErr == nil {
		if projectRelative, relErr := filepath.Rel(projectInfo.RootPath, absInput); relErr == nil {
			relPath = projectRelative
		}
	}

	// The checker primes the resolver with the program's whole Go import
	// closure before binding imports, so all Go types share a single
	// go/types universe (ADR 0044).
	goResolver := options.GoResolver
	if goResolver == nil {
		packages := checker.NewGoPackagesResolver(projectInfo.RootPath, projectInfo.Go.BuildTags)
		packages.DependencyModuleRoots = checker.DependencyGoModuleRoots(projectInfo)
		packages.Platform = projectInfo.Platform
		packages.UseProjectCToolchain(projectInfo)
		goResolver = packages
	}
	c := checker.New(relPath, program, moduleResolver, checker.CheckOptions{GoResolver: goResolver, TargetModules: options.TargetModules})
	c.Check()
	if len(c.Diagnostics()) > 0 {
		displayRoot, err := os.Getwd()
		if err != nil {
			displayRoot = projectInfo.RootPath
		}
		if err := diagnostics.RenderRelativeWithOptions(writer, c.Diagnostics(), projectInfo.RootPath, displayRoot, options.DiagnosticRenderOptions); err != nil {
			return nil, fmt.Errorf("render diagnostics: %w", err)
		}
	}
	if c.HasErrors() {
		return nil, diagnostics.AlreadyReported(fmt.Errorf("type errors"))
	}

	return &LoadResult{
		Module:      c.Module(),
		ProjectInfo: projectInfo,
	}, nil
}
