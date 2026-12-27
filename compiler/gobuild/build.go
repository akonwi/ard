package gobuild

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"go/version"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/akonwi/ard/compiler/toolchain"
)

// Options describes a program to build.
type Options struct {
	// Dir holds the workspace's go.mod and main package.
	Dir string
	// Output is where the executable goes.
	Output string
	// Env is the environment for the go command and the tools, the process
	// environment when nil.
	Env []string
	// Args are build flags as `go build` takes them, such as -race,
	// -tags=a,b, -gcflags=./...=-l or -ldflags=-s -w. GOFLAGS applies first,
	// as it does for the go command.
	Args []string
	// GoBuilt lists directories, relative to Dir, whose packages (and the
	// packages below them) the go command builds even when they are plain
	// Go, because people wrote them.
	GoBuilt []string
	// CacheDir holds the archives Ard compiles.
	CacheDir string
	// Stderr receives the tools' errors. It is os.Stderr when nil.
	Stderr io.Writer
	// Observe, when set, receives the duration of each step: gobuild.plan,
	// gobuild.export, gobuild.compile and gobuild.link.
	Observe func(step string, elapsed time.Duration)
}

func (o Options) observe(step string, start time.Time) {
	if o.Observe != nil {
		o.Observe(step, time.Since(start))
	}
}

// BuildError reports a step that failed after writing why to Options.Stderr.
type BuildError struct {
	Step string
	Err  error
}

func (e *BuildError) Error() string { return e.Step + ": " + e.Err.Error() }
func (e *BuildError) Unwrap() error { return e.Err }

// Build builds the program in opts.Dir. It returns an error wrapping
// ErrUnsupported, having built nothing, for a build it does not reproduce;
// the caller then runs `go build` with the same flags.
func Build(ctx context.Context, opts Options) error {
	_, err := run(ctx, opts)
	return err
}

func run(ctx context.Context, opts Options) (*builder, error) {
	tc, err := toolchain.Current()
	if err != nil {
		return nil, err
	}
	if opts.Stderr == nil {
		opts.Stderr = os.Stderr
	}
	if opts.Env == nil {
		opts.Env = os.Environ()
	}
	if opts.Dir, err = filepath.Abs(opts.Dir); err != nil {
		return nil, err
	}

	start := time.Now()
	cache := archiveCache{dir: opts.CacheDir}
	files := loadFileHashes(cache, opts.Dir)
	defer files.save()
	graph, err := graphKey(tc, opts, files)
	if err != nil {
		return nil, err
	}
	var record graphRecord
	ranGo := 0
	var listErr error
	if !cache.readRecord("graphs", graph, &record) || !watchedUnchanged(opts.Dir, record, files) {
		record = graphRecord{}
		ranGo++
		var envErr error
		envDone := make(chan struct{})
		go func() {
			defer close(envDone)
			record.Env, envErr = readGoEnv(ctx, tc, opts.Dir, opts.Env)
		}()
		listArgs := append(append([]string{"-deps", "-json=" + listFields}, opts.Args...), ".")
		record.Packages, listErr = goList(ctx, tc, opts.Dir, opts.Env, opts.Stderr, listArgs...)
		<-envDone
		if envErr != nil {
			return nil, envErr
		}
		if listErr == nil {
			if record.Watched, err = watchedInputs(opts.Dir, record.Packages, files); err != nil {
				return nil, err
			}
			cache.writeRecord("graphs", graph, record)
		}
	}
	env, packages := record.Env, record.Packages
	goflags, err := splitQuoted(env.GOFLAGS)
	if err != nil {
		return nil, fmt.Errorf("%w: GOFLAGS: %v", ErrUnsupported, err)
	}
	flags, err := parseBuildFlags(goflags, opts.Args)
	if err != nil {
		return nil, err
	}
	if listErr != nil {
		return nil, listErr
	}
	plan, err := newPlan(opts.Dir, packages, opts.GoBuilt)
	if err != nil {
		return nil, err
	}
	opts.observe("gobuild.plan", start)
	b := &builder{
		opts:      opts,
		tc:        tc,
		env:       env,
		flags:     flags,
		plan:      plan,
		cache:     cache,
		graphKey:  graph,
		files:     files,
		ranGo:     ranGo,
		archives:  map[string]string{},
		exportIDs: map[string]string{},
	}
	return b, b.build(ctx)
}

