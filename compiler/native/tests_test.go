package native

import (
	"bytes"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/akonwi/ard/compiler/air"
	"github.com/akonwi/ard/compiler/checker"
	"github.com/akonwi/ard/compiler/parse"
	"github.com/akonwi/ard/compiler/platform"
)

// testProgramForTest checks src and lowers it with its test functions,
// which it returns in the order they are written.
func testProgramForTest(t *testing.T, src string) (*air.Program, []TestCase) {
	t.Helper()
	res := parse.Parse([]byte(src), "main.ard")
	if len(res.Errors) > 0 {
		t.Fatalf("parse: %v", res.Errors[0])
	}
	c := checker.New("main.ard", res.Program, nil, checker.CheckOptions{
		GoResolver:    NewHostResolver(),
		TargetModules: Modules(),
		Platform:      platform.Platform{OS: "darwin", Arch: "arm64"},
	})
	c.Check()
	if c.HasErrors() {
		t.Fatalf("check: %v", c.Diagnostics()[0])
	}
	program, err := air.LowerWithTests(c.Module())
	if err != nil {
		t.Fatalf("lower: %v", err)
	}
	var tests []TestCase
	for _, test := range program.Tests {
		tests = append(tests, TestCase{Name: test.Name, Function: test.Function})
	}
	return program, tests
}

const testsToRun = `use ard/io
use ard/testing
use ard/time

fn fourth(items: [Int]) Int {
  items.at(3).expect("no fourth item")
}

test fn passes() Void!Str {
  io::print("printed by a test")
  time::sleep(2 * time::millisecond)
  testing::assert(1 + 1 == 2, "sums")
}

test fn fails() Void!Str {
  testing::assert(fourth([1, 2, 3, 4]) == 5, "the fourth item is not 5")
}

test fn panics() Void!Str {
  testing::assert(fourth([1]) == 5, "not reached")
}

test fn passes_after_a_panic() Void!Str {
  testing::pass()
}

test fn waits_for_nobody() Void!Str {
  let nobody = Chan::new<Int>(0)
  testing::assert(nobody.recv().is_none(), "not reached")
}

test fn passes_at_the_end() Void!Str {
  testing::pass()
}
`

func TestRunTests(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("cc"); err != nil {
		t.Skip("no C compiler available")
	}
	type outcome struct{ name, status, message string }
	all := []outcome{
		{"passes", "pass", ""},
		{"fails", "fail", "the fourth item is not 5"},
		{"panics", "panic", "no fourth item"},
		{"passes_after_a_panic", "pass", ""},
		{"waits_for_nobody", "panic", "all fibers are asleep"},
		{"passes_at_the_end", "pass", ""},
	}
	tests := []struct {
		name     string
		failFast bool
		want     []outcome
	}{
		{name: "every test is run, whatever became of the one before", want: all},
		{name: "the run stops at the first test that does not pass", failFast: true, want: all[:2]},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			program, cases := testProgramForTest(t, testsToRun)
			var stdout, stderr bytes.Buffer
			outcomes, err := RunTests(program, cases, TestOptions{FailFast: tt.failFast, Stdout: &stdout, Stderr: &stderr})
			if err != nil {
				t.Fatalf("run: %v\nstderr:\n%s", err, stderr.String())
			}
			if len(outcomes) != len(tt.want) {
				t.Fatalf("got %d outcomes, want %d: %+v", len(outcomes), len(tt.want), outcomes)
			}
			for i, want := range tt.want {
				got := outcomes[i]
				if got.Name != want.name || got.Status != want.status || !strings.Contains(got.Message, want.message) || (want.message == "" && got.Message != "") {
					t.Errorf("outcome %d = %+v, want %+v", i, got, want)
				}
			}
			if outcomes[0].Duration < 2*time.Millisecond || outcomes[0].Duration > 5*time.Second {
				t.Errorf("the first test took %s, want the two milliseconds it slept and not much more", outcomes[0].Duration)
			}
			if strings.Contains(stderr.String(), "panic: ") {
				t.Errorf("stderr = %q, want a panic said with its test and not here too", stderr.String())
			}
			if !strings.Contains(stdout.String(), "printed by a test\n") {
				t.Errorf("stdout = %q, want what the test printed", stdout.String())
			}
		})
	}
}

func TestRunTestsWithNoTests(t *testing.T) {
	t.Parallel()
	program, _ := testProgramForTest(t, "fn helper() Int {\n  1\n}\n")
	outcomes, err := RunTests(program, nil, TestOptions{})
	if err != nil || len(outcomes) != 0 {
		t.Fatalf("outcomes = %v, err = %v, want neither", outcomes, err)
	}
}
