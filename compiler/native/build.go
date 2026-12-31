package native

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/akonwi/ard/compiler/air"
	"github.com/akonwi/ard/compiler/platform"
)

// BuildOptions configures a native build.
type BuildOptions struct {
	// Output is the path of the executable to write.
	Output string
	// WorkDir receives the generated sources. A temporary directory is used
	// and removed when it is empty.
	WorkDir string
	// CC overrides the C compiler. It defaults to $CC, then "cc".
	CC string
	// Debug builds without optimization and with debug information.
	Debug bool
	// NoCollector builds a program that never runs the garbage collector,
	// for a project that turns it off (ADR 0095).
	NoCollector bool
	// Drops makes the program free its values as the plan says. It is only
	// meaningful together with NoCollector.
	Drops *DropPlan
	// Target is the system the program is to run on. The zero value is the
	// system doing the build.
	Target platform.Platform

	// CImports are the program's C imports, as the resolver that checked it
	// read them (ADR 0136).
	CImports *CImports

	// mbedtls is how much of Mbed TLS the program is built with.
	mbedtls MbedTLSPart
	// cUnits are the C files made for the program's calls into C.
	cUnits []*CUnit
	// countStrings builds a runtime that counts the strings the program
	// copies and frees, and reports them with ARD_GC_TRACE. Tests use it
	// to pin down what the compiler copies.
	countStrings bool
}

// GenerateSources lowers a program and returns the files of its native
// build: the generated translation unit and the runtime.
func GenerateSources(program *air.Program) (map[string][]byte, error) {
	return generateSources(program, nil)
}

func generateSources(program *air.Program, drops *DropPlan) (map[string][]byte, error) {
	lowered, err := LowerWithDrops(program, drops)
	if err != nil {
		return nil, err
	}
	return sourcesFor(lowered, false)
}

// sourcesFor writes a program's C. In parts it is one unit per module, for
// a build that compiles them at the same time and keeps each one's object;
// otherwise it is one unit, which lets the C compiler work across the whole
// program when it optimizes.
func sourcesFor(lowered *Program, parts bool) (map[string][]byte, error) {
	files, err := RuntimeSources()
	if err != nil {
		return nil, err
	}
	if !parts {
		source, err := EmitC(lowered)
		if err != nil {
			return nil, err
		}
		files["main.c"] = source
		return files, nil
	}
	units, err := EmitUnits(lowered)
	if err != nil {
		return nil, err
	}
	for name, data := range units {
		files[name] = data
	}
	return files, nil
}

// Build compiles a program to a native executable.
func Build(program *air.Program, options BuildOptions) error {
	if options.Output == "" {
		return fmt.Errorf("native: no output path")
	}
	lowered, err := lowerProgram(program, options.Drops, options.CImports)
	if err != nil {
		return err
	}
	files, err := sourcesFor(lowered, options.parts())
	if err != nil {
		return err
	}
	options.mbedtls = lowered.MbedTLS
	options.cUnits = lowered.C
	return compile(files, options)
}

// compiler is the C compiler the build runs.
func (o BuildOptions) compiler() string {
	if o.CC != "" {
		return o.CC
	}
	if cc := os.Getenv("CC"); cc != "" {
		return cc
	}
	return "cc"
}

// cross reports whether the program is built for another system than the
// one doing the build.
func (o BuildOptions) cross() bool {
	return !o.Target.IsZero() && (o.Target.OS != runtime.GOOS || o.Target.Arch != runtime.GOARCH)
}

// system is the system the program is built for.
func (o BuildOptions) system() string {
	if o.Target.IsZero() {
		return runtime.GOOS
	}
	return o.Target.OS
}

// The systems a native program runs on: those the runtime has a way to
// wait for sockets on, and the processors it can switch fibers on.
var (
	targetSystems    = []string{"darwin", "linux", "freebsd", "netbsd", "openbsd", "dragonfly", "windows"}
	targetProcessors = map[string]string{"amd64": "x86_64", "arm64": "aarch64"}
)

