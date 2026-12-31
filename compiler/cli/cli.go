// Package cli implements the Go commands shared by the command-line entry points.
package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime/pprof"
	"sort"
	"strconv"
	"strings"
	"time"

	"golang.org/x/term"

	"github.com/akonwi/ard/compiler/air"
	"github.com/akonwi/ard/compiler/checker"
	"github.com/akonwi/ard/compiler/diagnostics"
	"github.com/akonwi/ard/compiler/formatter"
	"github.com/akonwi/ard/compiler/frontend"
	gotarget "github.com/akonwi/ard/compiler/go"
	"github.com/akonwi/ard/compiler/guide"
	"github.com/akonwi/ard/compiler/lsp"
	"github.com/akonwi/ard/compiler/manifest"
	"github.com/akonwi/ard/compiler/parse"
	"github.com/akonwi/ard/compiler/platform"
	"github.com/akonwi/ard/compiler/skill"
	"github.com/akonwi/ard/compiler/toolchain"
	"github.com/akonwi/ard/compiler/version"
)

// WithCPUProfile runs dispatch with optional process-wide CPU profiling.
// The entry point must exit only after this function returns.
func WithCPUProfile(dispatch func() int) int {
	if path := os.Getenv("ARD_CPU_PROFILE"); path != "" {
		if file, err := os.Create(path); err == nil {
			defer file.Close()
			if pprof.StartCPUProfile(file) == nil {
				defer pprof.StopCPUProfile()
			}
		}
	}
	return dispatch()
}

// Run dispatches a command using process stdio and returns its exit status.
// argv includes the executable name. Run never calls os.Exit.
func Run(argv []string) int {
	if len(argv) < 2 {
		ReportError(os.Stderr, fmt.Errorf("expected a command"))
		fmt.Fprintln(os.Stderr)
		printUsage(os.Stderr)
		return 1
	}

	if argv[1] != "lsp" {
		// The language server reports a toolchain download to the editor
		// instead (ADR 0090).
		toolchain.SetProgress(toolchain.WriterProgress(os.Stderr))
	}

	switch argv[1] {
	case "help", "--help", "-h":
		printUsage(os.Stdout)
		return 0
	case "guide":
		return guide.Run(argv[2:])
	case "skill":
		return skill.Run(argv[2:])
	case "version":
		fmt.Println(version.Get())
		return 0
	case "check":
		{
			args, err := parseCheckArgs(argv[2:])
			if err != nil {
				ReportError(os.Stderr, err)
				return 1
			}
			if args.AllPlatforms {
				if !checkAllPlatforms(args.Input) {
					return 1
				}
				return 0
			}
			if err := check(args.Input, checker.BuildOptions{Platform: args.Platform, CC: args.CC, CXX: args.CXX}); err != nil {
				ReportError(os.Stderr, err)
				return 1
			}

			fmt.Println("✅ No errors found")
			return 0
		}
	case "ownership":
		{
			args, err := parseOwnershipArgs(argv[2:])
			if err != nil {
				ReportError(os.Stderr, err)
				return 1
			}
			if args.Check {
				count, err := checkOwnership(os.Stderr, args)
				if err != nil {
					ReportError(os.Stderr, err)
					return 1
				}
				if count > 0 {
					return 1
				}
				fmt.Println("✅ No errors found")
				return 0
			}
			if err := reportOwnership(os.Stdout, args); err != nil {
				ReportError(os.Stderr, err)
				return 1
			}
			return 0
		}
	case "run":
		{
			args, err := parseRunArgs(argv[2:])
			if err != nil {
				ReportError(os.Stderr, err)
				return 1
			}
			if targetFor(args.Target, args.Input) == targetNative {
				if args.Race {
					ReportError(os.Stderr, fmt.Errorf("--race requires the go target"))
					return 1
				}
				code, err := runNativeProgram(args.Input, args.ProgramArgs)
				if err != nil {
					ReportError(os.Stderr, err)
					return 1
				}
				return code
			}
			inputPath := args.Input
			if err := checkRaceFirst(args.Race, inputPath, platform.Platform{}); err != nil {
				ReportError(os.Stderr, err)
				return 1
			}
			profile := newPipelineProfile("run go")
			var loaded *frontend.LoadResult
			if err := profile.Time("frontend.load_module", func() error {
				var loadErr error
				loaded, loadErr = frontend.LoadModuleWithOptions(inputPath, frontend.LoadOptions{Build: checker.BuildOptions{CC: args.CC, CXX: args.CXX, Race: args.Race}})
				return loadErr
			}); err != nil {
				ReportError(os.Stderr, err)
				return 1
			}
			var program *air.Program
			if err := profile.Time("air.lower", func() error {
				var lowerErr error
				program, lowerErr = air.Lower(loaded.Module)
				return lowerErr
			}); err != nil {
				ReportError(os.Stderr, err)
				return 1
			}
			if err := validateEntrypoint(profile, inputPath, program); err != nil {
				ReportError(os.Stderr, err)
				return 1
			}
			runCommand := append([]string{argv[0], argv[1], inputPath}, args.ProgramArgs...)
			if err := gotarget.RunProgramWithOptions(program, runCommand, gotarget.RunOptions{Race: args.Race, NoSourceMap: args.NoSourceMap}, loaded.ProjectInfo); err != nil {
				// The program ran and failed: exit with its status and add nothing
				// to the output it already wrote.
				var exitErr *gotarget.ProgramExitError
				if errors.As(err, &exitErr) {
					return exitErr.Code
				}
				ReportError(os.Stderr, err)
				return 1
			}
			profile.Print()
		}
	case "build":
		{
			args, err := parseBuildArgs(argv[2:])
			if err != nil {
				ReportError(os.Stderr, err)
				return 1
			}
			if targetFor(args.Target, args.Input) == targetNative {
				if args.Race {
					ReportError(os.Stderr, fmt.Errorf("--race requires the go target"))
					return 1
				}
				if err := buildNativeBinary(args.Input, args.Output, checker.BuildOptions{Release: args.Release, Overrides: args.Overrides, Platform: args.Platform}); err != nil {
					ReportError(os.Stderr, err)
					return 1
				}
				return 0
			}
			if _, err := buildGoBinaryWithOptions(args.Input, args.Output, checker.BuildOptions{Release: args.Release, Overrides: args.Overrides, Platform: args.Platform, CC: args.CC, CXX: args.CXX}, args.Race, args.NoSourceMap); err != nil {
				ReportError(os.Stderr, err)
				return 1
			}
		}
	case "test":
		{
			args, err := parseTestArgs(argv[2:])
			if err != nil {
				ReportError(os.Stderr, err)
				return 1
			}
			if targetFor("", args.Input) == targetNative {
				passed, err := runNativeTests(os.Stdout, os.Stderr, args)
				if err != nil {
					ReportError(os.Stderr, err)
					return 1
				}
				if !passed {
					return 1
				}
				return 0
			}
			if !runGoTests(args) {
				return 1
			}
			return 0
		}
	case "add":
		{
			if err := runAddCommand(argv[2:]); err != nil {
				ReportError(os.Stderr, err)
				return 1
			}
			return 0
		}
	case "remove":
		{
			if err := runRemoveCommand(argv[2:]); err != nil {
				ReportError(os.Stderr, err)
				return 1
			}
			return 0
		}
	case "update":
		{
			if err := runUpdateCommand(argv[2:]); err != nil {
				ReportError(os.Stderr, err)
				return 1
			}
			return 0
		}
	case "deps":
		{
			if err := runDepsCommand(argv[2:]); err != nil {
				ReportError(os.Stderr, err)
				return 1
			}
			return 0
		}
	case "cache":
		{
			if err := runCacheCommand(argv[2:]); err != nil {
				ReportError(os.Stderr, err)
				return 1
			}
			return 0
		}
	case "toolchain":
		{
			if err := runToolchainCommand(argv[2:]); err != nil {
				ReportError(os.Stderr, err)
				return 1
			}
			return 0
		}
	case "lsp":
		{
			ctx := context.Background()
			server := lsp.NewServer()
			if err := server.Run(ctx); err != nil {
				ReportError(os.Stderr, err)
				return 1
			}
		}
	case "format":
		{
			inputPath, checkOnly, err := parseFormatArgs(argv[2:])
			if err != nil {
				ReportError(os.Stderr, err)
				return 1
			}
			changedPaths, err := formatPath(inputPath, checkOnly)
			if err != nil {
				ReportError(os.Stderr, err)
				return 1
			}
			if checkOnly {
				if len(changedPaths) > 0 {
					fmt.Fprintln(os.Stderr, "error: files require formatting")
					for _, changedPath := range changedPaths {
						fmt.Fprintln(os.Stderr, changedPath)
					}
					return 1
				}
				return 0
			}
			if len(changedPaths) > 0 {
				return 0
			}
			return 0
		}
	default:
		ReportError(os.Stderr, fmt.Errorf("unknown command %q", argv[1]))
		fmt.Fprintln(os.Stderr)
		printUsage(os.Stderr)
		return 1
	}
	return 0
}

