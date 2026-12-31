package cli

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/akonwi/ard/compiler/checker"
)

// C calls the program back (ADR 0137): functions it exports, called from C
// the program called, through function pointers, and from threads C made.

const eventsHeader = `#include <stdint.h>
void fire(int32_t code);
double measure(void);
void listen(uintptr_t context);
void emit(int32_t code);
const char *label(void);
`

const eventsSource = `#include "events.h"
#include "ard_export.h"
static uintptr_t saved;
void fire(int32_t code) { on_code(code); }
double measure(void) { double width = 0; int32_t n = ardMeasure(&width); return width * n; }
void listen(uintptr_t context) { saved = context; }
void emit(int32_t code) { on_event(code, (void *)saved); }
const char *label(void) { return ard_label(); }
`

// Main's TestCCallsExportedArdFunctions, on the native target, with ADR
// 0092's handle of a function, with the collector and without it.
func TestNativeCCallsExportedArdFunctions(t *testing.T) {
	requireNativeC(t)
	eachCollector(t, func(t *testing.T, withoutCollector bool) {
		mainPath := writeNativeCProject(t, "", withoutCollector, map[string]string{
			"ffi/events/events.h": eventsHeader,
			"ffi/events/events.c": eventsSource,
			"ffi/libc/libc.h":     "#include <string.h>\n",
			"labels.ard": `use ard/c
use c:ffi/libc

let text = libc::strdup("from ard")

#export
fn ard_label() c::Pointer {
  text
}
`,
			"main.ard": `use ard/c
use ard/io
use c:ffi/events
use capp/labels

#export
fn on_code(code: Int32) {
  io::print("code {code}")
}

#export("ardMeasure")
fn measure(width: &mut Float64) Int32 {
  width.* = 2.5
  let n: Int32 = 4
  n
}

#export
private fn on_event(code: Int32, context: c::Handle<fn(Int32)>) {
  context.value()(code)
}

fn main() {
  events::fire(7)
  io::print("measure {events::measure()}")
  let handle = c::handle<fn(Int32)>(fn(code: Int32) {
    io::print("handled {code}")
  })
  events::listen(handle)
  events::emit(9)
  handle.delete()
  io::print(c::string(events::label()).or("NULL"))
}
`,
		})
		got := runNativeCChecked(t, mainPath, withoutCollector)
		want := "code 7\nmeasure 10\nhandled 9\nfrom ard\n"
		if got != want {
			t.Fatalf("output =\n%s\nwant\n%s", got, want)
		}
	})
}

const callbackHeader = `typedef void (*visit_fn)(void *context, int value);
void sort_values(int (*compare)(const void *, const void *));
void each_value(visit_fn visit, void *context);
int read_int(const void *p);
void reset_values(void);
`

const callbackSource = `#include <stdlib.h>
#include "callback.h"
static int values[] = {3, 1, 4, 2};
void sort_values(int (*compare)(const void *, const void *)) {
  qsort(values, 4, sizeof(int), compare);
}
void each_value(visit_fn visit, void *context) {
  for (int i = 0; i < 4; i++) visit(context, values[i]);
}
int read_int(const void *p) { return *(const int *)p; }
void reset_values(void) { values[0] = 3; values[1] = 1; values[2] = 4; values[3] = 2; }
`

