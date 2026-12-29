package checker

import (
	"archive/tar"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"

	"slices"

	"github.com/akonwi/ard/compiler/ardcache"
	"github.com/akonwi/ard/compiler/manifest"
	"github.com/akonwi/ard/compiler/parse"
	"github.com/akonwi/ard/compiler/platform"
	"github.com/akonwi/ard/compiler/version"
)

// ProjectInfo holds information about the current project
type ProjectInfo struct {
	RootPath      string                    // absolute path to project root
	ProjectName   string                    // project name from ard.toml or directory name
	Dependencies  map[string]DependencyInfo // dependency aliases from ard.toml
	Go            GoProjectConfig
	Build         manifest.BuildConfig
	RootPackageID string
	Packages      map[string]PackageInfo
	// Platform is the explicit target platform for this invocation, as from
	// `--target`. When unset, Go tooling uses its default platform.
	Platform platform.Platform
	// Platforms holds the root project's `[platforms.<os>]` settings from
	// ard.toml, such as minimum OS versions (ADR 0091). Dependencies'
	// settings are not read.
	Platforms map[string]manifest.PlatformConfig
	// CC and CXX are the C and C++ compilers from --cc and --cxx for this
	// invocation (ADR 0091). Empty means Ard chooses.
	CC, CXX string
	// Race reports a build with Go's race detector.
	Race bool
	// CModuleRoots maps the Go modules Ard generated for the program's C
	// imports to their directories (ADR 0092). Checking sets it.
	CModuleRoots map[string]string
}

type GoProjectConfig struct {
	BuildTags []string
	Imports   map[string]string
}

type DependencyInfo struct {
	Alias      string
	SourcePath string // original local path for path dependencies
	Git        string
	Tag        string
	Commit     string
	// Dir is a Git dependency's package directory within its repository,
	// or "" for the repository root.
	Dir       string
	Requested string
	Integrity string
	RootPath  string // source root used by resolver: path dependency or locked cache checkout
	PackageID string
	Name      string
	// LockDrift describes how ard.lock disagrees with this dependency's
	// ard.toml entry, or is empty when they match (#542). A path dependency
	// still resolves from its path; a drifted Git dependency fails to resolve.
	LockDrift string
	// StaleGitPin marks a path dependency whose checkout declares a Git
	// dependency at a different ref than ard.lock pins. Builds would compile
	// the pinned ref, so they fail like a drifted Git dependency.
	StaleGitPin bool
}

type PackageInfo struct {
	ID           string
	Name         string
	RootPath     string
	Dependencies map[string]string
	Git          string
	Commit       string
	Dir          string
	Requested    string
	Integrity    string
	Path         string
}

type LockFile struct {
	Version  int             `json:"version"`
	Root     string          `json:"root"`
	Packages []LockedPackage `json:"packages"`
}

type LockedPackage struct {
	ID           string            `json:"id"`
	Name         string            `json:"name"`
	Path         string            `json:"path,omitempty"`
	Git          string            `json:"git,omitempty"`
	Commit       string            `json:"commit,omitempty"`
	Dir          string            `json:"dir,omitempty"`
	Requested    string            `json:"requested,omitempty"`
	Integrity    string            `json:"integrity,omitempty"`
	Dependencies map[string]string `json:"dependencies,omitempty"`
}

// ModuleResolver handles finding and loading user modules
type ModuleResolver struct {
	project         *ProjectInfo
	moduleCache     map[string]Module         // cache loaded modules by file path
	astCache        map[string]*parse.Program // cache parsed ASTs by file path
	overlays        map[string]string         // unsaved source text by resolved file path
	loadingChain    []string                  // track canonical module paths currently being loaded for circular dependency detection
	modulePackages  map[string]string         // canonical module path -> package ID
	goImportAliases map[string]goImportAliasesResult
	buildModule     Module

	platformOnce sync.Once
	platform     platform.Platform

	embedMu                  sync.Mutex
	embeddedResources        map[string]EmbeddedResource
	embeddedPatternSets      map[string]EmbeddedFileSet
	embeddedExactReferences  map[string]bool
	embeddedSetIdentities    map[string]bool
	embeddedProgramBytes     int
	embeddedProgramFileCount int

	// failedModules are the files of modules whose check had errors, by file
	// path. Their errors are reported where they were first imported; another
	// import of one fails without checking or reporting it again.
	failedModules map[string]bool
}

type goImportAliasesResult struct {
	aliases map[string]string
	err     error
}

type ResolvedImport struct {
	FilePath   string
	ModulePath string
	PackageID  string
}

// FindProjectRoot walks up the directory tree to find ard.toml or falls back to directory name
func FindProjectRoot(startPath string) (*ProjectInfo, error) {
	absPath, err := filepath.Abs(startPath)
	if err != nil {
		return nil, fmt.Errorf("failed to get absolute path: %w", err)
	}

	current := absPath
	for {
		// Check for ard.toml file
		tomlPath := filepath.Join(current, "ard.toml")
		manifestInfo, statErr := os.Lstat(tomlPath)
		if statErr == nil {
			if manifestInfo.Mode()&os.ModeSymlink != 0 {
				return nil, fmt.Errorf("package manifest must not be a symlink: %s", tomlPath)
			}
			current, err = validatePackageRoot(current)
			if err != nil {
				return nil, err
			}
			document, err := manifest.ParseFile(tomlPath)
			if err != nil {
				return nil, fmt.Errorf("failed to parse ard.toml: %w", err)
			}
			projectName := document.Name
			if projectName == "" {
				return nil, fmt.Errorf("failed to parse ard.toml: no project name found in ard.toml")
			}
			if document.Ard == "" {
				return nil, fmt.Errorf("ard.toml is missing required field: ard (e.g. ard = \">= 0.13.0\")")
			}
			if err := version.CheckVersion(document.Ard); err != nil {
				return nil, err
			}

			dependencies := projectDependencies(document.Dependencies, current)
			goConfig := GoProjectConfig{BuildTags: append([]string(nil), document.Go.BuildTags...), Imports: copyStringMap(document.Go.Imports)}
			rootPackageID := "root"
			packages := map[string]PackageInfo{
				rootPackageID: {
					ID:           rootPackageID,
					Name:         projectName,
					RootPath:     current,
					Path:         ".",
					Dependencies: map[string]string{},
				},
			}
			if lock, ok, err := ReadDependencyLock(current); err != nil {
				return nil, fmt.Errorf("failed to parse ard.lock: %w", err)
			} else if ok {
				rootPackageID, packages, dependencies = applyDependencyLock(current, projectName, dependencies, lock)
			}
			addPathDependencyPackages(packages, rootPackageID, dependencies)

			return &ProjectInfo{
				RootPath:      current,
				ProjectName:   projectName,
				Dependencies:  dependencies,
				Go:            goConfig,
				Build:         document.Build,
				Platforms:     document.Platforms,
				RootPackageID: rootPackageID,
				Packages:      packages,
			}, nil
		} else if !errors.Is(statErr, os.ErrNotExist) {
			return nil, fmt.Errorf("failed to inspect package manifest %s: %w", tomlPath, statErr)
		}

		// Move up one directory
		parent := filepath.Dir(current)
		if parent == current {
			// Reached filesystem root, use directory name as fallback
			rootPath, err := validatePackageRoot(absPath)
			if err != nil {
				return nil, err
			}
			dirName := filepath.Base(rootPath)
			return &ProjectInfo{
				RootPath:      rootPath,
				ProjectName:   dirName,
				Dependencies:  map[string]DependencyInfo{},
				RootPackageID: "root",
				Packages: map[string]PackageInfo{
					"root": {ID: "root", Name: dirName, RootPath: rootPath, Path: ".", Dependencies: map[string]string{}},
				},
			}, nil
		}
		current = parent
	}
}

func validatePackageRoot(rootPath string) (string, error) {
	absPath, err := filepath.Abs(rootPath)
	if err != nil {
		return "", fmt.Errorf("failed to get absolute package root path: %w", err)
	}
	info, err := os.Lstat(absPath)
	if err != nil {
		return "", fmt.Errorf("failed to inspect package root %s: %w", absPath, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("package root must not be a symlink: %s", absPath)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("package root is not a directory: %s", absPath)
	}
	manifestPath := filepath.Join(absPath, "ard.toml")
	manifestInfo, err := os.Lstat(manifestPath)
	if err == nil && manifestInfo.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("package manifest must not be a symlink: %s", manifestPath)
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("failed to inspect package manifest %s: %w", manifestPath, err)
	}
	return absPath, nil
}

func parseProjectName(tomlPath string) (string, error) {
	document, err := manifest.ParseFile(tomlPath)
	if err != nil {
		return "", err
	}
	if document.Name == "" {
		return "", fmt.Errorf("no project name found in ard.toml")
	}
	return document.Name, nil
}

func parseProjectDependencies(tomlPath string, projectRoot string) (map[string]DependencyInfo, error) {
	document, err := manifest.ParseFile(tomlPath)
	if err != nil {
		return nil, err
	}
	return projectDependencies(document.Dependencies, projectRoot), nil
}

func projectDependencies(declarations map[string]manifest.Dependency, projectRoot string) map[string]DependencyInfo {
	deps := make(map[string]DependencyInfo, len(declarations))
	for alias, declaration := range declarations {
		dep := DependencyInfo{
			Alias:  alias,
			Name:   alias,
			Git:    declaration.Git,
			Tag:    declaration.Tag,
			Commit: declaration.Commit,
			Dir:    declaration.Dir,
		}
		if declaration.Path != "" {
			dep.SourcePath = declaration.Path
			if !filepath.IsAbs(dep.SourcePath) {
				dep.SourcePath = filepath.Clean(filepath.Join(projectRoot, dep.SourcePath))
			}
			dep.RootPath = dep.SourcePath
			dep.PackageID = "path:" + dep.SourcePath
		}
		if dep.Tag != "" {
			dep.Requested = dep.Tag
		}
		if dep.Commit != "" {
			dep.Requested = dep.Commit
		}
		if dep.SourcePath == "" && dep.Git == "" {
			continue
		}
		deps[alias] = dep
	}
	return deps
}

func ReadDependencyLock(projectRoot string) (LockFile, bool, error) {
	path := filepath.Join(projectRoot, "ard.lock")
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return LockFile{}, false, nil
	}
	if err != nil {
		return LockFile{}, false, err
	}
	var lock LockFile
	if err := json.Unmarshal(data, &lock); err != nil {
		return LockFile{}, false, err
	}
	if lock.Version == 0 {
		lock.Version = 1
	}
	if lock.Root == "" {
		lock.Root = "root"
	}
	lock = normalizeLockPackageIDs(lock)
	return lock, true, nil
}