type CLIHintError interface {
	Hint() string
}

type cliFailure struct {
	err  error
	hint string
}

type prefixedError struct {
	prefix string
	err    error
}

func (e *prefixedError) Error() string { return e.prefix + e.err.Error() }
func (e *prefixedError) Unwrap() error { return e.err }

func (e *cliFailure) Error() string { return e.err.Error() }
func (e *cliFailure) Unwrap() error { return e.err }
func (e *cliFailure) Hint() string  { return e.hint }

func withCLIHint(err error, hint string) error {
	if err == nil {
		return nil
	}
	return &cliFailure{err: err, hint: hint}
}

// ReportError renders a command error not already reported by the frontend.
func ReportError(w io.Writer, err error) {
	if err == nil {
		return
	}
	if remaining, joined := filterReportedJoin(err); joined {
		for _, child := range remaining {
			ReportError(w, child)
		}
		return
	}
	if diagnostics.IsAlreadyReported(err) {
		return
	}
	fmt.Fprintf(w, "error: %s\n", err)
	var hinted CLIHintError
	if errors.As(err, &hinted) && hinted.Hint() != "" {
		fmt.Fprintf(w, "\nhint: %s\n", hinted.Hint())
	}
}

func filterReportedJoin(err error) ([]error, bool) {
	if err == nil || diagnostics.IsAlreadyReported(err) {
		return nil, false
	}
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		remaining := make([]error, 0, len(joined.Unwrap()))
		for _, child := range joined.Unwrap() {
			filtered, _ := filterReportedJoin(child)
			remaining = append(remaining, filtered...)
		}
		return remaining, true
	}
	child := errors.Unwrap(err)
	if child == nil {
		return []error{err}, false
	}
	remaining, joined := filterReportedJoin(child)
	if !joined {
		return []error{err}, false
	}
	prefix := strings.TrimSuffix(err.Error(), child.Error())
	for i := range remaining {
		remaining[i] = &prefixedError{prefix: prefix, err: remaining[i]}
	}
	return remaining, true
}

func printUsage(w io.Writer) {
	fmt.Fprint(w, `Usage: ard <command> [args]

Commands:
  check [--platform <os>/<arch> | --all-platforms] [--cc <command>] <file.ard>
                                      Type-check a program for one or every platform
  run [--race] [--no-source-map] [--cc <command>] [--target <go|native>]
      <file.ard> [args...]            Run a program
  build <file.ard> [--out <path>] [--release] [--race] [--no-source-map]
        [--define <name=value>] [--platform <os>/<arch>] [--cc <command>]
        [--target <go|native>]
                                      Build a program (--release keeps Go debug sections)
  test [path] [--filter <pattern>] [--fail-fast] [--race] [--no-source-map]
       [--cc <command>]               Run Ard tests
  add <git-source@ref> [as alias]    Add or update a Git dependency and lock it
  update [alias...]                  Update Git dependencies to their latest commit
  remove <alias>                     Remove a direct dependency
  deps fetch                         Restore locked Git dependencies into the cache
  deps verify                        Verify cached dependencies against ard.lock
  cache clean [--all]                Clear cached run binaries (--all clears entire cache)
  toolchain fetch                    Download the Go toolchain Ard compiles with
  format [--check] <path>            Format Ard source
  ownership <file.ard>... [--list] [--rule <name>] [--check]
                                      Experimental: report what a single-owner memory model would reject;
                                      --check lists the moves it rejects as errors
  guide [query | --open <ref>]       Browse or search docs (search supports --json)
  skill show [--path]               Print the embedded Ard agent skill
  lsp                                Start the language server
  version                            Print compiler version

Flags:
  --race                             Build with Go's race detector (run, build, test)
  --no-source-map                    Report generated Go positions instead of Ard source (run, build, test)
  --cc <command>, --cxx <command>    C and C++ compilers for cgo, such as "zig cc -target x86_64-linux-gnu"
                                      (check, run, build, test)
  --target <go|native>               Build for a target other than the one ard.toml names as its
                                     target (run, build). native is experimental and needs no Go toolchain
`)
}

func runAddCommand(args []string) error {
	spec, aliasOverride, err := parseAddCommandArgs(args)
	if err != nil {
		return err
	}
	dep, err := dependencyFromAddSpec(spec)
	if err != nil {
		return err
	}
	manifestName, resolvedCommit, err := dependencyMetadataFromGitManifest(dep)
	if err != nil {
		return err
	}
	if aliasOverride != "" {
		dep.Alias = aliasOverride
	} else if manifestName != "" {
		dep.Alias = manifestName
	}
	project, err := checker.FindProjectRoot(".")
	if err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(project.RootPath, "ard.toml")); err != nil {
		return withCLIHint(fmt.Errorf("ard add requires an ard.toml project"), "run this command from a directory containing ard.toml")
	}
	before, _, err := checker.ReadDependencyLock(project.RootPath)
	if err != nil {
		return err
	}
	replacedAliases, err := dependencyAliasesForGitInManifest(filepath.Join(project.RootPath, "ard.toml"), dep.Git, dep.Alias)
	if err != nil {
		return err
	}
	lock, err := checker.LockDependencyGraphReplacingAliases(project.RootPath, project.ProjectName, dep.Alias, replacedAliases, dep, manifestName, resolvedCommit)
	if err != nil {
		return err
	}
	if err := replaceDependencyInManifest(filepath.Join(project.RootPath, "ard.toml"), replacedAliases, dep); err != nil {
		return err
	}
	if err := checker.WriteDependencyLock(project.RootPath, lock); err != nil {
		return err
	}
	if err := reportLockChanges(project.RootPath, before); err != nil {
		return err
	}
	_, err = checker.FetchDependency(project.RootPath, dep.Alias)
	return err
}

func dependencyAliasesForGitInManifest(path string, git string, keepAlias string) ([]string, error) {
	document, err := manifest.ParseFile(path)
	if err != nil {
		return nil, err
	}
	git = checker.CanonicalGitSource(git)
	aliases := []string{}
	for alias, dependency := range document.Dependencies {
		if alias != keepAlias && checker.CanonicalGitSource(dependency.Git) == git {
			aliases = append(aliases, alias)
		}
	}
	sort.Strings(aliases)
	return aliases, nil
}

func dependencyAliasesForGit(deps map[string]checker.DependencyInfo, git string, keepAlias string) []string {
	git = checker.CanonicalGitSource(git)
	aliases := []string{}
	for alias, dep := range deps {
		if alias == keepAlias {
			continue
		}
		if checker.CanonicalGitSource(dep.Git) == git {
			aliases = append(aliases, alias)
		}
	}
	sort.Strings(aliases)
	return aliases
}

func parseAddCommandArgs(args []string) (string, string, error) {
	if len(args) < 1 {
		return "", "", fmt.Errorf("usage: ard add <github.com/owner/repo@tag|commit|latest> [as alias]")
	}
	if len(args) == 1 {
		return args[0], "", nil
	}
	if len(args) == 3 && args[1] == "as" && strings.TrimSpace(args[2]) != "" {
		return args[0], strings.TrimSpace(args[2]), nil
	}
	return "", "", fmt.Errorf("usage: ard add <github.com/owner/repo@tag|commit|latest> [as alias]")
}

func runRemoveCommand(args []string) error {
	if len(args) < 1 {
		return fmt.Errorf("usage: ard remove <dependency-alias>")
	}
	alias := strings.TrimSpace(args[0])
	if alias == "" {
		return fmt.Errorf("usage: ard remove <dependency-alias>")
	}
	project, err := checker.FindProjectRoot(".")
	if err != nil {
		return err
	}
	manifestPath := filepath.Join(project.RootPath, "ard.toml")
	if _, err := os.Stat(manifestPath); err != nil {
		return withCLIHint(fmt.Errorf("ard remove requires an ard.toml project"), "run this command from a directory containing ard.toml")
	}
	before, _, err := checker.ReadDependencyLock(project.RootPath)
	if err != nil {
		return err
	}
	removed, err := removeDependencyFromManifest(manifestPath, alias)
	if err != nil {
		return err
	}
	if !removed {
		return fmt.Errorf("dependency %q is not declared in ard.toml", alias)
	}
	if err := checker.PruneLockDependency(project.RootPath, alias); err != nil {
		return err
	}
	return reportLockChanges(project.RootPath, before)
}

