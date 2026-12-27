package native

import (
	"bytes"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// With ARD_VIRTUAL_TIME set, a program that is only waiting for a time
// finds it has come. What the program is told of the time is as if it had
// waited.
func TestVirtualTime(t *testing.T) {
	t.Parallel()
	binary := buildForTest(t, `use ard/async
use ard/io
use ard/time

fn main() {
  let start = time::now()
  let done = Chan::new<Int>()
  // Three fibers wake in the order of their times, whatever order they
  // were started in.
  for hours in [3, 1, 2] {
    let send = done.sender()
    async::start(fn() {
      time::sleep(hours * time::hour)
      let _ = send.send(hours)
    })
  }
  mut order = ""
  for n in 1..3 {
    order = "{order}{done.recv().or(0)}"
  }
  let took = time::since(start)
  io::print("{order} {took >= 3 * time::hour} {took < 4 * time::hour}")
}
`)
	for _, threads := range []string{"1", "4"} {
		cmd := exec.Command(binary)
		cmd.Env = virtualTime("ARD_THREADS=" + threads)
		start := time.Now()
		output, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s threads: %v\n%s", threads, err, output)
		}
		if got, want := strings.TrimSpace(string(output)), "123 true true"; got != want {
			t.Fatalf("%s threads: printed %q, want %q", threads, got, want)
		}
		if took := time.Since(start); took > 20*time.Second {
			t.Fatalf("%s threads: six hours of sleep took %s", threads, took)
		}
	}
}

// A virtual clock stands still while the program is waiting for something
// that is not a time: here a line of input, which comes well before a sleep
// that would otherwise be over at once.
func TestVirtualTimeWaitsForWhatIsNotATime(t *testing.T) {
	t.Parallel()
	binary := buildForTest(t, `use ard/async
use ard/io
use ard/time

fn main() {
  let first = Chan::new<Str>()
  let late = first.sender()
  async::start(fn() {
    time::sleep(time::hour)
    let _ = late.send("an hour went by")
  })
  let read = first.sender()
  async::start(fn() {
    let line = match io::read_line() {
      ok(found) => found.or("no line"),
      err(e) => e,
    }
    let _ = read.send(line)
  })
  io::print(first.recv().or("nothing"))
}
`)
	cmd := exec.Command(binary)
	cmd.Env = virtualTime()
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	cmd.Stdout = &output
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	// Far longer than the clock takes to move on when it may.
	time.Sleep(300 * time.Millisecond)
	if _, err := input.Write([]byte("a line\n")); err != nil {
		t.Fatal(err)
	}
	input.Close()
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(output.String()); got != "a line" {
		t.Fatalf("printed %q, want the line that was typed", got)
	}
}