// Main's TestCCallsExportsThroughFunctionPointers, on the native target,
// from the main fiber and from others, which C runs on their threads'
// stacks.
func TestNativeCCallsExportsThroughFunctionPointers(t *testing.T) {
	requireNativeC(t)
	eachCollector(t, func(t *testing.T, withoutCollector bool) {
		mainPath := writeNativeCProject(t, "", withoutCollector, map[string]string{
			"ffi/callback/callback.h": callbackHeader,
			"ffi/callback/callback.c": callbackSource,
			"order.ard": `use ard/c
use c:ffi/callback

#export("ard_compare")
fn compare(a: c::Pointer, b: c::Pointer) Int32 {
  callback::read_int(a) - callback::read_int(b)
}
`,
			"main.ard": `use ard/async
use ard/c
use ard/io
use c:ffi/callback
use capp/order

fn visit_all(label: Str) {
  callback::reset_values()
  callback::sort_values(order::compare)
  let name = label.copy()
  let print = c::handle<fn(Int32)>(fn(value: Int32) {
    io::print("{name} {value}")
  })
  callback::each_value(visit, print)
  print.delete()
}

fn main() {
  visit_all("main")
  let done = Chan::new<Bool>()
  async::start(fn() {
    visit_all("fiber")
    done.send(true)
  })
  done.recv()
}

#export
fn visit(context: c::Handle<fn(Int32)>, value: Int32) {
  context.value()(value)
}
`,
		})
		got := runNativeCChecked(t, mainPath, withoutCollector)
		want := "main 1\nmain 2\nmain 3\nmain 4\nfiber 1\nfiber 2\nfiber 3\nfiber 4\n"
		if got != want {
			t.Fatalf("output =\n%s\nwant\n%s", got, want)
		}
	})
}

// Main's TestExportsUseTheCTypesTheirHeaderDeclares, on the native target.
func TestNativeExportsUseTheCTypesTheirHeaderDeclares(t *testing.T) {
	requireNativeC(t)
	mainPath := writeNativeCProject(t, "", false, map[string]string{
		"ffi/types/types.h": "#include <stdbool.h>\n#include <stdint.h>\nvoid run(void);\n",
		"ffi/types/types.c": `#include <stdio.h>
#include "types.h"
#include "ard_export.h"
typedef bool (*mix_fn)(bool, int64_t, uint8_t, bool *, float);
void run(void) {
  bool flag = false;
  mix_fn mix = ard_mix;
  bool result = mix(true, -5000000000, 200, &flag, 1.5f);
  printf("%d %d\n", result, flag);
  fflush(stdout);
}
`,
		"main.ard": `use ard/io
use c:ffi/types

#export
fn ard_mix(on: Bool, big: Int64, small: Uint8, out: &mut Bool, scale: Float32) Bool {
  io::print("{on} {big} {small} {scale}")
  out.* = true
  big < 0
}

fn main() {
  types::run()
}
`,
	})
	if got, want := runNativeCProject(t, mainPath), "true -5000000000 200 1.5\n1 1\n"; got != want {
		t.Fatalf("output = %q, want %q", got, want)
	}
}

const nestHeader = `#include <stdint.h>
int32_t twice_through(int32_t n);
int32_t plus_one(int32_t n);
void work_on_threads(int32_t count);
void work_detached(int32_t count);
void wait_calls(void);
void record(int32_t n);
int32_t recorded(void);
`

const nestSource = `#include <pthread.h>
#include <stdatomic.h>
#include <unistd.h>
#include "nest.h"
#include "ard_export.h"
int32_t twice_through(int32_t n) { return ard_twice(n); }
int32_t plus_one(int32_t n) { return n + 1; }
static void *work(void *arg) { on_thread((int32_t)(intptr_t)arg); return 0; }
void work_on_threads(int32_t count) {
  pthread_t threads[16];
  for (int32_t i = 0; i < count; i++) pthread_create(&threads[i], 0, work, (void *)(intptr_t)i);
  for (int32_t i = 0; i < count; i++) pthread_join(threads[i], 0);
}
static _Atomic int running;
static void *detached(void *arg) { on_thread((int32_t)(intptr_t)arg); atomic_fetch_sub(&running, 1); return 0; }
void work_detached(int32_t count) {
  for (int32_t i = 0; i < count; i++) {
    pthread_t thread;
    atomic_fetch_add(&running, 1);
    pthread_create(&thread, 0, detached, (void *)(intptr_t)i);
    pthread_detach(thread);
  }
}
void wait_calls(void) { while (atomic_load(&running) > 0) usleep(1000); }
static _Atomic int32_t total;
void record(int32_t n) { atomic_fetch_add(&total, n); }
int32_t recorded(void) { return atomic_load(&total); }
`