// runUpdateCommand updates one or more Git dependencies to the latest commit on
// their default branch. With no arguments it updates every direct Git
// dependency. All targets are resolved and re-locked in a single graph rebuild,
// so the result is independent of update order and a repository shared
// transitively is updated everywhere it appears.
func runUpdateCommand(args []string) error {
	project, err := checker.FindProjectRoot(".")
	if err != nil {
		return err
	}
	manifestPath := filepath.Join(project.RootPath, "ard.toml")
	if _, err := os.Stat(manifestPath); err != nil {
		return withCLIHint(fmt.Errorf("ard update requires an ard.toml project"), "run this command from a directory containing ard.toml")
	}
	// Read the git sources as declared, not overlaid with lockfile metadata, so
	// a manually edited source is honored.
	declared, err := checker.ReadManifestDependencies(project.RootPath)
	if err != nil {
		return err
	}

	// A path dependency whose lock entry still pins another source (for
	// example after switching from Git to a local checkout) is re-locked to
	// its path; there is nothing else to update for paths (#542).
	pathDrifted := func(alias string) bool {
		dep, ok := project.Dependencies[alias]
		return ok && dep.SourcePath != "" && dep.LockDrift != ""
	}

	targets := append([]string{}, args...)
	if len(targets) == 0 {
		for alias, dep := range declared {
			if dep.Git != "" || pathDrifted(alias) {
				targets = append(targets, alias)
			}
		}
		sort.Strings(targets)
	}

	// updates maps a canonical git source to the newly resolved commit.
	updates := map[string]string{}
	relockedPaths := []string{}
	for _, alias := range targets {
		dep, ok := declared[alias]
		if !ok {
			return fmt.Errorf("dependency %q is not declared in ard.toml", alias)
		}
		if dep.Git == "" {
			if pathDrifted(alias) {
				relockedPaths = append(relockedPaths, alias)
				continue
			}
			continue
		}
		latest, err := resolveGitLatestCommit(dep.Git)
		if err != nil {
			return err
		}
		locked := ""
		lockedGit := ""
		// A dependency missing from ard.lock, or whose lock entry no longer
		// matches ard.toml, carries its manifest values here; it still needs
		// locking even when the manifest already names the latest commit.
		lockCurrent := false
		if info, ok := project.Dependencies[alias]; ok {
			locked = info.Commit
			lockedGit = info.Git
			lockCurrent = info.PackageID != "" && info.LockDrift == ""
		}
		sameSource := checker.CanonicalGitSource(dep.Git) == checker.CanonicalGitSource(lockedGit)
		if latest == locked && sameSource && lockCurrent {
			continue
		}
		updates[checker.CanonicalGitSource(dep.Git)] = latest
	}
	if len(updates) == 0 && len(relockedPaths) == 0 {
		fmt.Println("No lock changes")
		return nil
	}

	before, _, err := checker.ReadDependencyLock(project.RootPath)
	if err != nil {
		return err
	}

	if len(updates) == 0 {
		// Only path dependencies need re-locking. Lock each one's subtree on
		// its own: the other Git dependencies keep their pins and are not
		// re-resolved. Git dependencies inside the subtree are still resolved
		// from their sources.
		for _, alias := range relockedPaths {
			lock, err := checker.LockDependencyGraphReplacingAliases(project.RootPath, project.ProjectName, alias, nil, declared[alias], "", "")
			if err != nil {
				return err
			}
			if err := checker.WriteDependencyLock(project.RootPath, lock); err != nil {
				return err
			}
		}
		return reportLockChanges(project.RootPath, before)
	}

	// Rebuilding the graph for Git updates also re-locks every path
	// dependency from ard.toml.
	lock, err := checker.UpdateDependencyGraph(project.RootPath, project.ProjectName, updates)
	if err != nil {
		return err
	}

	// Rewrite every manifest entry whose git source was updated (covers sibling
	// aliases that point at the same repository).
	updatedAliases := []string{}
	for alias, dep := range declared {
		if dep.Git == "" {
			continue
		}
		commit, ok := updates[checker.CanonicalGitSource(dep.Git)]
		if !ok {
			continue
		}
		entry := checker.DependencyInfo{Alias: alias, Git: dep.Git, Commit: commit}
		if err := replaceDependencyInManifest(manifestPath, nil, entry); err != nil {
			return err
		}
		updatedAliases = append(updatedAliases, alias)
	}
	sort.Strings(updatedAliases)

	if err := checker.WriteDependencyLock(project.RootPath, lock); err != nil {
		return err
	}
	for _, alias := range updatedAliases {
		if _, err := checker.FetchDependency(project.RootPath, alias); err != nil {
			return err
		}
	}
	return reportLockChanges(project.RootPath, before)
}

func shortCommit(commit string) string {
	if len(commit) > 7 {
		return commit[:7]
	}
	return commit
}

func runDepsCommand(args []string) error {
	if len(args) < 1 {
		return fmt.Errorf("usage: ard deps <fetch|verify>")
	}
	switch args[0] {
	case "fetch":
		deps, err := checker.FetchDependencies(".")
		if err != nil {
			return err
		}
		for _, dep := range deps {
			if dep.Git != "" {
				fmt.Printf("Fetched %s -> %s\n", dep.Alias, dep.RootPath)
			}
		}
		return nil
	case "verify":
		if err := checker.VerifyLockMatchesManifest("."); err != nil {
			return err
		}
		if err := checker.VerifyDependencies("."); err != nil {
			return err
		}
		fmt.Println("Dependencies verified")
		return nil
	default:
		return fmt.Errorf("usage: ard deps <fetch|verify>")
	}
}

func runCacheCommand(args []string) error {
	if len(args) < 1 {
		return fmt.Errorf("usage: ard cache clean [--all]")
	}
	switch args[0] {
	case "clean":
		cleanAll := false
		for _, arg := range args[1:] {
			switch arg {
			case "--all":
				cleanAll = true
			default:
				return fmt.Errorf("usage: ard cache clean [--all]")
			}
		}
		if cleanAll {
			cacheDir := checker.ArdCacheDir()
			if err := os.RemoveAll(cacheDir); err != nil {
				return err
			}
			fmt.Printf("Cleared cache (%s)\n", cacheDir)
			return nil
		}
		runDir := gotarget.RunCacheDir()
		if err := gotarget.CleanRunCache(); err != nil {
			return err
		}
		fmt.Printf("Cleared run cache (%s)\n", runDir)
		buildDir := gotarget.BuildCacheDir()
		if err := gotarget.CleanBuildCache(); err != nil {
			return err
		}
		fmt.Printf("Cleared build cache (%s)\n", buildDir)
		return nil
	default:
		return fmt.Errorf("usage: ard cache clean [--all]")
	}
}

func runToolchainCommand(args []string) error {
	if len(args) != 1 || args[0] != "fetch" {
		return fmt.Errorf("usage: ard toolchain fetch")
	}
	tc, err := toolchain.Current()
	if err != nil {
		return err
	}
	fmt.Printf("Go %s is ready (%s)\n", strings.TrimPrefix(toolchain.GoVersion, "go"), tc.GOROOT)
	return nil
}

func dependencyFromAddSpec(raw string) (checker.DependencyInfo, error) {
	at := strings.LastIndex(raw, "@")
	if at < 0 {
		return checker.DependencyInfo{}, fmt.Errorf("dependency must be source@tag, source@commit, or source@latest")
	}
	source, ref := raw[:at], raw[at+1:]
	if strings.TrimSpace(source) == "" || strings.TrimSpace(ref) == "" {
		return checker.DependencyInfo{}, fmt.Errorf("dependency must be source@tag, source@commit, or source@latest")
	}
	gitURL, repo, err := normalizeGitSource(source)
	if err != nil {
		return checker.DependencyInfo{}, err
	}
	alias := dependencyAliasFromRepo(repo)
	dep := checker.DependencyInfo{Alias: alias, Git: gitURL}
	dep.Requested = ref
	if ref == "latest" {
		commit, err := resolveGitLatestCommit(gitURL)
		if err != nil {
			return checker.DependencyInfo{}, err
		}
		dep.Commit = commit
		return dep, nil
	}
	if isGitCommitish(ref) {
		dep.Commit = ref
	} else {
		dep.Tag = ref
	}
	return dep, nil
}

func normalizeGitSource(source string) (string, string, error) {
	source = strings.TrimSpace(source)
	if source == "" {
		return "", "", fmt.Errorf("empty dependency source")
	}
	lower := strings.ToLower(source)
	if strings.HasPrefix(lower, "git@") || strings.HasPrefix(lower, "https://") || strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "ssh://") || strings.HasPrefix(lower, "git+ssh://") {
		repo := strings.TrimSuffix(filepath.Base(strings.TrimRight(source, "/")), ".git")
		return source, repo, nil
	}
	if rest, ok := strings.CutPrefix(source, "github.com/"); ok {
		parts := strings.Split(rest, "/")
		if len(parts) == 1 && strings.Contains(parts[0], "-") {
			owner, repo, _ := strings.Cut(parts[0], "-")
			parts = []string{owner, repo}
		}
		if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
			return "", "", fmt.Errorf("github dependencies must be github.com/owner/repo@ref")
		}
		repo := strings.TrimSuffix(parts[1], ".git")
		return fmt.Sprintf("https://github.com/%s/%s.git", parts[0], repo), repo, nil
	}
	return "", "", fmt.Errorf("unsupported dependency source %q", source)
}

