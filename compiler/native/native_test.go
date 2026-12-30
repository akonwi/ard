package native

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/akonwi/ard/compiler/air"
	"github.com/akonwi/ard/compiler/ownership"
	"github.com/akonwi/ard/compiler/platform"
	"github.com/akonwi/ard/compiler/std_lib"
)

// runNative compiles Ard source with the native target and returns what the
// program writes to stdout.
func runNative(t *testing.T, source string) string {
	t.Helper()
	stdout, stderr, err := runNativeProcess(t, source)
	if err != nil {
		t.Fatalf("native program failed: %v\nstderr:\n%s", err, stderr)
	}
	return stdout
}

func runNativeProcess(t *testing.T, source string) (string, string, error) {
	t.Helper()
	if _, err := exec.LookPath("cc"); err != nil {
		t.Skip("no C compiler available")
	}
	program, err := frontendForTest("main.ard", source)
	if err != nil {
		t.Fatalf("frontend: %v", err)
	}
	dir := t.TempDir()
	binary := filepath.Join(dir, "program")
	options := BuildOptions{Output: binary, WorkDir: os.Getenv("ARD_NATIVE_KEEP")}
	if err := Build(program, options); err != nil {
		t.Fatalf("build: %v", err)
	}
	cmd := exec.Command(binary)
	// A program that makes files makes them beside itself.
	cmd.Dir = filepath.Dir(binary)
	cmd.Env = virtualTime()
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err = cmd.Run()
	return stdout.String(), stderr.String(), err
}

// The samples that read what is typed are written again for the native
// target, under samples/native, the others being written to Go's own
// reading of input. Each is given what a person might type and writes what
// is recorded for it.
func TestSamplesThatReadInput(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"guess", "tic-tac-toe", "todo-list", "word_frequency"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			source, err := os.ReadFile(filepath.Join("..", "samples", "native", name+".ard"))
			if err != nil {
				t.Fatal(err)
			}
			typed, err := os.ReadFile(filepath.Join("testdata", "samples", name+".in"))
			if err != nil {
				t.Fatal(err)
			}
			want, err := os.ReadFile(filepath.Join("testdata", "samples", name+".out"))
			if err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(buildForTest(t, string(source)))
			cmd.Stdin = bytes.NewReader(typed)
			var stdout, stderr bytes.Buffer
			cmd.Stdout = &stdout
			cmd.Stderr = &stderr
			if err := cmd.Run(); err != nil {
				t.Fatalf("the program failed: %v\nstderr:\n%s", err, stderr.String())
			}
			if got := stdout.String(); got != string(want) {
				t.Fatalf("stdout mismatch\n got:\n%s\nwant:\n%s", got, want)
			}
		})
	}
}

// buildForTest builds a program and returns the path of its binary.
func buildForTest(t *testing.T, source string) string {
	t.Helper()
	if _, err := exec.LookPath("cc"); err != nil {
		t.Skip("no C compiler available")
	}
	program, err := frontendForTest("main.ard", source)
	if err != nil {
		t.Fatalf("frontend: %v", err)
	}
	binary := filepath.Join(t.TempDir(), "program")
	if err := Build(program, BuildOptions{Output: binary}); err != nil {
		t.Fatalf("build: %v", err)
	}
	return binary
}

func expectOutput(t *testing.T, source, want string) {
	t.Helper()
	got := runNative(t, source)
	if got != want {
		t.Fatalf("stdout mismatch\n got:\n%s\nwant:\n%s", got, want)
	}
}

// socketPrograms are the test programs that open sockets. The runtime has
// a poller for the systems socketsSupported names, and on the others every
// socket call reports that it is not supported.
var socketPrograms = map[string]bool{"sockets": true, "socket_churn": true, "socket_timeouts": true, "net": true, "http": true, "datagrams": true, "unix_sockets": true, "readers": true, "http_client": true}

// virtualTime is the environment a test program is run in: the test's own,
// with the runtime's clock made virtual. A program that sleeps or gives a
// wait a time limit then finds that time gone by as soon as it has nothing
// else to do, so a test of what it does afterwards waits for nothing.
// TestVirtualTime covers the clock itself, and the few tests that are about
// real time run their programs without this.
func virtualTime(more ...string) []string {
	return append(append(os.Environ(), "ARD_VIRTUAL_TIME=1"), more...)
}

// alongside lets a program's test run at the same time as the others in
// its group. Each builds and runs a program of its own, so they share
// nothing but the machine; the ones that open sockets are kept apart.
func alongside(t *testing.T, name string) {
	if !socketPrograms[name] {
		t.Parallel()
	}
}

func socketsSupported() bool {
	switch runtime.GOOS {
	case "darwin", "linux", "freebsd", "netbsd", "openbsd", "dragonfly":
		return true
	}
	return false
}

func skipWithoutSockets(t *testing.T, program string) {
	t.Helper()
	if socketPrograms[program] && !socketsSupported() {
		t.Skipf("the native runtime has no socket poller for %s yet", runtime.GOOS)
	}
}

func TestSamples(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"fibonacci", "traits", "type-unions", "collections", "nullables", "escape-sequences", "fizzbuzz", "maps", "loops", "variables", "grades", "temperatures", "lights", "async"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			source, err := os.ReadFile(filepath.Join("..", "samples", name+".ard"))
			if err != nil {
				t.Fatal(err)
			}
			want, err := os.ReadFile(filepath.Join("testdata", name+".out"))
			if err != nil {
				t.Fatal(err)
			}
			if got := runNative(t, string(source)); got != string(want) {
				t.Fatalf("stdout mismatch\n got:\n%s\nwant:\n%s", got, strings.TrimSpace(string(want)))
			}
		})
	}
}

// TestCases runs each program under testdata/cases and compares its output
// with the recorded output of the Go target for the same source.
func TestCases(t *testing.T) {
	sources, err := filepath.Glob(filepath.Join("testdata", "cases", "*.ard"))
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range sources {
		name := strings.TrimSuffix(filepath.Base(path), ".ard")
		t.Run(name, func(t *testing.T) {
			skipWithoutSockets(t, name)
			alongside(t, name)
			source, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			want, err := os.ReadFile(strings.TrimSuffix(path, ".ard") + ".out")
			if err != nil {
				t.Fatal(err)
			}
			if got := runNative(t, string(source)); got != string(want) {
				t.Fatalf("stdout mismatch\n got:\n%s\nwant:\n%s", got, want)
			}
		})
	}
}

func TestPanicExitsWithMessage(t *testing.T) {
	t.Parallel()
	_, stderr, err := runNativeProcess(t, `
use go:fmt

fn main() {
  let items: [Int] = []
  fmt::Println(items.at(3).expect("no fourth item"))
}
`)
	exit, ok := err.(*exec.ExitError)
	if !ok || exit.ExitCode() != 2 {
		t.Fatalf("want exit status 2, got %v", err)
	}
	if want := "panic: no fourth item\n"; stderr != want {
		t.Fatalf("stderr = %q, want %q", stderr, want)
	}
}

// A list made with less room than its size is refused, as Go's make refuses
// it, rather than given the room it needs.
func TestListCapacityBelowSizePanics(t *testing.T) {
	_, stderr, err := runNativeProcess(t, `
use go:fmt

fn main() {
  let items = List::new<Int>(4, cap: 2)
  fmt::Println(items.size())
}
`)
	exit, ok := err.(*exec.ExitError)
	if !ok || exit.ExitCode() != 2 {
		t.Fatalf("want exit status 2, got %v", err)
	}
	if want := "panic: list capacity must not be less than its size\n"; stderr != want {
		t.Fatalf("stderr = %q, want %q", stderr, want)
	}
}