func normalizeLockPackageIDs(lock LockFile) LockFile {
	rootDepIDs := map[string]bool{}
	for _, pkg := range lock.Packages {
		if pkg.ID == lock.Root {
			for _, depID := range pkg.Dependencies {
				rootDepIDs[depID] = true
			}
			break
		}
	}
	idMap := map[string]string{}
	packages := map[string]LockedPackage{}
	rootPreferred := map[string]bool{}
	for _, pkg := range lock.Packages {
		oldID := pkg.ID
		if pkg.Git != "" && pkg.Commit != "" {
			pkg.ID = GitPackageIDInDir(pkg.Git, pkg.Commit, pkg.Dir)
		}
		if oldID != "" && oldID != pkg.ID {
			idMap[oldID] = pkg.ID
		}
		isRootDep := rootDepIDs[oldID]
		if existing, ok := packages[pkg.ID]; ok {
			if isRootDep && !rootPreferred[pkg.ID] {
				pkg = mergeLockedPackages(pkg, existing)
			} else {
				pkg = mergeLockedPackages(existing, pkg)
			}
		}
		packages[pkg.ID] = pkg
		if isRootDep {
			rootPreferred[pkg.ID] = true
		}
	}
	if mappedRoot := idMap[lock.Root]; mappedRoot != "" {
		lock.Root = mappedRoot
	}
	lock.Packages = lock.Packages[:0]
	for _, pkg := range packages {
		if pkg.Dependencies == nil {
			pkg.Dependencies = map[string]string{}
		}
		for alias, depID := range pkg.Dependencies {
			if mapped := idMap[depID]; mapped != "" {
				pkg.Dependencies[alias] = mapped
			}
		}
		lock.Packages = append(lock.Packages, pkg)
	}
	return lock
}

func mergeLockedPackages(left LockedPackage, right LockedPackage) LockedPackage {
	if left.Name == "" {
		left.Name = right.Name
	}
	if left.Path == "" {
		left.Path = right.Path
	}
	if left.Git == "" {
		left.Git = right.Git
	}
	if left.Commit == "" {
		left.Commit = right.Commit
	}
	if left.Dir == "" {
		left.Dir = right.Dir
	}
	if left.Requested == "" {
		left.Requested = right.Requested
	}
	if left.Integrity == "" {
		left.Integrity = right.Integrity
	}
	if left.Dependencies == nil {
		left.Dependencies = map[string]string{}
	}
	for alias, depID := range right.Dependencies {
		left.Dependencies[alias] = depID
	}
	return left
}