func dependencyAliasFromRepo(repo string) string {
	return strings.TrimSuffix(repo, ".git")
}

func dependencyMetadataFromGitManifest(dep checker.DependencyInfo) (string, string, error) {
	checkout, cleanup, err := cloneDependencyForManifest(dep)
	if err != nil {
		return "", "", err
	}
	defer cleanup()
	name := dep.Alias
	if manifestName, ok := parseManifestName(filepath.Join(checkout, "ard.toml")); ok {
		name = manifestName
	}
	commit, err := gitRevParse(checkout, "HEAD")
	if err != nil {
		return "", "", err
	}
	return name, commit, nil
}

func gitRevParse(dir string, rev string) (string, error) {
	cmd := exec.Command("git", "rev-parse", rev)
	cmd.Dir = dir
	output, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("git rev-parse %s: %w\n%s", rev, err, strings.TrimSpace(string(output)))
	}
	return strings.TrimSpace(string(output)), nil
}

func cloneDependencyForManifest(dep checker.DependencyInfo) (string, func(), error) {
	if dep.Git == "" {
		return "", func() {}, nil
	}
	if dep.Tag == "" && dep.Commit == "" {
		return "", func() {}, fmt.Errorf("git dependency must specify tag or commit")
	}
	tmp, err := os.MkdirTemp("", "ard-add-dep-*")
	if err != nil {
		return "", func() {}, err
	}
	cleanup := func() { _ = os.RemoveAll(tmp) }
	cloneDir := filepath.Join(tmp, "repo")
	args := []string{"clone", "--no-checkout", dep.Git, cloneDir}
	if output, err := exec.Command("git", args...).CombinedOutput(); err != nil {
		cleanup()
		return "", func() {}, fmt.Errorf("git %s: %w\n%s", strings.Join(args, " "), err, strings.TrimSpace(string(output)))
	}
	checkoutRef := dep.Commit
	if dep.Tag != "" {
		checkoutRef = "refs/tags/" + dep.Tag
	}
	commit, err := gitRevParse(cloneDir, checkoutRef+"^{commit}")
	if err != nil {
		cleanup()
		return "", func() {}, err
	}
	cmd := exec.Command("git", "checkout", commit)
	cmd.Dir = cloneDir
	if output, err := cmd.CombinedOutput(); err != nil {
		cleanup()
		return "", func() {}, fmt.Errorf("git checkout %s: %w\n%s", commit, err, strings.TrimSpace(string(output)))
	}
	return cloneDir, cleanup, nil
}

func parseManifestName(path string) (string, bool) {
	document, err := manifest.ParseFile(path)
	if err != nil || document.Name == "" {
		return "", false
	}
	return document.Name, true
}

func isGitCommitish(ref string) bool {
	matched, _ := regexp.MatchString("^[0-9a-fA-F]{7,40}$", ref)
	return matched
}

func resolveGitLatestCommit(gitURL string) (string, error) {
	cmd := exec.Command("git", "ls-remote", gitURL, "HEAD")
	output, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("git ls-remote %s HEAD: %w\n%s", gitURL, err, strings.TrimSpace(string(output)))
	}
	fields := strings.Fields(string(output))
	if len(fields) == 0 {
		return "", fmt.Errorf("git ls-remote %s HEAD returned no commit", gitURL)
	}
	return fields[0], nil
}

func addDependencyToManifest(path string, dep checker.DependencyInfo) error {
	return replaceDependencyInManifest(path, nil, dep)
}

func replaceDependencyInManifest(path string, removeAliases []string, dep checker.DependencyInfo) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	entry := dependencyManifestEntry(dep)
	lines := strings.Split(string(data), "\n")
	start := -1
	end := len(lines)
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") {
			if trimmed == "[dependencies]" {
				start = i
				continue
			}
			if start >= 0 {
				end = i
				break
			}
		}
	}
	remove := map[string]bool{dep.Alias: true}
	for _, alias := range removeAliases {
		remove[alias] = true
	}
	if err := requireEditableDependencyDeclarations(data, lines, remove); err != nil {
		return err
	}
	if start < 0 {
		text := strings.TrimRight(string(data), "\n") + "\n\n[dependencies]\n" + entry + "\n"
		return os.WriteFile(path, []byte(text), 0o644)
	}
	updated := make([]string, 0, len(lines)+1)
	inserted := false
	for i, line := range lines {
		if i > start && i < end && manifestLineMatchesAnyAlias(line, remove) {
			if !inserted {
				updated = append(updated, entry)
				inserted = true
			}
			continue
		}
		if i == end && !inserted {
			updated = append(updated, entry)
			inserted = true
		}
		updated = append(updated, line)
	}
	if !inserted {
		updated = append(updated, entry)
	}
	return os.WriteFile(path, []byte(strings.Join(updated, "\n")), 0o644)
}

func manifestLineMatchesAnyAlias(line string, aliases map[string]bool) bool {
	alias, ok := editableDependencyLineAlias(line)
	return ok && aliases[alias]
}

func requireEditableDependencyDeclarations(data []byte, lines []string, aliases map[string]bool) error {
	document, err := manifest.Parse(data)
	if err != nil {
		return err
	}
	found := map[string]bool{}
	inDependencies := false
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") {
			inDependencies = trimmed == "[dependencies]"
			continue
		}
		if inDependencies {
			if alias, ok := editableDependencyLineAlias(line); ok {
				found[alias] = true
			}
		}
	}
	for alias := range aliases {
		if _, exists := document.Dependencies[alias]; exists && !found[alias] {
			return fmt.Errorf("dependency %q uses a TOML form that cannot be edited safely; rewrite it as a one-line inline table", alias)
		}
	}
	return nil
}

func editableDependencyLineAlias(line string) (string, bool) {
	trimmed := strings.TrimSpace(line)
	equals := strings.IndexByte(trimmed, '=')
	if equals < 1 {
		return "", false
	}
	key := strings.TrimSpace(trimmed[:equals])
	value := strings.TrimSpace(trimmed[equals+1:])
	if !strings.HasPrefix(value, "{") || !strings.Contains(value, "}") {
		return "", false
	}
	if len(key) >= 2 && key[0] == '\'' && key[len(key)-1] == '\'' {
		return key[1 : len(key)-1], true
	}
	if len(key) >= 2 && key[0] == '"' && key[len(key)-1] == '"' {
		unquoted, err := strconv.Unquote(key)
		return unquoted, err == nil
	}
	matched, _ := regexp.MatchString(`^[A-Za-z_][A-Za-z0-9_-]*$`, key)
	return key, matched
}

func removeDependencyFromManifest(path string, alias string) (bool, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return false, err
	}
	lines := strings.Split(string(data), "\n")
	start := -1
	end := len(lines)
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") {
			if trimmed == "[dependencies]" {
				start = i
				continue
			}
			if start >= 0 {
				end = i
				break
			}
		}
	}
	if err := requireEditableDependencyDeclarations(data, lines, map[string]bool{alias: true}); err != nil {
		return false, err
	}
	if start < 0 {
		return false, nil
	}
	removed := false
	updated := make([]string, 0, len(lines))
	for i, line := range lines {
		if i > start && i < end && manifestLineMatchesAnyAlias(line, map[string]bool{alias: true}) {
			removed = true
			continue
		}
		updated = append(updated, line)
	}
	if !removed {
		return false, nil
	}
	return true, os.WriteFile(path, []byte(strings.Join(updated, "\n")), 0o644)
}

func dependencyManifestEntry(dep checker.DependencyInfo) string {
	if dep.Tag != "" {
		return fmt.Sprintf("%s = { git = %q, tag = %q }", dep.Alias, dep.Git, dep.Tag)
	}
	return fmt.Sprintf("%s = { git = %q, commit = %q }", dep.Alias, dep.Git, dep.Commit)
}

// check checks the program at inputPath for the target its project names.
// A native program is also held to the ownership rules a native build
// holds it to, and fails on what would fail the build.
func check(inputPath string, options checker.BuildOptions) error {
	if targetFor("", inputPath) == targetNative {
		return checkNativeProgram(os.Stderr, inputPath, options)
	}
	_, err := frontend.LoadModuleWithOptions(inputPath, frontend.LoadOptions{Build: options})
	return err
}

type checkArgs struct {
	Input        string
	Platform     platform.Platform
	AllPlatforms bool
	// CC and CXX are the C and C++ compilers from --cc and --cxx.
	CC, CXX string
}