func TestIndexOutOfRangeStops(t *testing.T) {
	tests := []struct {
		name string
		body string
		want string
	}{
		{name: "a read past the end", body: "let xs = [1, 2, 3]\n  let i = xs.size()\n  fmt::Println(xs[i])", want: "panic: index out of range [3] with length 3\n"},
		{name: "a read before the start", body: "let xs = [1, 2, 3]\n  let i = 0 - 1\n  fmt::Println(xs[i])", want: "panic: index out of range [-1] with length 3\n"},
		{name: "a write past the end", body: "let xs = &mut [1, 2, 3]\n  let i = 5\n  xs[i] = 0", want: "panic: index out of range [5] with length 3\n"},
		{name: "an array write past the end", body: "mut a: [Int; 2] = [1, 2]\n  let i = 2\n  a[i] = 0", want: "panic: index out of range [2] with length 2\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			stdout, stderr, err := runNativeProcess(t, "use go:fmt\n\nfn main() {\n  "+tt.body+"\n  fmt::Println(\"unreachable\")\n}\n")
			exit, ok := err.(*exec.ExitError)
			if !ok || exit.ExitCode() != 2 {
				t.Fatalf("want exit status 2, got %v (stdout %q)", err, stdout)
			}
			if stderr != tt.want {
				t.Fatalf("stderr = %q, want %q", stderr, tt.want)
			}
		})
	}
}

// `expect_err` on a Result that holds a value stops the program with the
// message, which is not made otherwise.
func TestExpectErrStopsWhenThereIsAValue(t *testing.T) {
	t.Parallel()
	const program = `use go:fmt

fn say(text: Str) Str {
  fmt::Println("made the message")
  text
}

fn parse(n: Int) Int!Str {
  match n > 0 {
    true => Result::ok(n),
    false => Result::err("not positive"),
  }
}

fn main() {
  fmt::Println(parse(0).expect_err(say("unused")))
  parse(1).expect_err(say("wanted an error"))
  fmt::Println("unreachable")
}
`
	stdout, stderr, err := runNativeProcess(t, program)
	exit, ok := err.(*exec.ExitError)
	if !ok || exit.ExitCode() != 2 {
		t.Fatalf("want exit status 2, got %v (stdout %q)", err, stdout)
	}
	if stdout != "not positive\nmade the message\n" {
		t.Fatalf("stdout = %q", stdout)
	}
	if stderr != "panic: wanted an error\n" {
		t.Fatalf("stderr = %q", stderr)
	}
}

func TestDeadlockIsReported(t *testing.T) {
	t.Parallel()
	_, stderr, err := runNativeProcess(t, `
fn main() {
  let never = Chan::new<Int>()
  let _ = never.recv()
}
`)
	if err == nil || !strings.Contains(stderr, "all fibers are asleep - deadlock!") {
		t.Fatalf("want a deadlock panic, got err=%v stderr=%q", err, stderr)
	}
}

// A deadlock is still found when the fibers that wait are spread over
// several threads.
func TestDeadlockAmongFibersIsReported(t *testing.T) {
	t.Parallel()
	_, stderr, err := runNativeProcess(t, `
use ard/async

fn main() {
  let never = Chan::new<Int>()
  let done = Chan::new<Int>()
  for i in 8 {
    async::start(fn() {
      done.send(never.recv().or(0))
    })
  }
  let _ = done.recv()
}
`)
	if err == nil || !strings.Contains(stderr, "all fibers are asleep - deadlock!") {
		t.Fatalf("want a deadlock panic, got err=%v stderr=%q", err, stderr)
	}
}

// TestFibersOnAnyNumberOfThreads runs the programs that lean on fibers with
// one thread, with a few, and with more threads than most machines have
// processors. Each is run several times, because what goes wrong between
// threads rarely goes wrong every time.
func TestFibersOnAnyNumberOfThreads(t *testing.T) {
	if _, err := exec.LookPath("cc"); err != nil {
		t.Skip("no C compiler available")
	}
	programs := []string{"parallel", "parallel_gc", "parallel_select", "channels", "gc_fibers", "many_fibers", "sockets", "socket_churn", "socket_timeouts", "file_fibers", "file_handle_fibers", "file_line_fibers"}
	for _, name := range programs {
		t.Run(name, func(t *testing.T) {
			skipWithoutSockets(t, name)
			alongside(t, name)
			path := filepath.Join("testdata", "cases", name)
			source, err := os.ReadFile(path + ".ard")
			if err != nil {
				t.Fatal(err)
			}
			want, err := os.ReadFile(path + ".out")
			if err != nil {
				t.Fatal(err)
			}
			program, err := frontendForTest("main.ard", string(source))
			if err != nil {
				t.Fatalf("frontend: %v", err)
			}
			binary := filepath.Join(t.TempDir(), "program")
			if err := Build(program, BuildOptions{Output: binary}); err != nil {
				t.Fatalf("build: %v", err)
			}
			// A closed connection keeps its port for half a minute, so the
			// programs that open hundreds are run fewer times.
			runs := 5
			if socketPrograms[name] {
				runs = 2
			}
			// Each number of threads is tried at the same time as the
			// others; the runs with one number follow one another.
			counts := []string{"1", "2", "3", "32"}
			failures := make([]string, len(counts))
			var wait sync.WaitGroup
			for i, threads := range counts {
				// A directory for each, since some of the programs write
				// files where they are run.
				dir := t.TempDir()
				wait.Add(1)
				go func() {
					defer wait.Done()
					for run := 0; run < runs && failures[i] == ""; run++ {
						// A program that never ends is a failure to report,
						// not one to wait out.
						ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
						cmd := exec.CommandContext(ctx, binary)
						cmd.Dir = dir
						cmd.Env = virtualTime("ARD_THREADS=" + threads)
						var stdout, stderr bytes.Buffer
						cmd.Stdout = &stdout
						cmd.Stderr = &stderr
						err := cmd.Run()
						late := ctx.Err() != nil
						cancel()
						if late {
							failures[i] = fmt.Sprintf("%s threads, run %d: the program had not ended after a minute", threads, run)
						} else if err != nil {
							failures[i] = fmt.Sprintf("%s threads, run %d: %v\nstderr:\n%s", threads, run, err, stderr.String())
						} else if stdout.String() != string(want) {
							failures[i] = fmt.Sprintf("%s threads, run %d: stdout = %q, want %q", threads, run, stdout.String(), want)
						}
					}
				}()
			}
			wait.Wait()
			for _, failure := range failures {
				if failure != "" {
					t.Fatal(failure)
				}
			}
		})
	}
}

// Two thousand fibers that each sleep for 50ms would take 100 seconds in turn if a
// sleeping fiber kept its thread. On one thread they must still all sleep at
// the same time.
func TestSleepingFibersShareAThread(t *testing.T) {
	if _, err := exec.LookPath("cc"); err != nil {
		t.Skip("no C compiler available")
	}
	source, err := os.ReadFile(filepath.Join("testdata", "cases", "sleeps.ard"))
	if err != nil {
		t.Fatal(err)
	}
	program, err := frontendForTest("main.ard", string(source))
	if err != nil {
		t.Fatalf("frontend: %v", err)
	}
	binary := filepath.Join(t.TempDir(), "program")
	if err := Build(program, BuildOptions{Output: binary}); err != nil {
		t.Fatalf("build: %v", err)
	}
	for _, threads := range []string{"1", "4"} {
		cmd := exec.Command(binary)
		cmd.Dir = filepath.Dir(binary)
		cmd.Env = append(os.Environ(), "ARD_THREADS="+threads)
		start := time.Now()
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s threads: %v\n%s", threads, err, output)
		}
		if took := time.Since(start); took > 10*time.Second {
			t.Fatalf("%s threads: took %s", threads, took)
		}
	}
}

