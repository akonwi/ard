// Package analysis is the LSP's snapshot-based analysis engine
// (docs/adrs/0043-rebuild-lsp-on-snapshot-analysis.md).
//
// A Workspace owns open-document overlays. Each change produces a new
// immutable Snapshot; feature requests run against a snapshot and never
// re-parse or re-check what a previous snapshot already computed. Memoization
// is content-addressed:
//
//   - parse results are keyed by file content hash
//   - check results are keyed by the content signature of the file's import
//     closure, so editing one module only re-checks its dependents
//   - Go package metadata lives in one shared, mutex-guarded resolver per
//     project, invalidated only when go.mod/go.sum change
package analysis

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"runtime/debug"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/akonwi/ard/compiler/air"
	"github.com/akonwi/ard/compiler/checker"
	"github.com/akonwi/ard/compiler/ctoolchain"
	"github.com/akonwi/ard/compiler/native"
	"github.com/akonwi/ard/compiler/ownership"
	"github.com/akonwi/ard/compiler/parse"
	"github.com/akonwi/ard/compiler/platform"
)

// Engine holds project-wide shared analysis state. It is safe for concurrent
// use by multiple snapshots.
type Engine struct {
	projectRoot string

	mu sync.Mutex
	// primary is the platform files are analyzed for. Declarations other
	// platforms select are analyzed in extra per-platform views (ADR 0082).
	primary platform.Platform
	// goSessions holds one primed Go resolver session per platform.
	goSessions   map[platform.Platform]*goSession
	parseCache   map[string]*parseEntry // content hash -> parse result
	checkCache   map[string]*FileAnalysis
	checkCalls   map[string]*checkCall // content signature -> in-flight check
	dependencies map[string]dependencyEntry
	dependents   map[string]map[string]struct{}
	// insertion order for simple bounded eviction
	parseOrder []string
	checkOrder []string
}

const (
	maxParseEntries = 256
	maxCheckEntries = 64
)

// parseEntry caches one parse result. The *parse.Program is shared across
// concurrent checks and snapshots; the checker must never mutate the parse
// tree (it builds its own checked program). This is a load-bearing invariant
// of the cache.
type parseEntry struct {
	program *parse.Program
	errors  []parse.ParseError
}

type checkCall struct {
	done     chan struct{}
	analysis *FileAnalysis
	err      error
	cache    bool
}

type dependencyEntry struct {
	revision uint64
	known    bool
	imports  map[string]struct{}
}

// FileAnalysis is the immutable result of analyzing one file. It retains
// only what features consume — not the whole Checker — so the bounded cache
// stays small.
type FileAnalysis struct {
	FilePath    string
	Program     *parse.Program
	ParseErrors []parse.ParseError
	Diagnostics []checker.Diagnostic
	Spans       *checker.SpanIndex
	// Checked is the checker's output program: imports, struct-method side
	// tables, and public symbols. Like Program, it is shared across snapshot
	// consumers and must be treated as read-only.
	Checked *checker.Program
	// Module is the checked module view exposing public symbols (functions,
	// types, enums, module values) by name. Read-only.
	Module checker.Module
	// Signature identifies the inputs this analysis was computed from.
	Signature string
	// Platform is the platform the file was checked for (ADR 0082).
	Platform platform.Platform
}

// goSession is one primed go/packages session for a platform.
type goSession struct {
	resolver *lockedGoResolver
	modHash  string
	// settings is goResolverSettings for the project the session loaded.
	settings string
	primed   map[string]bool // go import paths primed into the session
	// cNames holds, for each C import primed into the session, the C names
	// its generated package binds (ADR 0092).
	cNames   map[cImportKey]map[string]bool
	cRuntime bool
	// cExports are the exports the session's C headers declare, by name.
	cExports map[string]checker.CExport
}

type cImportKey struct{ packageID, name string }

// NewEngine creates an engine rooted at the given project directory.
func NewEngine(projectRoot string) *Engine {
	return &Engine{
		projectRoot:  projectRoot,
		goSessions:   map[platform.Platform]*goSession{},
		parseCache:   map[string]*parseEntry{},
		checkCache:   map[string]*FileAnalysis{},
		checkCalls:   map[string]*checkCall{},
		dependencies: map[string]dependencyEntry{},
		dependents:   map[string]map[string]struct{}{},
	}
}

// ProjectRoot returns the engine's project root directory.
func (e *Engine) ProjectRoot() string { return e.projectRoot }

// PrimaryPlatform is the platform files are analyzed for: the go tool's
// default platform unless SetPrimaryPlatform chose another.
func (e *Engine) PrimaryPlatform() platform.Platform {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.primary.IsZero() {
		e.primary = platform.Detect(e.projectRoot)
	}
	return e.primary
}