func WriteDependencyLock(projectRoot string, lock LockFile) error {
	if lock.Version == 0 {
		lock.Version = 1
	}
	if lock.Root == "" {
		lock.Root = "root"
	}
	sort.Slice(lock.Packages, func(i, j int) bool {
		return lock.Packages[i].ID < lock.Packages[j].ID
	})
	data, err := json.MarshalIndent(lock, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return os.WriteFile(filepath.Join(projectRoot, "ard.lock"), data, 0o644)
}

func applyDependencyLock(projectRoot string, projectName string, deps map[string]DependencyInfo, lock LockFile) (string, map[string]PackageInfo, map[string]DependencyInfo) {
	packages := map[string]PackageInfo{}
	for _, locked := range lock.Packages {
		rootPath := locked.Path
		if rootPath != "" && !filepath.IsAbs(rootPath) {
			rootPath = filepath.Clean(filepath.Join(projectRoot, rootPath))
		}
		if locked.Git != "" && locked.Commit != "" {
			rootPath = GitPackageRoot(locked.Git, locked.Commit, locked.Dir)
		}
		packages[locked.ID] = PackageInfo{
			ID:           locked.ID,
			Name:         locked.Name,
			RootPath:     rootPath,
			Dependencies: copyStringMap(locked.Dependencies),
			Git:          locked.Git,
			Commit:       locked.Commit,
			Dir:          locked.Dir,
			Requested:    locked.Requested,
			Integrity:    locked.Integrity,
			Path:         locked.Path,
		}
	}
	rootPackageID := lock.Root
	if rootPackageID == "" {
		rootPackageID = "root"
	}
	rootPkg, ok := packages[rootPackageID]
	if !ok {
		rootPkg = PackageInfo{ID: rootPackageID, Name: projectName, RootPath: projectRoot, Path: ".", Dependencies: map[string]string{}}
		packages[rootPackageID] = rootPkg
	}
	if rootPkg.Dependencies == nil {
		rootPkg.Dependencies = map[string]string{}
	}
	aliasesPerPackage := map[string]int{}
	for _, packageID := range rootPkg.Dependencies {
		aliasesPerPackage[packageID]++
	}
	for alias, dep := range deps {
		dep.Name = alias
		if pkg, ok := packages[rootPkg.Dependencies[alias]]; ok {
			// ard.toml is the source of truth for what a direct dependency is;
			// the lock only pins it. A stale entry must not silently replace
			// the declared source (#542).
			dep.LockDrift = dependencyLockDrift(projectRoot, dep, pkg, aliasesPerPackage[pkg.ID] > 1)
			switch {
			case dep.LockDrift == "":
				if dep.SourcePath != "" && pkg.RootPath != dep.SourcePath {
					// A locked path package keeps its identity and edges, but
					// builds read the checkout ard.toml names: an absolute
					// path recorded on another machine or before the project
					// moved must not win.
					pkg.RootPath = dep.SourcePath
					packages[pkg.ID] = pkg
				}
				dep.PackageID = pkg.ID
				dep.Name = pkg.Name
				dep.RootPath = pkg.RootPath
				if pkg.Git != "" {
					dep.Git = pkg.Git
				}
				if pkg.Commit != "" {
					dep.Commit = pkg.Commit
				}
				if pkg.Requested != "" {
					dep.Requested = pkg.Requested
				}
				if pkg.Integrity != "" {
					dep.Integrity = pkg.Integrity
				}
				deps[alias] = dep
				continue
			case dep.SourcePath == "":
				// The locked commit is not what ard.toml asks for, and the
				// requested one has not been resolved yet.
				dep.Name = pkg.Name
				delete(rootPkg.Dependencies, alias)
				deps[alias] = dep
				continue
			default:
				// A path has nothing to pin: build the declared checkout.
				delete(rootPkg.Dependencies, alias)
			}
		}
		if dep.SourcePath != "" {
			dep.RootPath = dep.SourcePath
			if dep.PackageID == "" {
				dep.PackageID = "path:" + dep.SourcePath
			}
		}
		deps[alias] = dep
	}
	packages[rootPackageID] = rootPkg
	return rootPackageID, packages, deps
}

// dependencyLockDrift reports how the locked package for a direct dependency
// disagrees with its ard.toml entry, or "" when the lock still describes the
// declared source. Only positive evidence counts as drift, so lock entries
// written by older versions without every field keep working.
func dependencyLockDrift(projectRoot string, dep DependencyInfo, locked PackageInfo, shared bool) string {
	if !lockedPackageDrifted(dep, locked, shared) {
		return ""
	}
	declared := describeDeclaredDependency(projectRoot, dep)
	pinned := describeLockedPackage(projectRoot, locked)
	if dep.SourcePath != "" {
		return fmt.Sprintf("ard.toml uses %s, but ard.lock pins %s", declared, pinned)
	}
	return fmt.Sprintf("ard.toml requests %s, but ard.lock pins %s", declared, pinned)
}

// lockedPackageDrifted reports whether a locked package positively disagrees
// with a dependency declaration. A path declaration matches any locked path
// package: builds read the declared path anyway, and recorded absolute paths
// differ across machines. A Git declaration matches the same canonical source
// pinned to its commit, or to its tag when the lock recorded one. A shared
// package is referenced by several aliases, so its recorded ref may be
// another alias's.
func lockedPackageDrifted(dep DependencyInfo, locked PackageInfo, shared bool) bool {
	if dep.SourcePath != "" {
		return locked.Git != ""
	}
	if locked.Git == "" || CanonicalGitSource(locked.Git) != CanonicalGitSource(dep.Git) || locked.Dir != dep.Dir {
		return true
	}
	switch {
	case dep.Commit != "":
		// Only a hex commit can be compared offline; other revisions such
		// as branch names or annotated tag objects are not evidence.
		return isHexCommit(dep.Commit) && locked.Commit != "" && isHexCommit(locked.Commit) &&
			!strings.HasPrefix(strings.ToLower(locked.Commit), strings.ToLower(dep.Commit)) &&
			!lockedCommitIsAnnotatedTag(dep, locked)
	case dep.Tag != "":
		// The lock records the ref it resolved. When another alias of the same
		// source pinned it by commit, that commit cannot be checked against
		// this tag offline.
		if locked.Requested == "" || (shared && isCommitPrefix(locked.Commit, locked.Requested)) {
			return false
		}
		return locked.Requested != dep.Tag
	}
	return false
}

// lockedCommitIsAnnotatedTag reports whether ard.toml names an object the lock
// recorded as requested but peeled to a different commit, as happens for an
// annotated tag's object hash.
func lockedCommitIsAnnotatedTag(dep DependencyInfo, locked PackageInfo) bool {
	return locked.Requested != "" && strings.EqualFold(locked.Requested, dep.Commit)
}

func isHexCommit(value string) bool {
	if len(value) < 7 || len(value) > 64 {
		return false
	}
	for _, r := range value {
		if !strings.ContainsRune("0123456789abcdefABCDEF", r) {
			return false
		}
	}
	return true
}

func isCommitPrefix(commit string, ref string) bool {
	return commit != "" && isHexCommit(ref) && strings.HasPrefix(strings.ToLower(commit), strings.ToLower(ref))
}

func lockedPackagePath(projectRoot string, locked PackageInfo) string {
	if locked.Path == "" {
		return ""
	}
	if filepath.IsAbs(locked.Path) {
		return filepath.Clean(locked.Path)
	}
	return filepath.Clean(filepath.Join(projectRoot, locked.Path))
}

func describeDeclaredDependency(projectRoot string, dep DependencyInfo) string {
	if dep.SourcePath != "" {
		return "path " + displayDependencyPath(projectRoot, dep.SourcePath)
	}
	description := dep.Git + inDirectory(dep.Dir)
	switch {
	case dep.Commit != "":
		return fmt.Sprintf("%s at commit %s", description, shortDependencyCommit(dep.Commit))
	case dep.Tag != "":
		return fmt.Sprintf("%s at tag %s", description, dep.Tag)
	}
	return description
}

// inDirectory describes a Git package's directory, or nothing for the
// repository root.
func inDirectory(dir string) string {
	if dir == "" {
		return ""
	}
	return " in directory " + dir
}

func describeLockedPackage(projectRoot string, locked PackageInfo) string {
	if locked.Git == "" {
		return "path " + displayDependencyPath(projectRoot, lockedPackagePath(projectRoot, locked))
	}
	description := locked.Git + inDirectory(locked.Dir)
	if locked.Commit != "" {
		description += " at commit " + shortDependencyCommit(locked.Commit)
	}
	if locked.Requested != "" && locked.Requested != locked.Commit && !strings.HasPrefix(locked.Commit, locked.Requested) {
		description += " (" + locked.Requested + ")"
	}
	return description
}

// displayDependencyPath shows a dependency path relative to the project, the
// way ard.toml usually spells it.
func displayDependencyPath(projectRoot string, path string) string {
	rel, err := filepath.Rel(projectRoot, path)
	if err != nil {
		return path
	}
	rel = filepath.ToSlash(rel)
	// Far-away paths read better absolute than as a long chain of `..`.
	if strings.HasPrefix(rel, "../../../") {
		return path
	}
	return rel
}

func shortDependencyCommit(commit string) string {
	if len(commit) > 7 {
		return commit[:7]
	}
	return commit
}

// lockDriftError is the error for a Git dependency whose ard.toml entry no
// longer matches ard.lock.
func lockDriftError(dep DependencyInfo) error {
	return fmt.Errorf("ard.lock is out of date for dependency %q: %s; run `%s` to lock the requested ref", dep.Alias, dep.LockDrift, relockGitCommand(dep))
}

// relockGitCommand is the `ard add` invocation that locks a Git dependency to
// its ard.toml ref under its current alias.
func relockGitCommand(dep DependencyInfo) string {
	ref := dep.Tag
	if ref == "" {
		ref = dep.Commit
	}
	if ref == "" {
		ref = "<ref>"
	}
	source, dirFlag := dep.Git, ""
	if dep.Dir != "" {
		// GitHub sources name the directory in the shorthand, others with --dir.
		if repo, ok := strings.CutPrefix(CanonicalGitSource(dep.Git), "https://github.com/"); ok {
			source = "github.com/" + strings.TrimSuffix(repo, ".git") + "/" + dep.Dir
		} else {
			dirFlag = " --dir " + dep.Dir
		}
	}
	command := fmt.Sprintf("ard add %s@%s", source, ref)
	if dep.Name != "" && dep.Alias != "" && dep.Name != dep.Alias {
		command += " as " + dep.Alias
	}
	return command + dirFlag
}

// pruneUnreachablePackages drops locked packages no longer reachable from the
// root, such as the Git package a drifted path dependency replaced.
func pruneUnreachablePackages(packages map[string]PackageInfo, rootPackageID string) {
	reachable := map[string]bool{}
	var visit func(string)
	visit = func(id string) {
		if reachable[id] {
			return
		}
		pkg, ok := packages[id]
		if !ok {
			return
		}
		reachable[id] = true
		for _, child := range pkg.Dependencies {
			visit(child)
		}
	}
	visit(rootPackageID)
	for id := range packages {
		if !reachable[id] {
			delete(packages, id)
		}
	}
}

// addPathDependencyPackages adds packages for path dependencies that ard.lock
// does not describe, then drops locked packages nothing reaches anymore.
func addPathDependencyPackages(packages map[string]PackageInfo, rootPackageID string, deps map[string]DependencyInfo) {
	aliases := make([]string, 0, len(deps))
	for alias := range deps {
		aliases = append(aliases, alias)
	}
	sort.Strings(aliases)
	graph := newLockedGraphIndex(packages, rootPackageID)
	for _, alias := range aliases {
		dep := deps[alias]
		unlocked, stale := addPathDependencyPackage(packages, graph, dep, map[string]bool{})
		if unlocked != "" && dep.LockDrift == "" {
			dep.LockDrift = unlocked
			dep.StaleGitPin = stale
		}
		if dep.PackageID != "" {
			if pkg, ok := packages[dep.PackageID]; ok {
				dep.Name = pkg.Name
				dep.RootPath = pkg.RootPath
			}
		}
		deps[alias] = dep
	}
	if root, ok := packages[rootPackageID]; ok {
		if root.Dependencies == nil {
			root.Dependencies = map[string]string{}
		}
		for _, alias := range aliases {
			if dep := deps[alias]; dep.SourcePath != "" && dep.PackageID != "" {
				root.Dependencies[alias] = dep.PackageID
			}
		}
		packages[rootPackageID] = root
	}
	pruneUnreachablePackages(packages, rootPackageID)
}

// lockedGraphIndex summarizes the locked graph for matching a path checkout's
// Git dependencies against it.
type lockedGraphIndex struct {
	// rootPins maps a canonical Git source a direct dependency declares to
	// its locked package. A direct pin wins for the whole graph, as it does
	// when the lock is rebuilt.
	rootPins map[string]string
	// referrers counts the locked edges into each package.
	referrers map[string]int
}

func newLockedGraphIndex(packages map[string]PackageInfo, rootPackageID string) lockedGraphIndex {
	index := lockedGraphIndex{rootPins: map[string]string{}, referrers: map[string]int{}}
	for _, pkg := range packages {
		for _, child := range pkg.Dependencies {
			index.referrers[child]++
		}
	}
	if root, ok := packages[rootPackageID]; ok {
		for _, child := range root.Dependencies {
			if pkg, ok := packages[child]; ok && pkg.Git != "" {
				index.rootPins[CanonicalGitSource(pkg.Git)] = child
			}
		}
	}
	return index
}

// gitEdgeMatches reports whether a locked edge to target still serves a path
// checkout's Git dependency declaration. Only positive disagreement counts, so
// lockfiles written by older versions keep working.
func (index lockedGraphIndex) gitEdgeMatches(dep DependencyInfo, target PackageInfo) bool {
	if rootPin, ok := index.rootPins[CanonicalGitSource(dep.Git)]; ok {
		return target.ID == rootPin
	}
	return !lockedPackageDrifted(dep, target, index.referrers[target.ID] > 1)
}

// lockedPackageFor returns the locked Git package a path checkout's Git
// dependency should link to, or "" when ard.lock pins nothing that provably
// matches its declaration.
func (index lockedGraphIndex) lockedPackageFor(packages map[string]PackageInfo, dep DependencyInfo) string {
	if rootPin, ok := index.rootPins[CanonicalGitSource(dep.Git)]; ok {
		return rootPin
	}
	ids := make([]string, 0, len(packages))
	for id, pkg := range packages {
		if lockedPackageMatches(dep, pkg) {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return ""
	}
	sort.Strings(ids)
	return ids[0]
}

// lockedPackageMatches reports whether a locked Git package provably provides
// a Git dependency declaration: the same source pinned to its commit, or
// resolved from its tag.
func lockedPackageMatches(dep DependencyInfo, locked PackageInfo) bool {
	if locked.Git == "" || locked.Commit == "" || CanonicalGitSource(locked.Git) != CanonicalGitSource(dep.Git) {
		return false
	}
	switch {
	case dep.Commit != "":
		return isCommitPrefix(locked.Commit, dep.Commit) || strings.EqualFold(locked.Requested, dep.Commit)
	case dep.Tag != "":
		return locked.Requested == dep.Tag
	}
	return false
}

// addPathDependencyPackage adds the package for a path dependency missing from
// ard.lock. Its Git dependencies link to the locked package that provably
// matches them, which covers switching a locked Git dependency to a local
// checkout of it (#542). A path package ard.lock already has is checked
// against the checkout's current ard.toml instead. It describes the first
// dependency in the subtree that ard.lock does not pin as declared, and
// reports whether ard.lock pins it to a different ref (see StaleGitPin).
func addPathDependencyPackage(packages map[string]PackageInfo, graph lockedGraphIndex, dep DependencyInfo, seen map[string]bool) (string, bool) {
	if dep.SourcePath == "" || dep.PackageID == "" || seen[dep.PackageID] {
		return "", false
	}
	if existing, exists := packages[dep.PackageID]; exists {
		return lockedPathPackageDrift(packages, graph, existing, seen)
	}
	seen[dep.PackageID] = true
	name := dep.Name
	manifestPath := filepath.Join(dep.SourcePath, "ard.toml")
	if parsedName, err := parseProjectName(manifestPath); err == nil && parsedName != "" {
		name = parsedName
	}
	childDeps, _ := parseProjectDependencies(manifestPath, dep.SourcePath)
	childAliases := make([]string, 0, len(childDeps))
	for alias := range childDeps {
		childAliases = append(childAliases, alias)
	}
	sort.Strings(childAliases)
	depAliases := map[string]string{}
	unlocked := ""
	stale := false
	for _, alias := range childAliases {
		child := childDeps[alias]
		switch {
		case child.PackageID != "":
			depAliases[alias] = child.PackageID
			if missing, missingStale := addPathDependencyPackage(packages, graph, child, seen); unlocked == "" {
				unlocked, stale = missing, missingStale
			}
		case child.Git != "":
			if lockedID := graph.lockedPackageFor(packages, child); lockedID != "" {
				depAliases[alias] = lockedID
			} else if unlocked == "" {
				unlocked = fmt.Sprintf("Git dependency %q of package %q is not pinned in ard.lock", alias, name)
			}
		}
	}
	packages[dep.PackageID] = PackageInfo{ID: dep.PackageID, Name: name, RootPath: dep.SourcePath, Path: dep.SourcePath, Dependencies: depAliases}
	return unlocked, stale
}

// lockedPathPackageDrift checks a locked path package's edges against the
// checkout's current ard.toml, since the checkout can change after it was
// locked (for example, bumping one of its Git dependencies). It returns a
// description of the first dependency ard.lock no longer pins as declared.
func lockedPathPackageDrift(packages map[string]PackageInfo, graph lockedGraphIndex, pkg PackageInfo, seen map[string]bool) (string, bool) {
	if pkg.Git != "" || pkg.RootPath == "" || seen[pkg.ID] {
		return "", false
	}
	seen[pkg.ID] = true
	declared, err := parseProjectDependencies(filepath.Join(pkg.RootPath, "ard.toml"), pkg.RootPath)
	if err != nil {
		return "", false
	}
	aliases := make([]string, 0, len(declared))
	for alias := range declared {
		aliases = append(aliases, alias)
	}
	sort.Strings(aliases)
	for _, alias := range aliases {
		child := declared[alias]
		target, linked := packages[pkg.Dependencies[alias]]
		switch {
		case child.Git != "":
			if !linked {
				return fmt.Sprintf("Git dependency %q of package %q is not pinned in ard.lock", alias, pkg.Name), false
			}
			if !graph.gitEdgeMatches(child, target) {
				return fmt.Sprintf("package %q declares Git dependency %q as %s, but ard.lock pins %s", pkg.Name, alias, describeDeclaredDependency("", child), describeLockedPackage("", target)), true
			}
		case child.SourcePath != "":
			if !linked || target.Git != "" {
				return fmt.Sprintf("path dependency %q of package %q is not pinned in ard.lock", alias, pkg.Name), false
			}
			if missing, stale := lockedPathPackageDrift(packages, graph, target, seen); missing != "" {
				return missing, stale
			}
		}
	}
	return "", false
}

func copyStringMap(in map[string]string) map[string]string {
	out := map[string]string{}
	for key, value := range in {
		out[key] = value
	}
	return out
}

func GitPackageID(git string, commit string) string {
	return GitPackageIDInDir(git, commit, "")
}

// GitPackageIDInDir identifies the package in dir of a Git repository at a
// commit. The repository root's package keeps the ID GitPackageID gives it.
func GitPackageIDInDir(git string, commit string, dir string) string {
	id := "git:" + cacheSourceHash(CanonicalGitSource(git)) + ":" + commit
	if dir != "" {
		id += ":" + dir
	}
	return id
}

// GitPackageRoot is the directory of a Git package: its directory within the
// cached checkout of the repository at the commit, which every package of
// that repository shares.
func GitPackageRoot(git string, commit string, dir string) string {
	return filepath.Join(DependencyCachePath(git, commit), filepath.FromSlash(dir))
}

func CanonicalGitSource(source string) string {
	source = strings.TrimRight(strings.TrimSpace(source), "/")
	if source == "" {
		return source
	}
	lower := strings.ToLower(source)
	if rest, ok := strings.CutPrefix(lower, "git@github.com:"); ok {
		return canonicalGitHubPath(rest)
	}
	if rest, ok := strings.CutPrefix(lower, "github.com/"); ok {
		return canonicalGitHubPath(rest)
	}
	if parsed, err := url.Parse(source); err == nil && strings.EqualFold(parsed.Hostname(), "github.com") {
		return canonicalGitHubPath(parsed.Path)
	}
	return source
}

func canonicalGitHubPath(path string) string {
	path = strings.Trim(strings.ToLower(path), "/")
	path = strings.TrimSuffix(path, ".git")
	return "https://github.com/" + path + ".git"
}

func PackageModulePrefix(packageID string) string {
	return "_pkg_" + cacheSourceHash(packageID)
}

func DependencyCachePath(git string, commit string) string {
	return filepath.Join(ArdCacheDir(), "git", cacheSourceHash(CanonicalGitSource(git)), commit)
}

// ArdCacheDir is the directory where Ard keeps downloads and build outputs.
func ArdCacheDir() string {
	return ardcache.Dir()
}

func cacheSourceHash(source string) string {
	sum := sha256.Sum256([]byte(source))
	return hex.EncodeToString(sum[:])[:16]
}

func PackageTreeIntegrity(rootPath string) (string, error) {
	files := []string{}
	if err := filepath.WalkDir(rootPath, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := d.Name()
		if d.IsDir() && (name == ".git" || name == "ard-out" || name == ".ard") {
			return filepath.SkipDir
		}
		if d.IsDir() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		files = append(files, path)
		return nil
	}); err != nil {
		return "", err
	}
	sort.Strings(files)
	h := sha256.New()
	for _, path := range files {
		rel, err := filepath.Rel(rootPath, path)
		if err != nil {
			return "", err
		}
		rel = filepath.ToSlash(rel)
		data, err := os.ReadFile(path)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(h, "file %d %s %d\n", len(rel), rel, len(data))
		if _, err := h.Write(data); err != nil {
			return "", err
		}
		if _, err := h.Write([]byte("\n")); err != nil {
			return "", err
		}
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil)), nil
}