const nestChurn = `fn churn(n: Int32) Int {
  mut kept: [Str] = []
  for i in 1..200 {
    let items = &mut kept
    items.push("item-{i}-{n}")
  }
  kept.size()
}

#export
fn ard_twice(n: Int32) Int32 {
  churn(n)
  nest::plus_one(n) + n - 1
}
`

// A callback calls C, which calls back again; and threads C made call the
// program, from C the main fiber called and from C another fiber called,
// and while main waits in C. The callbacks allocate enough for the
// collector to run while C is on the stack.
func TestNativeCallbacksNestAndComeFromThreadsCMade(t *testing.T) {
	requireNativeC(t)
	eachCollector(t, func(t *testing.T, withoutCollector bool) {
		mainPath := writeNativeCProject(t, "", withoutCollector, map[string]string{
			"ffi/nest/nest.h": nestHeader,
			"ffi/nest/nest.c": nestSource,
			"main.ard": `use ard/async
use ard/io
use c:ffi/nest

` + nestChurn + `
#export
fn on_thread(n: Int32) {
  churn(n)
  nest::record(nest::twice_through(n))
}

fn main() {
  io::print("{nest::twice_through(21)}")
  nest::work_on_threads(8)
  io::print("{nest::recorded()}")
  nest::work_detached(8)
  nest::wait_calls()
  io::print("{nest::recorded()}")
  let done = Chan::new<Int32>()
  async::start(fn() {
    nest::work_on_threads(4)
    done.send(nest::twice_through(5))
  })
  io::print("{done.recv().or(0)}")
  io::print("{nest::recorded()}")
}
`,
		})
		got := runNativeCChecked(t, mainPath, withoutCollector)
		want := "42\n56\n112\n10\n124\n"
		if got != want {
			t.Fatalf("output =\n%s\nwant\n%s", got, want)
		}
	})
}

// Callbacks from threads C made wake fibers that wait for them, main among
// them. (The channel is a global, which a program without the collector
// does not free.)
func TestNativeCallbacksFromThreadsCMadeWakeWaitingFibers(t *testing.T) {
	requireNativeC(t)
	mainPath := writeNativeCProject(t, "", false, map[string]string{
		"ffi/nest/nest.h": nestHeader,
		"ffi/nest/nest.c": nestSource,
		"main.ard": `use ard/async
use ard/io
use c:ffi/nest

let seen = Chan::new<Int32>(64)

` + nestChurn + `
#export
fn on_thread(n: Int32) {
  churn(n)
  seen.send(nest::twice_through(n))
}

fn main() {
  nest::work_detached(8)
  mut total: Int32 = 0
  for i in 1..8 {
    total = total + seen.recv().or(-100)
  }
  nest::wait_calls()
  io::print("{total}")
  let done = Chan::new<Int32>()
  async::start(fn() {
    nest::work_detached(4)
    for i in 1..4 {
      done.send(seen.recv().or(-100))
    }
  })
  for i in 1..4 {
    total = total + done.recv().or(-100)
  }
  nest::wait_calls()
  io::print("{total}")
}
`,
	})
	if got, want := runNativeCChecked(t, mainPath, false), "56\n68\n"; got != want {
		t.Fatalf("output = %q, want %q", got, want)
	}
}

const waitHeader = `#include <stdint.h>
int32_t call_back(int32_t n);
`

const waitSource = `#include "wait.h"
#include "ard_export.h"
int32_t call_back(int32_t n) { return ard_wait(n); }
`

const waitMain = `use ard/async
use ard/io
use c:ffi/wait

let values = Chan::new<Int32>(8)
let waiting = Chan::new<Bool>(8)

#export
fn ard_wait(n: Int32) Int32 {
  waiting.send(true)
  n + values.recv().or(-100)
}

fn main() {
  let done = Chan::new<Int32>(8)
  for i in 1..CALLERS {
    async::start(fn() {
      done.send(wait::call_back(10))
    })
  }
  SENDER
  mut total: Int32 = 0
  for i in 1..CALLERS {
    total = total + done.recv().or(-100)
  }
  io::print("{total}")
}
`