// SetPrimaryPlatform makes the engine analyze files for target.
func (e *Engine) SetPrimaryPlatform(target platform.Platform) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.primary = target
}

// --- shared Go resolver ---

// lockedGoResolver serializes access to the underlying GoPackagesResolver,
// which memoizes go/packages loads but is not goroutine-safe. Wrapping also
// intentionally opts LSP checks out of the checker's per-check auto-prime
// (which type-asserts *GoPackagesResolver): the engine owns session priming
// with the workspace-wide union in goResolverFor.
type lockedGoResolver struct {
	mu    sync.Mutex
	inner *checker.GoPackagesResolver
}

func (r *lockedGoResolver) ResolveGoPackage(path string) (*checker.GoPackage, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.inner.ResolveGoPackage(path)
}

func (r *lockedGoResolver) ResolveCImport(packageID string, name string) (string, map[string]string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.inner.ResolveCImport(packageID, name)
}

// goResolverFor returns the shared primed Go resolver session (ADR 0044 A3).
// The session is one go/packages load covering every Go import path the
// workspace has needed, so all Go types within a check share one go/types
// universe. It is rebuilt when go.mod/go.sum change or when a check needs
// paths the session has not primed; rebuilds prime the union of previous and
// newly needed paths so other files' packages stay in the same session.
func (e *Engine) goResolverFor(projectInfo *checker.ProjectInfo, moduleResolver *checker.ModuleResolver, imports checker.ForeignImports) checker.GoPackageResolver {
	goPaths := imports.Go
	sig := e.goModSignature()
	e.mu.Lock()
	defer e.mu.Unlock()
	var target platform.Platform
	if projectInfo != nil {
		target = projectInfo.Platform
	}
	settings := goResolverSettings(projectInfo)
	session := e.goSessions[target]
	if session != nil && (session.modHash != sig || session.settings != settings) {
		session = nil
	}
	if session != nil {
		covered := true
		for _, path := range goPaths {
			if !session.primed[path] {
				covered = false
				break
			}
		}
		if covered && (imports.CRuntime && !session.cRuntime) {
			covered = false
		}
		// ard_export.h declares exactly the program's exports, as a build's
		// does, so C that calls a removed export fails here too.
		if len(session.cExports) != len(imports.CExports) {
			covered = false
		}
		for _, export := range imports.CExports {
			if declared, ok := session.cExports[export.Name]; !ok || declared.Declaration() != export.Declaration() {
				covered = false
			}
		}
		for _, use := range imports.C {
			bound := session.cNames[cImportKey{use.PackageID, use.Name}]
			if bound == nil {
				covered = false
				break
			}
			for _, name := range use.Names {
				if !bound[name] {
					covered = false
					break
				}
			}
		}
		if covered {
			if projectInfo != nil && projectInfo.CModuleRoots == nil {
				projectInfo.CModuleRoots = session.resolver.inner.CModuleRoots()
			}
			return session.resolver
		}
	}
	root := e.projectRoot
	var tags []string
	if projectInfo != nil {
		root = projectInfo.RootPath
		tags = projectInfo.Go.BuildTags
	}
	primed := map[string]bool{}
	if session != nil {
		// Carry previously primed paths into the new session so the rest of
		// the workspace keeps resolving from the same universe. Paths that
		// fail to load only cost a per-path error entry.
		for path := range session.primed {
			primed[path] = true
		}
	}
	for _, path := range goPaths {
		primed[path] = true
	}
	union := make([]string, 0, len(primed))
	for path := range primed {
		union = append(union, path)
	}
	sort.Strings(union)
	// Likewise keep the C names earlier checks needed bound.
	cNames := map[cImportKey]map[string]bool{}
	cRuntime := imports.CRuntime
	if session != nil {
		cRuntime = cRuntime || session.cRuntime
		for key, names := range session.cNames {
			cNames[key] = maps.Clone(names)
		}
	}
	for _, use := range imports.C {
		key := cImportKey{use.PackageID, use.Name}
		if cNames[key] == nil {
			cNames[key] = map[string]bool{}
		}
		for _, name := range use.Names {
			cNames[key][name] = true
		}
	}
	cExports := map[string]checker.CExport{}
	for _, export := range imports.CExports {
		cExports[export.Name] = export
	}
	unionImports := checker.ForeignImports{Go: union, CRuntime: cRuntime}
	for _, name := range slices.Sorted(maps.Keys(cExports)) {
		unionImports.CExports = append(unionImports.CExports, cExports[name])
	}
	for key, names := range cNames {
		unionImports.C = append(unionImports.C, checker.CImportUse{PackageID: key.packageID, Name: key.name, Names: slices.Sorted(maps.Keys(names))})
	}
	resolver := checker.NewGoPackagesResolver(root, tags)
	resolver.DependencyModuleRoots = checker.DependencyGoModuleRoots(projectInfo)
	resolver.Platform = target
	resolver.UseProjectCToolchain(projectInfo)
	// Prime on a fresh resolver cannot fail: load-level failures (for
	// example an unreadable go.mod) are recorded per path and surface as
	// diagnostics at each Go import.
	if err := resolver.PrimeImports(moduleResolver, unionImports); err != nil {
		panic(fmt.Sprintf("prime fresh Go resolver session: %v", err))
	}
	session = &goSession{resolver: &lockedGoResolver{inner: resolver}, modHash: sig, settings: settings, primed: primed, cNames: cNames, cRuntime: cRuntime, cExports: cExports}
	e.goSessions[target] = session
	return session.resolver
}