// A fiber reading a named pipe waits for as long as nobody writes to it. The
// fiber that will write must keep running meanwhile, on one thread as on
// several: with one, the read has to be made on a spare thread.
func TestBlockedFileCallLeavesOtherFibersRunning(t *testing.T) {
	if _, err := exec.LookPath("cc"); err != nil {
		t.Skip("no C compiler available")
	}
	if _, err := exec.LookPath("mkfifo"); err != nil {
		t.Skip("no mkfifo available")
	}
	const source = `use ard/async
use ard/fs
use ard/time

use go:fmt

fn main() {
  let got = Chan::new<Str>(1)
  async::start(fn() {
    got.send(fs::read("pipe").expect("read"))
  })
  mut ticks = 0
  while ticks < 20 {
    time::sleep(2 * time::millisecond)
    ticks =+ 1
  }
  fs::write("pipe", "through the pipe").expect("write")
  fmt::Println(ticks, got.recv().expect("recv"))
}
`
	program, err := frontendForTest("main.ard", source)
	if err != nil {
		t.Fatalf("frontend: %v", err)
	}
	dir := t.TempDir()
	binary := filepath.Join(dir, "program")
	if err := Build(program, BuildOptions{Output: binary}); err != nil {
		t.Fatalf("build: %v", err)
	}
	if output, err := exec.Command("mkfifo", filepath.Join(dir, "pipe")).CombinedOutput(); err != nil {
		t.Fatalf("mkfifo: %v\n%s", err, output)
	}
	for _, threads := range []string{"1", "2", "8"} {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		cmd := exec.CommandContext(ctx, binary)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "ARD_THREADS="+threads)
		output, err := cmd.CombinedOutput()
		cancel()
		if err != nil {
			t.Fatalf("%s threads: %v\n%s", threads, err, output)
		}
		if got, want := string(output), "20 through the pipe\n"; got != want {
			t.Fatalf("%s threads: output = %q, want %q", threads, got, want)
		}
	}
}