// toolchain returns the C compiler to run and the arguments that come
// before every other, which make it build for the target.
//
// A build for the system it runs on uses the system's compiler. A build
// for another needs a compiler for that one. A compiler named by CC is
// taken to be it. Otherwise a Mac builds for the other kind of Mac with
// its own compiler, and anything else is built with zig, which carries
// the C library of every system it builds for: for Linux that is musl,
// linked into the program, so that the program runs on any Linux of its
// processor, and for Windows it is MinGW's, over the C library that is
// part of Windows.
func (o BuildOptions) toolchain() (string, []string, error) {
	cc := o.compiler()
	if !o.cross() {
		return cc, nil, nil
	}
	processor, ok := targetProcessors[o.Target.Arch]
	if !ok {
		return "", nil, fmt.Errorf("native: programs are built for amd64 and arm64, not %s", o.Target.Arch)
	}
	if !slices.Contains(targetSystems, o.Target.OS) {
		return "", nil, fmt.Errorf("native: programs do not run on %s yet", o.Target.OS)
	}
	if o.CC != "" || os.Getenv("CC") != "" {
		return cc, nil, nil
	}
	if runtime.GOOS == "darwin" && o.Target.OS == "darwin" {
		if o.Target.Arch == "arm64" {
			processor = "arm64"
		}
		return cc, []string{"-arch", processor}, nil
	}
	system := map[string]string{"linux": "linux-musl", "darwin": "macos", "windows": "windows-gnu"}[o.Target.OS]
	zig, err := exec.LookPath("zig")
	if system == "" || err != nil {
		return "", nil, fmt.Errorf("native: building for %s needs a C compiler that builds for it: set CC to one%s", o.Target, map[bool]string{true: ", or install zig", false: ""}[system != ""])
	}
	return zig, []string{"cc", "-target", processor + "-" + system}, nil
}

// parts reports whether the program is built as one unit per module, whose
// units compile at the same time and are not compiled again until they
// change. A debug build always is. A release build is when the units can
// still be optimized as one program, which takes link-time optimization;
// otherwise it is one unit, so that calls between modules can be inlined.
func (o BuildOptions) parts() bool {
	return o.Debug || o.linkTimeOptimization()
}

// linkTimeOptimization reports whether a release build leaves optimizing
// to the linker, which then sees the whole program and the runtime with
// it. It is used where it is known to work with nothing more installed:
// clang on macOS.
func (o BuildOptions) linkTimeOptimization() bool {
	return !o.Debug && !o.cross() && runtime.GOOS == "darwin" && strings.Contains(compilerIdentity(o.compiler()), "clang")
}

