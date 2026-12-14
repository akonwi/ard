package interp_test

import (
	"context"
	"slices"
	"testing"

	"github.com/akonwi/ard/compiler/interp"
)

func TestReviewWideMatchRanges(t *testing.T) {
	p := compileConcurrency(t, interp.NewEngine(), `fn run(n: Int) Int {
  match n {
    -4294967298..-4294967296 => -1,
    4294967296..4294967298 => 1,
    _ => 0,
  }
}`)
	for _, tc := range []struct{ n, want int }{{-4294967298, -1}, {-4294967297, -1}, {-4294967296, -1}, {-2, 0}, {0, 0}, {1, 0}, {4294967296, 1}, {4294967297, 1}, {4294967298, 1}} {
		got, err := p.Call1[int, int](context.Background(), "run", tc.n)
		if got != tc.want || err != nil {
			t.Errorf("run(%d) = %d, %v; want %d", tc.n, got, err, tc.want)
		}
	}
}

func TestReviewFreshBoxedBindings(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"map", `for key, value in [1: 10, 2: 20] {
  defer log::Record(key * 10 + value)
}`},
		{"maybe match", `for i in [1, 2] {
  match Maybe::new(i * 20) {
    value => { defer log::Record(value) },
    _ => (),
  }
}`},
		{"result match", `for i in [1, 2] {
  let result: Int!Str = Result::ok(i * 20)
  match result {
    ok(value) => { defer log::Record(value) },
    err(_) => (),
  }
}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var values []int
			e := interp.NewEngine()
			if err := e.RegisterPackage("host/log", interp.Package{Funcs: map[string]any{"Record": func(n int) { values = append(values, n) }}}); err != nil {
				t.Fatal(err)
			}
			p := compileConcurrency(t, e, "use go:host/log\nfn run() {\n"+tc.body+"\n}")
			if _, err := p.Call0[struct{}](context.Background(), "run"); err != nil {
				t.Fatal(err)
			}
			if tc.name == "map" {
				slices.Sort(values)
			} else {
				slices.Reverse(values)
			}
			if !slices.Equal(values, []int{20, 40}) {
				t.Fatalf("got %v; want [20 40]", values)
			}
		})
	}
}

func TestReviewZeroChannels(t *testing.T) {
	p := compileConcurrency(t, interp.NewEngine(), `fn run() Int {
  let recv = List::new<Receiver<Int>>(1).at(0).expect("receiver")
  let send = List::new<Sender<Int>>(1).at(0).expect("sender")
  let both = List::new<Chan<Int>>(1).at(0).expect("channel")
  select {
    recv.recv() => 1,
    send.send(1) => 2,
    both.recv() => 3,
    _ => 42,
  }
}`)
	got, err := p.Call0[int](context.Background(), "run")
	if got != 42 || err != nil {
		t.Fatalf("got %d, %v; want 42", got, err)
	}
}