// A callback that waits for another fiber keeps its thread, and is woken
// there by a fiber another worker runs, or by main.
func TestNativeCallbacksWaitForOtherFibers(t *testing.T) {
	requireNativeC(t)
	tests := []struct {
		name, sender, threads string
	}{
		{"by a fiber", "async::start(fn() {\n    values.send(1)\n  })", "3"},
		{"by main", "values.send(1)", "2"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			main := strings.ReplaceAll(strings.ReplaceAll(waitMain, "CALLERS", "1"), "SENDER", tt.sender)
			mainPath := writeNativeCProject(t, "", false, map[string]string{
				"ffi/wait/wait.h": waitHeader,
				"ffi/wait/wait.c": waitSource,
				"main.ard":        main,
			})
			stdout, stderr, code := runWith(t, buildNativeC(t, mainPath), "ARD_THREADS="+tt.threads)
			if code != 0 || stdout != "11\n" {
				t.Fatalf("exit %d\n%s%s", code, stdout, stderr)
			}
		})
	}
}

// A callback that waits for a fiber no worker is free to run is a
// deadlock, and is reported as one, naming the callback.
func TestNativeReportsCallbacksThatCanNeverBeWoken(t *testing.T) {
	requireNativeC(t)
	tests := []struct {
		name, callers, threads string
	}{
		{"one worker for fibers", "1", "1"},
		{"every worker in a callback", "2", "3"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// The sender starts once the callers hold every worker: a fiber
			// in a callback keeps its worker from the time C calls back.
			sender := "for i in 1.." + tt.callers + " {\n    waiting.recv()\n  }\n  async::start(fn() {\n    for i in 1.." + tt.callers + " {\n      values.send(1)\n    }\n  })"
			main := strings.ReplaceAll(strings.ReplaceAll(waitMain, "CALLERS", tt.callers), "SENDER", sender)
			mainPath := writeNativeCProject(t, "", false, map[string]string{
				"ffi/wait/wait.h": waitHeader,
				"ffi/wait/wait.c": waitSource,
				"main.ard":        main,
			})
			stdout, stderr, code := runWith(t, buildNativeC(t, mainPath), "ARD_THREADS="+tt.threads)
			want := "The callback ard_wait waits for another fiber, and no worker is free to run one"
			if code == 0 || !strings.Contains(stderr, want) {
				t.Fatalf("exit %d\n%s%s\nwant a panic with %q", code, stdout, stderr, want)
			}
		})
	}
}

const holderHeader = `void hold(void *context);
int is_held(void *context);
`

const holderSource = `#include "holder.h"
static void *kept;
void hold(void *context) { kept = context; }
int is_held(void *context) { return context == kept; }
`

// A handle keeps its value, which C holds only as an address, until it is
// deleted; with the collector running all the while, and without one, in
// which the handle frees its value when it is deleted.
func TestNativeHandlesKeepTheirValues(t *testing.T) {
	requireNativeC(t)
	eachCollector(t, func(t *testing.T, withoutCollector bool) {
		mainPath := writeNativeCProject(t, "", withoutCollector, map[string]string{
			"ffi/holder/holder.h": holderHeader,
			"ffi/holder/holder.c": holderSource,
			"main.ard": `use ard/c
use ard/io
use c:ffi/holder

fn keep() c::Handle<[Str]> {
  mut tags: [Str] = []
  for i in 1..50 {
    let items = &mut tags
    items.push("tag-{i}")
  }
  let handle = c::handle<[Str]>(tags)
  holder::hold(handle)
  handle
}

fn main() {
  let handle = keep()
  mut noise: [Str] = []
  for i in 1..2000 {
    let items = &mut noise
    items.push("noise-{i}")
  }
  let other = c::handle<[Str]>([])
  other.delete()
  io::print("{handle.value().size()} {handle.value().at(48).or("none")} {handle.uintptr() == other.uintptr()} {holder::is_held(handle)}")
  handle.delete()
}
`,
		})
		got := runNativeCChecked(t, mainPath, withoutCollector)
		if want := "50 tag-49 false 1\n"; got != want {
			t.Fatalf("output = %q, want %q", got, want)
		}
	})
}