func parseCheckArgs(args []string) (checkArgs, error) {
	result := checkArgs{}
	seenPlatform := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch arg {
		case "--platform":
			target, err := parsePlatformFlag(args, i, seenPlatform)
			if err != nil {
				return checkArgs{}, err
			}
			seenPlatform = true
			result.Platform = target
			i++
		case "--all-platforms":
			result.AllPlatforms = true
		case "--cc", "--cxx":
			current := map[string]*string{"--cc": &result.CC, "--cxx": &result.CXX}[arg]
			value, err := parseCompilerFlag(args, i, *current)
			if err != nil {
				return checkArgs{}, err
			}
			*current = value
			i++
		default:
			if strings.HasPrefix(arg, "-") {
				return checkArgs{}, fmt.Errorf("unknown flag: %s", arg)
			}
			if result.Input != "" {
				return checkArgs{}, fmt.Errorf("unexpected argument: %s", arg)
			}
			result.Input = arg
		}
	}
	if seenPlatform && result.AllPlatforms {
		return checkArgs{}, fmt.Errorf("--platform and --all-platforms cannot be combined")
	}
	if result.AllPlatforms && (result.CC != "" || result.CXX != "") {
		flag := "--cc"
		if result.CC == "" {
			flag = "--cxx"
		}
		return checkArgs{}, fmt.Errorf("%s cannot be combined with --all-platforms: one C compiler cannot build for every platform", flag)
	}
	if result.Input == "" {
		return checkArgs{}, fmt.Errorf("expected filepath argument")
	}
	return result, nil
}

// parsePlatformFlag reads the value of a `--platform` flag at args[index].
func parsePlatformFlag(args []string, index int, seen bool) (platform.Platform, error) {
	if seen {
		return platform.Platform{}, fmt.Errorf("--platform may be provided only once")
	}
	if index+1 >= len(args) || args[index+1] == "" || strings.HasPrefix(args[index+1], "-") {
		return platform.Platform{}, fmt.Errorf("--platform requires <os>/<arch>")
	}
	return platform.Parse(args[index+1])
}

// parseCompilerFlag reads the command given to --cc or --cxx (ADR 0091) at
// args[index]. current is the value already read, if any.
func parseCompilerFlag(args []string, index int, current string) (string, error) {
	flag := args[index]
	if current != "" {
		return "", fmt.Errorf("%s may be provided only once", flag)
	}
	if index+1 >= len(args) || strings.TrimSpace(args[index+1]) == "" || strings.HasPrefix(args[index+1], "-") {
		return "", fmt.Errorf("%s requires a command", flag)
	}
	return args[index+1], nil
}

// checkAllPlatforms checks inputPath once for each distinct selection of its
// `#platform` declarations (ADR 0082) and reports whether every check passed.
func checkAllPlatforms(inputPath string) bool {
	host := platform.Detect(filepath.Dir(inputPath))
	targets, err := frontend.RepresentativePlatforms(inputPath, host)
	if err != nil {
		ReportError(os.Stderr, err)
		return false
	}
	names := make([]string, 0, len(targets))
	failed := false
	for _, target := range targets {
		names = append(names, target.String())
		if len(targets) > 1 {
			fmt.Fprintf(os.Stderr, "Checking for %s\n", target)
		}
		if err := check(inputPath, checker.BuildOptions{Platform: target}); err != nil {
			failed = true
			if !diagnostics.IsAlreadyReported(err) {
				ReportError(os.Stderr, err)
			}
		}
	}
	if failed {
		return false
	}
	fmt.Printf("✅ No errors found on %s\n", strings.Join(names, ", "))
	return true
}

func loadModule(inputPath string) (checker.Module, error) {
	result, err := frontend.LoadModule(inputPath)
	if err != nil {
		return nil, err
	}
	return result.Module, nil
}

type runArgs struct {
	Input       string
	Target      string
	Race        bool
	NoSourceMap bool
	CC, CXX     string
	ProgramArgs []string
}

func parseRunArgs(args []string) (runArgs, error) {
	// `ard run [--race] [--no-source-map] <file.ard> [program args...]` forwards
	// everything after the input file to the program verbatim, so run flags must
	// precede it.
	result := runArgs{}
	for len(args) > 0 {
		switch args[0] {
		case "--race":
			result.Race = true
			args = args[1:]
		case "--no-source-map":
			result.NoSourceMap = true
			args = args[1:]
		case "--cc", "--cxx":
			current := map[string]*string{"--cc": &result.CC, "--cxx": &result.CXX}[args[0]]
			value, err := parseCompilerFlag(args, 0, *current)
			if err != nil {
				return runArgs{}, err
			}
			*current = value
			args = args[2:]
		case "--target":
			if len(args) < 2 {
				return runArgs{}, fmt.Errorf("--target requires go or native")
			}
			target, err := parseTargetName(args[1])
			if err != nil {
				return runArgs{}, err
			}
			result.Target = target
			args = args[2:]
		default:
			goto doneFlags
		}
	}
doneFlags:
	if len(args) == 0 {
		return runArgs{}, fmt.Errorf("expected filepath argument")
	}
	inputPath := args[0]
	if strings.HasPrefix(inputPath, "-") {
		return runArgs{}, fmt.Errorf("unknown flag: %s", inputPath)
	}
	if inputPath == "" {
		return runArgs{}, fmt.Errorf("expected filepath argument")
	}
	result.Input = inputPath
	result.ProgramArgs = args[1:]
	return result, nil
}

type buildArgs struct {
	Input       string
	Output      string
	Target      string
	Release     bool
	Race        bool
	NoSourceMap bool
	Overrides   []checker.BuildOverride
	Platform    platform.Platform
	CC, CXX     string
}

func parseBuildArgs(args []string) (buildArgs, error) {
	result := buildArgs{}
	seenOutput := false
	seenRelease := false
	seenRace := false
	seenNoSourceMap := false
	seenPlatform := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch arg {
		case "--platform":
			target, err := parsePlatformFlag(args, i, seenPlatform)
			if err != nil {
				return buildArgs{}, err
			}
			seenPlatform = true
			result.Platform = target
			i++
		case "--out":
			if seenOutput {
				return buildArgs{}, fmt.Errorf("--out may be provided only once")
			}
			if i+1 >= len(args) || args[i+1] == "" || strings.HasPrefix(args[i+1], "-") {
				return buildArgs{}, fmt.Errorf("--out requires a path")
			}
			seenOutput = true
			result.Output = args[i+1]
			i++
		case "--target":
			if i+1 >= len(args) {
				return buildArgs{}, fmt.Errorf("--target requires go or native")
			}
			target, err := parseTargetName(args[i+1])
			if err != nil {
				return buildArgs{}, err
			}
			result.Target = target
			i++
		case "--release":
			if seenRelease {
				return buildArgs{}, fmt.Errorf("--release may be provided only once")
			}
			seenRelease = true
			result.Release = true
		case "--race":
			if seenRace {
				return buildArgs{}, fmt.Errorf("--race may be provided only once")
			}
			seenRace = true
			result.Race = true
		case "--no-source-map":
			if seenNoSourceMap {
				return buildArgs{}, fmt.Errorf("--no-source-map may be provided only once")
			}
			seenNoSourceMap = true
			result.NoSourceMap = true
		case "--define":
			if i+1 >= len(args) {
				return buildArgs{}, fmt.Errorf("--define requires name=value")
			}
			definition := args[i+1]
			name, value, ok := strings.Cut(definition, "=")
			if !ok || name == "" {
				return buildArgs{}, fmt.Errorf("--define requires name=value")
			}
			result.Overrides = append(result.Overrides, checker.BuildOverride{Name: name, Value: value})
			i++
		case "--cc", "--cxx":
			current := map[string]*string{"--cc": &result.CC, "--cxx": &result.CXX}[arg]
			value, err := parseCompilerFlag(args, i, *current)
			if err != nil {
				return buildArgs{}, err
			}
			*current = value
			i++
		default:
			if strings.HasPrefix(arg, "-") {
				return buildArgs{}, fmt.Errorf("unknown flag: %s", arg)
			}
			if result.Input == "" {
				result.Input = arg
				continue
			}
			return buildArgs{}, fmt.Errorf("unexpected argument: %s", arg)
		}
	}
	if result.Input == "" {
		return buildArgs{}, fmt.Errorf("expected filepath argument")
	}
	if result.Output == "" {
		result.Output = filepath.Base(strings.TrimSuffix(result.Input, filepath.Ext(result.Input)))
		if result.Output == "" || result.Output == "." || result.Output == string(filepath.Separator) {
			result.Output = "main"
		}
		if result.Platform.OS == "windows" {
			result.Output += ".exe"
		}
	}
	return result, nil
}

func parseFormatArgs(args []string) (string, bool, error) {
	inputPath := ""
	checkOnly := false
	for i := range args {
		arg := args[i]
		if arg == "--check" {
			checkOnly = true
			continue
		}
		if strings.HasPrefix(arg, "-") {
			return "", false, fmt.Errorf("unknown flag: %s", arg)
		}
		if inputPath == "" {
			inputPath = arg
			continue
		}
		return "", false, fmt.Errorf("unexpected argument: %s", arg)
	}
	if inputPath == "" {
		return "", false, fmt.Errorf("expected filepath argument")
	}
	return inputPath, checkOnly, nil
}

