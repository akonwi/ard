package native

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"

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
	return sourcesFor(lowered)
}

// sourcesFor returns the files of a lowered program's build.
func sourcesFor(lowered *Program) (map[string][]byte, error) {
	source, err := EmitC(lowered)
	if err != nil {
		return nil, err
	}
	files, err := RuntimeSources()
	if err != nil {
		return nil, err
	}
	files["main.c"] = source
	return files, nil
}

// Build compiles a program to a native executable.
func Build(program *air.Program, options BuildOptions) error {
	if options.Output == "" {
		return fmt.Errorf("native: no output path")
	}
	files, err := generateSources(program, options.Drops)
	if err != nil {
		return err
	}
	return compile(files, options)
}

// compile builds an executable from the files of a build.
func compile(files map[string][]byte, options BuildOptions) error {
	var err error
	dir := options.WorkDir
	if dir == "" {
		if dir, err = os.MkdirTemp("", "ard-native-"); err != nil {
			return err
		}
		defer os.RemoveAll(dir)
	} else if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
			return err
		}
	}
	cc := options.CC
	if cc == "" {
		cc = os.Getenv("CC")
	}
	if cc == "" {
		cc = "cc"
	}
	// -fwrapv and -fno-strict-aliasing pin down the two places where the
	// generated code's semantics differ from ISO C: integer arithmetic wraps,
	// and memory is read at whatever type the program stored.
	args := []string{"-std=c11", "-fwrapv", "-fno-strict-aliasing", "-w"}
	if options.Debug {
		args = append(args, "-O0", "-g")
	} else {
		args = append(args, "-O2")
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
	// The runtime runs fibers on several threads. The math library is its
	// own on some systems and has to be named after what uses it.
	args = append(args, "-pthread", "-o", output, "main.c", "ard_rt.c", "-lm")
	cmd := exec.Command(cc, args...)
	cmd.Dir = dir
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("native: %s failed: %w\n%s", cc, err, stderr.String())
	}
	return nil
}