type builder struct {
	opts        Options
	tc          toolchain.Toolchain
	env         goEnv
	flags       buildFlags
	plan        *plan
	cache       archiveCache
	toolEnv     []string
	toolID      string
	ldBuildmode string
	compiled    int
	linked      bool
	graphKey    string
	files       *fileHashes // digests of the files the keys are made from
	ranGo       int         // go command runs, for tests
	info        *debug.BuildInfo

	mu        sync.Mutex
	archives  map[string]string // import path to archive
	exportIDs map[string]string // import path to export data hash, for Ard's archives
}

func (b *builder) build(ctx context.Context) error {
	now := time.Now()
	b.toolEnv = b.env.toolEnv(b.tc, b.opts.Env)
	toolID, err := b.toolIdentity()
	if err != nil {
		return err
	}
	b.toolID = toolID
	b.ldBuildmode = linkBuildmode(b.flags.buildmode, b.env.GOOS, b.env.GOARCH, b.flags.race)

	// Build information comes first: it may find the build is one to leave
	// to the go command.
	info, err := b.buildInfo()
	if err != nil {
		return err
	}
	b.info = info
	start := time.Now()
	if err := b.listExports(ctx); err != nil {
		return err
	}
	b.opts.observe("gobuild.export", start)
	start = time.Now()
	if err := b.compileOwn(ctx, now); err != nil {
		return err
	}
	b.opts.observe("gobuild.compile", start)
	start = time.Now()
	if err := b.link(ctx); err != nil {
		return err
	}
	b.opts.observe("gobuild.link", start)
	b.cache.trim(now)
	return nil
}

// toolIdentity names the compiler that builds Ard's archives, so a
// different toolchain never reuses them.
func (b *builder) toolIdentity() (string, error) {
	info, err := os.Stat(b.tc.Tool("compile"))
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%s %s %d %d", b.env.GOVERSION, b.tc.GOROOT, info.Size(), info.ModTime().UnixNano()), nil
}

// listExports has the go command build its packages and report their
// archives.
func (b *builder) listExports(ctx context.Context) error {
	built := b.plan.goBuilt()
	if len(built) == 0 {
		return nil
	}
	key := ""
	if b.graphKey != "" {
		var err error
		if key, err = exportKey(b.graphKey, b.plan, b.files); err != nil {
			return err
		}
		var record exportRecord
		if b.cache.readRecord("exports", key, &record) && archivesPresent(built, record.Exports) {
			for path, archive := range record.Exports {
				b.archives[path] = archive
			}
			return nil
		}
	}
	b.ranGo++
	args := append([]string{"-export", "-json=ImportPath,Export"}, b.opts.Args...)
	for _, pkg := range built {
		args = append(args, pkg.ImportPath)
	}
	exports, err := goList(ctx, b.tc, b.opts.Dir, b.opts.Env, b.opts.Stderr, args...)
	if err != nil {
		return err
	}
	for _, pkg := range exports {
		if pkg.Export == "" {
			return fmt.Errorf("go list reported no archive for %s", pkg.ImportPath)
		}
		b.archives[pkg.ImportPath] = pkg.Export
	}
	b.cache.writeRecord("exports", key, exportRecord{Exports: b.archives})
	return nil
}

// watchedUnchanged reports whether the inputs a graph record depends on
// outside the workspace are as they were.
func watchedUnchanged(workspace string, record graphRecord, files *fileHashes) bool {
	watched, err := watchedInputs(workspace, record.Packages, files)
	return err == nil && maps.Equal(watched, record.Watched)
}

// archivesPresent reports whether every package has an archive that is
// still on disk: the go command trims its cache, and Ard's records do not
// keep its entries alive.
func archivesPresent(packages []*listPackage, archives map[string]string) bool {
	for _, pkg := range packages {
		archive, ok := archives[pkg.ImportPath]
		if !ok {
			return false
		}
		if _, err := os.Stat(archive); err != nil {
			return false
		}
	}
	return true
}

// compileOwn compiles Ard's packages, each once its imports are ready,
// reusing archives whose inputs have not changed.
func (b *builder) compileOwn(ctx context.Context, now time.Time) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	done := map[string]chan struct{}{}
	for path := range b.plan.own {
		done[path] = make(chan struct{})
	}
	pool := newCompilePool(runtime.GOMAXPROCS(0))
	var wg sync.WaitGroup
	for path := range b.plan.own {
		pkg := b.plan.byPath[path]
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer close(done[pkg.ImportPath])
			for _, imp := range pkg.Imports {
				if ch, ok := done[pkg.resolve(imp)]; ok {
					select {
					case <-ch:
					case <-ctx.Done():
						return
					}
				}
			}
			if ctx.Err() != nil {
				return
			}
			if err := b.compile(ctx, pkg, pool, now); err != nil {
				cancel(err)
			}
		}()
	}
	wg.Wait()
	if err := context.Cause(ctx); err != nil {
		return err
	}
	return nil
}