type testArgs struct {
	Input       string
	Filter      string
	FailFast    bool
	Race        bool
	NoSourceMap bool
	CC, CXX     string
}

func parseTestArgs(args []string) (testArgs, error) {
	result := testArgs{Input: "."}
	seenPath := false

	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch arg {
		case "--fail-fast":
			result.FailFast = true
		case "--race":
			result.Race = true
		case "--no-source-map":
			result.NoSourceMap = true
		case "--filter":
			if i+1 >= len(args) {
				return testArgs{}, fmt.Errorf("--filter requires a value")
			}
			result.Filter = args[i+1]
			i++
		case "--cc", "--cxx":
			current := map[string]*string{"--cc": &result.CC, "--cxx": &result.CXX}[arg]
			value, err := parseCompilerFlag(args, i, *current)
			if err != nil {
				return testArgs{}, err
			}
			*current = value
			i++
		default:
			if strings.HasPrefix(arg, "-") {
				return testArgs{}, fmt.Errorf("unknown flag: %s", arg)
			}
			if seenPath {
				return testArgs{}, fmt.Errorf("unexpected argument: %s", arg)
			}
			result.Input = arg
			seenPath = true
		}
	}

	return result, nil
}

func formatPath(inputPath string, checkOnly bool) ([]string, error) {
	fileInfo, err := os.Stat(inputPath)
	if err != nil {
		return nil, fmt.Errorf("error reading path %s - %w", inputPath, err)
	}

	if !fileInfo.IsDir() {
		changed, err := formatFile(inputPath, checkOnly)
		if err != nil {
			return nil, err
		}
		if changed {
			return []string{inputPath}, nil
		}
		return nil, nil
	}

	ardFiles := make([]string, 0)
	err = filepath.WalkDir(inputPath, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			if entry.Name() == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		if filepath.Ext(path) == ".ard" {
			ardFiles = append(ardFiles, path)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("error walking directory %s - %w", inputPath, err)
	}

	changedPaths := make([]string, 0)
	for _, filePath := range ardFiles {
		changed, fileErr := formatFile(filePath, checkOnly)
		if fileErr != nil {
			return nil, fileErr
		}
		if changed {
			changedPaths = append(changedPaths, filePath)
		}
	}
	return changedPaths, nil
}

func formatFile(inputPath string, checkOnly bool) (bool, error) {
	sourceCode, err := os.ReadFile(inputPath)
	if err != nil {
		return false, fmt.Errorf("error reading file %s - %w", inputPath, err)
	}

	formatted, err := formatter.Format(sourceCode, inputPath)
	if err != nil {
		return false, fmt.Errorf("error formatting file %s - %w", inputPath, err)
	}
	changed := !bytes.Equal(sourceCode, formatted)
	if !changed || checkOnly {
		return changed, nil
	}

	fileInfo, err := os.Stat(inputPath)
	if err != nil {
		return false, fmt.Errorf("error reading file info %s - %w", inputPath, err)
	}

	if err := os.WriteFile(inputPath, formatted, fileInfo.Mode()); err != nil {
		return false, fmt.Errorf("error writing file %s - %w", inputPath, err)
	}

	return true, nil
}

type discoveredTest struct {
	displayPath string
	modulePath  string
	name        string
}

type loadedGoTestModule struct {
	module checker.Module
	tests  []discoveredTest
}

type testStatus string

const (
	testPass  testStatus = "pass"
	testFail  testStatus = "fail"
	testPanic testStatus = "panic"
)

func (s testStatus) symbol() string {
	switch s {
	case testPass:
		return "✓"
	case testFail:
		return "✗"
	case testPanic:
		return "!"
	default:
		return "?"
	}
}

type testOutcome struct {
	test     discoveredTest
	status   testStatus
	message  string
	duration time.Duration
}

func runTests(inputPath, filter string, failFast bool) bool {
	return runGoTests(testArgs{Input: inputPath, Filter: filter, FailFast: failFast})
}

func runGoTests(args testArgs) bool {
	inputPath, filter, failFast := args.Input, args.Filter, args.FailFast
	profile := newPipelineProfile("test go")
	defer profile.Print()

	var files []string
	if err := profile.Time("test.discover_files", func() error {
		var discoverErr error
		files, discoverErr = discoverTestFiles(inputPath)
		return discoverErr
	}); err != nil {
		ReportError(os.Stderr, err)
		return false
	}

	if err := checkRaceFirst(args.Race, inputPath, platform.Platform{}); err != nil {
		ReportError(os.Stderr, err)
		return false
	}
	loadedModules, projectInfo, err := loadGoTestModules(profile, inputPath, files, filter, checker.BuildOptions{CC: args.CC, CXX: args.CXX, Race: args.Race})
	if err != nil {
		ReportError(os.Stderr, err)
		return false
	}

	modules := make([]checker.Module, 0, len(loadedModules))
	tests := make([]discoveredTest, 0)
	for _, loaded := range loadedModules {
		// A file without tests is linked in only for the exports it reaches,
		// which the header C sources include declares (ADR 0092).
		if len(loaded.tests) == 0 && !loaded.module.Program().ReachesExports() {
			continue
		}
		modules = append(modules, loaded.module)
		tests = append(tests, loaded.tests...)
	}
	if len(tests) == 0 {
		fmt.Println("No tests found")
		return true
	}

	var program *air.Program
	if err := profile.Time("air.lower_and_validate", func() error {
		var lowerErr error
		program, lowerErr = air.LowerModulesWithTests(modules)
		return lowerErr
	}); err != nil {
		ReportError(os.Stderr, err)
		return false
	}
	if err := profile.Time("air.revalidate", func() error {
		return air.Validate(program)
	}); err != nil {
		ReportError(os.Stderr, err)
		return false
	}
	var goTests []gotarget.TestCase
	if err := profile.Time("test.resolve_cases", func() error {
		var resolveErr error
		goTests, resolveErr = goTestCasesForDiscovered(program, tests)
		return resolveErr
	}); err != nil {
		ReportError(os.Stderr, err)
		return false
	}
	var stageObserver gotarget.StageObserver
	if profile != nil {
		stageObserver = profile.Observe
	}
	if os.Getenv("CI") == "" && os.Getenv("TERM") != "dumb" && term.IsTerminal(int(os.Stdout.Fd())) && term.IsTerminal(int(os.Stderr.Fd())) {
		fmt.Fprintln(os.Stderr, "Building test runner…")
		stageObserver = func(stage string, elapsed time.Duration, err error) {
			profile.Observe(stage, elapsed, err)
			if stage == "go.compile_link" && err == nil {
				fmt.Fprintln(os.Stderr, "Running tests…")
			}
		}
	}
	goOutcomes, err := gotarget.RunTestsWithOptions(program, []string{"ard", "test", inputPath}, goTests, gotarget.TestOptions{FailFast: failFast, Race: args.Race, NoSourceMap: args.NoSourceMap, Observer: stageObserver}, projectInfo)
	// A detected race fails the run as a whole; report the outcomes first so the
	// race does not hide which tests passed or failed.
	raceDetected := errors.Is(err, gotarget.ErrDataRaceDetected)
	if err != nil && !raceDetected {
		ReportError(os.Stderr, err)
		return false
	}

	testsPassed := true
	if err := profile.Time("test.report", func() error {
		outcomes := make([]testOutcome, 0, len(goOutcomes))
		byName := map[string]discoveredTest{}
		for _, test := range tests {
			byName[test.displayName()] = test
		}
		for _, goOutcome := range goOutcomes {
			test, ok := byName[goOutcome.DisplayName]
			if !ok {
				test = discoveredTest{displayPath: strings.TrimSuffix(filepath.Clean(inputPath), filepath.Ext(inputPath)), name: goOutcome.Name}
			}
			outcome := testOutcome{test: test, message: goOutcome.Message, duration: goOutcome.Duration}
			switch goOutcome.Status {
			case "pass":
				outcome.status = testPass
			case "fail":
				outcome.status = testFail
			default:
				outcome.status = testPanic
			}
			outcomes = append(outcomes, outcome)
			if failFast && outcome.status != testPass {
				break
			}
		}

		reportTestResults(os.Stdout, outcomes, os.Getenv(testWatchSummaryEnv) == "1")
		for _, outcome := range outcomes {
			if outcome.status != testPass {
				testsPassed = false
				break
			}
		}
		if unattributedRace(raceDetected, goOutcomes) {
			ReportError(os.Stderr, gotarget.ErrDataRaceDetected)
			testsPassed = false
		}
		return nil
	}); err != nil {
		ReportError(os.Stderr, err)
		return false
	}
	return testsPassed
}

func loadGoTestModules(profile *pipelineProfile, inputPath string, files []string, filter string, options checker.BuildOptions) ([]loadedGoTestModule, *checker.ProjectInfo, error) {
	startDir := inputPath
	if info, err := os.Stat(inputPath); err != nil || !info.IsDir() {
		startDir = filepath.Dir(inputPath)
	}
	var resolver *checker.ModuleResolver
	if err := profile.Time("test.init_resolver", func() error {
		var resolverErr error
		resolver, resolverErr = checker.NewModuleResolverWithOptions(startDir, options)
		return resolverErr
	}); err != nil {
		return nil, nil, err
	}
	if err := profile.Time("test.verify_dependencies", func() error {
		return checker.VerifyDependencies(startDir)
	}); err != nil {
		return nil, nil, err
	}
	projectInfo := resolver.GetProjectInfo()
	var goResolver *checker.GoPackagesResolver
	if err := profile.Time("frontend.init_go_resolver", func() error {
		goResolver = checker.NewGoPackagesResolver(projectInfo.RootPath, projectInfo.Go.BuildTags)
		goResolver.DependencyModuleRoots = checker.DependencyGoModuleRoots(projectInfo)
		goResolver.UseProjectCToolchain(projectInfo)
		return nil
	}); err != nil {
		return nil, projectInfo, err
	}
	// Load every test module's Go imports in one go/packages session so all
	// Go types share a single go/types universe (ADR 0044).
	scanEntries := make([]checker.GoImportScanEntry, 0, len(files))
	parsedFiles := make(map[string]*parse.Program, len(files))
	if err := profile.Time("frontend.parse_discovered_files", func() error {
		for _, path := range files {
			program, err := parseTestFile(path)
			if err != nil {
				return err
			}
			parsedFiles[path] = program
			scanEntries = append(scanEntries, checker.GoImportScanEntry{Program: program, ModulePath: goTestModulePath(projectInfo, path)})
		}
		return nil
	}); err != nil {
		return nil, projectInfo, err
	}
	var foreignImports checker.ForeignImports
	if err := profile.Time("frontend.collect_go_imports", func() error {
		foreignImports = checker.CollectForeignImports(resolver, scanEntries...)
		return nil
	}); err != nil {
		return nil, projectInfo, err
	}
	if err := profile.Time("frontend.load_go_packages", func() error {
		return goResolver.PrimeImports(resolver, foreignImports)
	}); err != nil {
		return nil, projectInfo, fmt.Errorf("error loading Go packages: %w", err)
	}
	loaded := make([]loadedGoTestModule, 0, len(files))
	if err := profile.Time("frontend.check_discovered_modules", func() error {
		// Diagnostics are rendered once for the whole run so collapsed-warning
		// summaries cover every test file in a single line each (#529).
		root := startDir
		if projectInfo != nil && projectInfo.RootPath != "" {
			root = projectInfo.RootPath
		}
		var collected []checker.Diagnostic
		for _, path := range files {
			checked := checkGoTestModule(path, parsedFiles[path], resolver, projectInfo, goResolver)
			collected = append(collected, checked.Diagnostics...)
			if checked.HasErrors() {
				if err := renderTestDiagnostics(collected, root); err != nil {
					return err
				}
				return diagnostics.AlreadyReported(fmt.Errorf("type errors"))
			}
			module := checked.Module
			loaded = append(loaded, loadedGoTestModule{
				module: module,
				tests:  collectTests(module, path, filter),
			})
		}
		// The test files are checked one at a time but linked into one
		// program, where C has one namespace for their exports.
		modules := make([]checker.Module, len(loaded))
		for i := range loaded {
			modules[i] = loaded[i].module
		}
		if duplicates := checker.DuplicateExports(modules); len(duplicates) > 0 {
			collected = append(collected, duplicates...)
			if err := renderTestDiagnostics(collected, root); err != nil {
				return err
			}
			return diagnostics.AlreadyReported(fmt.Errorf("type errors"))
		}
		return renderTestDiagnostics(collected, root)
	}); err != nil {
		return nil, projectInfo, err
	}
	return loaded, projectInfo, nil
}

// checkGoTestModule checks a test file as an entry module. Entries share the
// resolver's import cache, so a project module that is both a test file and
// another test file's import is checked, and its diagnostics reported, once.
func checkGoTestModule(path string, program *parse.Program, resolver *checker.ModuleResolver, projectInfo *checker.ProjectInfo, goResolver checker.GoPackageResolver) checker.EntryResult {
	return checkTestModule(path, program, resolver, projectInfo, checker.CheckOptions{GoResolver: goResolver})
}

// parseTestFile parses a test file, reporting what is wrong with one that
// does not parse.
func parseTestFile(path string) (*parse.Program, error) {
	sourceCode, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("error reading file %s - %v", path, err)
	}
	result := parse.Parse(sourceCode, path)
	if len(result.Errors) > 0 {
		if err := diagnostics.RenderParseErrors(os.Stderr, path, result.Errors); err != nil {
			return nil, fmt.Errorf("render parse diagnostics: %w", err)
		}
		return nil, diagnostics.AlreadyReported(fmt.Errorf("parse errors"))
	}
	return result.Program, nil
}