// A deleted handle stays invalid: using or deleting it again panics, and
// no new handle is given its address.
func TestNativeDeletedHandlesStayInvalid(t *testing.T) {
	requireNativeC(t)
	tests := []struct{ name, body, want string }{
		{"used", "  first.value()", "use of a deleted or invalid c::Handle"},
		{"deleted", "  first.delete()", "delete of a deleted or invalid c::Handle"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mainPath := writeNativeCProject(t, "", false, map[string]string{
				"main.ard": `use ard/c
use ard/io

fn main() {
  let first = c::handle<Int>(1)
  first.delete()
  mut same = 0
  for i in 1..1000 {
    let next = c::handle<Int>(i)
    if next.uintptr() == first.uintptr() {
      same = same + 1
    }
    next.delete()
  }
  io::print("{same}")
` + tt.body + `
}
`,
			})
			stdout, stderr, code := runWith(t, buildNativeC(t, mainPath))
			if code == 0 || stdout != "0\n" || !strings.Contains(stderr, tt.want) {
				t.Fatalf("exit %d\n%s%s\nwant a panic with %q", code, stdout, stderr, tt.want)
			}
		})
	}
}

// A fiber in C keeps its thread, but not the program's only thread for
// fibers: when every such thread is in C and fibers wait to run, another
// is started, as cgo hands a call's processor to another thread. C that
// waits for callbacks from threads it made, from the only thread for
// fibers, then gets them.
func TestNativeStartsAThreadWhenEveryThreadIsInC(t *testing.T) {
	requireNativeC(t)
	mainPath := writeNativeCProject(t, "", false, map[string]string{
		"ffi/nest/nest.h": nestHeader,
		"ffi/nest/nest.c": nestSource,
		"main.ard": `use ard/async
use ard/io
use c:ffi/nest

` + nestChurn + `
#export
fn on_thread(n: Int32) {
  churn(n)
  nest::record(nest::twice_through(n))
}

fn main() {
  let done = Chan::new<Int32>()
  async::start(fn() {
    nest::work_on_threads(4)
    done.send(nest::recorded())
  })
  io::print("{done.recv().or(0)}")
}
`,
	})
	stdout, stderr, code := runWith(t, buildNativeC(t, mainPath), "ARD_THREADS=1", "ARD_SCHED_TRACE=1")
	if code != 0 || stdout != "12\n" {
		t.Fatalf("exit %d\n%s%s", code, stdout, stderr)
	}
	if want := "ard: 2 workers, main held yes, main ran on 1 threads, 1 more for C"; !strings.Contains(stderr, want) {
		t.Fatalf("stderr = %q, want %q", stderr, want)
	}
}

const laterHeader = `#include <stdint.h>
int32_t call_back(int32_t n);
void send_later(void);
void sleep_in_callback(void);
`

const laterSource = `#include <pthread.h>
#include <unistd.h>
#include "later.h"
#include "ard_export.h"
int32_t call_back(int32_t n) { return on_wait(n); }
static void *later(void *arg) { (void)arg; usleep(100000); on_send(); return 0; }
void send_later(void) {
  pthread_t thread;
  pthread_create(&thread, 0, later, 0);
  pthread_detach(thread);
}
void sleep_in_callback(void) { on_sleep(); }
`

