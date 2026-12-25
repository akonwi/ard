package gotarget

import (
	"strings"
	"testing"

	"github.com/akonwi/ard/compiler/air"
)

// While conditions whose lowering emits setup statements (Maybe.or/expect and
// Result.or/expect) must evaluate the condition on every iteration and keep the
// default/message operands lazy (ADR 0079).
func TestGoTargetWhileConditionWithSetupStatements(t *testing.T) {
	got := runGoTargetSourceStdout(t, `use go:fmt

fn result_at(xs: [Int], i: Int) Int!Str {
  match xs.at(i) {
    some(value) => Result::ok(value),
    none => Result::err("out of range"),
  }
}

fn maybe_fallback() Int {
  fmt::Println("maybe fallback")
  0
}

fn result_fallback() Int {
  fmt::Println("result fallback")
  0
}

fn main() {
  let xs = [1, 2, 0]
  mut i = 0
  while xs.at(i).or(0) != 0 {
    i =+ 1
  }
  fmt::Println("maybe or: {i}")

  i = 0
  while xs.at(i).expect("missing") != 0 {
    i =+ 1
  }
  fmt::Println("maybe expect: {i}")

  mut j = 0
  while result_at(xs, j).or(0) != 0 {
    j =+ 1
  }
  fmt::Println("result or: {j}")

  mut k = 0
  while result_at(xs, k).expect("missing") != 0 {
    k =+ 1
  }
  fmt::Println("result expect: {k}")

  let short = [1, 2]
  mut n = 0
  while short.at(n).or(maybe_fallback()) != 0 {
    n =+ 1
  }
  fmt::Println("short maybe or: {n}")

  mut p = 0
  while result_at(short, p).or(result_fallback()) != 0 {
    p =+ 1
  }
  fmt::Println("short result or: {p}")
}
`)
	want := `maybe or: 2
maybe expect: 2
result or: 2
result expect: 2
maybe fallback
short maybe or: 2
result fallback
short result or: 2
`
	if got != want {
		t.Fatalf("stdout = %q, want %q", got, want)
	}
}

// A break inside a select arm in a while body still exits the loop when the
// condition needs setup statements and the loop must be labeled.
func TestGoTargetWhileConditionSetupPreservesBreakLabeling(t *testing.T) {
	got := runGoTargetSourceStdout(t, `use go:fmt

fn main() {
  let jobs = Chan::new<Int>(3)
  jobs.send(1)
  jobs.send(2)
  jobs.send(3)
  let items = [1, 2, 3]
  mut index = 0
  mut seen = 0
  while items.at(index).or(0) != 0 {
    select {
      let value = jobs.recv() => {
        if value.or(0) == 2 {
          break
        }
        seen =+ 1
      },
    }
    index =+ 1
  }
  fmt::Println(index, seen)
}
`)
	want := "1 1\n"
	if got != want {
		t.Fatalf("stdout = %q, want %q", got, want)
	}
}

// AIR currently lowers a map for-in subject into a preceding StmtLet and loads
// it in StmtForMap, so ordinary Ard source does not produce setup statements on
// the StmtForMap target. Exercise the backend contract directly by moving a
// setup-producing map expression (Maybe.or) onto the StmtForMap target.
func TestGoTargetMapForTargetWithSetupStatements(t *testing.T) {
	program := lowerParitySource(t, `fn main() Int {
  let base = ["a": 1, "b": 2]
  let maybe_map = Maybe::new(base)
  mut count = 0
  mut total = 0
  for key, value in maybe_map.or(["c": 3]) {
    count =+ 1
    total =+ value
  }
  count * 10 + total
}
`)
	if !moveMapForTargetIntoLoop(program) {
		t.Fatal("could not find a StmtForMap with a preceding map StmtLet to mutate")
	}
	got := strings.TrimSpace(runGoTargetParityJSON(t, program))
	want := "23"
	if got != want {
		t.Fatalf("result = %q, want %q", got, want)
	}
}

func moveMapForTargetIntoLoop(program *air.Program) bool {
	for fi := range program.Functions {
		fn := &program.Functions[fi]
		if fn.Name != "main" {
			continue
		}
		if moveMapForTargetInBlock(&fn.Body) {
			return true
		}
	}
	return false
}

func moveMapForTargetInBlock(block *air.Block) bool {
	for i := range block.Stmts {
		stmt := &block.Stmts[i]
		if stmt.Kind == air.StmtForMap {
			if i == 0 {
				continue
			}
			prev := block.Stmts[i-1]
			if prev.Kind != air.StmtLet || prev.Value == nil || prev.Value.Kind != air.ExprMaybeOr {
				continue
			}
			if stmt.Target == nil || stmt.Target.Kind != air.ExprLoadLocal || stmt.Target.LocalPayload() == nil || stmt.Target.LocalPayload().Local != prev.Local {
				continue
			}
			target := *prev.Value
			stmt.Target = &target
			block.Stmts = append(block.Stmts[:i-1], block.Stmts[i:]...)
			return true
		}
		if stmt.Kind == air.StmtWhile || stmt.Kind == air.StmtForMap || stmt.Kind == air.StmtDefer {
			if moveMapForTargetInBlock(&stmt.Body) {
				return true
			}
		}
	}
	return false
}