// compile builds an executable from the files of a build. Each C file is
// compiled on its own, all of them at the same time, and the objects are
// linked.
//
// A build writes as little as it can. The C of a unit goes to the compiler
// on its standard input, and only for a unit whose object is not already
// kept. The headers are kept beside the objects, written once for each
// version of them. A build of a program that has not changed writes the
// executable and nothing else. Only a build asked to keep its sources, or
// one with the cache off, writes them out.
func compile(files map[string][]byte, options BuildOptions) error {
	var units []string
	headers := sha256.New()
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		switch filepath.Ext(name) {
		case ".c":
			units = append(units, name)
		case ".h":
			// A unit is compiled again when a header it includes changes.
			// Each includes them all, or near enough.
			fmt.Fprintf(headers, "%s\x00%d\x00", name, len(files[name]))
			headers.Write(files[name])
		}
	}
	cc, forTarget, err := options.toolchain()
	if err != nil {
		return err
	}
	// -fwrapv and -fno-strict-aliasing pin down the two places where the
	// generated code's semantics differ from ISO C: integer arithmetic wraps,
	// and memory is read at whatever type the program stored.
	args := append(slices.Clone(forTarget), "-std=c11", "-fwrapv", "-fno-strict-aliasing", "-w")
	if options.Debug {
		args = append(args, "-O0", "-g")
	} else {
		args = append(args, "-O2")
	}
	if options.linkTimeOptimization() {
		args = append(args, "-flto=thin")
	}
	if options.NoCollector {
		args = append(args, "-DARD_NO_COLLECTOR")
		if options.Debug {
			args = append(args, "-DARD_POISON_FREED")
		}
	}
	if options.countStrings {
		args = append(args, "-DARD_COUNT_STRINGS")
	}
	output, err := filepath.Abs(options.Output)
	if err != nil {
		return err
	}
	// The linker does not make the directory it is told to write in.
	if err := os.MkdirAll(filepath.Dir(output), 0o755); err != nil {
		return err
	}
	cache := newObjectCache(cc, args, headers.Sum(nil))
	if options.WorkDir != "" || cache.dir == "" {
		// The sources are wanted, or there is nowhere else to build.
		dir := options.WorkDir
		if dir == "" {
			if dir, err = os.MkdirTemp("", "ard-native-"); err != nil {
				return err
			}
			defer os.RemoveAll(dir)
		} else if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		for _, name := range names {
			if err := os.WriteFile(filepath.Join(dir, name), files[name], 0o644); err != nil {
				return err
			}
		}
		cache.work = dir
	}
	if err := cache.keepHeaders(files, names); err != nil {
		return err
	}
	var mbed *mbedtlsBuild
	if options.mbedtls != MbedTLSNone {
		runtimeHeaders := sha256.New()
		for _, name := range names {
			if filepath.Ext(name) == ".h" {
				runtimeHeaders.Write(files[name])
			}
		}
		if mbed, err = prepareMbedTLS(cc, forTarget, options, cache, runtimeHeaders.Sum(nil), options.mbedtls); err != nil {
			return err
		}
	}
	// Every unit the build compiles: the program's, then Mbed TLS's.
	compiled := len(units)
	if mbed != nil {
		compiled += len(mbed.units)
	}
	objects := make([]string, compiled)
	failures := make([]error, compiled)
	var wait sync.WaitGroup
	slots := make(chan struct{}, runtime.NumCPU())
	for i, unit := range units {
		wait.Add(1)
		go func() {
			defer wait.Done()
			slots <- struct{}{}
			defer func() { <-slots }()
			objects[i], failures[i] = cache.object(unit, files[unit])
		}()
	}
	if mbed != nil {
		for j, unit := range mbed.units {
			i := len(units) + j
			wait.Add(1)
			go func() {
				defer wait.Done()
				slots <- struct{}{}
				defer func() { <-slots }()
				objects[i], failures[i] = mbed.object(unit)
			}()
		}
	}
	wait.Wait()
	for _, err := range failures {
		if err != nil {
			return err
		}
	}
	// Every cache an object of the build was kept in.
	caches := []*objectCache{cache}
	if mbed != nil {
		caches = append(caches, mbed.cache)
	}
	var cLinkFlags []string
	if len(options.CImports.All()) > 0 {
		work := cache.work
		if work == "" && cache.dir == "" {
			return fmt.Errorf("native: no directory to build C imports in")
		}
		cObjects, flags, cCaches, err := cImportObjects(cc, forTarget, options, work)
		if err != nil {
			return err
		}
		objects = append(objects, cObjects...)
		caches = append(caches, cCaches...)
		cLinkFlags = flags
	}
	// The runtime runs fibers on several threads. The math library is its
	// own on some systems and has to be named after what uses it.
	link := append(append(slices.Clone(forTarget), "-pthread", "-o", output), objects...)
	link = append(link, cLinkFlags...)
	link = append(link, "-lm")
	if options.system() == "windows" {
		// Sockets, and the reading of the command line, are in libraries of
		// the system's that are not linked unless named.
		link = append(link, "-lws2_32", "-lshell32")
		if !options.Debug {
			// What a debugger wants of a Windows program is written to a
			// file of its own beside it, which a release has no use for.
			link = append(link, "-s")
		}
	}
	switch {
	case options.Debug:
		link = append(link, "-g")
	case options.linkTimeOptimization():
		link = append(link, "-O2", "-flto=thin")
		if cache.dir != "" {
			// The linker keeps the code it makes for each unit, and makes
			// it again only when the unit or what is inlined into it
			// changes.
			link = append(link, "-Wl,-cache_path_lto,"+filepath.Join(filepath.Dir(cache.dir), "lto"))
		}
	}
	if beforeLink != nil {
		beforeLink(objects)
	}
	// Linked in a directory of the build's own, as each unit is compiled.
	err = runCC(cc, cache.include, link, nil)
	if err == nil {
		return nil
	}
	if cache.dir == "" {
		return err
	}
	// An object kept may be gone since it was handed to this build, as
	// another build's trimming may take it: linked once more from objects
	// of the build's own (privateObjects).
	partials := filepath.Join(filepath.Dir(cache.dir), "partial")
	if mkErr := os.MkdirAll(partials, 0o755); mkErr != nil {
		return err
	}
	dir, dirErr := os.MkdirTemp(partials, "link-")
	if dirErr != nil {
		return err
	}
	defer os.RemoveAll(dir)
	private, privateErr := privateObjects(objects, caches, dir)
	if privateErr != nil {
		return privateErr
	}
	if private == nil {
		return err
	}
	replaced := make(map[string]string, len(objects))
	for i, object := range objects {
		replaced[object] = private[i]
	}
	for i, arg := range link {
		if own, ok := replaced[arg]; ok {
			link[i] = own
		}
	}
	return runCC(cc, cache.include, link, nil)
}

func runCC(cc, dir string, args []string, input []byte) error {
	cmd := exec.Command(cc, args...)
	cmd.Dir = dir
	if input != nil {
		cmd.Stdin = bytes.NewReader(input)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("native: %s failed: %w\n%s", cc, err, stderr.String())
	}
	return nil
}