func LockWithDependency(projectRoot string, projectName string, alias string, dep DependencyInfo, packageName string, commit string) (LockFile, error) {
	return LockDependencyGraph(projectRoot, projectName, alias, dep, packageName, commit)
}

func LockDependencyGraph(projectRoot string, projectName string, alias string, dep DependencyInfo, packageName string, commit string) (LockFile, error) {
	return LockDependencyGraphReplacingAliases(projectRoot, projectName, alias, nil, dep, packageName, commit)
}

func LockDependencyGraphReplacingAliases(projectRoot string, projectName string, alias string, replacedAliases []string, dep DependencyInfo, packageName string, commit string) (LockFile, error) {
	builder, err := newLockGraphBuilder(projectRoot, projectName)
	if err != nil {
		return LockFile{}, err
	}
	builder.dropRootDependency(alias)
	for _, replacedAlias := range replacedAliases {
		builder.dropRootDependency(replacedAlias)
	}
	if dep.Git != "" {
		builder.dropRootDependenciesByGit(dep.Git, dep.Dir)
	}
	if dep.SourcePath != "" {
		builder.pinRootGitSources()
	}
	if packageName != "" {
		dep.Name = packageName
	}
	if commit != "" {
		dep.Commit = commit
	}
	// The explicitly added dependency pins its git source across the whole
	// graph, so a shared/transitive reference to the same repo updates too
	// instead of conflicting with the previously locked commit. Clearing the
	// stale pin lets the override take effect without a spurious conflict.
	if dep.Git != "" && dep.Commit != "" {
		peeled, err := resolveGitRefCommit(dep.Git, dep.Commit)
		if err != nil {
			return LockFile{}, err
		}
		dep.Commit = peeled
		key := CanonicalGitSource(dep.Git)
		builder.overrides[key] = peeled
		delete(builder.gitCommits, key)
	}
	packageID, err := builder.resolveDependencyPackage(dep, alias, true)
	if err != nil {
		return LockFile{}, err
	}
	rootPkg := builder.packages[builder.lock.Root]
	if rootPkg.Dependencies == nil {
		rootPkg.Dependencies = map[string]string{}
	}
	rootPkg.Dependencies[alias] = packageID
	builder.packages[rootPkg.ID] = rootPkg
	// Repoint any transitive edges that still target an older commit of the
	// same git so the graph keeps a single commit per source.
	if dep.Git != "" {
		if err := builder.repointGitEdges(dep.Git, dep.Dir, packageID); err != nil {
			return LockFile{}, err
		}
	}
	return builder.lockFile(), nil
}

// ReadManifestDependencies returns the direct dependencies declared in the
// project's ard.toml, keyed by alias. Unlike ProjectInfo.Dependencies it is not
// overlaid with lockfile metadata, so callers see the git source and ref exactly
// as declared.
func ReadManifestDependencies(projectRoot string) (map[string]DependencyInfo, error) {
	return parseProjectDependencies(filepath.Join(projectRoot, "ard.toml"), projectRoot)
}

// UpdateDependencyGraph re-resolves the entire dependency graph from the root
// manifest, forcing each updated git source (canonical form -> commit) to its
// new commit. Every direct git dependency is made authoritative for its source,
// so a repository shared transitively resolves to the root's chosen commit
// deterministically, independent of the order updates are requested. Packages
// whose commit does not change keep their recorded integrity and are not
// refetched.
func UpdateDependencyGraph(projectRoot string, projectName string, updates map[string]string) (LockFile, error) {
	builder, err := newLockGraphBuilder(projectRoot, projectName)
	if err != nil {
		return LockFile{}, err
	}
	rootDeps, err := parseProjectDependencies(filepath.Join(projectRoot, "ard.toml"), projectRoot)
	if err != nil {
		return LockFile{}, err
	}
	aliases := make([]string, 0, len(rootDeps))
	for alias := range rootDeps {
		aliases = append(aliases, alias)
	}
	sort.Strings(aliases)

	// Phase 1: make every direct git dependency authoritative for its source.
	// Updated targets pin their new commit; the rest pin the commit their
	// manifest ref currently resolves to. Transitive references to any of these
	// sources then yield to the root's choice instead of conflicting.
	for _, alias := range aliases {
		dep := rootDeps[alias]
		if dep.Git == "" {
			continue
		}
		key := CanonicalGitSource(dep.Git)
		commit := updates[key]
		if commit == "" {
			resolved, err := resolveGitDependencyCommit(dep)
			if err != nil {
				return LockFile{}, err
			}
			commit = resolved
		} else {
			peeled, err := resolveGitRefCommit(dep.Git, commit)
			if err != nil {
				return LockFile{}, err
			}
			commit = peeled
			// This target is now pinned to the resolved commit; record it so the
			// lock's requested ref matches the manifest entry rewritten by the
			// caller instead of retaining the previous pin.
			dep.Commit = commit
			dep.Tag = ""
			dep.Requested = commit
			rootDeps[alias] = dep
		}
		// Two direct aliases that name the same repository must agree on a
		// commit; the graph keeps a single commit per source. A shared source
		// that is being updated already resolves to the same target commit for
		// every alias, so only genuinely divergent manifest pins conflict here.
		if prev, ok := builder.overrides[key]; ok && prev != commit {
			return LockFile{}, fmt.Errorf("dependency conflict for %s: direct dependencies pin different commits (%s and %s)", dep.Git, prev, commit)
		}
		builder.overrides[key] = commit
	}

	// Phase 2: rebuild the root dependency set with the overrides applied.
	// Discard the pins seeded from the previous lock so a transitive dependency
	// whose commit legitimately moves in the rebuilt graph is not rejected
	// against a stale value; genuine conflicts are still detected while
	// traversing the fresh graph.
	builder.gitCommits = map[string]string{}
	rootPkg := builder.packages[builder.lock.Root]
	rootPkg.Dependencies = map[string]string{}
	builder.packages[rootPkg.ID] = rootPkg
	for _, alias := range aliases {
		packageID, err := builder.resolveDependencyPackage(rootDeps[alias], alias, true)
		if err != nil {
			return LockFile{}, err
		}
		rootPkg = builder.packages[builder.lock.Root]
		rootPkg.Dependencies[alias] = packageID
		builder.packages[rootPkg.ID] = rootPkg
	}
	return builder.lockFile(), nil
}