// A program reads its arguments, its environment and its input, writes to
// both outputs and ends with the status it chooses.
func TestProgramInputAndOutput(t *testing.T) {
	t.Parallel()
	const source = `use ard/env
use ard/io
use ard/process

fn main() {
  io::print("args: {env::args().size()}")
  for arg in env::args() {
    io::print("  {arg}")
  }
  io::print(env::get("ARD_TEST_SET").or("unset"))
  io::print(env::get("ARD_TEST_EMPTY").or("unset").size().to_str())
  io::print(env::get("ARD_TEST_MISSING").or("unset"))
  io::write("no newline; ").expect("write")
  io::write_bytes([Byte::from(111), Byte::from(107), Byte::from(10)]).expect("bytes")
  io::print_error("to the error output")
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
	binary := buildForTest(t, source)
	cmd := exec.Command(binary, "a", "b c")
	cmd.Env = append(os.Environ(), "ARD_TEST_SET=yes", "ARD_TEST_EMPTY=")
	cmd.Stdin = strings.NewReader("one\r\ntwo\n\nlast without newline")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 3 {
		t.Fatalf("run: %v, want exit status 3\nstderr:\n%s", err, stderr.String())
	}
	want := "args: 2\n  a\n  b c\nyes\n0\nunset\nno newline; ok\n" +
		"1: [one]\n2: [two]\n3: []\n4: [last without newline]\nlines: 4\n"
	if stdout.String() != want {
		t.Fatalf("stdout = %q, want %q", stdout.String(), want)
	}
	if got, want := stderr.String(), "to the error output\n"; got != want {
		t.Fatalf("stderr = %q, want %q", got, want)
	}
}

// What a file or the output holds back is written when the program ends,
// however it ends short of being killed.
func TestHeldBackWritesAreWrittenWhenTheProgramEnds(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		ending string
		status int
	}{
		{name: "main returns", ending: `io::print("done")`, status: 0},
		{name: "the program exits", ending: `process::exit(3)`, status: 3},
		{name: "the program panics", ending: `panic("stop")`, status: 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			binary := buildForTest(t, `use ard/fs
use ard/io
use ard/process

fn main() {
  let out = fs::create("held.txt").expect("create")
  out.buffer_writes()
  out.write_text("kept\n").expect("write")
  io::buffer_output()
  io::print("printed")
  `+tt.ending+`
}
`)
			cmd := exec.Command(binary)
			cmd.Dir = filepath.Dir(binary)
			var stdout bytes.Buffer
			cmd.Stdout = &stdout
			err := cmd.Run()
			status := 0
			var exit *exec.ExitError
			if errors.As(err, &exit) {
				status = exit.ExitCode()
			} else if err != nil {
				t.Fatalf("run: %v", err)
			}
			if status != tt.status {
				t.Fatalf("exit status = %d, want %d", status, tt.status)
			}
			if !strings.HasPrefix(stdout.String(), "printed\n") {
				t.Fatalf("stdout = %q, want it to start with the held back line", stdout.String())
			}
			kept, err := os.ReadFile(filepath.Join(cmd.Dir, "held.txt"))
			if err != nil {
				t.Fatal(err)
			}
			if string(kept) != "kept\n" {
				t.Fatalf("file holds %q, want %q", kept, "kept\n")
			}
		})
	}
}

// Output that is held back stays out of the way until it is flushed or
// there is too much of it to hold, and the error output is never held.
func TestOutputIsHeldBackWhenAsked(t *testing.T) {
	t.Parallel()
	binary := buildForTest(t, `use ard/fs
use ard/io

fn sent() Int {
  fs::read("out.txt").expect("read").size()
}

fn main() {
  io::print("at once")
  io::print_error("before: {sent()}")
  io::buffer_output()
  io::print("one")
  io::write("two").expect("write")
  io::write_bytes([Byte::from(33), Byte::from(10)]).expect("bytes")
  io::print_error("held: {sent()}")
  io::flush().expect("flush")
  io::print_error("flushed: {sent()}")
  mut n = 0
  while n < 20000 {
    io::print("line {n}")
    n =+ 1
  }
  io::print_error("much: {sent() > 100000}")
}
`)
	dir := filepath.Dir(binary)
	out, err := os.Create(filepath.Join(dir, "out.txt"))
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	cmd := exec.Command(binary)
	cmd.Dir = dir
	cmd.Stdout = out
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("run: %v\nstderr:\n%s", err, stderr.String())
	}
	if got, want := stderr.String(), "before: 8\nheld: 8\nflushed: 17\nmuch: true\n"; got != want {
		t.Fatalf("stderr = %q, want %q", got, want)
	}
	written, err := os.ReadFile(out.Name())
	if err != nil {
		t.Fatal(err)
	}
	var want strings.Builder
	want.WriteString("at once\none\ntwo!\n")
	for n := 0; n < 20000; n++ {
		fmt.Fprintf(&want, "line %d\n", n)
	}
	if string(written) != want.String() {
		t.Fatalf("output is %d bytes, want %d; it starts %q", len(written), want.Len(), string(written[:min(len(written), 60)]))
	}
}

// A fiber waiting for a line of input waits for as long as nobody types
// one. The other fibers must keep running meanwhile, on one thread as on
// several.
func TestWaitingForInputLeavesOtherFibersRunning(t *testing.T) {
	const source = `use ard/async
use ard/io
use ard/time

fn main() {
  let lines = Chan::new<Str>(1)
  async::start(fn() {
    mut more = true
    while more {
      match io::read_line().expect("read_line") {
        line => lines.send(line),
        _ => { more = false },
      }
    }
    lines.close()
  })
  mut ticks = 0
  while ticks < 20 {
    time::sleep(2 * time::millisecond)
    ticks =+ 1
  }
  io::print("ticked {ticks}")
  mut got = 0
  mut open = true
  while open {
    match lines.recv() {
      line => {
        got =+ 1
        io::print("line {got}: {line}")
      },
      _ => { open = false },
    }
  }
  io::print("done")
}
`
	binary := buildForTest(t, source)
	for _, threads := range []string{"1", "2", "8"} {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		cmd := exec.CommandContext(ctx, binary)
		cmd.Env = append(os.Environ(), "ARD_THREADS="+threads)
		stdin, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		lines := bufio.NewScanner(stdout)
		// Nothing is written until the program has shown that it ran
		// while its other fiber waited.
		if !lines.Scan() || lines.Text() != "ticked 20" {
			t.Fatalf("%s threads: first line = %q, want %q\nstderr:\n%s", threads, lines.Text(), "ticked 20", stderr.String())
		}
		fmt.Fprint(stdin, "first\nsecond\n")
		stdin.Close()
		var rest []string
		for lines.Scan() {
			rest = append(rest, lines.Text())
		}
		err = cmd.Wait()
		cancel()
		if err != nil {
			t.Fatalf("%s threads: %v\nstderr:\n%s", threads, err, stderr.String())
		}
		if got, want := strings.Join(rest, "|"), "line 1: first|line 2: second|done"; got != want {
			t.Fatalf("%s threads: output = %q, want %q", threads, got, want)
		}
	}
}

// A program runs other programs to their end and is given how each ended
// and what it wrote, one at a time and several at once.
func TestRunningPrograms(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh available")
	}
	const source = `use ard/async
use ard/io
use ard/process

fn show(out: process::Output) {
  io::print("status {out.status} out [{Str::from(out.stdout).trim()}] err [{Str::from(out.stderr).trim()}]")
}

fn main() {
  show(process::run("echo", ["hello", "two words"]).expect("echo"))
  show(process::run("sh", ["-c", "echo out; echo err >&2; exit 7"]).expect("sh"))
  show(process::run("sh", ["-c", "kill -TERM $$"]).expect("sh"))
  io::print(process::run("sh", ["-c", "head -c 300000 /dev/zero; head -c 200000 /dev/zero >&2"]).expect("big").stdout.size().to_str())
  match process::run("surely-no-such-program", []) {
    ok(out) => io::print("ran"),
    err(e) => io::print(e),
  }
  let done = Chan::new<Int>(8)
  for i in 1..8 {
    async::start(fn() {
      let out = process::run("sh", ["-c", "sleep 0.05; echo {i}"]).expect("sh")
      done.send(Str::from(out.stdout).trim().size() + out.status)
    })
  }
  mut total = 0
  for i in 1..8 {
    total =+ done.recv().expect("done")
  }
  io::print("total {total}")
}
`
	want := "status 0 out [hello two words] err []\n" +
		"status 7 out [out] err [err]\n" +
		"status 143 out [] err []\n" +
		"300000\n" +
		"surely-no-such-program: No such file or directory\n" +
		"total 8\n"
	binary := buildForTest(t, source)
	for _, threads := range []string{"1", "2", "8"} {
		cmd := exec.Command(binary)
		cmd.Env = append(os.Environ(), "ARD_THREADS="+threads)
		output, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s threads: %v\n%s", threads, err, output)
		}
		if string(output) != want {
			t.Fatalf("%s threads: output = %q, want %q", threads, output, want)
		}
	}
}

// Connecting to an address that does not answer gives up when its time is
// up. A machine with no route there fails at once instead, which is no
// fault of the time limit.
func TestDialGivesUpWhenItsTimeIsUp(t *testing.T) {
	if !socketsSupported() {
		t.Skip("no poller for this system")
	}
	stdout := runNative(t, `use ard/io
use ard/net
use ard/time

fn main() {
  let start = time::now()
  match net::dial("10.255.255.1:81", timeout: 200 * time::millisecond) {
    ok(conn) => io::print("connected"),
    err(e) => io::print(e),
  }
  io::print("{time::since(start) < 3 * time::second}")
}
`)
	lines := strings.Split(strings.TrimSpace(stdout), "\n")
	if len(lines) != 2 || lines[0] == "connected" || lines[1] != "true" {
		t.Fatalf("stdout = %q, want a failure within three seconds", stdout)
	}
}

// A fiber that computes without waiting gives way to the fibers queued
// behind it. With one thread, the fiber that would stop the loop can only
// run if the loop gives it the thread.
func TestBusyFiberGivesWay(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("cc"); err != nil {
		t.Skip("no C compiler available")
	}
	program, err := frontendForTest("main.ard", `use ard/async
use ard/io
use ard/time

struct Flag {
  set: Bool,
}

fn main() {
  let stop = &mut Flag{set: false}
  let done = Chan::new<Bool>()
  async::start(fn() {
    mut passes = 0
    while stop.set == false {
      passes =+ 1
    }
    done.send(passes > 0)
  })
  time::sleep(30 * time::millisecond)
  stop.set = true
  io::print("stopped: {done.recv().or(false)}")
}
`)
	if err != nil {
		t.Fatalf("frontend: %v", err)
	}
	binary := filepath.Join(t.TempDir(), "program")
	if err := Build(program, BuildOptions{Output: binary}); err != nil {
		t.Fatalf("build: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary)
	cmd.Env = append(os.Environ(), "ARD_THREADS=1")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("the loop kept the only thread: %v", err)
	}
	if string(out) != "stopped: true\n" {
		t.Fatalf("stdout = %q", out)
	}
}

// With every thread taken by a fiber that never waits, a fiber whose sleep
// is over still gets to run, with the collector and without it.
func TestBusyFibersGiveWayOnEveryThread(t *testing.T) {
	if _, err := exec.LookPath("cc"); err != nil {
		t.Skip("no C compiler available")
	}
	const source = `use ard/async
use ard/io
use ard/time

fn main() {
  let start = time::now()
  let done = Chan::new<Int>(8)
  for n in 1..4 {
    async::start(fn() {
      mut passes = 0
      while time::since(start) < 1500 * time::millisecond {
        passes =+ 1
      }
      done.send(passes)
    })
  }
  time::sleep(5 * time::millisecond)
  let woke = time::since(start) / time::millisecond
  io::print("woke while the others were busy: {woke < 1000}")
  mut finished = 0
  for n in 1..4 {
    match done.recv() {
      passes => { finished =+ 1 },
      _ => (),
    }
  }
  io::print("finished: {finished}")
}
`
	for _, collected := range []bool{true, false} {
		name := "collected"
		if !collected {
			name = "without the collector"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			options := BuildOptions{Output: filepath.Join(t.TempDir(), "program")}
			var program *air.Program
			var err error
			if collected {
				program, err = frontendForTest("main.ard", source)
			} else {
				program, err = singleOwnerFrontendForTest("main.ard", source)
			}
			if err != nil {
				t.Fatalf("frontend: %v", err)
			}
			if !collected {
				found, plan := ownership.CheckWithPlan(program, ownership.Options{Include: FollowsOwnership})
				if len(found) != 0 {
					t.Fatalf("ownership: %s at line %d", found[0].Message, found[0].Pos.Line)
				}
				drops := &DropPlan{Functions: map[*air.Function]*FunctionDrops{}}
				for fn, facts := range plan.Functions {
					drops.Functions[fn] = &FunctionDrops{Owners: facts.Owners, Moves: facts.Moves, Copies: facts.Copies, CaptureCopies: facts.CaptureCopies, Temporaries: facts.Temporaries, Matched: facts.Matched, Owning: facts.Owning, Unwrapped: facts.Unwrapped, Lent: facts.Lent, Emptied: facts.Emptied, Held: facts.Held, Copied: facts.Copied, Boxes: facts.Boxes, Scoped: facts.Scoped}
				}
				options.NoCollector = true
				options.Drops = drops
			}
			if err := Build(program, options); err != nil {
				t.Fatalf("build: %v", err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, options.Output)
			cmd.Env = append(os.Environ(), "ARD_THREADS=2")
			out, err := cmd.Output()
			if err != nil {
				t.Fatalf("run: %v", err)
			}
			if want := "woke while the others were busy: true\nfinished: 4\n"; string(out) != want {
				t.Fatalf("stdout = %q, want %q", out, want)
			}
		})
	}
}

// The local time is the time in the zone the machine is set to, which a
// program is told by TZ. The zones here are spelled out, so that the test
// needs no table of zones installed.
func TestLocalTimeFollowsTheZone(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("cc"); err != nil {
		t.Skip("no C compiler available")
	}
	program, err := frontendForTest("main.ard", `use ard/io
use ard/time

fn main() {
  let winter = time::date(2026, 1, 15, hour: 12).time()
  let summer = time::date(2026, 7, 15, hour: 12).time()
  io::print(winter.local().format("%F %T %z %Z"))
  io::print(summer.local().format("%F %T %z %Z"))
  io::print(summer.local().to_str())
  io::print("{summer.local().time().unix() == summer.unix()}")
}
`)
	if err != nil {
		t.Fatalf("frontend: %v", err)
	}
	binary := filepath.Join(t.TempDir(), "program")
	if err := Build(program, BuildOptions{Output: binary}); err != nil {
		t.Fatalf("build: %v", err)
	}
	for _, test := range []struct{ zone, want string }{
		{"UTC0", "2026-01-15 12:00:00 +0000 UTC\n2026-07-15 12:00:00 +0000 UTC\n2026-07-15T12:00:00Z\ntrue\n"},
		{"EST5EDT,M3.2.0,M11.1.0", "2026-01-15 07:00:00 -0500 EST\n2026-07-15 08:00:00 -0400 EDT\n2026-07-15T08:00:00-04:00\ntrue\n"},
		{"IST-5:30", "2026-01-15 17:30:00 +0530 IST\n2026-07-15 17:30:00 +0530 IST\n2026-07-15T17:30:00+05:30\ntrue\n"},
	} {
		cmd := exec.Command(binary)
		cmd.Env = append(os.Environ(), "TZ="+test.zone)
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("TZ=%s: %v", test.zone, err)
		}
		if string(out) != test.want {
			t.Errorf("TZ=%s: stdout = %q, want %q", test.zone, out, test.want)
		}
	}
}

// A program that is started is a value: it is written to and read from
// while it runs, waited for, and stopped.
func TestStartedPrograms(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh available")
	}
	const source = `use ard/async
use ard/io
use ard/process

fn line(from: process::Child) Str {
  from.stdout.read_line().expect("read_line").or("<none>")
}

fn main() {
  // Lines go to a program and come back while it runs.
  let cat = process::start("cat", []).expect("cat")
  cat.stdin.write_text("one\n").expect("write")
  io::print("back: {line(cat)}")
  cat.stdin.write_text("two\n").expect("write")
  io::print("back: {line(cat)}")
  cat.stdin.close().expect("close")
  io::print("after its input ends: {line(cat)}")
  io::print("status {cat.wait().expect("wait")}")
  match cat.wait() {
    ok(status) => io::print("waited twice"),
    err(e) => io::print(e),
  }
  match cat.stdout.read_line() {
    ok(found) => io::print("read from a program that was waited for"),
    err(e) => io::print(e),
  }

  // What a program writes is read as it comes, and its status is its own.
  let slow = process::start("sh", ["-c", "echo first; sleep 0.2; echo second; echo oops >&2; exit 4"]).expect("sh")
  io::print(line(slow))
  io::print(line(slow))
  io::print(line(slow))
  io::print("error output: {slow.stderr.read_line().expect("read_line").or("<none>")}")
  io::print("status {slow.wait().expect("wait")}")

  // Waiting gives a program the end of its input.
  let reader = process::start("sh", ["-c", "cat >/dev/null; exit 5"]).expect("sh")
  reader.stdin.buffer_writes()
  reader.stdin.write_text("held back until the wait").expect("write")
  io::print("status {reader.wait().expect("wait")}")

  // A program is asked to end, and one that will not listen is made to.
  let sleeper = process::start("sleep", ["30"]).expect("sleep")
  sleeper.stop().expect("stop")
  io::print("stopped: {sleeper.wait().expect("wait")}")
  sleeper.stop().expect("stop after the end")
  let stubborn = process::start("sh", ["-c", "trap '' TERM; echo ready; read x"]).expect("sh")
  io::print(line(stubborn))
  stubborn.stop().expect("stop")
  stubborn.kill().expect("kill")
  io::print("killed: {stubborn.wait().expect("wait")}")

  // Writing to a program that has gone fails and does not end this one.
  let gone = process::start("true", []).expect("true")
  io::print("gone: {line(gone)}")
  mut text = "0123456789"
  while text.size() < 200000 {
    text = "{text}{text}"
  }
  match gone.stdin.write_text(text) {
    ok(_) => io::print("wrote to a program that had gone"),
    err(e) => io::print(e),
  }
  io::print("status {gone.wait().expect("wait")}")

  match process::start("surely-no-such-program", []) {
    ok(child) => io::print("started"),
    err(e) => io::print(e),
  }

  // Fibers each talk to a program of their own.
  let done = Chan::new<Int>(8)
  for i in 1..8 {
    async::start(fn() {
      let child = process::start("sh", ["-c", "read x; echo got $x; exit {i}"]).expect("sh")
      child.stdin.write_text("{i}\n").expect("write")
      let answer = line(child)
      let status = child.wait().expect("wait")
      match answer == "got {i}" {
        true => done.send(status),
        false => done.send(1000),
      }
    })
  }
  mut total = 0
  for i in 1..8 {
    total =+ done.recv().expect("done")
  }
  io::print("total {total}")
}
`
	want := "back: one\nback: two\nafter its input ends: <none>\nstatus 0\n" +
		"the program has been waited for\nthe file is closed\n" +
		"first\nsecond\n<none>\nerror output: oops\nstatus 4\n" +
		"status 5\n" +
		"stopped: 143\nready\nkilled: 137\n" +
		"gone: <none>\nBroken pipe\nstatus 0\n" +
		"surely-no-such-program: No such file or directory\n" +
		"total 36\n"
	binary := buildForTest(t, source)
	for _, threads := range []string{"1", "2", "8"} {
		cmd := exec.Command(binary)
		cmd.Env = append(os.Environ(), "ARD_THREADS="+threads)
		output, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s threads: %v\n%s", threads, err, output)
		}
		if string(output) != want {
			t.Fatalf("%s threads: output = %q, want %q", threads, output, want)
		}
	}
}

// A signal the program waits for is given to it instead of ending it.
func TestSignalsAreGivenToTheProgram(t *testing.T) {
	const source = `use ard/async
use ard/io
use ard/process
use ard/time

fn main() {
  let stops = Chan::new<Int>(1)
  async::start(fn() {
    mut more = true
    while more {
      let signal = process::wait_for_signal([process::interrupt, process::terminate]).expect("wait")
      stops.send(signal)
      more = signal == process::interrupt
    }
  })
  // Long enough for the other fiber to have asked for the signals.
  time::sleep(100 * time::millisecond)
  io::print("ready")
  io::print("got {stops.recv().expect("recv")}")
  io::print("got {stops.recv().expect("recv")}")
}
`
	binary := buildForTest(t, source)
	for _, threads := range []string{"1", "4"} {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		cmd := exec.CommandContext(ctx, binary)
		cmd.Env = append(os.Environ(), "ARD_THREADS="+threads)
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		lines := bufio.NewScanner(stdout)
		var got []string
		for _, signal := range []os.Signal{os.Interrupt, syscall.SIGTERM} {
			if !lines.Scan() {
				break
			}
			got = append(got, lines.Text())
			if err := cmd.Process.Signal(signal); err != nil {
				t.Fatal(err)
			}
		}
		for lines.Scan() {
			got = append(got, lines.Text())
		}
		err = cmd.Wait()
		cancel()
		if err != nil {
			t.Fatalf("%s threads: %v\nstderr:\n%s", threads, err, stderr.String())
		}
		if got, want := strings.Join(got, "|"), "ready|got 2|got 15"; got != want {
			t.Fatalf("%s threads: output = %q, want %q", threads, got, want)
		}
	}
}

// A fiber that sleeps will wake, so the fibers waiting on it are not
// deadlocked; once nothing sleeps any more, they are.
func TestDeadlockAfterSleepIsReported(t *testing.T) {
	_, stderr, err := runNativeProcess(t, `
use ard/async
use ard/time

fn main() {
  let never = Chan::new<Int>()
  async::start(fn() {
    time::sleep(30 * time::millisecond)
  })
  let _ = never.recv()
}
`)
	if err == nil || !strings.Contains(stderr, "all fibers are asleep - deadlock!") {
		t.Fatalf("want a deadlock panic, got err=%v stderr=%q", err, stderr)
	}
}

func TestGoPackagesAreRejected(t *testing.T) {
	t.Parallel()
	_, err := frontendForTest("main.ard", "use go:os\n\nfn main() {\n  os::Exit(1)\n}\n")
	if err == nil || !strings.Contains(err.Error(), "os") {
		t.Fatalf("want an unavailable-package diagnostic, got %v", err)
	}
}

// The runtime functions under the target's own modules belong to those
// modules. A program has no spelling that imports them.
func TestRuntimeIsNotImportable(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		use  string
	}{
		{name: "as the module the target's modules import", use: "use ard/rt"},
		{name: "as a host package", use: "use go:ard/rt"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			src := tt.use + "\n\nfn main() {\n  rt::sleep(1)\n}\n"
			if _, err := frontendForTest("rt.ard", src); err == nil {
				t.Fatal("expected the import to be rejected")
			}
		})
	}
}

// The `ard/list` supplied to a program without the collector declares what
// the shared one does, so a program need not know which it has.
func TestOwnedListModuleDeclaresTheSharedFunctions(t *testing.T) {
	t.Parallel()
	declared := func(source string) []string {
		var found []string
		for _, line := range strings.Split(source, "\n") {
			if strings.HasPrefix(line, "fn ") || strings.HasPrefix(line, "struct ") {
				found = append(found, strings.TrimSuffix(line, " {"))
			}
		}
		return found
	}
	shared, err := std_lib.Find("ard/list")
	if err != nil {
		t.Fatal(err)
	}
	owned, err := moduleFS.ReadFile("lib/owned/list.ard")
	if err != nil {
		t.Fatal(err)
	}
	got, want := declared(string(owned)), declared(string(shared))
	if len(want) == 0 || strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("declarations differ\n got:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// A program gets the same answers from `ard/list` with the collector as
// without it, where the module copies what the shared one shares.
func TestListModuleAgreesWithTheCollector(t *testing.T) {
	t.Parallel()
	path := filepath.Join("testdata", "nogc", "list_module")
	source, err := os.ReadFile(path + ".ard")
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile(path + ".out")
	if err != nil {
		t.Fatal(err)
	}
	expectOutput(t, string(source), string(want))
}

// A list of things that cannot be copied is refused by the functions that
// would copy them, only where the collector is off.
func TestListModuleRefusesWhatCannotBeCopied(t *testing.T) {
	t.Parallel()
	const source = `use ard/list

fn main() {
  let steps = [fn(n: Int) Int { n + 1 }, fn(n: Int) Int { n * 2 }]
  let kept = list::keep(steps, fn(step: fn(Int) Int) Bool { step(1) == 2 })
}
`
	if _, err := frontendForTest("main.ard", source); err != nil {
		t.Fatalf("with the collector: %v", err)
	}
	_, err := singleOwnerFrontendForTest("main.ard", source)
	if err == nil || !strings.Contains(err.Error(), "copied") {
		t.Fatalf("without the collector: err = %v, want one about a value that cannot be copied", err)
	}
}

// A program without the collector frees what it owns only in the modules
// that are held to the ownership rules.
func TestModulesThatFollowOwnership(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		path string
		want bool
	}{
		{name: "the program's entry module", path: "main", want: true},
		{name: "a module of the program", path: "app/store", want: true},
		{name: "a module of the native target", path: "ard/fs", want: true},
		{name: "another module of the native target", path: "ard/net", want: true},
		{name: "a module supplied in place of a shared one", path: "ard/list", want: true},
		{name: "a module every target shares", path: "ard/map", want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := FollowsOwnership(air.Module{Path: tt.path}); got != tt.want {
				t.Fatalf("FollowsOwnership(%q) = %v, want %v", tt.path, got, tt.want)
			}
		})
	}
}

// Each function of `ard/rt` is a runtime function, declared to the checker
// by that function's signature.
func TestRuntimeModuleFunctionsAreRuntimeFunctions(t *testing.T) {
	t.Parallel()
	pkg := runtimePackage()
	for name, symbol := range runtimeModuleFuncs {
		sig, ok := runtimeFuncs[symbol]
		if !ok {
			t.Errorf("%s names %s, which is not a runtime function", name, symbol)
			continue
		}
		declared := pkg.Functions[name]
		if declared == nil || len(declared.Parameters) != len(sig.params) {
			t.Errorf("%s is declared as %v, want %d parameters", name, declared, len(sig.params))
		}
	}
}

// The Go target prints an optional value or a result as Go prints the
// struct behind it, an address included. The native target prints what the
// value holds.
func TestValuesPrintAsWhatTheyHold(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		body string
		want string
	}{
		{
			name: "an optional value that is there",
			body: "let n: Int? = Maybe::new(5)\n  fmt::Println(n)",
			want: "5\n",
		},
		{
			name: "an optional value that is not, as nothing",
			body: "let n: Int? = Maybe::new()\n  fmt::Println(n)",
			want: "\n",
		},
		{
			name: "a result that succeeded, as its value",
			body: "let r: Int!Str = Result::ok(9)\n  fmt::Println(r)",
			want: "9\n",
		},
		{
			name: "a result that failed, as its error",
			body: "let r: Int!Str = Result::err(\"late\")\n  fmt::Println(r)",
			want: "late\n",
		},
		{
			name: "a map, in the order its entries were added",
			body: "let ports: [Str:Int] = [\"https\": 443, \"http\": 80]\n  fmt::Println(ports)",
			want: "map[https:443 http:80]\n",
		},
		{
			name: "an empty map",
			body: "let ports: [Str:Int] = [:]\n  fmt::Println(ports)",
			want: "map[]\n",
		},
		{
			name: "a pointer, as what it points to",
			body: "let xs = &mut [1, 2]\n  fmt::Println(xs)",
			want: "&[1 2]\n",
		},
		{
			name: "a list of optional values",
			body: "let xs = [1, 2]\n  fmt::Println([xs.at(0), xs.at(5)])",
			want: "[1 ]\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			source := "use go:fmt\n\nfn main() {\n  " + tt.body + "\n}\n"
			if got := runNative(t, source); got != tt.want {
				t.Fatalf("stdout = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestIntegersFormatAsDecimal(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		expr string
		want string
	}{
		{name: "zero", expr: "0", want: "0"},
		{name: "single digit", expr: "7", want: "7"},
		{name: "negative", expr: "0 - 42", want: "-42"},
		{name: "round number", expr: "1000000", want: "1000000"},
		{name: "largest", expr: "9223372036854775807", want: "9223372036854775807"},
		{name: "smallest", expr: "0 - 9223372036854775807 - 1", want: "-9223372036854775808"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			source := "use go:fmt\n\nfn main() {\n  let n = " + tt.expr + "\n  fmt::Println(\"[{n}]\")\n}\n"
			expectOutput(t, source, "["+tt.want+"]\n")
		})
	}
}

func TestCollectorCanBeTurnedOff(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("cc"); err != nil {
		t.Skip("no C compiler available")
	}
	source, err := os.ReadFile(filepath.Join("testdata", "cases", "gc.ard"))
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile(filepath.Join("testdata", "cases", "gc.out"))
	if err != nil {
		t.Fatal(err)
	}
	program, err := frontendForTest("main.ard", string(source))
	if err != nil {
		t.Fatalf("frontend: %v", err)
	}
	tests := []struct {
		name        string
		noCollector bool
		collects    bool
	}{
		{name: "collector on", collects: true},
		{name: "collector off", noCollector: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			binary := filepath.Join(t.TempDir(), "program")
			if err := Build(program, BuildOptions{Output: binary, NoCollector: tt.noCollector}); err != nil {
				t.Fatalf("build: %v", err)
			}
			cmd := exec.Command(binary)
			cmd.Dir = filepath.Dir(binary)
			cmd.Env = append(os.Environ(), "ARD_GC_TRACE=1")
			var stdout, stderr bytes.Buffer
			cmd.Stdout = &stdout
			cmd.Stderr = &stderr
			if err := cmd.Run(); err != nil {
				t.Fatalf("run: %v\nstderr:\n%s", err, stderr.String())
			}
			if stdout.String() != string(want) {
				t.Fatalf("stdout = %q, want %q", stdout.String(), want)
			}
			idle := strings.HasPrefix(stderr.String(), "ard: 0 collections,")
			if !strings.HasPrefix(stderr.String(), "ard: ") || idle == tt.collects {
				t.Fatalf("stderr = %q, want collections: %v", stderr.String(), tt.collects)
			}
		})
	}
}

// TestCollectorUnderStress runs programs with a collection at every
// allocation, and with what each collection frees overwritten. Whatever
// the collector does not find is then gone the moment after, on every
// run, and the program's answer is wrong.
func TestCollectorUnderStress(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("cc"); err != nil {
		t.Skip("no C compiler available")
	}
	tests := []struct {
		name   string
		source string
		want   string
	}{
		// A pointer kept at an odd address of the stack, as an optimizing
		// compiler keeps the value of a result.
		{name: "the values of results", source: "results.ard", want: "2781400\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			source, err := os.ReadFile(filepath.Join("testdata", "collector", tt.source))
			if err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(buildForTest(t, string(source)))
			cmd.Env = append(os.Environ(), "ARD_GC_STRESS=1")
			var stdout, stderr bytes.Buffer
			cmd.Stdout = &stdout
			cmd.Stderr = &stderr
			if err := cmd.Run(); err != nil {
				t.Fatalf("the program failed: %v\nstdout:\n%s\nstderr:\n%s", err, stdout.String(), stderr.String())
			}
			if got := stdout.String(); got != tt.want {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}

// buildWithoutCollector builds a program that frees what it allocates
// itself, with no collector, as the options say otherwise.
func buildWithoutCollector(t *testing.T, source string, options BuildOptions) {
	t.Helper()
	program, err := singleOwnerFrontendForTest("main.ard", source)
	if err != nil {
		t.Fatalf("frontend: %v", err)
	}
	found, plan := ownership.CheckWithPlan(program, ownership.Options{Include: FollowsOwnership})
	if len(found) != 0 {
		t.Fatalf("ownership: %s at line %d", found[0].Message, found[0].Pos.Line)
	}
	drops := &DropPlan{Functions: map[*air.Function]*FunctionDrops{}}
	for fn, facts := range plan.Functions {
		drops.Functions[fn] = &FunctionDrops{Owners: facts.Owners, Moves: facts.Moves, Copies: facts.Copies, CaptureCopies: facts.CaptureCopies, Temporaries: facts.Temporaries, Matched: facts.Matched, Owning: facts.Owning, Unwrapped: facts.Unwrapped, Lent: facts.Lent, Emptied: facts.Emptied, Held: facts.Held, Copied: facts.Copied, Boxes: facts.Boxes, Scoped: facts.Scoped}
	}
	options.NoCollector = true
	options.Drops = drops
	if err := Build(program, options); err != nil {
		t.Fatalf("build: %v", err)
	}
}

// TestProgramsWithoutCollector builds each program under testdata/nogc the
// way a project with the collector off is built: checked against the
// ownership rules, then freeing its values as the check's plan says. Each
// program runs many rounds of allocation, so a value that is not freed shows
// up as thousands of live objects, and one freed twice stops the program.
func TestProgramsWithoutCollector(t *testing.T) {
	if _, err := exec.LookPath("cc"); err != nil {
		t.Skip("no C compiler available")
	}
	// liveAtExit bounds the objects each program may still hold when it
	// exits: a channel, a string that was being printed, a table the module
	// keeps for as long as it runs, and the like.
	const liveAtExit = 32
	programs := 49
	sources, err := filepath.Glob(filepath.Join("testdata", "nogc", "*.ard"))
	if err != nil {
		t.Fatal(err)
	}
	if len(sources) != programs {
		t.Fatalf("found %d programs, want %d", len(sources), programs)
	}
	for _, path := range sources {
		runWithoutCollector(t, path, liveAtExit)
	}
}

// ownedCases are the programs under testdata/cases that are also built
// with the collector off: those that test the modules written in Ard that
// a program without a collector is as likely to use as one with it.
var ownedCases = []string{"hashes", "ciphers", "key_exchange", "encodings", "random", "signatures", "certificates", "files", "file_info"}

// TestCasesWithoutCollector builds the programs ownedCases names the way
// TestProgramsWithoutCollector builds its own, and expects of each what it
// writes with the collector on, and nothing left allocated.
func TestCasesWithoutCollector(t *testing.T) {
	if _, err := exec.LookPath("cc"); err != nil {
		t.Skip("no C compiler available")
	}
	for _, name := range ownedCases {
		runWithoutCollector(t, filepath.Join("testdata", "cases", name+".ard"), 8)
	}
}

// runWithoutCollector builds the program at path with the collector off,
// for debugging and for release, and expects what the file beside it says
// it writes, no collections, and at most liveAtExit objects still
// allocated when it exits.
func runWithoutCollector(t *testing.T, path string, liveAtExit int) {
	name := strings.TrimSuffix(filepath.Base(path), ".ard")
	for _, debug := range []bool{true, false} {
		mode := "release"
		if debug {
			mode = "debug"
		}
		t.Run(name+"/"+mode, func(t *testing.T) {
			skipWithoutSockets(t, name)
			alongside(t, name)
			source, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			want, err := os.ReadFile(strings.TrimSuffix(path, ".ard") + ".out")
			if err != nil {
				t.Fatal(err)
			}
			binary := filepath.Join(t.TempDir(), "program")
			buildWithoutCollector(t, string(source), BuildOptions{Output: binary, Debug: debug})
			cmd := exec.Command(binary)
			cmd.Dir = filepath.Dir(binary)
			cmd.Env = virtualTime("ARD_GC_TRACE=1")
			var stdout, stderr bytes.Buffer
			cmd.Stdout = &stdout
			cmd.Stderr = &stderr
			if err := cmd.Run(); err != nil {
				t.Fatalf("run: %v\nstderr:\n%s", err, stderr.String())
			}
			if stdout.String() != string(want) {
				t.Fatalf("stdout = %q, want %q", stdout.String(), want)
			}
			var collections, live int
			if _, err := fmt.Sscanf(stderr.String(), "ard: %d collections, %d objects live", &collections, &live); err != nil {
				t.Fatalf("stderr = %q: %v", stderr.String(), err)
			}
			if collections != 0 || live > liveAtExit {
				t.Fatalf("%d collections and %d objects live at exit, want 0 and at most %d", collections, live, liveAtExit)
			}
		})
	}
}

// A program is built for another system than the one doing the build: for
// the other kind of Mac with the Mac's own compiler, and for Linux with
// zig, which is skipped where zig is not installed.
func TestBuildsForAnotherSystem(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("cc"); err != nil {
		t.Skip("no C compiler available")
	}
	program, err := frontendForTest("main.ard", "use ard/io\n\nfn main() {\n  io::print(\"hello\")\n}\n")
	if err != nil {
		t.Fatalf("frontend: %v", err)
	}
	if os.Getenv("CC") != "" {
		t.Skip("CC names the compiler, which is then taken to build for whatever is asked")
	}
	_, noZig := exec.LookPath("zig")
	// Where a program's file says which processor it is for, and what it
	// says for each.
	tests := []struct {
		target platform.Platform
		magic  []byte
		at     int
		want   []byte
	}{
		{platform.Platform{OS: "linux", Arch: "amd64"}, []byte("\x7fELF"), 18, []byte{62, 0}},
		{platform.Platform{OS: "linux", Arch: "arm64"}, []byte("\x7fELF"), 18, []byte{183, 0}},
		{platform.Platform{OS: "darwin", Arch: "amd64"}, []byte{0xcf, 0xfa, 0xed, 0xfe}, 4, []byte{7, 0, 0, 1}},
		{platform.Platform{OS: "darwin", Arch: "arm64"}, []byte{0xcf, 0xfa, 0xed, 0xfe}, 4, []byte{12, 0, 0, 1}},
		// A program for Windows says so 120 bytes in, where its first
		// header points, as zig's linker lays it out.
		{platform.Platform{OS: "windows", Arch: "amd64"}, []byte("MZ"), 0x78, []byte{'P', 'E', 0, 0, 0x64, 0x86}},
		{platform.Platform{OS: "windows", Arch: "arm64"}, []byte("MZ"), 0x78, []byte{'P', 'E', 0, 0, 0x64, 0xaa}},
	}
	for _, test := range tests {
		t.Run(test.target.String(), func(t *testing.T) {
			if noZig != nil && !(runtime.GOOS == "darwin" && test.target.OS == "darwin") {
				t.Skip("zig is not installed")
			}
			output := filepath.Join(t.TempDir(), "program")
			if err := Build(program, BuildOptions{Output: output, Target: test.target}); err != nil {
				t.Fatalf("build: %v", err)
			}
			built, err := os.ReadFile(output)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.HasPrefix(built, test.magic) || !bytes.Equal(built[test.at:test.at+len(test.want)], test.want) {
				t.Fatalf("the file starts % x, which is not a program for %s", built[:24], test.target)
			}
			// The program is the one file made.
			if made, _ := os.ReadDir(filepath.Dir(output)); len(made) != 1 {
				t.Fatalf("the build made %d files, want the program alone", len(made))
			}
		})
	}
	for target, want := range map[platform.Platform]string{
		{OS: "plan9", Arch: "amd64"}: "do not run on plan9",
		{OS: "linux", Arch: "386"}:   "amd64 and arm64",
	} {
		err := Build(program, BuildOptions{Output: filepath.Join(t.TempDir(), "program"), Target: target})
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("building for %s: %v, want an error saying %q", target, err, want)
		}
	}
}

// A list whose items own nothing is freed, copied and added to as a whole.
// A loop over its items would do nothing and still run: each pass ends at a
// safepoint, which the C compiler cannot take out.
func TestItemsThatOwnNothingAreNotWalked(t *testing.T) {
	const source = `
struct Span {
  from: Int,
  to: Int,
}

fn bytes(text: [Byte], more: [Byte]) [Byte] {
  let all: &mut [Byte] = &mut []
  all.append(text)
  all.append(more.copy())
  all.truncate()
  all.*
}

fn spans(found: [Span]) [Span] {
  found.copy()
}

fn counts(found: [Int: Bool]) [Int: Bool] {
  found.copy()
}

fn names(found: [Str], more: [Str]) [Str] {
  let all: &mut [Str] = &mut []
  all.append(found)
  all.append(more.copy())
  all.*
}

fn main() {
  bytes("a".bytes(), "b".bytes())
  spans([Span{from: 0, to: 1}])
  counts([1: true])
  names(["a"], ["b"])
}
`
	program, err := singleOwnerFrontendForTest("main.ard", source)
	if err != nil {
		t.Fatalf("frontend: %v", err)
	}
	found, plan := ownership.CheckWithPlan(program, ownership.Options{Include: FollowsOwnership})
	if len(found) != 0 {
		t.Fatalf("ownership: %s at line %d", found[0].Message, found[0].Pos.Line)
	}
	drops := &DropPlan{Functions: map[*air.Function]*FunctionDrops{}}
	for fn, facts := range plan.Functions {
		drops.Functions[fn] = &FunctionDrops{Owners: facts.Owners, Moves: facts.Moves, Copies: facts.Copies, CaptureCopies: facts.CaptureCopies, Temporaries: facts.Temporaries, Matched: facts.Matched, Owning: facts.Owning, Unwrapped: facts.Unwrapped, Lent: facts.Lent, Emptied: facts.Emptied, Held: facts.Held, Copied: facts.Copied, Boxes: facts.Boxes, Scoped: facts.Scoped}
	}
	lowered, err := LowerWithDrops(program, drops)
	if err != nil {
		t.Fatalf("lower: %v", err)
	}
	var loops func(body []Instr) int
	loops = func(body []Instr) int {
		n := 0
		for _, in := range body {
			if in.Op == OpLoop {
				n++
			}
			n += loops(in.Then) + loops(in.Else)
		}
		return n
	}
	walked := map[string]int{}
	for _, f := range lowered.Funcs {
		walked[f.Name] = loops(f.Body)
	}
	seen := 0
	for name, n := range walked {
		owns := strings.Contains(name, "Str") || strings.HasSuffix(name, "_names")
		plain := strings.HasSuffix(name, "_bytes") || strings.HasSuffix(name, "_spans") || strings.HasSuffix(name, "_counts") ||
			((strings.HasPrefix(name, "ard_drop") || strings.HasPrefix(name, "ard_copy")) && !owns)
		switch {
		case plain && n != 0:
			t.Errorf("%s walks items that own nothing: %d loops", name, n)
		case plain:
			seen++
		case owns && strings.HasPrefix(name, "ard_drop__Str_") && n == 0:
			t.Errorf("%s does not free its strings", name)
		}
	}
	if seen < 5 {
		t.Fatalf("looked at %d functions, want the three written and what frees and copies their lists: %v", seen, walked)
	}
}