// archive returns the archive for the package at path, and what identifies
// its export data in the keys of packages that import it: its export data
// hash when Ard compiled it, and otherwise its path, which the go command's
// cache derives from its content.
func (b *builder) archive(path string) (string, string, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	archive, ok := b.archives[path]
	if id, own := b.exportIDs[path]; own {
		return archive, "export " + id, ok
	}
	return archive, "archive " + archive, ok
}

func (b *builder) compile(ctx context.Context, pkg *listPackage, pool *compilePool, now time.Time) error {
	// The importcfg names the archives to read; the key names what the
	// compiler reads from them.
	var importcfg, imports strings.Builder
	for _, imp := range pkg.Imports {
		path := pkg.resolve(imp)
		if path == "unsafe" || path == "C" {
			continue
		}
		archive, id, ok := b.archive(path)
		if !ok {
			return fmt.Errorf("compile %s: no archive for %s", pkg.ImportPath, path)
		}
		if path != imp {
			fmt.Fprintf(&importcfg, "importmap %s=%s\n", imp, path)
			fmt.Fprintf(&imports, "importmap %s=%s\n", imp, path)
		}
		fmt.Fprintf(&importcfg, "packagefile %s=%s\n", path, archive)
		fmt.Fprintf(&imports, "import %s %s\n", path, id)
	}
	flags := b.compileFlags(pkg)
	files := make([]string, len(pkg.GoFiles))
	for i, name := range pkg.GoFiles {
		files[i] = filepath.Join(pkg.Dir, name)
	}

	key, err := b.compileKey(flags, imports.String(), files)
	if err != nil {
		return err
	}
	if archive, ok := b.cache.lookup(key, now); ok {
		id, err := b.cache.exportID(key, archive)
		if err != nil {
			return err
		}
		b.replayOutput(pkg, archive)
		b.setArchive(pkg.ImportPath, archive, id)
		return nil
	}

	temp, err := b.cache.tempPath(key)
	if err != nil {
		return err
	}
	cfgPath := temp + ".importcfg"
	if err := os.WriteFile(cfgPath, []byte(importcfg.String()), 0o644); err != nil {
		return err
	}
	defer os.Remove(cfgPath)

	c, release := pool.acquire(ctx)
	if ctx.Err() != nil {
		os.Remove(temp)
		return ctx.Err()
	}
	defer release()
	args := []string{"-o", temp}
	args = append(args, flags...)
	if c > 1 {
		args = append(args, fmt.Sprintf("-c=%d", c))
	}
	args = append(args, "-nolocalimports", "-importcfg", cfgPath, "-pack")
	args = append(args, files...)
	cmd := b.toolCommand("compile", args...)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if _, err := runContext(ctx, cmd); err != nil {
		os.Remove(temp)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		b.reportOutput(pkg, out.Bytes())
		return &BuildError{Step: "compile " + pkg.ImportPath, Err: err}
	}
	archive, err := b.cache.store(key, temp)
	if err != nil {
		return err
	}
	id, err := b.cache.exportID(key, archive)
	if err != nil {
		return err
	}
	if out.Len() > 0 {
		os.WriteFile(archive+".out", out.Bytes(), 0o644)
		b.reportOutput(pkg, out.Bytes())
	}
	b.setArchive(pkg.ImportPath, archive, id)
	b.mu.Lock()
	b.compiled++
	b.mu.Unlock()
	return nil
}

func (b *builder) setArchive(path, archive, exportID string) {
	b.mu.Lock()
	b.archives[path] = archive
	b.exportIDs[path] = exportID
	b.mu.Unlock()
}

// replayOutput repeats what the compiler printed when it built a cached
// archive, such as -m diagnostics, as the go command does.
func (b *builder) replayOutput(pkg *listPackage, archive string) {
	if out, err := os.ReadFile(archive + ".out"); err == nil && len(out) > 0 {
		b.reportOutput(pkg, out)
	}
}

func (b *builder) reportOutput(pkg *listPackage, out []byte) {
	b.mu.Lock()
	defer b.mu.Unlock()
	fmt.Fprintf(b.opts.Stderr, "# %s\n%s", pkg.ImportPath, out)
	if len(out) > 0 && out[len(out)-1] != '\n' {
		fmt.Fprintln(b.opts.Stderr)
	}
}