// goResolverSettings describes the project settings a Go resolver session
// loads packages with, other than the platform it is kept under: build
// tags, and the C compilers and minimum OS versions cgo is built with
// (ADR 0091), as well as the Go and C compiler settings of the environment.
func goResolverSettings(info *checker.ProjectInfo) string {
	var b strings.Builder
	if info != nil {
		fmt.Fprintf(&b, "root=%s\ntags=%s\ncc=%s\ncxx=%s\n", info.RootPath, strings.Join(info.Go.BuildTags, ","), info.CC, info.CXX)
		names := make([]string, 0, len(info.Platforms))
		for name := range info.Platforms {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			fmt.Fprintf(&b, "platform %s min_version=%s\n", name, info.Platforms[name].MinVersion)
		}
	}
	b.WriteString(ctoolchain.EnvSignature(os.Environ()))
	return b.String()
}

// manifestSignature hashes the project manifest and lockfile so dependency
// configuration changes invalidate cached checks.
func (e *Engine) manifestSignature() string {
	h := sha256.New()
	for _, name := range []string{"ard.toml", "ard.lock"} {
		data, err := os.ReadFile(filepath.Join(e.projectRoot, name))
		if err == nil {
			h.Write(data)
		}
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil)[:8])
}

func (e *Engine) goModSignature() string {
	h := sha256.New()
	// ard.toml holds the [c] tables that configure C imports (ADR 0092).
	for _, name := range []string{"go.mod", "go.sum", "ard.toml"} {
		data, err := os.ReadFile(filepath.Join(e.projectRoot, name))
		if err == nil {
			h.Write(data)
		}
		h.Write([]byte{0})
	}
	// The project's C, whose headers declare what C imports bind. Sizes and
	// times stand for contents, so a check reads no more than it lists.
	ffi := filepath.Join(e.projectRoot, "ffi")
	_ = filepath.WalkDir(ffi, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !cInputExtensions[filepath.Ext(path)] {
			return nil
		}
		info, err := entry.Info()
		if err == nil {
			fmt.Fprintf(h, "%s\x00%d\x00%d\x00", path, info.Size(), info.ModTime().UnixNano())
		}
		return nil
	})
	return hex.EncodeToString(h.Sum(nil)[:8])
}

// cInputExtensions are the files of a project C directory whose changes
// change what a C import binds.
var cInputExtensions = map[string]bool{
	".h": true, ".hh": true, ".hpp": true, ".hxx": true,
	".c": true, ".cc": true, ".cpp": true, ".cxx": true, ".m": true, ".s": true, ".S": true,
}

// --- memoized parsing ---

// parseFile parses source, memoized by content hash.
func (e *Engine) parseFile(content []byte, filePath string) *parseEntry {
	key := hashBytes(content)
	e.mu.Lock()
	if entry, ok := e.parseCache[key]; ok {
		e.mu.Unlock()
		return entry
	}
	e.mu.Unlock()

	result := parse.Parse(content, filePath)
	entry := &parseEntry{program: result.Program, errors: result.Errors}

	e.mu.Lock()
	if _, ok := e.parseCache[key]; !ok {
		e.parseCache[key] = entry
		e.parseOrder = append(e.parseOrder, key)
		if len(e.parseOrder) > maxParseEntries {
			evict := e.parseOrder[0]
			e.parseOrder = e.parseOrder[1:]
			delete(e.parseCache, evict)
		}
	}
	e.mu.Unlock()
	return entry
}

func hashBytes(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:16])
}

// --- snapshots ---

// Workspace owns the mutable open-document state and produces snapshots.
type Workspace struct {
	engine *Engine

	mu       sync.Mutex
	overlays map[string]string // absolute file path -> content
	revision uint64
}