// repointGitEdges points every edge to the package in dir of a Git
// repository at newID. A lock pins one commit per repository, so an edge to a
// package in another directory of the repository at an older commit is
// pointed at that package resolved at newID's commit and requested ref.
// Packages left unreachable are pruned.
func (b *lockGraphBuilder) repointGitEdges(git string, dir string, newID string) error {
	key := CanonicalGitSource(git)
	commit, requested := b.packages[newID].Commit, b.packages[newID].Requested
	siblings := map[string]string{}
	for id, pkg := range b.packages {
		if pkg.Dependencies == nil {
			continue
		}
		changed := false
		for alias, childID := range pkg.Dependencies {
			if childID == newID {
				continue
			}
			child := b.packages[childID]
			if child.Git == "" || CanonicalGitSource(child.Git) != key {
				continue
			}
			target := newID
			if child.Dir != dir {
				if child.Commit == commit {
					continue
				}
				target = siblings[childID]
				if target == "" {
					sibling := DependencyInfo{Alias: alias, Name: child.Name, Git: child.Git, Dir: child.Dir, Requested: requested}
					resolved, err := b.resolveDependencyPackage(sibling, alias, false)
					if err != nil {
						return err
					}
					siblings[childID] = resolved
					target = resolved
				}
				pkg = b.packages[id]
			}
			pkg.Dependencies[alias] = target
			changed = true
		}
		if changed {
			b.packages[id] = pkg
		}
	}
	b.pruneUnreachablePackages()
	return nil
}

type lockGraphBuilder struct {
	projectRoot string
	projectName string
	lock        LockFile
	packages    map[string]LockedPackage
	gitCommits  map[string]string
	visiting    map[string]bool
	// overrides forces a git source (canonical form) to a specific commit for
	// every reference in the graph, so an explicit add/update wins over the
	// commits transitive dependencies pin in their own manifests.
	overrides map[string]string
}

func newLockGraphBuilder(projectRoot string, projectName string) (*lockGraphBuilder, error) {
	lock, ok, err := ReadDependencyLock(projectRoot)
	if err != nil {
		return nil, err
	}
	if !ok {
		lock = LockFile{Version: 1, Root: "root", Packages: []LockedPackage{{ID: "root", Name: projectName, Path: ".", Dependencies: map[string]string{}}}}
	}
	if lock.Version == 0 {
		lock.Version = 1
	}
	if lock.Root == "" {
		lock.Root = "root"
	}
	builder := &lockGraphBuilder{
		projectRoot: projectRoot,
		projectName: projectName,
		lock:        lock,
		packages:    map[string]LockedPackage{},
		gitCommits:  map[string]string{},
		visiting:    map[string]bool{},
		overrides:   map[string]string{},
	}
	for _, pkg := range lock.Packages {
		if pkg.Dependencies == nil {
			pkg.Dependencies = map[string]string{}
		}
		builder.packages[pkg.ID] = pkg
		if pkg.Git != "" && pkg.Commit != "" {
			builder.gitCommits[CanonicalGitSource(pkg.Git)] = pkg.Commit
		}
	}
	rootPkg, ok := builder.packages[lock.Root]
	if !ok {
		rootPkg = LockedPackage{ID: lock.Root, Name: projectName, Path: ".", Dependencies: map[string]string{}}
	}
	if rootPkg.Dependencies == nil {
		rootPkg.Dependencies = map[string]string{}
	}
	builder.packages[rootPkg.ID] = rootPkg
	return builder, nil
}

// pinRootGitSources prepares locking a path dependency's subtree on its own.
// Pins left behind by packages the dropped alias no longer reaches are
// forgotten, and each remaining direct Git dependency pins its source for the
// whole graph, as it does when the lock is rebuilt.
func (b *lockGraphBuilder) pinRootGitSources() {
	b.gitCommits = map[string]string{}
	for _, pkg := range b.packages {
		if pkg.Git != "" && pkg.Commit != "" {
			b.gitCommits[CanonicalGitSource(pkg.Git)] = pkg.Commit
		}
	}
	for _, packageID := range b.packages[b.lock.Root].Dependencies {
		if pkg := b.packages[packageID]; pkg.Git != "" && pkg.Commit != "" {
			b.overrides[CanonicalGitSource(pkg.Git)] = pkg.Commit
		}
	}
}

func (b *lockGraphBuilder) dropRootDependency(alias string) {
	rootPkg := b.packages[b.lock.Root]
	if rootPkg.Dependencies != nil {
		delete(rootPkg.Dependencies, alias)
	}
	b.packages[rootPkg.ID] = rootPkg
	b.pruneUnreachablePackages()
}

// dropRootDependenciesByGit drops the root's dependencies on the package in
// dir of a Git repository. Packages in other directories of the repository
// are other packages, and stay.
func (b *lockGraphBuilder) dropRootDependenciesByGit(git string, dir string) {
	git = CanonicalGitSource(git)
	rootPkg := b.packages[b.lock.Root]
	for alias, packageID := range rootPkg.Dependencies {
		if pkg := b.packages[packageID]; CanonicalGitSource(pkg.Git) == git && pkg.Dir == dir {
			delete(rootPkg.Dependencies, alias)
		}
	}
	b.packages[rootPkg.ID] = rootPkg
	b.pruneUnreachablePackages()
}

func (b *lockGraphBuilder) pruneUnreachablePackages() {
	reachable := map[string]bool{}
	var visit func(string)
	visit = func(id string) {
		if id == "" || reachable[id] {
			return
		}
		reachable[id] = true
		for _, child := range b.packages[id].Dependencies {
			visit(child)
		}
	}
	visit(b.lock.Root)
	for id := range b.packages {
		if !reachable[id] {
			delete(b.packages, id)
		}
	}
	b.gitCommits = map[string]string{}
	for _, pkg := range b.packages {
		if pkg.Git != "" && pkg.Commit != "" {
			b.gitCommits[CanonicalGitSource(pkg.Git)] = pkg.Commit
		}
	}
}

func (b *lockGraphBuilder) resolveDependencyPackage(dep DependencyInfo, fallbackName string, preferMetadata bool) (string, error) {
	if dep.Name == "" {
		dep.Name = fallbackName
	}
	if dep.Requested == "" {
		dep.Requested = requestedDependencyRef(dep)
	}
	if dep.SourcePath != "" {
		return b.resolvePathDependencyPackage(dep, preferMetadata)
	}
	if dep.Git != "" {
		return b.resolveGitDependencyPackage(dep, preferMetadata)
	}
	return "", fmt.Errorf("dependency %q has no source", fallbackName)
}

func (b *lockGraphBuilder) resolvePathDependencyPackage(dep DependencyInfo, preferMetadata bool) (string, error) {
	if !filepath.IsAbs(dep.SourcePath) {
		dep.SourcePath = filepath.Clean(filepath.Join(b.projectRoot, dep.SourcePath))
	}
	packageID := "path:" + dep.SourcePath
	if b.visiting[packageID] {
		return packageID, nil
	}
	b.visiting[packageID] = true
	defer delete(b.visiting, packageID)

	name := dep.Name
	manifestPath := filepath.Join(dep.SourcePath, "ard.toml")
	if parsedName, err := parseProjectName(manifestPath); err == nil && parsedName != "" {
		name = parsedName
	}
	path := dep.SourcePath
	if rel, err := filepath.Rel(b.projectRoot, path); err == nil && !strings.HasPrefix(rel, "..") && rel != "." {
		path = rel
	}
	pkg := b.packages[packageID]
	pkg.ID = packageID
	pkg.Name = name
	pkg.Path = path
	pkg.Dependencies = map[string]string{}
	childDeps, err := parseProjectDependencies(manifestPath, dep.SourcePath)
	if err != nil {
		return "", err
	}
	for alias, child := range childDeps {
		childID, err := b.resolveDependencyPackage(child, alias, false)
		if err != nil {
			return "", err
		}
		pkg.Dependencies[alias] = childID
	}
	b.packages[packageID] = pkg
	return packageID, nil
}

func (b *lockGraphBuilder) resolveGitDependencyPackage(dep DependencyInfo, preferMetadata bool) (string, error) {
	sourceKey := CanonicalGitSource(dep.Git)
	if !preferMetadata {
		dep.Git = b.transportForGitSource(sourceKey, dep.Git)
	}
	// An explicit add/update pins this git source; the forced commit wins over
	// whatever commit this reference pins in its own manifest, keeping the
	// single-commit-per-git graph consistent.
	commit := b.overrides[sourceKey]
	if commit == "" {
		resolved, err := resolveGitDependencyCommit(dep)
		if err != nil {
			return "", err
		}
		commit = resolved
	}
	if existing := b.gitCommits[sourceKey]; existing != "" && existing != commit {
		return "", fmt.Errorf("dependency conflict for %s: already locked to %s, requested %s", dep.Git, existing, commit)
	}
	b.gitCommits[sourceKey] = commit
	packageID := GitPackageIDInDir(dep.Git, commit, dep.Dir)
	if b.visiting[packageID] {
		return packageID, nil
	}
	b.visiting[packageID] = true
	defer delete(b.visiting, packageID)

	dep.Commit = commit
	dep.PackageID = packageID
	dep.RootPath = GitPackageRoot(dep.Git, commit, dep.Dir)
	if dep.Requested == "" {
		dep.Requested = requestedDependencyRef(dep)
	}
	existingPkg := b.packages[packageID]
	if existingPkg.Integrity != "" {
		dep.Integrity = existingPkg.Integrity
	}
	if dep.Integrity == "" {
		if err := os.RemoveAll(DependencyCachePath(dep.Git, commit)); err != nil {
			return "", err
		}
	}
	if _, err := fetchDependency(dep); err != nil {
		return "", err
	}
	integrity, err := PackageTreeIntegrity(dep.RootPath)
	if err != nil {
		return "", err
	}
	name := dep.Name
	manifestPath := filepath.Join(dep.RootPath, "ard.toml")
	if parsedName, err := parseProjectName(manifestPath); err == nil && parsedName != "" {
		name = parsedName
	}
	pkg := existingPkg
	requested := dep.Requested
	if !preferMetadata && pkg.Requested != "" {
		requested = pkg.Requested
	}
	transportGit := dep.Git
	if !preferMetadata && pkg.Git != "" {
		transportGit = pkg.Git
	}
	pkg.ID = packageID
	pkg.Name = name
	pkg.Git = transportGit
	pkg.Commit = commit
	pkg.Dir = dep.Dir
	pkg.Requested = requested
	pkg.Integrity = integrity
	pkg.Dependencies = map[string]string{}
	childDeps, err := parseProjectDependencies(manifestPath, dep.RootPath)
	if err != nil {
		return "", err
	}
	for alias, child := range childDeps {
		childID, err := b.resolveDependencyPackage(child, alias, false)
		if err != nil {
			return "", err
		}
		pkg.Dependencies[alias] = childID
	}
	b.packages[packageID] = pkg
	return packageID, nil
}

func (b *lockGraphBuilder) transportForGitSource(sourceKey string, fallback string) string {
	for _, pkg := range b.packages {
		if pkg.Git != "" && CanonicalGitSource(pkg.Git) == sourceKey {
			return pkg.Git
		}
	}
	return fallback
}

