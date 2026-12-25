package ownership

import (
	"sort"
	"strings"
	"testing"

	"github.com/akonwi/ard/compiler/air"
)

func TestPlan(t *testing.T) {
	program := lowerForTest(t, `struct Bag {
  items: [Int],
}

fn take(own xs: [Int]) Int {
  xs.size()
}

fn work(own given: [Int], lent: [Int], n: Int) Bag {
  let made = [n]
  let copied = lent.copy()
  let pointer = &made
  let rows = [[1], [2]]
  mut total = pointer.size() + take(move copied)
  for row in rows {
    total =+ row.size()
  }
  total =+ match rows.at(0) {
    first => first.size(),
    _ => 0,
  }
  let keep = fn() Int { n }
  total =+ keep()
  Bag{items: given}
}
`)
	diagnostics, plan := CheckWithPlan(program, Options{})
	if len(diagnostics) != 0 {
		t.Fatalf("unexpected diagnostics: %v", moveLines(diagnostics))
	}
	var work *air.Function
	for i := range program.Functions {
		if program.Functions[i].Name == "work" {
			work = &program.Functions[i]
		}
	}
	facts := plan.Functions[work]
	if work == nil || facts == nil {
		t.Fatal("no plan for work")
	}
	names := func(locals []air.LocalID) string {
		out := make([]string, len(locals))
		for i, local := range locals {
			out[i] = work.Locals[local].Name
		}
		sort.Strings(out)
		return strings.Join(out, " ")
	}

	// A binding the function declares, or an `own` parameter, owns its value
	// when that value holds storage; a function value counts, because a
	// closure has an environment. A parameter that is not `own`, a pointer,
	// a number, a loop variable, and a name bound by a pattern over an
	// element do not.
	var owners []air.LocalID
	for local := range facts.Owners {
		owners = append(owners, local)
	}
	if got, want := names(owners), "copied given keep made rows"; got != want {
		t.Errorf("owners = %q, want %q", got, want)
	}

	// `copied` is given to take and `given` is stored in the result.
	var moved []air.LocalID
	for expr, locals := range facts.Moves {
		if expr.Kind != air.ExprLoadLocal {
			t.Errorf("unexpected moving expression kind %d", expr.Kind)
		}
		moved = append(moved, locals...)
	}
	if got, want := names(moved), "copied given"; got != want {
		t.Errorf("moved = %q, want %q", got, want)
	}
}

func TestPlanTemporaries(t *testing.T) {
	program := lowerForTest(t, `struct Bag {
  items: [Int],
}

fn make() [Int] {
  [1, 2]
}

fn sum(xs: [Int]) Int {
  xs.size()
}

fn take(own xs: [Int]) Int {
  xs.size()
}

fn work() Int {
  let kept = make()
  make()
  let n = sum(make()) + make().size() + take(make())
  let boxed = &mut Bag{items: make()}
  for x in make() {
    sum([x])
  }
  let wrapped: [Int]? = Maybe::new(make())
  n + kept.size() + boxed.items.size() + wrapped.or([]).size()
}
`)
	diagnostics, plan := CheckWithPlan(program, Options{})
	if len(diagnostics) != 0 {
		t.Fatalf("unexpected diagnostics: %v", moveLines(diagnostics))
	}
	var work *air.Function
	for i := range program.Functions {
		if program.Functions[i].Name == "work" {
			work = &program.Functions[i]
		}
	}
	facts := plan.Functions[work]
	if work == nil || facts == nil {
		t.Fatal("no plan for work")
	}

	// A temporary is a new value nothing takes: a discarded result, an
	// argument to a parameter that is not `own`, the subject of a method, a
	// list built in an argument, and the fallback of an `or` whose result is
	// only read. A value that is bound, given to an `own` parameter, put in a
	// cell or a wrapper that is bound, or walked by a loop has an owner and
	// is not one.
	kinds := map[air.ExprKind]int{}
	for expr := range facts.Temporaries {
		kinds[expr.Kind]++
	}
	if kinds[air.ExprCall] != 3 || kinds[air.ExprMakeList] != 2 || len(facts.Temporaries) != 5 {
		t.Errorf("temporaries by kind = %v, want 3 calls and 2 lists", kinds)
	}

	// The list the loop walks is held by a binding the compiler made, which
	// owns it.
	owners := 0
	for local := range facts.Owners {
		if !isSourceBinding(work, local) {
			owners++
		}
	}
	if owners != 1 {
		t.Errorf("found %d compiler-made owners, want 1", owners)
	}
}