// NewWorkspace creates a workspace over the engine.
func NewWorkspace(engine *Engine) *Workspace {
	return &Workspace{
		engine:   engine,
		overlays: map[string]string{},
	}
}

// SetOverlay records unsaved editor content for a file and bumps the
// revision. Setting identical content is a no-op so callers may sync
// overlays idempotently.
func (w *Workspace) SetOverlay(filePath string, content string) uint64 {
	w.mu.Lock()
	defer w.mu.Unlock()
	if existing, ok := w.overlays[filePath]; ok && existing == content {
		return w.revision
	}
	w.overlays[filePath] = content
	w.revision++
	return w.revision
}

// DeleteOverlay removes editor content for a closed file.
func (w *Workspace) DeleteOverlay(filePath string) uint64 {
	w.mu.Lock()
	defer w.mu.Unlock()
	if _, ok := w.overlays[filePath]; !ok {
		return w.revision
	}
	delete(w.overlays, filePath)
	w.revision++
	return w.revision
}

// Revision returns the current workspace revision.
func (w *Workspace) Revision() uint64 {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.revision
}

// Snapshot captures the current overlay state as an immutable view.
func (w *Workspace) Snapshot() *Snapshot {
	w.mu.Lock()
	defer w.mu.Unlock()
	overlays := make(map[string]string, len(w.overlays))
	for k, v := range w.overlays {
		overlays[k] = v
	}
	return &Snapshot{
		engine:   w.engine,
		overlays: overlays,
		revision: w.revision,
	}
}

// Snapshot is an immutable view of workspace state. Feature requests run
// against a snapshot.
type Snapshot struct {
	engine   *Engine
	overlays map[string]string
	revision uint64
}

// Revision returns the workspace revision this snapshot was taken at.
func (s *Snapshot) Revision() uint64 { return s.revision }

// WithOverlay derives an immutable snapshot with one file replaced. The base
// snapshot and workspace remain unchanged. Synthetic completion and signature
// requests use this to retain one coherent set of sibling overlays.
func (s *Snapshot) WithOverlay(filePath string, content string) *Snapshot {
	overlays := make(map[string]string, len(s.overlays)+1)
	for path, source := range s.overlays {
		overlays[path] = source
	}
	overlays[filePath] = content
	return &Snapshot{engine: s.engine, overlays: overlays, revision: s.revision}
}

// Content returns the file's current content: the overlay when open,
// otherwise the on-disk bytes.
func (s *Snapshot) Content(filePath string) ([]byte, error) {
	if text, ok := s.overlays[filePath]; ok {
		return []byte(text), nil
	}
	return os.ReadFile(filePath)
}

// Parse returns the memoized parse of the file at this snapshot.
func (s *Snapshot) Parse(filePath string) (*parse.Program, []parse.ParseError, error) {
	content, err := s.Content(filePath)
	if err != nil {
		return nil, nil, err
	}
	entry := s.engine.parseFile(content, filePath)
	return entry.program, entry.errors, nil
}

// Analyze parses and checks the file at this snapshot, memoized by the
// content signature of the file's import closure. Panics in the checker are
// recovered and reported as errors; failed analyses are not cached.
func (s *Snapshot) Analyze(filePath string) (*FileAnalysis, error) {
	return s.analyze(context.Background(), filePath, true, platform.Platform{})
}

// AnalyzeCtx is Analyze with cooperative cancellation: the context is
// checked between pipeline stages (before parse, signature, and check), so
// a superseded or timed-out request stops before the expensive stage instead
// of burning a full check. The checker itself is not interruptible.
func (s *Snapshot) AnalyzeCtx(ctx context.Context, filePath string) (*FileAnalysis, error) {
	return s.analyze(ctx, filePath, true, platform.Platform{})
}

// AnalyzeEphemeral analyzes without inserting into the check cache. Used for
// synthetic content (e.g. completion placeholder patching) that would
// otherwise thrash the bounded cache with never-reused entries.
func (s *Snapshot) AnalyzeEphemeral(ctx context.Context, filePath string) (*FileAnalysis, error) {
	return s.analyze(ctx, filePath, false, platform.Platform{})
}

