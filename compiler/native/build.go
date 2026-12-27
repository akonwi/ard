package native

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"

	"github.com/akonwi/ard/compiler/air"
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
	// for a project that turns it off (ADR 0090).
	NoCollector bool
	// Drops makes the program free its values as the plan says. It is only
	// meaningful together with NoCollector.
	Drops *DropPlan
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
	lowered, err := LowerWithDrops(program, options.Drops)
	if err != nil {
		return err
	}
	files, err := sourcesFor(lowered, options.parts())
	if err != nil {
		return err
	}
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
	return !o.Debug && runtime.GOOS == "darwin" && strings.Contains(compilerIdentity(o.compiler()), "clang")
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
	cc := options.compiler()
	// -fwrapv and -fno-strict-aliasing pin down the two places where the
	// generated code's semantics differ from ISO C: integer arithmetic wraps,
	// and memory is read at whatever type the program stored.
	args := []string{"-std=c11", "-fwrapv", "-fno-strict-aliasing", "-w"}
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
	output, err := filepath.Abs(options.Output)
	if err != nil {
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
	objects := make([]string, len(units))
	failures := make([]error, len(units))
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
	wait.Wait()
	for _, err := range failures {
		if err != nil {
			return err
		}
	}
	// The runtime runs fibers on several threads. The math library is its
	// own on some systems and has to be named after what uses it.
	link := append([]string{"-pthread", "-o", output}, objects...)
	link = append(link, "-lm")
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
	return runCC(cc, os.TempDir(), link, nil)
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
