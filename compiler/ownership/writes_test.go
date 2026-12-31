package ownership

import (
	"sort"
	"strings"
	"testing"

	"github.com/akonwi/ard/compiler/air"
)

// The fields a function may write through a pointer parameter: never fewer
// than it writes, and never more than a brute-force answer, which counts a
// field as written when any statement that mentions it through the
// pointer writes or calls anything, and every field when the pointer is
// used other than to reach a field.
func TestWriteSummaries(t *testing.T) {
	const src = `
struct Inner {
  items: [Str],
}

struct Store {
  items: [Str],
  rows: [[Str]],
  grid: [[[Str]]],
  inner: Inner,
  boxes: [Inner],
  byname: [Str: [Str]],
  opt: [Str]?,
  hits: Int,
}

fn fill(xs: &mut [Str], i: Int) {
  xs[0] = "f {i}"
}

fn set_elem(s: &mut Store) {
  s.rows[0][0] = "x"
}

fn push_elem(s: &mut Store) {
  s.rows[0].push("x")
}

fn sort_grid(s: &mut Store) {
  s.grid[0][0].sort(fn(a: Str, b: Str) Bool { a < b })
}

fn push_inner(s: &mut Store) {
  s.inner.items.push("x")
}

fn set_box(s: &mut Store) {
  s.boxes[0].items = ["x"]
}

fn lend(s: &mut Store) {
  fill(&mut s.items, 1)
}

fn lend_elem(s: &mut Store) {
  fill(&mut s.rows[0], 1)
}

fn through_slice(s: &mut Store) {
  let v = &mut s.items.slice(start: 0).expect("b")
  v.set(0, "x")
}

fn map_set(s: &mut Store) {
  s.byname.set("k", ["x"])
}

fn take_opt(s: &mut Store) {
  s.opt = Maybe::new(["x"])
}

fn read_payload(s: &mut Store) Int {
  match s.opt {
    xs => xs.size(),
    _ => s.opt.expect("o").size(),
  }
}

fn count(s: &mut Store) {
  s.hits =+ 1
}

fn reads(s: &mut Store) Int {
  let x = s.rows[0][0]
  let line = "{x} {s.inner.items.size()} {s.boxes[0].items[0]}"
  line.size()
}

fn once_down(s: &mut Store) {
  push_elem(s)
}

fn twice_down(s: &mut Store) {
  once_down(s)
  count(s)
}

fn rec(s: &mut Store, i: Int) {
  if i > 0 {
    rec(s, i - 1)
  } else {
    push_inner(s)
  }
}

fn ping(s: &mut Store, i: Int) {
  if i > 0 {
    pong(s, i - 1)
  } else {
    set_box(s)
  }
}

fn pong(s: &mut Store, i: Int) {
  ping(s, i)
}

fn copies(s: &mut Store) {
  let me = s
  me.hits =+ 1
}

fn whole(s: &mut Store) {
  s.* = Store{items: [], rows: [], grid: [], inner: Inner{items: []}, boxes: [], byname: [:], opt: Maybe::new(), hits: 0}
}

fn main() {}
`
	want := map[string]string{
		"set_elem":      "rows",
		"push_elem":     "rows",
		"sort_grid":     "grid",
		"push_inner":    "inner",
		"set_box":       "boxes",
		"lend":          "items",
		"lend_elem":     "rows",
		"through_slice": "items",
		"map_set":       "byname",
		"take_opt":      "opt",
		"read_payload":  "",
		"count":         "hits",
		"reads":         "",
		"once_down":     "rows",
		"twice_down":    "rows hits",
		"rec":           "inner",
		"ping":          "boxes",
		"pong":          "boxes",
		"copies":        "*",
		"whole":         "*",
	}
	program := lowerForTest(t, src)
	a := newAnalysis(program, Options{}, nil)
	a.summarizeWrites()
	var fields []string
	for i := range program.Functions {
		if fn := &program.Functions[i]; fn.Name == "count" {
			info := a.types.info(a.types.info(fn.Signature.Params[0].Type).Elem)
			for _, f := range info.Fields {
				fields = append(fields, f.Name)
			}
		}
	}
	render := func(w *fieldWrites) string {
		if w.none() {
			return ""
		}
		if w.all {
			return "*"
		}
		var names []string
		for f := range w.fields {
			names = append(names, fields[f])
		}
		sort.Strings(names)
		return strings.Join(names, " ")
	}
	parse := func(s string) *fieldWrites {
		w := &fieldWrites{fields: map[int]bool{}}
		for _, name := range strings.Fields(s) {
			if name == "*" {
				w.all = true
				continue
			}
			for i, f := range fields {
				if f == name {
					w.fields[i] = true
				}
			}
		}
		return w
	}
	covers := func(big, small *fieldWrites) bool {
		if big.all || small.none() {
			return true
		}
		if small.all {
			return false
		}
		for f := range small.fields {
			if !big.fields[f] {
				return false
			}
		}
		return true
	}
	seen := 0
	for i := range program.Functions {
		fn := &program.Functions[i]
		expected, ok := want[fn.Name]
		if !ok {
			continue
		}
		seen++
		got := a.paramWrites[air.FunctionID(i)][0]
		brute := bruteWrites(a, fn, 0)
		if !covers(got, parse(expected)) {
			t.Errorf("%s writes %q, want at least %q", fn.Name, render(got), expected)
		}
		if !covers(brute, got) {
			t.Errorf("%s writes %q, more than the brute-force %q", fn.Name, render(got), render(brute))
		}
		if render(got) != render(parse(expected)) {
			t.Errorf("%s writes %q, want exactly %q", fn.Name, render(got), expected)
		}
	}
	if seen != len(want) {
		t.Fatalf("found %d of %d functions", seen, len(want))
	}
}

