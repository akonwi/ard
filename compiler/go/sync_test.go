package gotarget

import "testing"

// syncProgram shares values between fibers through mutexes. It panics where
// a result is wrong, so it can be run as it is on any target.
const syncProgram = `
use ard/async
use ard/sync

struct Tally {
  seen: Int,
  names: [Str],
}

fn check(what: Str, got: Str, want: Str) {
  if got != want {
    panic("{what}: got {got}, want {want}")
  }
}

fn main() {
  let count = sync::Mutex::new(0)
  let tally = sync::Mutex::new(Tally{seen: 0, names: []})
  let done = Chan::new<Bool>(8)
  for worker in 1..8 {
    async::start(fn() {
      for i in 1..5000 {
        count.with(fn(n: &mut Int) {
          n.* = n.* + 1
        })
      }
      tally.with(fn(t: &mut Tally) {
        t.seen = t.seen + worker
        t.names.push("worker {worker}")
      })
      let _ = done.send(true)
    })
  }
  for worker in 1..8 {
    let _ = done.recv()
  }
  check("every addition counted", "{count.get()}", "40000")
  let after = tally.get()
  check("a struct changed by each fiber", "{after.seen} {after.names.size()}", "36 8")

  // What get gives is a copy: changing it changes nothing in the mutex.
  let copy = &mut tally.get()
  copy.names.push("one more")
  check("a copy is the caller's own", "{copy.names.size()} {tally.get().names.size()}", "9 8")

  count.set(7)
  check("a value replaced", "{count.get()}", "7")

  // A copy of a mutex is the same mutex.
  let same = count
  same.with(fn(n: &mut Int) {
    n.* = n.* * 2
  })
  check("a copy of the mutex", "{count.get()}", "14")
}
`

func TestSync(t *testing.T) {
	program := lowerSource(t, syncProgram)
	if err := RunProgram(program, []string{"ard", "run", "sample.ard"}); err != nil {
		t.Fatalf("RunProgram error = %v", err)
	}
}