const laterMain = `use ard/async
use ard/io
use ard/time
use c:ffi/later

let values = Chan::new<Int32>(8)

#export
fn on_wait(n: Int32) Int32 {
  n + values.recv().or(-100)
}

#export
fn on_send() {
  values.send(1)
}

#export
fn on_sleep() {
  time::sleep(3600000 * time::millisecond)
}

fn main() {
  MAIN
}
`

// A callback that waits while another worker is idle is not a deadlock: a
// thread C made may yet call the program, and that worker runs it.
func TestNativeCallbacksWaitForThreadsCMade(t *testing.T) {
	requireNativeC(t)
	mainPath := writeNativeCProject(t, "", false, map[string]string{
		"ffi/later/later.h": laterHeader,
		"ffi/later/later.c": laterSource,
		"main.ard": strings.Replace(laterMain, "MAIN", `let done = Chan::new<Int32>(1)
  async::start(fn() {
    done.send(later::call_back(10))
  })
  later::send_later()
  io::print("{done.recv().or(0)}")`, 1),
	})
	stdout, stderr, code := runWith(t, buildNativeC(t, mainPath), "ARD_THREADS=3")
	if code != 0 || stdout != "11\n" {
		t.Fatalf("exit %d\n%s%s", code, stdout, stderr)
	}
}

// A virtual clock moves for a callback that sleeps: the C that called it
// is not what the program waits for meanwhile.
func TestNativeCallbacksSleepOnAVirtualClock(t *testing.T) {
	requireNativeC(t)
	mainPath := writeNativeCProject(t, "", false, map[string]string{
		"ffi/later/later.h": laterHeader,
		"ffi/later/later.c": laterSource,
		"main.ard": strings.Replace(laterMain, "MAIN", `let done = Chan::new<Bool>(1)
  async::start(fn() {
    later::sleep_in_callback()
    done.send(true)
  })
  later::sleep_in_callback()
  io::print("{done.recv().or(false)}")`, 1),
	})
	stdout, stderr, code := runWith(t, buildNativeC(t, mainPath), "ARD_VIRTUAL_TIME=1")
	if code != 0 || stdout != "true\n" {
		t.Fatalf("exit %d\n%s%s", code, stdout, stderr)
	}
}

// A handle C passes back is checked against the type the export says it
// holds.
func TestNativeHandlesOfAnotherTypeAreRefused(t *testing.T) {
	requireNativeC(t)
	mainPath := writeNativeCProject(t, "", false, map[string]string{
		"ffi/holder/holder.h": "#include <stdint.h>\n" + holderHeader + "int32_t read_held(void);\n",
		"ffi/holder/holder.c": holderSource + "#include \"ard_export.h\"\nint32_t read_held(void) { return ard_read(kept); }\n",
		"main.ard": `use ard/c
use ard/io
use c:ffi/holder

#export
fn ard_read(context: c::Handle<[Str]>) Int32 {
  let tags = context.value()
  let n: Int32 = 1
  n
}

fn main() {
  let handle = c::handle<Int>(7)
  holder::hold(handle)
  io::print("{holder::read_held()}")
}
`,
	})
	stdout, stderr, code := runWith(t, buildNativeC(t, mainPath))
	want := "ard/c: use of a c::Handle<Int> as a c::Handle<[Str]>"
	if code == 0 || !strings.Contains(stderr, want) {
		t.Fatalf("exit %d\n%s%s\nwant a panic with %q", code, stdout, stderr, want)
	}
}