func resolveGitDependencyCommit(dep DependencyInfo) (string, error) {
	if dep.Commit != "" {
		return resolveGitRefCommit(dep.Git, dep.Commit)
	}
	if dep.Tag != "" {
		return resolveGitTagCommit(dep.Git, dep.Tag)
	}
	return "", fmt.Errorf("git dependency %q must specify tag or commit", dep.Alias)
}

func isFullGitCommit(ref string) bool {
	matched, _ := regexp.MatchString("^[0-9a-fA-F]{40}$", ref)
	return matched
}

func resolveGitRefCommit(gitURL string, ref string) (string, error) {
	return resolveGitRevisionCommit(gitURL, ref+"^{commit}")
}

func resolveGitTagCommit(gitURL string, tag string) (string, error) {
	return resolveGitRevisionCommit(gitURL, "refs/tags/"+tag+"^{commit}")
}

func resolveGitRevisionCommit(gitURL string, revision string) (string, error) {
	tmp, err := os.MkdirTemp("", "ard-resolve-git-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	cloneDir := filepath.Join(tmp, "repo")
	args := []string{"clone", "--no-checkout", gitURL, cloneDir}
	if output, err := gitCommand(args...).CombinedOutput(); err != nil {
		return "", fmt.Errorf("git %s: %w\n%s", strings.Join(args, " "), err, strings.TrimSpace(string(output)))
	}
	cmd := gitCommand("rev-parse", revision)
	cmd.Dir = cloneDir
	output, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("git rev-parse %s: %w\n%s", revision, err, strings.TrimSpace(string(output)))
	}
	commit := strings.TrimSpace(string(output))
	if !isFullGitCommit(commit) {
		return "", fmt.Errorf("git ref %s resolved to non-commit %q", revision, commit)
	}
	return commit, nil
}

func requestedDependencyRef(dep DependencyInfo) string {
	if dep.Requested != "" {
		return dep.Requested
	}
	if dep.Tag != "" {
		return dep.Tag
	}
	return dep.Commit
}

func (b *lockGraphBuilder) lockFile() LockFile {
	lock := b.lock
	lock.Packages = lock.Packages[:0]
	for _, pkg := range b.reachablePackages() {
		lock.Packages = append(lock.Packages, pkg)
	}
	return lock
}

func (b *lockGraphBuilder) reachablePackages() []LockedPackage {
	reachable := map[string]bool{}
	var visit func(string)
	visit = func(id string) {
		if id == "" || reachable[id] {
			return
		}
		reachable[id] = true
		for _, child := range b.packages[id].Dependencies {
			visit(child)
		}
	}
	visit(b.lock.Root)
	ids := make([]string, 0, len(reachable))
	for id := range reachable {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	packages := make([]LockedPackage, 0, len(ids))
	for _, id := range ids {
		packages = append(packages, b.packages[id])
	}
	return packages
}

func PruneLockDependency(projectRoot string, alias string) error {
	lock, ok, err := ReadDependencyLock(projectRoot)
	if err != nil || !ok {
		return err
	}
	packages := map[string]LockedPackage{}
	for _, pkg := range lock.Packages {
		if pkg.Dependencies == nil {
			pkg.Dependencies = map[string]string{}
		}
		packages[pkg.ID] = pkg
	}
	rootPkg, ok := packages[lock.Root]
	if ok {
		delete(rootPkg.Dependencies, alias)
		packages[rootPkg.ID] = rootPkg
	}
	reachable := map[string]bool{}
	var visit func(string)
	visit = func(id string) {
		if id == "" || reachable[id] {
			return
		}
		reachable[id] = true
		for _, child := range packages[id].Dependencies {
			visit(child)
		}
	}
	visit(lock.Root)
	lock.Packages = lock.Packages[:0]
	for id, pkg := range packages {
		if reachable[id] {
			lock.Packages = append(lock.Packages, pkg)
		}
	}
	return WriteDependencyLock(projectRoot, lock)
}

// NewModuleResolver creates a resolver using manifest defaults for build values.
func NewModuleResolver(workingDir string) (*ModuleResolver, error) {
	return NewModuleResolverWithOptions(workingDir, BuildOptions{})
}

// NewModuleResolverWithOptions creates a resolver with invocation-specific
// build value overrides and release policy.
func NewModuleResolverWithOptions(workingDir string, options BuildOptions) (*ModuleResolver, error) {
	project, err := FindProjectRoot(workingDir)
	if err != nil {
		return nil, err
	}
	values, err := resolveBuildValues(project.Build, options)
	if err != nil {
		return nil, err
	}
	project.Platform = options.Platform
	project.CC = options.CC
	project.CXX = options.CXX
	project.Race = options.Race

	return &ModuleResolver{
		project:                 project,
		moduleCache:             make(map[string]Module),
		astCache:                make(map[string]*parse.Program),
		overlays:                make(map[string]string),
		loadingChain:            make([]string, 0),
		modulePackages:          make(map[string]string),
		goImportAliases:         make(map[string]goImportAliasesResult),
		buildModule:             newBuildModule(values),
		embeddedResources:       make(map[string]EmbeddedResource),
		embeddedPatternSets:     make(map[string]EmbeddedFileSet),
		embeddedExactReferences: make(map[string]bool),
		embeddedSetIdentities:   make(map[string]bool),
	}, nil
}

// IsRootPackageModule reports whether a checked module belongs to the
// application package whose manifest supplied the build values. Unknown files
// fail closed instead of inheriting packageIDForModule's root fallback.
func (mr *ModuleResolver) IsRootPackageModule(modulePath string, filePath string) bool {
	if mr == nil || mr.project == nil {
		return false
	}
	if packageID, ok := mr.modulePackages[modulePath]; ok {
		return packageID == mr.project.RootPackageID
	}
	absolutePath := filePath
	if !filepath.IsAbs(absolutePath) {
		absolutePath = filepath.Join(mr.project.RootPath, absolutePath)
	}
	absolutePath = filepath.Clean(absolutePath)
	for packageID, pkg := range mr.project.Packages {
		if packageID == mr.project.RootPackageID || pkg.RootPath == "" {
			continue
		}
		if pathWithinRoot(absolutePath, pkg.RootPath) {
			return false
		}
	}
	root, ok := mr.project.Packages[mr.project.RootPackageID]
	return ok && pathWithinRoot(absolutePath, root.RootPath)
}

func pathWithinRoot(filePath string, rootPath string) bool {
	absoluteRoot, err := filepath.Abs(rootPath)
	if err != nil {
		return false
	}
	relative, err := filepath.Rel(absoluteRoot, filePath)
	return err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)) && !filepath.IsAbs(relative)
}

func (mr *ModuleResolver) resolveBuildModule(importerModulePath string, filePath string) (Module, error) {
	if !mr.IsRootPackageModule(importerModulePath, filePath) {
		return nil, fmt.Errorf("%s is available only to modules in the root application package", BuildModulePath)
	}
	if mr.buildModule == nil || len(mr.project.Build.Values) == 0 {
		return nil, fmt.Errorf("%s requires declarations in [build.values] in the root ard.toml", BuildModulePath)
	}
	return mr.buildModule, nil
}

// SetOverlay provides unsaved source text for a resolved module file path.
// The LSP uses this so imported open documents are checked from the editor
// buffer instead of stale on-disk contents.
func (mr *ModuleResolver) SetOverlay(filePath string, source string) {
	if mr == nil || strings.TrimSpace(filePath) == "" {
		return
	}
	if mr.overlays == nil {
		mr.overlays = make(map[string]string)
	}
	clean := filepath.Clean(filePath)
	mr.overlays[clean] = source
	delete(mr.astCache, clean)
}

func FetchDependency(startPath string, alias string) (DependencyInfo, error) {
	project, err := FindProjectRoot(startPath)
	if err != nil {
		return DependencyInfo{}, err
	}
	dep, ok := project.Dependencies[alias]
	if !ok {
		return DependencyInfo{}, fmt.Errorf("dependency %q is not declared in ard.toml", alias)
	}
	return fetchDependency(dep)
}

func FetchDependencies(startPath string) ([]DependencyInfo, error) {
	project, err := FindProjectRoot(startPath)
	if err != nil {
		return nil, err
	}
	deps := projectGitDependencies(project)
	fetched := make([]DependencyInfo, 0, len(deps))
	for _, dep := range deps {
		fetchedDep, err := fetchDependency(dep)
		if err != nil {
			return fetched, err
		}
		fetched = append(fetched, fetchedDep)
	}
	return fetched, nil
}

// VerifyLockMatchesManifest reports the first direct dependency whose ard.lock
// entry no longer describes its ard.toml entry (#542). Builds tolerate a path
// dependency that replaced a locked source, because they use the path; `ard
// deps verify` still reports it so a stale lock is not shipped.
func VerifyLockMatchesManifest(startPath string) error {
	project, err := FindProjectRoot(startPath)
	if err != nil {
		return err
	}
	aliases := make([]string, 0, len(project.Dependencies))
	for alias := range project.Dependencies {
		aliases = append(aliases, alias)
	}
	sort.Strings(aliases)
	for _, alias := range aliases {
		dep := project.Dependencies[alias]
		if dep.LockDrift == "" {
			continue
		}
		if dep.SourcePath != "" {
			return fmt.Errorf("ard.lock is out of date for path dependency %q: %s; run `ard update %s` to lock it, or restore the locked source in ard.toml", dep.Alias, dep.LockDrift, dep.Alias)
		}
		return lockDriftError(dep)
	}
	return nil
}

// VerifyDependencies checks that every Git dependency is locked to what
// ard.toml requests and that its cached checkout matches the lock.
func VerifyDependencies(startPath string) error {
	project, err := FindProjectRoot(startPath)
	if err != nil {
		return err
	}
	aliases := make([]string, 0, len(project.Dependencies))
	for alias := range project.Dependencies {
		aliases = append(aliases, alias)
	}
	sort.Strings(aliases)
	for _, alias := range aliases {
		if dep := project.Dependencies[alias]; dep.StaleGitPin {
			return fmt.Errorf("ard.lock is out of date for path dependency %q: %s; run `ard update %s` to lock it", dep.Alias, dep.LockDrift, dep.Alias)
		}
	}
	for _, dep := range projectGitDependencies(project) {
		if dep.LockDrift != "" {
			return lockDriftError(dep)
		}
		if dep.PackageID == "" || dep.Commit == "" || dep.RootPath == "" {
			return fmt.Errorf("dependency %q is not locked; run `ard add` with a tag, commit, or latest", dep.Alias)
		}
		if _, err := os.Stat(filepath.Join(dep.RootPath, "ard.toml")); err != nil {
			return fmt.Errorf("dependency %q is not available in Ard cache at %s; run `ard deps fetch`", dep.Alias, dep.RootPath)
		}
		if err := verifyDependencyIntegrity(dep); err != nil {
			return err
		}
	}
	return nil
}

