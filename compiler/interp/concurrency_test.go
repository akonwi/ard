package interp_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/akonwi/ard/compiler/interp"
)

func compileConcurrency(t *testing.T, e *interp.Engine, source string) *interp.Program {
	t.Helper()
	p, err := e.Compile("concurrency.ard", source)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestConcurrencyValues(t *testing.T) {
	for _, tc := range []struct {
		name, source string
		want         int
	}{
		{"async reference and zero before close", `use ard/async
struct Box { value: Int }
fn run() Int {
  let box = &mut Box{value: 1}
  let ch = Chan::new<Int>()
  let tx = ch.sender()
  let rx = ch.receiver()
  async::start(fn() {
    box.value = 42
    tx.send(0)
    tx.close()
  })
  let zero = rx.recv().expect("zero")
  select {
    let drained = rx.recv() => {
      if drained.is_none() { box.value + zero } else { -1 }
    },
  }
}`, 42},
		{"select send and unbound receive", `fn run() Int {
  let ch = Chan::new<Int>(2)
  ch.send(9)
  let result = select {
    ch.sender().send(7) => 20,
  }
  select {
    ch.receiver().recv() => (),
  }
  result + ch.recv().expect("7")
}`, 27},
		{"select break targets loop", `fn run() Int {
  let ch = Chan::new<Int>(1)
  ch.send(3)
  mut count = 0
  while count < 2 {
    count =+ 1
    select {
      ch.recv() => { break },
      _ => (),
    }
  }
  count
}`, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := compileConcurrency(t, interp.NewEngine(), tc.source)
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			got, err := p.Call0[int](ctx, "run")
			if err != nil || got != tc.want {
				t.Fatalf("got %d, %v; want %d", got, err, tc.want)
			}
		})
	}
}

func TestConcurrencySelectOperandOrder(t *testing.T) {
	var log []string
	e := interp.NewEngine()
	if err := e.RegisterPackage("host/log", interp.Package{Funcs: map[string]any{
		"Record": func(s string) { log = append(log, s) },
	}}); err != nil {
		t.Fatal(err)
	}
	p := compileConcurrency(t, e, `use go:host/log
fn channel(label: Str, ch: Chan<Int>) Chan<Int> {
  log::Record(label)
  ch
}
fn value() Int {
  log::Record("value")
  7
}
fn run() Int {
  let full = Chan::new<Int>(1)
  full.send(10)
  let empty = Chan::new<Int>()
  select {
    channel("send", full).send(value()) => 1,
    channel("receive", empty).recv() => 2,
    _ => {
      log::Record("default")
      3
    },
  }
}`)
	got, err := p.Call0[int](context.Background(), "run")
	if err != nil || got != 3 || strings.Join(log, ",") != "send,value,receive,default" {
		t.Fatalf("got %d, %v, log %v", got, err, log)
	}
}

func TestConcurrencyWorkerFailure(t *testing.T) {
	for _, tc := range []struct {
		name, body, message string
		limit               uint64
	}{
		{"panic", `panic("worker boom")`, "worker boom", 0},
		{"budget", `while true {}`, "instruction limit", 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := compileConcurrency(t, interp.NewEngine(interp.WithStepLimit(tc.limit)), `use ard/async
fn run() {
  let wait = Chan::new<Int>()
  async::start(fn() { `+tc.body+` })
  wait.recv()
}`)
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			_, err := p.Call0[struct{}](ctx, "run")
			if err == nil || !strings.Contains(err.Error(), tc.message) || (tc.limit != 0 && !errors.Is(err, interp.ErrStepLimit)) {
				t.Fatalf("got %v, want %q", err, tc.message)
			}
		})
	}
}

func TestConcurrencyExitCancelsAndJoinsWorkers(t *testing.T) {
	p := compileConcurrency(t, interp.NewEngine(), `use ard/async
fn run() Int {
  let ready = Chan::new<Void>()
  let blocked = Chan::new<Int>()
  async::start(fn() {
    ready.send(())
    blocked.send(1)
  })
  ready.recv().expect("started")
  42
}`)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	got, err := p.Call0[int](ctx, "run")
	if err != nil || got != 42 {
		t.Fatalf("got %d, %v", got, err)
	}
}

func TestConcurrencyDeadlineUnblocksSelect(t *testing.T) {
	p := compileConcurrency(t, interp.NewEngine(), `fn run() Int {
  let ch = Chan::new<Int>()
  select {
    ch.recv() => 1,
  }
}`)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	_, err := p.Call0[int](ctx, "run")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("got %v, want deadline exceeded", err)
	}
}