// bruteWrites over-approximates what fn writes through parameter p: every
// field when p is used other than to reach a field, and otherwise each
// field reached in a statement that writes or calls anything.
func bruteWrites(a *analysis, fn *air.Function, p air.LocalID) *fieldWrites {
	w := &fieldWrites{fields: map[int]bool{}}
	writesAnything := func(e *air.Expr) bool {
		found := false
		eachExprIn(e, func(x *air.Expr) {
			switch {
			case changesInPlace(x.Kind), x.Kind == air.ExprCall, x.Kind == air.ExprCallClosure,
				x.Kind == air.ExprCallTrait, x.Kind == air.ExprMakeClosure:
				found = true
			case x.Kind == air.ExprMutRef:
				payload, _ := x.Payload.(*air.ReferenceExprPayload)
				found = found || payload == nil || !payload.ReadOnly
			}
		})
		return found
	}
	var block func(b *air.Block)
	scan := func(e *air.Expr, writing bool) {
		if e == nil {
			return
		}
		writing = writing || writesAnything(e)
		parentOf := map[*air.Expr]*air.Expr{}
		eachExprIn(e, func(x *air.Expr) {
			eachChild(x, func(c *air.Expr) { parentOf[c] = x }, func(*air.Block) {})
			if payload, _ := x.Payload.(*air.CallExprPayload); x.Kind == air.ExprMakeClosure && payload != nil {
				for _, c := range payload.CaptureLocals {
					if c == p {
						w.all = true
					}
				}
			}
		})
		eachExprIn(e, func(x *air.Expr) {
			if !isLocal(x, p) {
				return
			}
			up := parentOf[x]
			for up != nil && up.Kind == air.ExprDeref {
				up = parentOf[up]
			}
			if up == nil || up.Kind != air.ExprGetField && up.Kind != air.ExprTupleElem {
				if up != nil && up.Kind == air.ExprCall {
					// Given to a known function: what it may write.
					payload, _ := up.Payload.(*air.CallExprPayload)
					for j := range up.Args {
						if &up.Args[j] == x {
							w.add(a.paramWrites[payload.Function][j])
						}
					}
					return
				}
				w.all = true
				return
			}
			if writing {
				payload, _ := up.Payload.(*air.FieldExprPayload)
				w.fields[payload.Field] = true
			}
		})
	}
	block = func(b *air.Block) {
		for i := range b.Stmts {
			st := &b.Stmts[i]
			writing := st.Kind == air.StmtSetField || st.Kind == air.StmtSetPointee || st.Take ||
				st.Kind == air.StmtSetForeignField || st.Kind == air.StmtSetForeignValue
			if st.Kind == air.StmtAssign && st.Local == p {
				w.all = true
			}
			for _, e := range []*air.Expr{st.Value, st.Expr, st.Target, st.Condition} {
				scan(e, writing)
			}
			block(&st.Body)
		}
		scan(b.Result, false)
	}
	block(&fn.Body)
	return w
}