// compileFlags are the compiler flags for pkg that go into its cache key, in
// the order the go command passes them (cmd/go/internal/work.gcToolchain.gc).
// Ard adds -dwarf=false when the link discards DWARF anyway.
func (b *builder) compileFlags(pkg *listPackage) []string {
	pkgpath := pkg.ImportPath
	if pkg.Name == "main" {
		pkgpath = "main"
	}
	flags := []string{"-p", pkgpath, "-lang=" + langVersion(pkg.Module, b.env.GOVERSION), "-complete"}
	if b.omitDWARF() {
		flags = append(flags, "-dwarf=false")
	}
	flags = append(flags, "-goversion", b.env.GOVERSION)
	if b.flags.trimpath {
		flags = append(flags, "-trimpath", pkg.Dir+"=>"+pkg.ImportPath)
	}
	if b.flags.race {
		flags = append(flags, "-race")
	}
	if b.ldBuildmode == "pie" && b.env.GOOS != "aix" && b.env.GOOS != "windows" {
		flags = append(flags, "-shared")
	}
	ref := pkgRef{importPath: pkg.ImportPath, dir: pkg.Dir, cmdline: pkg == b.plan.main}
	return append(flags, flagsFor(b.flags.gcflags, ref, b.opts.Dir)...)
}

// omitDWARF reports whether the link strips DWARF, so compiling it is wasted.
func (b *builder) omitDWARF() bool {
	return slices.Contains(b.linkUserFlags(), "-w")
}

func (b *builder) linkUserFlags() []string {
	main := b.plan.main
	return flagsFor(b.flags.ldflags, pkgRef{importPath: main.ImportPath, dir: main.Dir, cmdline: true}, b.opts.Dir)
}

// compileKey hashes everything a compile reads: the compiler, the target,
// the flags, the archives imported and the source files.
func (b *builder) compileKey(flags []string, imports string, files []string) (string, error) {
	h := sha256.New()
	field := func(name, value string) { fmt.Fprintf(h, "%s %d %s\n", name, len(value), value) }
	field("format", cacheFormat)
	field("tool", b.toolID)
	field("goos", b.env.GOOS)
	field("goarch", b.env.GOARCH)
	key, value := b.env.archSetting()
	field("arch", key+"="+value)
	field("goexperiment", b.env.GOEXPERIMENT)
	for _, flag := range flags {
		field("flag", flag)
	}
	field("imports", imports)
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			return "", err
		}
		sum := sha256.Sum256(data)
		field("file", file+" "+hex.EncodeToString(sum[:]))
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func (b *builder) toolCommand(tool string, args ...string) *exec.Cmd {
	cmd := exec.Command(b.tc.Tool(tool), args...)
	cmd.Dir = b.opts.Dir
	cmd.Env = b.toolEnv
	return cmd
}

// link links the program, writing it beside Output and moving it into
// place once it is complete.
func (b *builder) link(ctx context.Context) error {
	main := b.plan.main
	mainArchive, _, ok := b.archive(main.ImportPath)
	if !ok {
		return fmt.Errorf("link: no archive for %s", main.ImportPath)
	}
	var importcfg strings.Builder
	for _, pkg := range b.plan.packages {
		if archive, _, ok := b.archive(pkg.ImportPath); ok && pkg != main {
			fmt.Fprintf(&importcfg, "packagefile %s=%s\n", pkg.ImportPath, archive)
		}
	}
	fmt.Fprintf(&importcfg, "modinfo %q\n", modInfoData(b.info.String()))

	output, err := filepath.Abs(b.opts.Output)
	if err != nil {
		return err
	}
	ldflags, err := b.linkFlags()
	if err != nil {
		return err
	}
	key := b.linkKey(ldflags, importcfg.String(), mainArchive)
	if b.cache.linkCurrent(output, key) {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(output), 0o755); err != nil {
		return err
	}
	temp, err := os.CreateTemp(filepath.Dir(output), "."+filepath.Base(output)+"-*")
	if err != nil {
		return err
	}
	tempPath := temp.Name()
	temp.Close()
	defer os.Remove(tempPath)
	cfgPath := tempPath + ".importcfg"
	if err := os.WriteFile(cfgPath, []byte(importcfg.String()), 0o644); err != nil {
		return err
	}
	defer os.Remove(cfgPath)

	args := append([]string{"-o", tempPath, "-importcfg", cfgPath}, ldflags...)
	cmd := b.toolCommand("link", append(args, mainArchive)...)
	if b.flags.trimpath {
		cmd.Env = append(slices.Clip(cmd.Env), "GOROOT=")
	}
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if _, err := runContext(ctx, cmd); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		b.reportOutput(main, out.Bytes())
		return &BuildError{Step: "link", Err: err}
	}
	if out.Len() > 0 {
		b.reportOutput(main, out.Bytes())
	}
	if err := os.Rename(tempPath, output); err != nil {
		return err
	}
	b.linked = true
	b.cache.recordLink(output, key)
	return nil
}