// With the collector, a handle's value() is the value the handle holds, as
// on the Go target, which prints the same: what a list's elements, a map
// and a closure's captures refer to is shared, and a struct is a copy.
func TestNativeHandlesShareWhatTheGoTargetShares(t *testing.T) {
	requireNativeC(t)
	mainPath := writeNativeCProject(t, "", false, map[string]string{
		"main.ard": `use ard/c
use ard/io

struct Counter {
  n: Int,
  seen: [Int],
}

fn main() {
  // A list: an element written through value(), and a push.
  let lh = c::handle<[Int]>([1, 2, 3])
  mut xs = lh.value()
  let items = &mut xs
  items.set(0, 9)
  items.push(4)
  io::print("list: {lh.value().at(0).or(-1)} {lh.value().size()}")

  // A map.
  let mh = c::handle<[Str:Int]>(["a": 1])
  mut m = mh.value()
  let entries = &mut m
  entries.set("b", 2)
  io::print("map: {mh.value().size()}")

  // A struct with a counter and a list.
  let sh = c::handle<Counter>(Counter{n: 0, seen: []})
  mut s = sh.value()
  s.n = 5
  let seen = &mut s.seen
  seen.push(1)
  io::print("struct: {sh.value().n} {sh.value().seen.size()}")

  // A closure over a counter.
  mut count = 0
  let fh = c::handle<fn()>(fn() {
    count = count + 1
  })
  fh.value()()
  fh.value()()
  io::print("closure: {count}")
}
`,
	})
	got := runNativeCChecked(t, mainPath, false)
	if want := "list: 9 3\nmap: 2\nstruct: 0 0\nclosure: 2\n"; got != want {
		t.Fatalf("output = %q, want %q", got, want)
	}
}

// go's TestHandlesMeanTheSameOnEveryTarget, with the collector and without
// it: what value() lends is the handle's own value, changing it takes a
// copy, and a function is called where it is lent, with captures of its own.
func TestNativeHandlesMeanTheSameOnEveryTarget(t *testing.T) {
	requireNativeC(t)
	eachCollector(t, func(t *testing.T, withoutCollector bool) {
		mainPath := writeNativeCProject(t, "", withoutCollector, map[string]string{
			"main.ard": `use ard/c
use ard/io

struct Counter {
  n: Int,
  seen: [Int],
}

fn main() {
  // What value() lends is the handle's own value; changing it takes a
  // copy, on every target.
  let lh = c::handle<[Int]>([1, 2, 3])
  mut xs = lh.value().copy()
  let items = &mut xs
  items.set(0, 9)
  items.push(4)
  io::print("list: {lh.value().at(0).or(-1)} {lh.value().size()} {xs.size()}")
  lh.delete()

  let mh = c::handle<[Str:Int]>(["a": 1])
  mut m = mh.value().copy()
  let entries = &mut m
  entries.set("b", 2)
  io::print("map: {mh.value().size()} {m.size()}")
  mh.delete()

  let sh = c::handle<Counter>(Counter{n: 0, seen: []})
  mut s = sh.value().copy()
  s.n = 5
  let seen = &mut s.seen
  seen.push(1)
  io::print("struct: {sh.value().n} {sh.value().seen.size()} {s.n}")
  sh.delete()

  // A function is called where it is lent, and its captures are its own.
  mut count = 0
  let fh = c::handle<fn()>(fn() {
    count = count + 1
    io::print("closure: {count}")
  })
  fh.value()()
  fh.value()()
  fh.delete()
}
`,
		})
		if got, want := runNativeCChecked(t, mainPath, withoutCollector), "list: 1 3 4\nmap: 1 2\nstruct: 0 0 5\nclosure: 1\nclosure: 2\n"; got != want {
			t.Fatalf("output = %q, want %q", got, want)
		}
	})
}

const closeHeader = `void close_now(void *handle);
void close_on_thread(void *handle);
`

const closeSource = `#include <pthread.h>
#include "close.h"
#include "ard_export.h"
void close_now(void *handle) { on_close(handle); }
static void *run(void *handle) { on_close(handle); return 0; }
void close_on_thread(void *handle) {
  pthread_t thread;
  pthread_create(&thread, 0, run, handle);
  pthread_join(thread, 0);
}
`

