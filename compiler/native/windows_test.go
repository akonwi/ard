package native

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/akonwi/ard/compiler/platform"
)

// The tests here build programs for Windows and run them. They need
// something to run a Windows program with, which ARD_WINDOWS_RUNNER names:
// a command given the program and its arguments, whose input, output and
// exit status are the program's, and which passes on the variables of the
// environment that start with ARD_. scripts/wine-run.sh is one, over Wine.
// Without it the tests are skipped, as they are without zig to build with.
//
// ARD_WINDOWS_ARCH is the processor to build for, amd64 unless it says
// arm64. ARD_WINDOWS_DEBUG, when set, has the programs built for debugging
// and not for speed. ARD_WINDOWS_SKIP names programs to leave out, with
// commas between them, where what runs them cannot run those: see
// scripts/wine-run.sh.

func windowsRunner(t *testing.T) string {
	t.Helper()
	runner := os.Getenv("ARD_WINDOWS_RUNNER")
	if runner == "" {
		t.Skip("ARD_WINDOWS_RUNNER names nothing to run a Windows program with")
	}
	if _, err := exec.LookPath("zig"); err != nil && os.Getenv("CC") == "" {
		t.Skip("zig is not installed")
	}
	return runner
}

func windowsTarget() platform.Platform {
	arch := os.Getenv("ARD_WINDOWS_ARCH")
	if arch == "" {
		arch = "amd64"
	}
	return platform.Platform{OS: "windows", Arch: arch}
}

func skipOnWindows(t *testing.T, program string) {
	t.Helper()
	if slices.Contains(strings.Split(os.Getenv("ARD_WINDOWS_SKIP"), ","), program) {
		t.Skipf("ARD_WINDOWS_SKIP leaves out %s", program)
	}
}

// buildForWindows builds a program for Windows and returns its path.
func buildForWindows(t *testing.T, source string) string {
	t.Helper()
	program, err := frontendForTest("main.ard", source)
	if err != nil {
		t.Fatalf("frontend: %v", err)
	}
	output := filepath.Join(t.TempDir(), "program.exe")
	if err := Build(program, BuildOptions{Output: output, Target: windowsTarget(), Debug: os.Getenv("ARD_WINDOWS_DEBUG") != ""}); err != nil {
		t.Fatalf("build: %v", err)
	}
	return output
}

// onWindows is the command that runs a Windows program, in a directory
// that is the test's own.
func onWindows(t *testing.T, runner, binary string, arguments ...string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(runner, append([]string{binary}, arguments...)...)
	cmd.Dir = t.TempDir()
	cmd.Env = virtualTime()
	return cmd
}

func runOnWindows(cmd *exec.Cmd) (string, string, error) {
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	return stdout.String(), stderr.String(), err
}

// expectOnWindows runs each program in a directory of testdata and
// compares what it writes with what is recorded beside it.
func expectOnWindows(t *testing.T, dir string, differs map[string]string, build func(t *testing.T, source string) string) {
	runner := windowsRunner(t)
	sources, err := filepath.Glob(filepath.Join("testdata", dir, "*.ard"))
	if err != nil {
		t.Fatal(err)
	}
	if len(sources) == 0 {
		t.Fatalf("no programs in testdata/%s", dir)
	}
	for _, path := range sources {
		name := strings.TrimSuffix(filepath.Base(path), ".ard")
		t.Run(name, func(t *testing.T) {
			if why, differs := differs[name]; differs {
				t.Skip(why)
			}
			skipOnWindows(t, name)
			alongside(t, name)
			source, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			want, err := os.ReadFile(strings.TrimSuffix(path, ".ard") + ".out")
			if err != nil {
				t.Fatal(err)
			}
			got, stderr, err := runOnWindows(onWindows(t, runner, build(t, string(source))))
			if err != nil {
				t.Fatalf("the program failed: %v\nstdout:\n%s\nstderr:\n%s", err, got, stderr)
			}
			if got != string(want) {
				t.Fatalf("stdout mismatch\n got:\n%s\nwant:\n%s", got, want)
			}
		})
	}
}