// linkKey hashes everything the linker reads. The archives are named by
// paths that change with their content: Ard's by their compile keys, the go
// command's by its cache.
func (b *builder) linkKey(ldflags []string, importcfg, mainArchive string) string {
	h := sha256.New()
	field := func(name, value string) { fmt.Fprintf(h, "%s %d %s\n", name, len(value), value) }
	field("format", cacheFormat)
	field("tool", b.toolID)
	for _, kv := range b.toolEnv {
		if key, _, _ := strings.Cut(kv, "="); key == "GOOS" || key == "GOARCH" || key == "GOEXPERIMENT" || strings.HasPrefix(key, "GOARM") || key == "GOAMD64" || key == "GOROOT" {
			field("env", kv)
		}
	}
	field("trimpath", fmt.Sprint(b.flags.trimpath))
	for _, flag := range ldflags {
		field("flag", flag)
	}
	field("importcfg", importcfg)
	field("main", mainArchive)
	return hex.EncodeToString(h.Sum(nil))
}

// linkFlags are the linker flags in the order the go command passes them
// (cmd/go/internal/work.gcToolchain.ld).
func (b *builder) linkFlags() ([]string, error) {
	var flags []string
	if godebug := b.plan.main.DefaultGODEBUG; godebug != "" {
		flags = append(flags, "-X=runtime.godebugDefault="+godebug)
	}
	flags = append(flags, "-buildmode="+b.ldBuildmode)
	if b.flags.race {
		flags = append(flags, "-race")
	}
	flags = append(flags, b.linkUserFlags()...)
	for _, flag := range flags {
		if flag == "-extld" || strings.HasPrefix(flag, "-extld=") {
			return flags, nil
		}
	}
	compiler := b.env.CC
	for _, pkg := range b.plan.packages {
		if len(pkg.CXXFiles) > 0 || len(pkg.SwigCXXFiles) > 0 {
			compiler = b.env.CXX
			break
		}
	}
	fields, err := splitQuoted(compiler)
	if err != nil {
		return nil, fmt.Errorf("CC: %v", err)
	}
	if len(fields) == 0 {
		return flags, nil
	}
	return append(flags, "-extld="+quoteJoin(fields)), nil
}

// linkBuildmode is the linker's -buildmode for a go build -buildmode value
// (cmd/go/internal/work.buildModeInit and internal/platform.DefaultPIE).
func linkBuildmode(buildmode, goos, goarch string, race bool) string {
	switch buildmode {
	case "pie":
		return "pie"
	case "exe":
		return "exe"
	}
	switch goos {
	case "android", "ios", "darwin":
		return "pie"
	case "windows":
		if !race {
			return "pie"
		}
	}
	return "exe"
}

// langVersion is the -lang value for a package in module m
// (cmd/go/internal/work.gcToolchain.gc).
func langVersion(m *listModule, toolchainVersion string) string {
	v := toolchainVersion
	if m != nil {
		goVersion := m.GoVersion
		if goVersion == "" {
			goVersion = "1.16"
		}
		if version.Compare("go"+goVersion, toolchainVersion) <= 0 {
			v = "go" + goVersion
		}
	}
	return version.Lang(v)
}

// compilePool shares the compiler's backend concurrency (-c) between
// compiles as the go command does (cmd/go/internal/work.compilerConcurrency).
type compilePool struct {
	sem       chan struct{}
	mu        sync.Mutex
	max       int
	minTokens int
	tokens    int
	parallel  int
	running   int
}

func newCompilePool(procs int) *compilePool {
	minTokens := min(4, procs)
	return &compilePool{
		sem:       make(chan struct{}, procs),
		max:       procs,
		minTokens: minTokens,
		tokens:    2*procs + minTokens*procs,
		parallel:  procs,
	}
}

func (p *compilePool) acquire(ctx context.Context) (int, func()) {
	select {
	case p.sem <- struct{}{}:
	case <-ctx.Done():
		return 0, func() {}
	}
	p.mu.Lock()
	p.running++
	available := p.tokens - (p.parallel-p.running)*p.minTokens
	c := max(min(available/2, p.max), p.minTokens)
	p.tokens -= c
	p.mu.Unlock()
	return c, func() {
		p.mu.Lock()
		p.running--
		p.tokens += c
		p.mu.Unlock()
		<-p.sem
	}
}