// checkTestModule checks a test file as an entry module for the target the
// options are for.
func checkTestModule(path string, program *parse.Program, resolver *checker.ModuleResolver, projectInfo *checker.ProjectInfo, options checker.CheckOptions) checker.EntryResult {
	modulePath := goTestModulePath(projectInfo, path)
	filePath := path
	if projectInfo != nil && projectInfo.RootPath != "" {
		absPath, err := filepath.Abs(path)
		if err == nil {
			if rel, err := filepath.Rel(projectInfo.RootPath, absPath); err == nil {
				filePath = rel
			}
		}
	}
	options.ModulePath = modulePath
	return checker.CheckEntry(path, filePath, program, resolver, options)
}

// renderTestDiagnostics renders the diagnostics collected across every test
// file of a run at once, so collapsed-warning summaries cover the whole run.
func renderTestDiagnostics(collected []checker.Diagnostic, root string) error {
	if len(collected) == 0 {
		return nil
	}
	displayRoot, err := os.Getwd()
	if err != nil {
		displayRoot = root
	}
	if err := diagnostics.RenderRelative(os.Stderr, collected, root, displayRoot); err != nil {
		return fmt.Errorf("render diagnostics: %w", err)
	}
	return nil
}

func goTestModulePath(projectInfo *checker.ProjectInfo, filePath string) string {
	cleaned, err := filepath.Abs(filepath.Clean(filePath))
	if err != nil {
		cleaned = filepath.Clean(filePath)
	}
	if projectInfo == nil || projectInfo.RootPath == "" {
		return strings.TrimSuffix(cleaned, filepath.Ext(cleaned))
	}
	if modulePath, ok := stdlibModulePathForTestFile(projectInfo.RootPath, cleaned); ok {
		return modulePath
	}
	rel, err := filepath.Rel(projectInfo.RootPath, cleaned)
	if err != nil {
		return strings.TrimSuffix(cleaned, filepath.Ext(cleaned))
	}
	rel = filepath.ToSlash(strings.TrimSuffix(rel, filepath.Ext(rel)))
	if rel == "" || strings.HasPrefix(rel, "../") {
		return strings.TrimSuffix(cleaned, filepath.Ext(cleaned))
	}
	return projectInfo.ProjectName + "/" + rel
}

func goTestCasesForDiscovered(program *air.Program, tests []discoveredTest) ([]gotarget.TestCase, error) {
	functions, err := testFunctionsForDiscovered(program, tests)
	if err != nil {
		return nil, err
	}
	goTests := make([]gotarget.TestCase, 0, len(tests))
	for i, test := range tests {
		goTests = append(goTests, gotarget.TestCase{Name: test.name, DisplayName: test.displayName(), Function: functions[i]})
	}
	return goTests, nil
}

// testFunctionsForDiscovered returns the lowered function of each test, in
// the order of tests.
func testFunctionsForDiscovered(program *air.Program, tests []discoveredTest) ([]air.FunctionID, error) {
	byModuleAndName := map[string]air.FunctionID{}
	for _, airTest := range program.Tests {
		if airTest.Function < 0 || int(airTest.Function) >= len(program.Functions) {
			continue
		}
		fn := program.Functions[airTest.Function]
		if fn.Module < 0 || int(fn.Module) >= len(program.Modules) {
			continue
		}
		modulePath := program.Modules[fn.Module].Path
		byModuleAndName[testLookupKey(modulePath, airTest.Name)] = airTest.Function
	}

	functions := make([]air.FunctionID, 0, len(tests))
	for _, test := range tests {
		fnID, ok := byModuleAndName[testLookupKey(test.modulePath, test.name)]
		if !ok {
			return nil, fmt.Errorf("test not found: %s", test.displayName())
		}
		functions = append(functions, fnID)
	}
	return functions, nil
}

func testLookupKey(modulePath string, name string) string {
	return modulePath + "\x00" + name
}