// analyze checks the file for target, or for the engine's primary platform
// when target is zero. Only primary analyses track the dependency graph;
// other platforms import a subset of the same files.
func (s *Snapshot) analyze(ctx context.Context, filePath string, cache bool, target platform.Platform) (analysis *FileAnalysis, err error) {
	defer func() {
		if r := recover(); r != nil {
			analysis = nil
			err = fmt.Errorf("analysis panic: %v\n%s", r, debug.Stack())
		}
	}()

	if err := ctx.Err(); err != nil {
		return nil, err
	}
	content, err := s.Content(filePath)
	if err != nil {
		return nil, err
	}
	entry := s.engine.parseFile(content, filePath)
	if entry.program == nil {
		return nil, fmt.Errorf("parse returned no program for %s", filePath)
	}
	primary := target.IsZero()
	if primary {
		target = s.engine.PrimaryPlatform()
	}
	track := cache && primary
	if len(entry.errors) > 0 && cache {
		if track {
			s.engine.updateDependencies(filePath, nil, s.revision, false)
		}
		// Parse errors block checking on the cached path; not cached in
		// checkCache because the parse cache already makes this cheap.
		// Ephemeral (tooling-patched) analyses continue: signature help and
		// completion need best-effort checking of partial ASTs, and Analyze
		// recovers checker panics.
		return &FileAnalysis{
			FilePath:    filePath,
			Program:     entry.program,
			ParseErrors: entry.errors,
			Platform:    target,
		}, nil
	}

	if err := ctx.Err(); err != nil {
		return nil, err
	}
	moduleResolver, relPath, err := s.newModuleResolver(filePath, target)
	if err != nil {
		if track {
			s.engine.updateDependencies(filePath, nil, s.revision, false)
		}
		return nil, err
	}

	sig := s.signature(filePath, content, entry.program, moduleResolver, relPath, track, target)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return s.engine.checkOnce(ctx, sig, cache, func() (*FileAnalysis, error) {
		return s.check(filePath, relPath, entry.program, entry.errors, moduleResolver, sig)
	})
}