// A handle deleted while its value is lent keeps the value until the
// statement it is lent to ends, and then frees it once: deleted by a
// callback, from the fiber that lent it and from a thread C made, and by
// another fiber. The collector runs at every allocation in one build, and
// the other frees everything it made.
func TestNativeHandlesDeletedWhileLent(t *testing.T) {
	requireNativeC(t)
	eachCollector(t, func(t *testing.T, withoutCollector bool) {
		mainPath := writeNativeCProject(t, "", withoutCollector, map[string]string{
			"ffi/close/close.h": closeHeader,
			"ffi/close/close.c": closeSource,
			"main.ard": `use ard/async
use ard/c
use ard/io
use c:ffi/close

#export
fn on_close(context: c::Handle<[Str]>) {
  context.delete()
}

fn first_after_close(names: [Str], handle: c::Handle<[Str]>, on_thread: Bool) Str {
  if on_thread {
    close::close_on_thread(handle)
  } else {
    close::close_now(handle)
  }
  names.at(0).or("none")
}

fn first_after_signal(names: [Str], go: Chan<Bool>, done: Chan<Bool>) Str {
  go.send(true)
  done.recv()
  names.at(0).or("none")
}

fn main() {
  mut kept = 0
  for i in 1..200 {
    let handle = c::handle<[Str]>(["name-{i}", "other"])
    if first_after_close(handle.value(), handle, i % 2 == 0) == "name-{i}" {
      kept = kept + 1
    }
  }
  io::print("by a callback: {kept}")
  kept = 0
  for i in 1..200 {
    let handle = c::handle<[Str]>(["name-{i}"])
    let go = Chan::new<Bool>(1)
    let done = Chan::new<Bool>(1)
    async::start(fn() {
      go.recv()
      handle.delete()
      done.send(true)
    })
    if first_after_signal(handle.value(), go, done) == "name-{i}" {
      kept = kept + 1
    }
  }
  io::print("by another fiber: {kept}")
}
`,
		})
		got := runNativeCChecked(t, mainPath, withoutCollector)
		if want := "by a callback: 200\nby another fiber: 200\n"; got != want {
			t.Fatalf("output = %q, want %q", got, want)
		}
	})
}

// A call into C may call back a function the program exports, so it
// changes what that function may change: a name that reads a `mut`
// module binding in place keeps the value it read when the callback
// assigns the binding.
func TestNativeCCallbacksThatAssignModuleBindings(t *testing.T) {
	requireNativeC(t)
	eachCollector(t, func(t *testing.T, withoutCollector bool) {
		mainPath := writeNativeCProject(t, "", withoutCollector, map[string]string{
			"ffi/poke/poke.h": "void poke(void);\n",
			"ffi/poke/poke.c": "#include \"poke.h\"\n#include \"ard_export.h\"\nvoid poke(void) { on_poke(); }\n",
			"main.ard": `use ard/io
use c:ffi/poke

mut G: [Str] = ["g {1}", "h"]

#export
fn on_poke() {
  G = ["r {2}"]
}

fn main() {
  let x = G[0]
  poke::poke()
  io::print(x)
  io::print(G[0])
}
`,
		})
		binary := filepath.Join(t.TempDir(), "program")
		if err := buildNativeBinary(mainPath, binary, checker.BuildOptions{}); err != nil {
			t.Fatalf("build: %v", err)
		}
		cmd := exec.Command(binary)
		cmd.Env = append(os.Environ(), "ARD_GC_TRACE=1")
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		if err := cmd.Run(); err != nil {
			t.Fatalf("run: %v\n%s%s", err, stdout.String(), stderr.String())
		}
		if got, want := stdout.String(), "g 1\nr 2\n"; got != want {
			t.Fatalf("output = %q, want %q", got, want)
		}
		if withoutCollector {
			var collections, live int
			if _, err := fmt.Sscanf(stderr.String(), "ard: %d collections, %d objects live", &collections, &live); err != nil {
				t.Fatalf("stderr = %q: %v", stderr.String(), err)
			}
			// What G holds at the end: its list and the string "r 2". At
			// f530ad7b a third was allowed for, which was the temporary
			// G's initializer made and never freed.
			if live != 2 {
				t.Fatalf("%d objects live at exit, want the 2 G holds", live)
			}
		}
	})
}