func stdlibModulePathForTestFile(root, filePath string) (string, bool) {
	root = filepath.Clean(root)
	filePath = filepath.Clean(filePath)
	if filepath.Base(root) != "std_lib" || filepath.Ext(filePath) != ".ard" {
		return "", false
	}
	rel, err := filepath.Rel(root, filePath)
	if err != nil {
		return "", false
	}
	rel = filepath.ToSlash(strings.TrimSuffix(rel, ".ard"))
	if rel == "" || strings.HasPrefix(rel, "../") {
		return "", false
	}
	return "ard/" + rel, true
}

func discoverTestFiles(inputPath string) ([]string, error) {
	info, err := os.Stat(inputPath)
	if err != nil {
		return nil, fmt.Errorf("error reading path %s - %w", inputPath, err)
	}

	if !info.IsDir() {
		if filepath.Ext(inputPath) != ".ard" {
			return nil, fmt.Errorf("expected an .ard file or directory: %s", inputPath)
		}
		return []string{filepath.Clean(inputPath)}, nil
	}

	inputPath = filepath.Clean(inputPath)
	files := make([]string, 0)
	seen := make(map[string]struct{})
	err = filepath.WalkDir(inputPath, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			if path == inputPath {
				return nil
			}
			if strings.HasPrefix(entry.Name(), ".") {
				return filepath.SkipDir
			}
			if _, manifestErr := os.Stat(filepath.Join(path, "ard.toml")); manifestErr == nil {
				return filepath.SkipDir
			} else if !os.IsNotExist(manifestErr) {
				return manifestErr
			}
			return nil
		}
		if filepath.Ext(path) != ".ard" {
			return nil
		}
		cleaned := filepath.Clean(path)
		if _, ok := seen[cleaned]; ok {
			return nil
		}
		seen[cleaned] = struct{}{}
		files = append(files, cleaned)
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(files)
	return files, nil
}

func collectTests(module checker.Module, filePath string, filter string) []discoveredTest {
	program := module.Program()
	if program == nil {
		return nil
	}

	displayPath := strings.TrimSuffix(filepath.Clean(filePath), filepath.Ext(filePath))
	tests := make([]discoveredTest, 0)
	for _, stmt := range program.Statements {
		fn, ok := stmt.Expr.(*checker.FunctionDef)
		if !ok || !fn.IsTest {
			continue
		}
		test := discoveredTest{
			displayPath: displayPath,
			modulePath:  module.Path(),
			name:        fn.Name,
		}
		if filter != "" && !strings.Contains(test.displayName(), filter) {
			continue
		}
		tests = append(tests, test)
	}
	return tests
}

func (t discoveredTest) displayName() string {
	return fmt.Sprintf("%s::%s", t.displayPath, t.name)
}

// unattributedRace reports whether the race detector failed the test run
// without any test being marked as racing, so the outcomes alone would not
// show the race.
func unattributedRace(raceDetected bool, outcomes []gotarget.TestOutcome) bool {
	if !raceDetected {
		return false
	}
	for _, outcome := range outcomes {
		if outcome.Race {
			return false
		}
	}
	return true
}

func reportTestResults(w io.Writer, outcomes []testOutcome, boxedSummary bool) {
	passed := 0
	failed := 0
	panicked := 0
	for i, outcome := range outcomes {
		if i == 0 || outcome.test.displayPath != outcomes[i-1].test.displayPath {
			if i > 0 {
				fmt.Fprintln(w)
			}
			fmt.Fprintln(w, outcome.test.displayPath)
		}
		fmt.Fprintf(w, "  %s  %s (%s)\n", outcome.status.symbol(), outcome.test.displayName(), outcome.duration)
		if outcome.message != "" && outcome.status != testPass {
			for line := range strings.SplitSeq(outcome.message, "\n") {
				fmt.Fprintf(w, "    %s\n", line)
			}
		}
		switch outcome.status {
		case testPass:
			passed++
		case testFail:
			failed++
		case testPanic:
			panicked++
		}
	}
	if boxedSummary {
		fmt.Fprintf(w, "\n[ %d passed │ %d failed │ %d panicked ]\n", passed, failed, panicked)
		return
	}
	fmt.Fprintf(w, "\n%d passed; %d failed; %d panicked\n", passed, failed, panicked)
}

func buildGoBinary(inputPath string, outputPath string) (string, error) {
	return buildGoBinaryWithOptions(inputPath, outputPath, checker.BuildOptions{}, false, false)
}

// checkRaceFirst, for a --race command, reports a platform without a race
// detector before the program is checked: the checker resolves Go packages
// with -race, and would report it less clearly at every Go import.
func checkRaceFirst(race bool, input string, target platform.Platform) error {
	if !race {
		return nil
	}
	dir := input
	if info, err := os.Stat(input); err == nil && !info.IsDir() {
		dir = filepath.Dir(input)
	}
	return gotarget.CheckRaceDetector(dir, target)
}

func buildGoBinaryWithOptions(inputPath string, outputPath string, buildOptions checker.BuildOptions, race bool, noSourceMap bool) (string, error) {
	buildOptions.Race = race
	if err := checkRaceFirst(race, inputPath, buildOptions.Platform); err != nil {
		return "", err
	}
	profile := newPipelineProfile("build go")
	defer profile.Print()
	var loaded *frontend.LoadResult
	if err := profile.Time("frontend.load_module", func() error {
		var loadErr error
		loaded, loadErr = frontend.LoadModuleWithOptions(inputPath, frontend.LoadOptions{Build: buildOptions})
		return loadErr
	}); err != nil {
		return "", err
	}
	var program *air.Program
	if err := profile.Time("air.lower", func() error {
		var lowerErr error
		program, lowerErr = air.Lower(loaded.Module)
		return lowerErr
	}); err != nil {
		return "", err
	}
	if err := profile.Time("air.validate", func() error {
		return air.Validate(program)
	}); err != nil {
		return "", err
	}
	if err := validateEntrypoint(profile, inputPath, program); err != nil {
		return "", err
	}
	if outputPath == "" {
		outputPath = filepath.Base(strings.TrimSuffix(inputPath, filepath.Ext(inputPath)))
		if outputPath == "" || outputPath == "." || outputPath == string(filepath.Separator) {
			outputPath = "main"
		}
	}
	var builtPath string
	var stageObserver gotarget.StageObserver
	if profile != nil {
		stageObserver = profile.Observe
	}
	if err := profile.Time("go.build", func() error {
		var buildErr error
		builtPath, buildErr = gotarget.BuildProgramWithOptions(program, outputPath, gotarget.BuildOptions{Release: buildOptions.Release, Race: race, NoSourceMap: noSourceMap}, stageObserver, loaded.ProjectInfo)
		return buildErr
	}); err != nil {
		return "", err
	}
	return builtPath, nil
}

// validateEntrypoint requires the program run or built from inputPath to
// define a valid `main`, its only entry point (#533).
func validateEntrypoint(profile *pipelineProfile, inputPath string, program *air.Program) error {
	return profile.Time("air.validate_entrypoint", func() error {
		if program.Entry == air.NoFunction {
			return fmt.Errorf("%s has no `main` function; define `fn main()` as the program's entry point", inputPath)
		}
		return air.ValidateEntrypointSignature(program)
	})
}

const pipelineProfileEnvVar = "ARD_PIPELINE_PROFILE"

type pipelineProfile struct {
	scope   string
	started time.Time
	stages  []pipelineProfileStage
}

type pipelineProfileStage struct {
	name string
	dur  time.Duration
}

func newPipelineProfile(scope string) *pipelineProfile {
	if !pipelineProfilingEnabled() {
		return nil
	}
	return &pipelineProfile{scope: scope, started: time.Now()}
}

func pipelineProfilingEnabled() bool {
	raw, ok := os.LookupEnv(pipelineProfileEnvVar)
	if !ok {
		return false
	}
	raw = strings.TrimSpace(strings.ToLower(raw))
	return raw != "" && raw != "0" && raw != "false" && raw != "off"
}

func (p *pipelineProfile) Time(name string, fn func() error) error {
	if p == nil {
		return fn()
	}
	started := time.Now()
	err := fn()
	p.Observe(name, time.Since(started), err)
	return err
}

func (p *pipelineProfile) Observe(name string, duration time.Duration, _ error) {
	if p == nil {
		return
	}
	p.stages = append(p.stages, pipelineProfileStage{name: name, dur: duration})
}

func (p *pipelineProfile) Print() {
	if p == nil {
		return
	}
	fmt.Fprintln(os.Stderr, p.Report())
}

func (p *pipelineProfile) Report() string {
	if p == nil {
		return ""
	}
	var out strings.Builder
	fmt.Fprintf(&out, "[ard pipeline profile: %s]\n", p.scope)
	fmt.Fprintf(&out, "total=%s\n", time.Since(p.started).Round(time.Microsecond))
	for _, stage := range p.stages {
		fmt.Fprintf(&out, "%s=%s\n", stage.name, stage.dur.Round(time.Microsecond))
	}
	return strings.TrimRight(out.String(), "\n")
}
