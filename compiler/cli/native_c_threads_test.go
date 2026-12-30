package cli

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/akonwi/ard/compiler/checker"
)

// Threads and stacks of a native program that imports C (ADR 0137).

const threadsHeader = `int on_first_thread(void);
int deep(int depth);
`

const threadsSource = `#include <string.h>
#include <pthread.h>
#include "threads.h"
#ifdef __APPLE__
int on_first_thread(void) { return pthread_main_np(); }
#else
#include <unistd.h>
#include <sys/syscall.h>
int on_first_thread(void) { return syscall(SYS_gettid) == getpid(); }
#endif
// deep uses about depth times 4 KiB of stack.
int deep(int depth) {
  volatile char room[4096];
  memset((char *)room, 1, sizeof room);
  if (depth == 0) return 0;
  return deep(depth - 1) + room[7];
}
`

// buildNativeC builds the project at mainPath and returns the binary.
func buildNativeC(t *testing.T, mainPath string) string {
	t.Helper()
	binary := filepath.Join(t.TempDir(), "program")
	if err := buildNativeBinary(mainPath, binary, checker.BuildOptions{}); err != nil {
		t.Fatalf("build: %v", err)
	}
	return binary
}

// runWith runs binary with env added, within a time limit, and returns what
// it wrote to stdout and stderr, and its exit code.
func runWith(t *testing.T, binary string, env ...string) (string, string, int) {
	t.Helper()
	cmd := exec.Command(binary)
	cmd.Env = append(os.Environ(), env...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		cmd.Process.Kill()
		<-done
		t.Fatalf("%s did not finish\n%s%s", strings.Join(env, " "), stdout.String(), stderr.String())
	}
	return stdout.String(), stderr.String(), cmd.ProcessState.ExitCode()
}

// main stays on the process's first thread, which runs nothing else, while
// it waits and while other fibers work; with one thread asked for, the
// others get a second.
func TestNativeKeepsMainOnTheFirstThread(t *testing.T) {
	requireNativeC(t)
	mainPath := writeNativeCProject(t, "", false, map[string]string{
		"ffi/threads/threads.h": threadsHeader,
		"ffi/threads/threads.c": threadsSource,
		"main.ard": `use ard/async
use ard/io
use ard/time
use c:ffi/threads

fn main() {
  mut first = threads::on_first_thread()
  let found = Chan::new<Int32>(64)
  for i in 1..32 {
    async::start(fn() {
      mut kept: [Str] = []
      for j in 0..2000 {
        let items = &mut kept
        items.push("item-{j}")
      }
      time::sleep(time::millisecond)
      found.send(threads::on_first_thread())
    })
  }
  mut elsewhere: Int32 = 0
  for i in 1..32 {
    elsewhere = elsewhere + found.recv().or(1)
    time::sleep(time::millisecond)
    first = first + threads::on_first_thread()
  }
  io::print("{first} {elsewhere}")
}
`,
	})
	binary := buildNativeC(t, mainPath)
	for _, threads := range []string{"1", "4"} {
		stdout, stderr, code := runWith(t, binary, "ARD_THREADS="+threads, "ARD_SCHED_TRACE=1")
		if code != 0 || stdout != "33 0\n" {
			t.Fatalf("ARD_THREADS=%s: exit %d\n%s%s", threads, code, stdout, stderr)
		}
		workers := threads
		if threads == "1" {
			workers = "2"
		}
		if want := "ard: " + workers + " workers, main held yes, main ran on 1 threads"; !strings.Contains(stderr, want) {
			t.Fatalf("ARD_THREADS=%s: stderr = %q, want %q", threads, stderr, want)
		}
	}
}

// A program without a C import is scheduled as it was: as many workers as
// asked for, and nothing holds its main fiber.
func TestNativeProgramsWithoutCAreScheduledAsBefore(t *testing.T) {
	requireNativeC(t)
	mainPath := writeNativeCProject(t, "", false, map[string]string{
		"main.ard": `use ard/async
use ard/io
use ard/time

fn main() {
  let found = Chan::new<Int>(64)
  for i in 1..32 {
    async::start(fn() {
      time::sleep(time::millisecond)
      found.send(1)
    })
  }
  mut n = 0
  for i in 1..32 {
    n = n + found.recv().or(0)
  }
  io::print("{n}")
}
`,
	})
	binary := buildNativeC(t, mainPath)
	for _, threads := range []string{"1", "4"} {
		stdout, stderr, code := runWith(t, binary, "ARD_THREADS="+threads, "ARD_SCHED_TRACE=1")
		if code != 0 || stdout != "32\n" {
			t.Fatalf("ARD_THREADS=%s: exit %d\n%s%s", threads, code, stdout, stderr)
		}
		if want := "ard: " + threads + " workers, main held no"; !strings.Contains(stderr, want) {
			t.Fatalf("ARD_THREADS=%s: stderr = %q, want %q", threads, stderr, want)
		}
	}
}

// C runs on its thread's stack, which is as large as a main thread's, not
// on the fiber's: C that needs 4 MiB of stack runs from any fiber.
func TestNativeRunsCOnTheThreadsStack(t *testing.T) {
	requireNativeC(t)
	eachCollector(t, func(t *testing.T, withoutCollector bool) {
		mainPath := writeNativeCProject(t, "", withoutCollector, map[string]string{
			"ffi/threads/threads.h": threadsHeader,
			"ffi/threads/threads.c": threadsSource,
			"main.ard": `use ard/async
use ard/io
use c:ffi/threads

fn main() {
  let done = Chan::new<Int32>(8)
  for i in 1..4 {
    async::start(fn() {
      done.send(threads::deep(1000))
    })
  }
  mut total = threads::deep(1000)
  for i in 1..4 {
    total = total + done.recv().or(0)
  }
  io::print("{total}")
}
`,
		})
		got := runNativeCChecked(t, mainPath, withoutCollector)
		if got != "5000\n" {
			t.Fatalf("output = %q", got)
		}
	})
}