// windowsDiffers names the programs under testdata/cases that are not run
// on Windows, each with why. What they cover that Windows has is covered
// by testdata/windows/files.ard.
var windowsDiffers = map[string]string{
	"files":        "expects paths from the root, which on Windows start at a drive",
	"file_attrs":   "expects the permissions of other systems, of which Windows keeps one",
	"file_info":    "makes a named pipe with mkfifo, which Windows does not have",
	"unix_sockets": "needs sockets that are files, which Wine does not have",
}

// TestWindowsCases runs each program under testdata/cases on Windows and
// compares what it writes with what it writes everywhere else.
func TestWindowsCases(t *testing.T) {
	expectOnWindows(t, "cases", windowsDiffers, buildForWindows)
}

// TestWindowsPrograms runs the programs under testdata/windows, which are
// about what Windows does its own way: paths and files, starting other
// programs, and fibers' stacks, which the system makes usable as they are
// reached.
func TestWindowsPrograms(t *testing.T) {
	expectOnWindows(t, "windows", nil, buildForWindows)
}

// TestWindowsWithoutCollector runs the programs under testdata/nogc on
// Windows, built to free what they allocate themselves.
func TestWindowsWithoutCollector(t *testing.T) {
	differs := map[string]string{
		"datagrams": windowsDiffers["unix_sockets"],
		"process":   "runs sh and echo, which Windows does not have",
	}
	expectOnWindows(t, "nogc", differs, func(t *testing.T, source string) string {
		output := filepath.Join(t.TempDir(), "program.exe")
		buildWithoutCollector(t, source, BuildOptions{Output: output, Target: windowsTarget()})
		return output
	})
}

// The arguments, the environment and the input reach a program as they
// were given, whatever letters they are written in, and its output and
// what it ends with come back.
func TestWindowsProgramInputAndOutput(t *testing.T) {
	t.Parallel()
	runner := windowsRunner(t)
	const source = `use ard/env
use ard/io
use ard/process

fn main() {
  io::print("args: {env::args().size()}")
  for arg in env::args() {
    io::print("  {arg}")
  }
  io::print(env::get("ARD_TEST_SET").or("unset"))
  io::print(env::get("ARD_TEST_MISSING").or("unset"))
  io::print(env::get("ard_test_set").or("unset"))
  io::print("named: {env::program().size() > 0}")
  io::write("no newline; ").expect("write")
  io::write_bytes([Byte::from(111), Byte::from(107), Byte::from(13), Byte::from(10)]).expect("bytes")
  io::print_error("to the error output: żółw")
  mut lines = 0
  mut more = true
  while more {
    match io::read_line().expect("read_line") {
      line => {
        lines =+ 1
        io::print("{lines}: [{line}]")
      },
      _ => { more = false },
    }
  }
  io::print("lines: {lines}")
  process::exit(3)
  io::print("not reached")
}
`
	cmd := onWindows(t, runner, buildForWindows(t, source), "a", "b c", "żółw ✓")
	cmd.Env = append(cmd.Env, "ARD_TEST_SET=tak, żółw")
	cmd.Stdin = strings.NewReader("one\r\ntwo\n\nzażółć\r\nlast without newline")
	stdout, stderr, err := runOnWindows(cmd)
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 3 {
		t.Fatalf("run: %v, want exit status 3\nstderr:\n%s", err, stderr)
	}
	// Windows does not tell the cases of a variable's name apart. What is
	// written is not changed: the carriage return goes out as it was given.
	want := "args: 3\n  a\n  b c\n  żółw ✓\ntak, żółw\nunset\ntak, żółw\nnamed: true\nno newline; ok\r\n" +
		"1: [one]\n2: [two]\n3: []\n4: [zażółć]\n5: [last without newline]\nlines: 5\n"
	if stdout != want {
		t.Fatalf("stdout = %q, want %q", stdout, want)
	}
	if want := "to the error output: żółw\n"; stderr != want {
		t.Fatalf("stderr = %q, want %q", stderr, want)
	}
}