// checkOnce shares one in-flight check for a content signature. Each caller
// waits with its own context; cancellation stops that waiter without aborting
// work still needed by other requests. Failed checks are shared but not cached.
func (e *Engine) checkOnce(ctx context.Context, sig string, cache bool, run func() (*FileAnalysis, error)) (*FileAnalysis, error) {
	e.mu.Lock()
	if cached, ok := e.checkCache[sig]; ok {
		e.mu.Unlock()
		return cached, nil
	}
	if err := ctx.Err(); err != nil {
		e.mu.Unlock()
		return nil, err
	}
	call := e.checkCalls[sig]
	start := false
	if call == nil {
		call = &checkCall{done: make(chan struct{}), cache: cache}
		e.checkCalls[sig] = call
		start = true
	} else if cache {
		// An ephemeral request may have started the call. Upgrade it when a
		// normal analysis joins so the successful result is retained.
		call.cache = true
	}
	e.mu.Unlock()

	if start {
		go e.finishCheckCall(sig, call, run)
	}

	select {
	case <-call.done:
		return call.analysis, call.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (e *Engine) finishCheckCall(sig string, call *checkCall, run func() (*FileAnalysis, error)) {
	analysis, err := runCheckSafely(run)

	e.mu.Lock()
	if err == nil && call.cache {
		if cached, ok := e.checkCache[sig]; ok {
			analysis = cached
		} else {
			e.checkCache[sig] = analysis
			e.checkOrder = append(e.checkOrder, sig)
			if len(e.checkOrder) > maxCheckEntries {
				evict := e.checkOrder[0]
				e.checkOrder = e.checkOrder[1:]
				delete(e.checkCache, evict)
			}
		}
	}
	call.analysis = analysis
	call.err = err
	if e.checkCalls[sig] == call {
		delete(e.checkCalls, sig)
	}
	close(call.done)
	e.mu.Unlock()
}

func runCheckSafely(run func() (*FileAnalysis, error)) (analysis *FileAnalysis, err error) {
	defer func() {
		if r := recover(); r != nil {
			analysis = nil
			err = fmt.Errorf("analysis panic: %v\n%s", r, debug.Stack())
		}
	}()
	return run()
}

func (e *Engine) updateDependencies(filePath string, imports []string, revision uint64, known bool) {
	filePath = filepath.Clean(filePath)
	e.mu.Lock()
	defer e.mu.Unlock()
	previous, exists := e.dependencies[filePath]
	if exists && previous.revision > revision {
		return
	}
	for imported := range previous.imports {
		delete(e.dependents[imported], filePath)
		if len(e.dependents[imported]) == 0 {
			delete(e.dependents, imported)
		}
	}
	entry := dependencyEntry{revision: revision, known: known, imports: map[string]struct{}{}}
	if known {
		for _, imported := range imports {
			imported = filepath.Clean(imported)
			if imported == filePath {
				continue
			}
			entry.imports[imported] = struct{}{}
			if e.dependents[imported] == nil {
				e.dependents[imported] = map[string]struct{}{}
			}
			e.dependents[imported][filePath] = struct{}{}
		}
	}
	e.dependencies[filePath] = entry
}

// AffectedFiles returns candidate files equal to or transitively dependent on
// changedPath. complete is false when any candidate's import closure has not
// been resolved successfully, so callers can safely fall back to broader
// invalidation.
func (e *Engine) AffectedFiles(changedPath string, candidates []string) (affected []string, complete bool) {
	changedPath = filepath.Clean(changedPath)
	e.mu.Lock()
	defer e.mu.Unlock()
	candidateSet := make(map[string]struct{}, len(candidates))
	known := make(map[string]struct{}, len(candidates))
	queue := make([]string, 0, len(candidates))
	for _, candidate := range candidates {
		candidate = filepath.Clean(candidate)
		candidateSet[candidate] = struct{}{}
		queue = append(queue, candidate)
	}
	for len(queue) > 0 {
		current := queue[0]
		queue = queue[1:]
		if _, ok := known[current]; ok {
			continue
		}
		known[current] = struct{}{}
		entry, ok := e.dependencies[current]
		if !ok || !entry.known {
			return nil, false
		}
		for imported := range entry.imports {
			queue = append(queue, imported)
		}
	}
	seen := map[string]struct{}{changedPath: {}}
	queue = []string{changedPath}
	for len(queue) > 0 {
		current := queue[0]
		queue = queue[1:]
		for dependent := range e.dependents[current] {
			if _, ok := seen[dependent]; ok {
				continue
			}
			seen[dependent] = struct{}{}
			queue = append(queue, dependent)
		}
	}
	for filePath := range seen {
		if _, ok := candidateSet[filePath]; ok {
			affected = append(affected, filePath)
		}
	}
	sort.Strings(affected)
	return affected, true
}

// newModuleResolver builds a resolver rooted at the project with snapshot
// overlays applied, and returns the file's project-relative module path.
func (s *Snapshot) newModuleResolver(filePath string, target platform.Platform) (*checker.ModuleResolver, string, error) {
	root := s.engine.projectRoot
	if root == "" {
		root = filepath.Dir(filePath)
	}
	moduleResolver, err := checker.NewModuleResolverWithOptions(root, checker.BuildOptions{Platform: target})
	if err != nil {
		return nil, "", fmt.Errorf("module resolver: %w", err)
	}
	for overlayPath, overlaySource := range s.overlays {
		moduleResolver.SetOverlay(overlayPath, overlaySource)
	}
	relPath, err := filepath.Rel(root, filePath)
	if err != nil || strings.HasPrefix(relPath, "..") {
		relPath = filePath
	}
	return moduleResolver, relPath, nil
}

// nativeTarget is what a project's ard.toml names to be built for the
// native target.
const nativeTarget = "native"

// check runs the checker for the file with snapshot overlays applied.
func (s *Snapshot) check(filePath string, relPath string, program *parse.Program, parseErrors []parse.ParseError, moduleResolver *checker.ModuleResolver, sig string) (*FileAnalysis, error) {
	projectInfo := moduleResolver.GetProjectInfo()
	// Pre-scan this check's import closure for Go paths so the shared
	// session is primed before checking begins (ADR 0044). The module
	// resolver carries the snapshot overlays, so unsaved edits participate.
	options := checker.CheckOptions{RecordSpans: true, HasParseErrors: len(parseErrors) > 0}
	if projectInfo != nil && projectInfo.Target == nativeTarget {
		// A project built for the native target has that target's modules
		// and its stand-ins for Go packages, and no Go toolchain to ask.
		options.GoResolver = native.NewHostResolverFor(projectInfo.Platform, "")
		options.TargetModules = native.Modules()
	} else {
		imports := checker.CollectForeignImports(moduleResolver, checker.GoImportScanEntry{Program: program, ModulePath: strings.TrimSuffix(relPath, ".ard")})
		options.GoResolver = s.engine.goResolverFor(projectInfo, moduleResolver, imports)
	}

	c := checker.New(relPath, program, moduleResolver, options)
	c.Check()

	module := c.Module()
	diagnostics := c.Diagnostics()
	if projectInfo != nil && projectInfo.Target == nativeTarget && len(parseErrors) == 0 {
		diagnostics = append(diagnostics, ownershipDiagnostics(module, diagnostics, projectInfo.RootPath, filePath, projectInfo.NoCollector)...)
	}
	return &FileAnalysis{
		FilePath:    filePath,
		Program:     program,
		ParseErrors: parseErrors,
		Diagnostics: diagnostics,
		Spans:       c.Spans(),
		Checked:     module.Program(),
		Module:      module,
		Signature:   sig,
		Platform:    projectInfo.Platform,
	}, nil
}

// ownershipDiagnostics returns where a file breaks the ownership rules a
// native project is built by (ADR 0095), as building it would report them:
// every rule without the collector, and with it only the warning about a
// `mut` module binding code a fiber runs uses. The rules are checked on a
// program that has passed the checker, so a file with errors of that kind
// has none of these yet.
func ownershipDiagnostics(module checker.Module, found []checker.Diagnostic, root string, filePath string, noCollector bool) (result []checker.Diagnostic) {
	for _, diagnostic := range found {
		if diagnostic.Kind == checker.Error {
			return nil
		}
	}
	// A file that is being typed is not always one the later stages were
	// written for. Whatever they make of it, the editor keeps its answers.
	defer func() {
		if recover() != nil {
			result = nil
		}
	}()
	program, err := air.Lower(module)
	if err != nil {
		return nil
	}
	target, err := filepath.Abs(filePath)
	if err != nil {
		target = filePath
	}
	options := ownership.Options{Root: root, Include: native.FollowsOwnership}
	check := ownership.FiberWarnings
	if noCollector {
		check = ownership.Check
	}
	var here []ownership.Diagnostic
	for _, diagnostic := range check(program, options) {
		// The modules a file imports are checked with it, and report in
		// their own files.
		if diagnostic.File == target {
			here = append(here, diagnostic)
		}
	}
	return ownership.CheckerDiagnostics(here)
}

// signature computes a content signature over the file and its transitive
// import closure, resolved through the real module resolver so dependency
// aliases and package deps participate. Check results are reusable across
// snapshots that did not touch any input of this file.
//
// Standard-library imports (ard/*) are skipped because they are embedded in the
// compiler binary. `ard/embed` is the exception: importing it adds the owning
// package's resource tree to the signature.
func collectEmbeddedInputSpec(program *parse.Program) checker.EmbeddedInputSpec {
	spec := checker.EmbeddedInputSpec{}
	if program == nil {
		return spec
	}
	aliases := map[string]bool{}
	for _, imported := range program.Imports {
		if imported.Path == checker.EmbedModulePath {
			aliases[imported.Alias()] = true
		}
	}
	if len(aliases) == 0 {
		return spec
	}
	exactSeen := map[string]bool{}
	patternSetSeen := map[string]bool{}
	seenPointers := map[uintptr]bool{}
	var walk func(reflect.Value)
	walk = func(value reflect.Value) {
		if !value.IsValid() {
			return
		}
		if value.Kind() == reflect.Interface || value.Kind() == reflect.Pointer {
			if value.IsNil() {
				return
			}
			if value.Kind() == reflect.Pointer {
				pointer := value.Pointer()
				if seenPointers[pointer] {
					return
				}
				seenPointers[pointer] = true
			}
			if value.CanInterface() {
				if call, ok := value.Interface().(*parse.StaticFunction); ok {
					if target, ok := call.Target.(*parse.Identifier); ok && aliases[target.Name] && len(call.Function.TypeArgs) == 0 && len(call.Function.Args) == 1 && call.Function.Args[0].Name == "" && !call.Function.Args[0].Spread {
						switch call.Function.Name {
						case "text", "bytes":
							if literal, ok := call.Function.Args[0].Value.(*parse.StrLiteral); ok && !exactSeen[literal.Value] {
								exactSeen[literal.Value] = true
								spec.ExactPaths = append(spec.ExactPaths, literal.Value)
							}
						case "fs":
							if list, ok := call.Function.Args[0].Value.(*parse.ListLiteral); ok && len(list.Items) > 0 {
								patterns := make([]string, 0, len(list.Items))
								for _, item := range list.Items {
									literal, ok := item.(*parse.StrLiteral)
									if !ok {
										patterns = nil
										break
									}
									patterns = append(patterns, literal.Value)
								}
								patternKey := strings.Join(patterns, "\x00")
								if patterns != nil && !patternSetSeen[patternKey] {
									patternSetSeen[patternKey] = true
									spec.PatternSets = append(spec.PatternSets, patterns)
								}
							}
						}
					}
				}
			}
			walk(value.Elem())
			return
		}
		switch value.Kind() {
		case reflect.Struct:
			for index := 0; index < value.NumField(); index++ {
				walk(value.Field(index))
			}
		case reflect.Slice, reflect.Array:
			for index := 0; index < value.Len(); index++ {
				walk(value.Index(index))
			}
		case reflect.Map:
			iterator := value.MapRange()
			for iterator.Next() {
				walk(iterator.Value())
			}
		}
	}
	walk(reflect.ValueOf(program))
	return spec
}

func (s *Snapshot) signature(filePath string, content []byte, program *parse.Program, moduleResolver *checker.ModuleResolver, relPath string, trackDependencies bool, target platform.Platform) string {
	h := sha256.New()
	h.Write([]byte(target.String()))
	h.Write([]byte{0})
	h.Write([]byte(filePath))
	h.Write([]byte{0})
	h.Write(content)
	h.Write([]byte{0})

	seen := map[string]bool{filePath: true}
	seenPackageManifests := map[string]bool{}
	projectInfo := moduleResolver.GetProjectInfo()
	if projectInfo != nil {
		seenPackageManifests[projectInfo.RootPackageID] = true
	}
	hashPackageManifest := func(packageID string) {
		if projectInfo == nil || packageID == "" || seenPackageManifests[packageID] {
			return
		}
		seenPackageManifests[packageID] = true
		pkg, ok := projectInfo.Packages[packageID]
		if !ok || pkg.RootPath == "" {
			return
		}
		manifestPath := filepath.Join(pkg.RootPath, "ard.toml")
		h.Write([]byte(manifestPath))
		h.Write([]byte{0})
		if data, err := os.ReadFile(manifestPath); err == nil {
			h.Write(data)
		} else {
			h.Write([]byte(":missing"))
		}
		h.Write([]byte{0})
	}
	var visit func(prog *parse.Program, importerModulePath string, importerFilePath string)
	visit = func(prog *parse.Program, importerModulePath string, importerFilePath string) {
		if prog == nil {
			return
		}
		type dep struct {
			file      string
			module    string
			packageID string
		}
		deps := make([]dep, 0, len(prog.Imports))
		known := true
		for _, imp := range prog.Imports {
			if imp.IsForeign() || strings.HasPrefix(imp.Path, "ard/") {
				continue
			}
			resolved, err := moduleResolver.ResolveImport(importerModulePath, imp.Path)
			if err != nil || resolved.FilePath == "" {
				known = false
				// Unresolvable imports still influence the hash so adding the
				// missing module later invalidates this analysis.
				h.Write([]byte(imp.Path))
				h.Write([]byte(":unresolved"))
				h.Write([]byte{0})
				continue
			}
			deps = append(deps, dep{file: resolved.FilePath, module: resolved.ModulePath, packageID: resolved.PackageID})
		}
		embedSpec := collectEmbeddedInputSpec(prog)
		if len(embedSpec.ExactPaths) > 0 || len(embedSpec.PatternSets) > 0 {
			h.Write([]byte(moduleResolver.EmbeddedInputSignature(importerModulePath, embedSpec)))
			h.Write([]byte{0})
		}
		sort.Slice(deps, func(a, b int) bool { return deps[a].file < deps[b].file })
		if trackDependencies {
			imports := make([]string, 0, len(deps))
			for _, dependency := range deps {
				imports = append(imports, dependency.file)
			}
			s.engine.updateDependencies(importerFilePath, imports, s.revision, known)
		}
		for _, d := range deps {
			hashPackageManifest(d.packageID)
			if seen[d.file] {
				continue
			}
			seen[d.file] = true
			depContent, err := s.Content(d.file)
			if err != nil {
				if trackDependencies {
					s.engine.updateDependencies(d.file, nil, s.revision, false)
				}
				h.Write([]byte(d.file))
				h.Write([]byte(":missing"))
				h.Write([]byte{0})
				continue
			}
			h.Write([]byte(d.file))
			h.Write([]byte{0})
			h.Write(depContent)
			h.Write([]byte{0})
			entry := s.engine.parseFile(depContent, d.file)
			if len(entry.errors) > 0 {
				if trackDependencies {
					s.engine.updateDependencies(d.file, nil, s.revision, false)
				}
				continue
			}
			visit(entry.program, d.module, d.file)
		}
	}
	visit(program, strings.TrimSuffix(relPath, ".ard"), filePath)

	// Project manifest and Go module metadata participate so dependency and
	// FFI configuration changes invalidate checks.
	h.Write([]byte(s.engine.manifestSignature()))
	h.Write([]byte(s.engine.goModSignature()))
	// So do the environment's Go and C compiler settings, which decide
	// whether cgo is on and so which Go files packages have.
	h.Write([]byte(ctoolchain.EnvSignature(os.Environ())))
	return hex.EncodeToString(h.Sum(nil))
}

// Engine returns the engine backing this workspace.
func (w *Workspace) Engine() *Engine { return w.engine }

// Engine returns the engine backing this snapshot.
func (s *Snapshot) Engine() *Engine { return s.engine }
