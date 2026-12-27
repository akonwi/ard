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

// A test that asks for a virtual clock has one until it ends, and the test
// after it has the real clock again.
func TestATestCanAskForAVirtualClock(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("cc"); err != nil {
		t.Skip("no C compiler available")
	}
	program, cases := testProgramForTest(t, `use ard/testing
use ard/time

test fn an_hour_goes_by() Void!Str {
  testing::virtual_time()
  let start = time::now()
  time::sleep(time::hour)
  let took = time::since(start)
  testing::assert(took >= time::hour and took < 2 * time::hour, "an hour's sleep took {took}")
}

test fn the_next_test_waits() Void!Str {
  let start = time::now()
  time::sleep(300 * time::millisecond)
  let took = time::since(start)
  testing::assert(took >= 300 * time::millisecond and took < time::minute, "a short sleep took {took}")
}

test fn and_can_ask_again() Void!Str {
  testing::virtual_time()
  time::sleep(time::hour)
  testing::pass()
}
`)
	start := time.Now()
	var stdout, stderr bytes.Buffer
	outcomes, err := RunTests(program, cases, TestOptions{Stdout: &stdout, Stderr: &stderr})
	if err != nil {
		t.Fatalf("run: %v\nstderr:\n%s", err, stderr.String())
	}
	if len(outcomes) != 3 {
		t.Fatalf("got %d outcomes, want 3: %+v", len(outcomes), outcomes)
	}
	for _, outcome := range outcomes {
		if outcome.Status != "pass" {
			t.Errorf("%s: %s %s", outcome.Name, outcome.Status, outcome.Message)
		}
	}
	// A test is timed on the real clock: the hour took no time, and the
	// test between the two that asked really waited.
	if outcomes[0].Duration > 30*time.Second || outcomes[2].Duration > 30*time.Second {
		t.Errorf("an hour of virtual sleep took %s and %s", outcomes[0].Duration, outcomes[2].Duration)
	}
	if outcomes[1].Duration < 300*time.Millisecond {
		t.Errorf("the test with the real clock took %s, want the 300ms it slept", outcomes[1].Duration)
	}
	if took := time.Since(start); took > 2*time.Minute {
		t.Errorf("the run took %s", took)
	}
}
