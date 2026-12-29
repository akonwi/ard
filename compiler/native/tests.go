package native

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/akonwi/ard/compiler/air"
)

// TestCase is a test function to run: one of no parameters that returns
// `Void!Str`.
type TestCase struct {
	Name     string
	Function air.FunctionID
}

// What became of a test.
const (
	TestPassed   = "pass"
	TestFailed   = "fail"
	TestPanicked = "panic"
)

// TestOutcome is what became of one test.
type TestOutcome struct {
	Name string
	// Status is TestPassed, TestFailed for a test that returned an error,
	// or TestPanicked for one that ended the program.
	Status string
	// Message is the error a failed test returned, or what a test that
	// panicked said as it ended.
	Message  string
	Duration time.Duration
}

// TestOptions configures a run of tests.
type TestOptions struct {
	// FailFast ends the run at the first test that does not pass.
	FailFast bool
	// Build is how the program that runs the tests is built. Its Output is
	// not used.
	Build BuildOptions
	// Stdout and Stderr take what the tests write. Nil discards it.
	Stdout, Stderr io.Writer
}

// RunTests builds a program that runs the tests and returns what became of
// each, in the order given. With FailFast the outcomes end at the first
// test that did not pass.
//
// A test that panics ends the program it runs in, since a native program
// has no way to carry on from one. The tests after it are run by starting
// the program again from the next.
func RunTests(program *air.Program, tests []TestCase, options TestOptions) ([]TestOutcome, error) {
	if len(tests) == 0 {
		return nil, nil
	}
	functions := make([]air.FunctionID, len(tests))
	for i, test := range tests {
		functions[i] = test.Function
	}
	lowered, err := lowerTests(program, functions, options.Build.Drops, options.Build.CImports)
	if err != nil {
		return nil, err
	}
	files, err := sourcesFor(lowered, options.Build.parts())
	if err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp("", "ard-native-test-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	build := options.Build
	build.Output = filepath.Join(dir, "tests")
	build.mbedtls = lowered.MbedTLS
	build.cUnits = lowered.C
	if err := compile(files, build); err != nil {
		return nil, err
	}

	results := filepath.Join(dir, "results")
	outcomes := make([]TestOutcome, 0, len(tests))
	for len(outcomes) < len(tests) {
		first := len(outcomes)
		if err := os.Remove(results); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		said := &panicLines{to: options.Stderr}
		cmd := exec.Command(build.Output)
		cmd.Env = append(os.Environ(), "ARD_TEST_RESULTS="+results, "ARD_TEST_FIRST="+strconv.Itoa(first))
		if options.FailFast {
			cmd.Env = append(cmd.Env, "ARD_TEST_FAIL_FAST=1")
		}
		cmd.Stdout = options.Stdout
		cmd.Stderr = said
		runErr := cmd.Run()
		said.end()
		var exit *exec.ExitError
		if runErr != nil && !errors.As(runErr, &exit) {
			return nil, fmt.Errorf("native: running tests: %w", runErr)
		}
		recorded, err := os.ReadFile(results)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		ran, started, err := readTestResults(recorded, tests, first)
		if err != nil {
			return nil, err
		}
		outcomes = append(outcomes, ran...)
		if started {
			// The program ended inside a test.
			outcomes = append(outcomes, TestOutcome{Name: tests[len(outcomes)].Name, Status: TestPanicked, Message: said.endingMessage(runErr)})
		} else if runErr != nil {
			return nil, fmt.Errorf("native: the test program failed outside any test: %w: %s", runErr, said.endingMessage(runErr))
		} else if len(ran) == 0 {
			return nil, fmt.Errorf("native: the test program ran no test from number %d", first)
		}
		if options.FailFast && outcomes[len(outcomes)-1].Status != TestPassed {
			break
		}
	}
	return outcomes, nil
}

// readTestResults reads what a run of the test program recorded from test
// number first on. It returns the outcomes of the tests that finished, and
// whether the program then started a test it did not finish.
func readTestResults(recorded []byte, tests []TestCase, first int) ([]TestOutcome, bool, error) {
	var outcomes []TestOutcome
	started := false
	rest := string(recorded)
	malformed := func(line string) ([]TestOutcome, bool, error) {
		return nil, false, fmt.Errorf("native: cannot read the test results at %q", line)
	}
	for rest != "" {
		line, after, _ := strings.Cut(rest, "\n")
		rest = after
		fields := strings.Fields(line)
		if len(fields) < 2 {
			return malformed(line)
		}
		number, err := strconv.Atoi(fields[1])
		if err != nil || number != first+len(outcomes) || number >= len(tests) {
			return malformed(line)
		}
		switch {
		case fields[0] == "start" && len(fields) == 2 && !started:
			started = true
			continue
		case !started:
			return malformed(line)
		}
		started = false
		outcome := TestOutcome{Name: tests[number].Name}
		if len(fields) < 3 {
			return malformed(line)
		}
		took, err := strconv.ParseInt(fields[2], 10, 64)
		if err != nil {
			return malformed(line)
		}
		outcome.Duration = time.Duration(took)
		switch {
		case fields[0] == "pass" && len(fields) == 3:
			outcome.Status = TestPassed
		case fields[0] == "fail" && len(fields) == 4:
			// The message may hold lines of its own, so it is taken by its
			// length, with the line ending that follows it.
			length, err := strconv.Atoi(fields[3])
			if err != nil || length < 0 || length+1 > len(rest) {
				return malformed(line)
			}
			outcome.Status = TestFailed
			outcome.Message = rest[:length]
			rest = rest[length+1:]
		default:
			return malformed(line)
		}
		outcomes = append(outcomes, outcome)
	}
	return outcomes, started, nil
}

// panicLines passes on what the test program writes to its error output,
// a line at a time, and keeps back the line a panic is announced on: that
// is reported with the test it ended, and would only be said twice.
type panicLines struct {
	to      io.Writer // nil discards
	partial bytes.Buffer
	panic   string
	found   bool
}

const panicPrefix = "panic: "

func (p *panicLines) Write(data []byte) (int, error) {
	p.partial.Write(data)
	for {
		line, err := p.partial.ReadBytes('\n')
		if err != nil {
			// Not a whole line yet: it is put back for the rest to join.
			p.partial.Reset()
			p.partial.Write(line)
			return len(data), nil
		}
		p.line(line)
	}
}

func (p *panicLines) line(line []byte) {
	if message, ok := bytes.CutPrefix(line, []byte(panicPrefix)); ok {
		p.panic, p.found = string(bytes.TrimRight(message, "\n")), true
		return
	}
	if p.to != nil {
		p.to.Write(line)
	}
}

// end passes on what was written after the last line ending.
func (p *panicLines) end() {
	if p.partial.Len() > 0 {
		p.line(p.partial.Bytes())
		p.partial.Reset()
	}
}

// endingMessage says why a test ended the program: the panic it announced,
// or else how the program ended.
func (p *panicLines) endingMessage(runErr error) string {
	if p.found {
		return p.panic
	}
	if runErr != nil {
		return "the test ended the program: " + runErr.Error()
	}
	return "the test ended the program"
}