func projectGitDependencies(project *ProjectInfo) []DependencyInfo {
	if project == nil {
		return nil
	}
	byID := map[string]DependencyInfo{}
	for alias, dep := range project.Dependencies {
		if dep.Git == "" {
			continue
		}
		if dep.Alias == "" {
			dep.Alias = alias
		}
		if dep.PackageID != "" {
			byID[dep.PackageID] = dep
		} else {
			byID[alias] = dep
		}
	}
	for packageID, pkg := range project.Packages {
		if packageID == project.RootPackageID || pkg.Git == "" {
			continue
		}
		if _, exists := byID[packageID]; exists {
			continue
		}
		alias := pkg.Name
		if alias == "" {
			alias = PackageModulePrefix(packageID)
		}
		byID[packageID] = DependencyInfo{Alias: alias, Name: pkg.Name, Git: pkg.Git, Commit: pkg.Commit, Dir: pkg.Dir, Requested: pkg.Requested, Integrity: pkg.Integrity, RootPath: pkg.RootPath, PackageID: packageID}
	}
	ids := make([]string, 0, len(byID))
	for id := range byID {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	deps := make([]DependencyInfo, 0, len(ids))
	for _, id := range ids {
		deps = append(deps, byID[id])
	}
	return deps
}

func verifyDependencyIntegrity(dep DependencyInfo) error {
	if dep.Integrity == "" {
		return nil
	}
	got, err := PackageTreeIntegrity(dep.RootPath)
	if err != nil {
		return err
	}
	if got != dep.Integrity {
		return fmt.Errorf("dependency %q cache integrity mismatch: got %s, want %s", dep.Alias, got, dep.Integrity)
	}
	return nil
}

func fetchDependency(dep DependencyInfo) (DependencyInfo, error) {
	if dep.SourcePath != "" {
		dep.RootPath = dep.SourcePath
		return dep, nil
	}
	if dep.Git != "" {
		if dep.LockDrift != "" {
			return DependencyInfo{}, lockDriftError(dep)
		}
		if dep.PackageID == "" || dep.Commit == "" || dep.RootPath == "" {
			return DependencyInfo{}, fmt.Errorf("dependency %q is not locked; run `ard add` with a tag, commit, or latest", dep.Alias)
		}
		if _, err := os.Stat(filepath.Join(dep.RootPath, "ard.toml")); err == nil {
			if err := verifyDependencyIntegrity(dep); err == nil {
				return dep, nil
			}
			if err := os.RemoveAll(DependencyCachePath(dep.Git, dep.Commit)); err != nil {
				return DependencyInfo{}, err
			}
		} else if !os.IsNotExist(err) {
			return DependencyInfo{}, err
		}
		if err := fetchGitDependency(dep); err != nil {
			return DependencyInfo{}, fmt.Errorf("fetch dependency %s: %w", dep.Alias, err)
		}
		if err := verifyDependencyIntegrity(dep); err != nil {
			return DependencyInfo{}, err
		}
		return dep, nil
	}
	return DependencyInfo{}, fmt.Errorf("dependency %q has no source", dep.Alias)
}

func fetchGitDependency(dep DependencyInfo) error {
	if dep.RootPath == "" {
		return fmt.Errorf("dependency %q has no cache path", dep.Alias)
	}
	tmp, err := os.MkdirTemp("", "ard-dep-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	if dep.Commit == "" {
		return fmt.Errorf("git dependency must be locked to a commit")
	}
	cloneDir := filepath.Join(tmp, "repo")
	args := []string{"clone", "--no-checkout", dep.Git, cloneDir}
	if output, err := gitCommand(args...).CombinedOutput(); err != nil {
		return fmt.Errorf("git %s: %w\n%s", strings.Join(args, " "), err, strings.TrimSpace(string(output)))
	}
	// The whole repository is the checkout, which packages in any of its
	// directories share.
	checkout := DependencyCachePath(dep.Git, dep.Commit)
	if err := os.RemoveAll(checkout); err != nil {
		return err
	}
	return archiveGitTree(cloneDir, dep.Commit, checkout)
}

func gitCommand(args ...string) *exec.Cmd {
	gitArgs := append([]string{"-c", "core.autocrlf=false", "-c", "core.eol=lf", "-c", "filter.lfs.smudge=", "-c", "filter.lfs.required=false"}, args...)
	cmd := exec.Command("git", gitArgs...)
	cmd.Env = append(os.Environ(), "GIT_LFS_SKIP_SMUDGE=1")
	return cmd
}

func archiveGitTree(repoDir string, commit string, dst string) error {
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	cmd := gitCommand("archive", "--format=tar", commit)
	cmd.Dir = repoDir
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return err
	}
	tr := tar.NewReader(stdout)
	for {
		header, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			_ = cmd.Wait()
			return err
		}
		if shouldSkipArchivePath(header.Name) {
			continue
		}
		target := filepath.Join(dst, filepath.FromSlash(header.Name))
		if !strings.HasPrefix(filepath.Clean(target), filepath.Clean(dst)+string(os.PathSeparator)) && filepath.Clean(target) != filepath.Clean(dst) {
			_ = cmd.Wait()
			return fmt.Errorf("git archive contains invalid path %q", header.Name)
		}
		switch header.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, os.FileMode(header.Mode)&0o777); err != nil {
				_ = cmd.Wait()
				return err
			}
		case tar.TypeReg, tar.TypeRegA:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				_ = cmd.Wait()
				return err
			}
			file, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, os.FileMode(header.Mode)&0o777)
			if err != nil {
				_ = cmd.Wait()
				return err
			}
			_, copyErr := io.Copy(file, tr)
			closeErr := file.Close()
			if copyErr != nil {
				_ = cmd.Wait()
				return copyErr
			}
			if closeErr != nil {
				_ = cmd.Wait()
				return closeErr
			}
		}
	}
	if err := cmd.Wait(); err != nil {
		return fmt.Errorf("git archive %s: %w\n%s", commit, err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

func shouldSkipArchivePath(name string) bool {
	for _, part := range strings.Split(filepath.ToSlash(name), "/") {
		if part == ".git" || part == "ard-out" || part == ".ard" {
			return true
		}
	}
	return false
}

// ResolveImportPath converts an import path to a file system path from the root package context.
// Example: "my_project/utils" -> "utils.ard"
// Example: "my_project/math/operations" -> "math/operations.ard"
func (mr *ModuleResolver) ResolveImportPath(importPath string) (string, error) {
	resolved, err := mr.ResolveImport("", importPath)
	if err != nil {
		return "", err
	}
	return resolved.FilePath, nil
}

func (mr *ModuleResolver) ResolveImport(importerModulePath string, importPath string) (ResolvedImport, error) {
	if err := validateLogicalImportPath(importPath); err != nil {
		return ResolvedImport{}, err
	}
	if strings.HasPrefix(importPath, "ard/") {
		return ResolvedImport{}, fmt.Errorf("standard library imports should be handled separately")
	}
	parts := strings.Split(importPath, "/")
	importerPackageID := mr.packageIDForModule(importerModulePath)
	pkg := mr.packageInfo(importerPackageID)
	rootName := parts[0]
	if rootName == pkg.Name {
		modulePath := strings.Join(parts[1:], "/")
		if modulePath == "" {
			modulePath = pkg.Name
		}
		return mr.resolvePackageModule(pkg.ID, modulePath)
	}
	if pkg.ID == mr.project.RootPackageID {
		if dep, ok := mr.project.Dependencies[rootName]; ok {
			if dep.LockDrift != "" && dep.SourcePath == "" {
				return ResolvedImport{}, lockDriftError(dep)
			}
			modulePath := strings.Join(parts[1:], "/")
			if modulePath == "" {
				modulePath = dep.Name
				if modulePath == "" {
					modulePath = dep.Alias
				}
			}
			if dep.PackageID != "" {
				if _, ok := mr.project.Packages[dep.PackageID]; ok {
					return mr.resolvePackageModule(dep.PackageID, modulePath)
				}
			}
			return mr.resolveDependencyModule(dep, modulePath)
		}
	} else if depPackageID := pkg.Dependencies[rootName]; depPackageID != "" {
		depPkg := mr.packageInfo(depPackageID)
		modulePath := strings.Join(parts[1:], "/")
		if modulePath == "" {
			modulePath = depPkg.Name
		}
		return mr.resolvePackageModule(depPkg.ID, modulePath)
	}
	if pkg.ID == mr.project.RootPackageID {
		return ResolvedImport{}, fmt.Errorf("unknown import root %q for package %q; import path '%s' does not match project name '%s' or a dependency alias", rootName, pkg.Name, importPath, mr.project.ProjectName)
	}
	if pkg.Git == "" && pkg.RootPath != "" {
		// A path package's own Git dependencies resolve through ard.lock.
		if declared, err := parseProjectDependencies(filepath.Join(pkg.RootPath, "ard.toml"), pkg.RootPath); err == nil && declared[rootName].Git != "" {
			return ResolvedImport{}, fmt.Errorf("dependency %q of package %q is not pinned in ard.lock; run `ard update` to lock path dependencies", rootName, pkg.Name)
		}
	}
	return ResolvedImport{}, fmt.Errorf("unknown import root %q for package %q", rootName, pkg.Name)
}

func validateLogicalImportPath(importPath string) error {
	if importPath == "" || strings.HasPrefix(importPath, "/") || filepath.IsAbs(importPath) || strings.Contains(importPath, `\`) {
		return fmt.Errorf("invalid import path: %q", importPath)
	}
	for _, segment := range strings.Split(importPath, "/") {
		if segment == "" || segment == "." || segment == ".." {
			return fmt.Errorf("invalid import path: %q", importPath)
		}
	}
	return nil
}

func (mr *ModuleResolver) packageIDForModule(modulePath string) string {
	if mr == nil || mr.project == nil {
		return "root"
	}
	if modulePath != "" {
		if packageID, ok := mr.modulePackages[modulePath]; ok && packageID != "" {
			return packageID
		}
		if rootPkg, ok := mr.project.Packages[mr.project.RootPackageID]; ok {
			if modulePath == rootPkg.Name || strings.HasPrefix(modulePath, rootPkg.Name+"/") {
				return rootPkg.ID
			}
		}
		for id := range mr.project.Packages {
			if id == mr.project.RootPackageID {
				continue
			}
			prefix := PackageModulePrefix(id)
			if modulePath == prefix || strings.HasPrefix(modulePath, prefix+"/") {
				return id
			}
		}
	}
	if mr.project.RootPackageID != "" {
		return mr.project.RootPackageID
	}
	return "root"
}

func (mr *ModuleResolver) resolveGoImportPath(importerModulePath string, importPath string) (string, error) {
	packageID := mr.packageIDForModule(importerModulePath)
	pkg := mr.packageInfo(packageID)
	aliases, err := mr.goImportAliasesForPackage(packageID, pkg)
	if err != nil {
		return "", err
	}
	ffiRoot := pkg.Name + "/ffi"
	if pkg.Name != "" && (importPath == ffiRoot || strings.HasPrefix(importPath, ffiRoot+"/")) {
		modulePath, err := readGoModulePath(pkg.RootPath)
		if os.IsNotExist(err) {
			return "", fmt.Errorf("project-local Go FFI requires a go.mod; run `go mod init %s` in %s", pkg.Name, pkg.RootPath)
		}
		if err != nil {
			return "", fmt.Errorf("read Go module for Ard package %q: %w", pkg.Name, err)
		}
		if modulePath != "" {
			return modulePath + strings.TrimPrefix(importPath, pkg.Name), nil
		}
	}

	alias, suffix, _ := strings.Cut(importPath, "/")
	target := aliases[alias]
	if target == "" {
		return importPath, nil
	}
	if suffix == "" {
		return target, nil
	}
	return target + "/" + suffix, nil
}

func (mr *ModuleResolver) goImportAliasesForPackage(packageID string, pkg PackageInfo) (map[string]string, error) {
	if packageID == mr.project.RootPackageID {
		return mr.project.Go.Imports, nil
	}
	if cached, ok := mr.goImportAliases[packageID]; ok {
		return cached.aliases, cached.err
	}
	document, err := manifest.ParseFile(filepath.Join(pkg.RootPath, "ard.toml"))
	if err != nil {
		err = fmt.Errorf("read Go import aliases for Ard package %q: %w", pkg.Name, err)
	}
	result := goImportAliasesResult{err: err}
	if document != nil {
		result.aliases = document.Go.Imports
	}
	mr.goImportAliases[packageID] = result
	return result.aliases, result.err
}

func (mr *ModuleResolver) packageInfo(packageID string) PackageInfo {
	if mr != nil && mr.project != nil {
		if pkg, ok := mr.project.Packages[packageID]; ok {
			if pkg.Dependencies == nil {
				pkg.Dependencies = map[string]string{}
			}
			return pkg
		}
		if pkg, ok := mr.project.Packages[mr.project.RootPackageID]; ok {
			if pkg.Dependencies == nil {
				pkg.Dependencies = map[string]string{}
			}
			return pkg
		}
		return PackageInfo{ID: "root", Name: mr.project.ProjectName, RootPath: mr.project.RootPath, Dependencies: map[string]string{}}
	}
	return PackageInfo{ID: "root", Name: "", RootPath: ".", Dependencies: map[string]string{}}
}

func (mr *ModuleResolver) resolvePackageModule(packageID string, modulePath string) (ResolvedImport, error) {
	pkg, ok := mr.project.Packages[packageID]
	if !ok {
		return ResolvedImport{}, fmt.Errorf("unknown package ID %q", packageID)
	}
	if pkg.RootPath == "" {
		return ResolvedImport{}, fmt.Errorf("package %q has no source root", pkg.Name)
	}
	dep := DependencyInfo{Alias: pkg.Name, Name: pkg.Name, RootPath: pkg.RootPath, Git: pkg.Git, Commit: pkg.Commit, Requested: pkg.Requested, PackageID: pkg.ID, SourcePath: pkg.Path}
	if pkg.Git != "" {
		dep.SourcePath = ""
	}
	return mr.resolveDependencyModule(dep, modulePath)
}

func (mr *ModuleResolver) resolveDependencyModule(dep DependencyInfo, modulePath string) (ResolvedImport, error) {
	depRoot := dep.RootPath
	if depRoot == "" && dep.SourcePath != "" {
		depRoot = dep.SourcePath
	}
	if depRoot == "" && dep.Git != "" {
		return ResolvedImport{}, fmt.Errorf("dependency %q is not locked; run `ard add` with a tag, commit, or latest", dep.Alias)
	}
	if depRoot == "" {
		return ResolvedImport{}, fmt.Errorf("dependency %q has no source root", dep.Alias)
	}
	validatedRoot, err := validatePackageRoot(depRoot)
	if errors.Is(err, os.ErrNotExist) {
		if dep.Git != "" {
			return ResolvedImport{}, fmt.Errorf("dependency %q is not available in Ard cache at %s; run `ard deps fetch`", dep.Alias, depRoot)
		}
		return ResolvedImport{}, fmt.Errorf("dependency %q path does not exist: %s", dep.Alias, depRoot)
	}
	if err != nil {
		return ResolvedImport{}, fmt.Errorf("failed to resolve dependency %q: %w", dep.Alias, err)
	}
	fullPath, err := resolveContainedModulePath(validatedRoot, modulePath)
	if errors.Is(err, os.ErrNotExist) {
		expectedPath := filepath.Join(validatedRoot, filepath.FromSlash(modulePath)+".ard")
		return ResolvedImport{}, fmt.Errorf("module file not found: %s", expectedPath)
	}
	if err != nil {
		return ResolvedImport{}, err
	}
	packageID := dep.PackageID
	if packageID == "" {
		packageID = dep.Alias
	}
	canonicalModulePath := mr.canonicalModulePath(packageID, dep.Name, modulePath)
	if mr.modulePackages != nil {
		mr.modulePackages[canonicalModulePath] = packageID
	}
	return ResolvedImport{FilePath: fullPath, ModulePath: canonicalModulePath, PackageID: packageID}, nil
}

func resolveContainedModulePath(packageRoot string, modulePath string) (string, error) {
	if err := validateLogicalImportPath(modulePath); err != nil {
		return "", err
	}

	components := strings.Split(modulePath, "/")
	components[len(components)-1] += ".ard"
	fullPath := filepath.Join(packageRoot, filepath.Join(components...))
	rel, err := filepath.Rel(packageRoot, fullPath)
	if err != nil {
		return "", fmt.Errorf("failed to verify module path containment: %w", err)
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", fmt.Errorf("invalid import path: module resolves outside package root")
	}

	current := packageRoot
	for _, component := range components {
		current = filepath.Join(current, component)
		info, err := os.Lstat(current)
		if err != nil {
			return "", fmt.Errorf("failed to inspect module path %s: %w", current, err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("module path must not contain a symlink: %s", current)
		}
	}
	return fullPath, nil
}

func (mr *ModuleResolver) canonicalModulePath(packageID string, packageName string, modulePath string) string {
	if packageID == "" || packageID == mr.project.RootPackageID {
		if packageName != "" && modulePath != packageName && !strings.HasPrefix(modulePath, packageName+"/") {
			return packageName + "/" + modulePath
		}
		return modulePath
	}
	return PackageModulePrefix(packageID) + "/" + modulePath
}

// GetProjectInfo returns the current project information
// DependencyPackageName reports the name of the dependency package with the
// given ID. It returns false for the root project and unknown packages.
func (mr *ModuleResolver) DependencyPackageName(packageID string) (string, bool) {
	if mr == nil || mr.project == nil || packageID == "" || packageID == mr.project.RootPackageID {
		return "", false
	}
	pkg, ok := mr.project.Packages[packageID]
	if !ok {
		return "", false
	}
	if pkg.Name == "" {
		return packageID, true
	}
	return pkg.Name, true
}

func (mr *ModuleResolver) GetProjectInfo() *ProjectInfo {
	return mr.project
}

// Platform is the target platform modules are selected for (ADR 0082): the
// explicit platform from BuildOptions, or the go tool's default.
func (mr *ModuleResolver) Platform() platform.Platform {
	mr.platformOnce.Do(func() {
		if mr.project != nil && !mr.project.Platform.IsZero() {
			mr.platform = mr.project.Platform
			return
		}
		dir := ""
		if mr.project != nil {
			dir = mr.project.RootPath
		}
		mr.platform = platform.Detect(dir)
	})
	return mr.platform
}

// LoadModule loads and parses a module file from the given import path.
func (mr *ModuleResolver) LoadModule(importPath string) (*parse.Program, error) {
	filePath, err := mr.ResolveImportPath(importPath)
	if err != nil {
		return nil, err
	}
	return mr.LoadModuleFile(filePath)
}

func (mr *ModuleResolver) LoadModuleFile(filePath string) (*parse.Program, error) {
	filePath = filepath.Clean(filePath)
	if cachedAST, exists := mr.astCache[filePath]; exists {
		return cachedAST, nil
	}
	var sourceCode []byte
	if overlay, ok := mr.overlays[filePath]; ok {
		sourceCode = []byte(overlay)
	} else {
		var err error
		sourceCode, err = os.ReadFile(filePath)
		if err != nil {
			return nil, fmt.Errorf("failed to read module file %s: %w", filePath, err)
		}
	}
	result := parse.Parse(sourceCode, filePath)
	if len(result.Errors) > 0 {
		return nil, fmt.Errorf("failed to parse module %s: %s", filePath, result.Errors[0].Message)
	}
	program := result.Program
	mr.astCache[filePath] = program
	return program, nil
}

// LoadModuleWithDependencies loads a module and all its dependencies, detecting circular dependencies.
func (mr *ModuleResolver) LoadModuleWithDependencies(importPath string) (*parse.Program, error) {
	resolved, err := mr.ResolveImport("", importPath)
	if err != nil {
		return nil, err
	}
	return mr.loadModuleRecursive(resolved)
}

// loadModuleRecursive is the internal method that handles recursive loading with cycle detection.
func (mr *ModuleResolver) loadModuleRecursive(resolved ResolvedImport) (*parse.Program, error) {
	modulePath := resolved.ModulePath
	if slices.Contains(mr.loadingChain, modulePath) {
		chain := append(mr.loadingChain, modulePath)
		return nil, fmt.Errorf("circular dependency detected: %s", strings.Join(chain, " -> "))
	}
	mr.loadingChain = append(mr.loadingChain, modulePath)
	defer func() {
		if len(mr.loadingChain) > 0 {
			mr.loadingChain = mr.loadingChain[:len(mr.loadingChain)-1]
		}
	}()

	program, err := mr.LoadModuleFile(resolved.FilePath)
	if err != nil {
		return nil, err
	}

	for _, imp := range program.Imports {
		if strings.HasPrefix(imp.Path, "ard/") {
			continue
		}
		child, err := mr.ResolveImport(modulePath, imp.Path)
		if err != nil {
			return nil, fmt.Errorf("failed to load dependency %s: %w", imp.Path, err)
		}
		_, err = mr.loadModuleRecursive(child)
		if err != nil {
			return nil, fmt.Errorf("failed to load dependency %s: %w", imp.Path, err)
		}
	}

	return program, nil
}