// A program that cannot go on says why and ends with a status that says
// it failed, as on every other system.
func TestWindowsProgramsThatStop(t *testing.T) {
	t.Parallel()
	runner := windowsRunner(t)
	tests := []struct {
		name, source, stderr string
	}{
		{"panic", "use ard/io\n\nfn main() {\n  let items: [Int] = []\n  io::print(items.at(3).expect(\"no fourth item\").to_str())\n}\n", "panic: no fourth item\n"},
		{"deadlock", "fn main() {\n  let never = Chan::new<Int>()\n  let _ = never.recv()\n}\n", "all fibers are asleep - deadlock!"},
		{"deadlock among fibers", "use ard/async\n\nfn main() {\n  let never = Chan::new<Int>()\n  for i in 1..8 {\n    async::start(fn() {\n      let _ = never.recv()\n    })\n  }\n  let _ = never.recv()\n}\n", "all fibers are asleep - deadlock!"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			_, stderr, err := runOnWindows(onWindows(t, runner, buildForWindows(t, test.source)))
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 2 {
				t.Fatalf("run: %v, want exit status 2\nstderr:\n%s", err, stderr)
			}
			if !strings.Contains(stderr, test.stderr) {
				t.Fatalf("stderr = %q, want %q in it", stderr, test.stderr)
			}
		})
	}
}

// A fiber that calls itself until it has no stack left ends the program.
// The system walks back up the fiber's stack to find who is to be told,
// and has to find where the stack ends.
func TestWindowsFiberOutOfStack(t *testing.T) {
	t.Parallel()
	runner := windowsRunner(t)
	skipOnWindows(t, "stacks")
	const source = `use ard/async
use ard/io

fn down(n: Int) Int {
  match n == 0 {
    true => 0,
    false => 1 + down(n - 1) * 2 / 2,
  }
}

fn main() {
  io::print("started")
  let done = Chan::new<Int>(1)
  async::start(fn() {
    let _ = done.send(down(100000000))
  })
  io::print("not reached: {done.recv().expect("done")}")
}
`
	cmd := onWindows(t, runner, buildForWindows(t, source))
	ended := make(chan struct{})
	var stdout string
	var err error
	go func() {
		stdout, _, err = runOnWindows(cmd)
		close(ended)
	}()
	select {
	case <-ended:
	case <-time.After(time.Minute):
		_ = cmd.Process.Kill()
		<-ended
		t.Fatal("the program did not end")
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) || stdout != "started\n" {
		t.Fatalf("run: %v, want a failure after %q, got %q", err, "started\n", stdout)
	}
}

// Fibers run on however many threads there are, and move between them,
// each taking the bounds of its stack along.
func TestWindowsFibersOnAnyNumberOfThreads(t *testing.T) {
	t.Parallel()
	runner := windowsRunner(t)
	const source = `use ard/async
use ard/io
use ard/time

fn work(i: Int) Int {
  let held: &mut [Str] = &mut []
  for j in 1..200 {
    held.push("{i}-{j}")
    if j % 50 == 0 {
      time::sleep(time::microsecond)
    }
  }
  held.size()
}

fn main() {
  let results = Chan::new<Int>(64)
  for i in 1..200 {
    async::start(fn() {
      results.send(work(i))
    })
  }
  mut total = 0
  for i in 1..200 {
    total =+ results.recv().expect("result")
  }
  io::print(total.to_str())
}
`
	binary := buildForWindows(t, source)
	for _, threads := range []int{1, 2, 3, 8} {
		cmd := onWindows(t, runner, binary)
		cmd.Env = append(os.Environ(), fmt.Sprintf("ARD_THREADS=%d", threads))
		stdout, stderr, err := runOnWindows(cmd)
		if err != nil || stdout != "40000\n" {
			t.Fatalf("%d threads: %v, stdout = %q\nstderr:\n%s", threads, err, stdout, stderr)
		}
	}
}
