package ownership

import (
	"fmt"
	"sort"
	"strings"
	"testing"

	"github.com/akonwi/ard/compiler/air"
	"github.com/akonwi/ard/compiler/checker"
	"github.com/akonwi/ard/compiler/native"
	"github.com/akonwi/ard/compiler/parse"
)

func lowerForTest(t *testing.T, src string) *air.Program {
	t.Helper()
	res := parse.Parse([]byte(src), "main.ard")
	if len(res.Errors) > 0 {
		t.Fatalf("parse: %v", res.Errors[0])
	}
	c := checker.New("main.ard", res.Program, nil, checker.CheckOptions{GoResolver: native.NewHostResolver(), SingleOwnerValues: true})
	c.Check()
	if c.HasErrors() {
		t.Fatalf("check: %v", c.Diagnostics()[0])
	}
	program, err := air.Lower(c.Module())
	if err != nil {
		t.Fatalf("lower: %v", err)
	}
	return program
}

// findings renders a report as sorted "rule function: detail" lines.
func findings(report *Report) []string {
	lines := make([]string, 0, len(report.Findings))
	for _, f := range report.Findings {
		line := fmt.Sprintf("%s %s: %s", f.Rule, f.Function, f.Detail)
		if f.Assumed {
			line += " [assumed]"
		}
		lines = append(lines, line)
	}
	sort.Strings(lines)
	return lines
}

const nodeDecl = `
struct Node {
  id: Int,
  tags: [Str],
}
`

func TestAnalyze(t *testing.T) {
	tests := []struct {
		name string
		src  string
		want []string
	}{
		{
			name: "pointer parameter is a borrow",
			src: nodeDecl + `
fn rename(node: &mut Node, id: Int) {
  node.id = id
}
fn main() {
  mut node = Node{id: 1, tags: []}
  rename(&mut node, 2)
}`,
		},
		{
			name: "pointer stored in a field",
			src: `
struct Tree {
  parent: (&mut Tree)?,
  children: [&mut Tree],
  depth: Int,
}
fn main() {}`,
			want: []string{
				"stored-borrow : field Tree.children: [&mut Tree]",
				"stored-borrow : field Tree.parent: (&mut Tree)?",
			},
		},
		{
			name: "pointer stored in a union",
			src: nodeDecl + `
type Target = &mut Node | Int
fn main() {}`,
			want: []string{"stored-borrow : union Target member &mut Node"},
		},
		{
			name: "collection of pointers in a signature and a local",
			src: nodeDecl + `
fn pick(nodes: [&mut Node]) [&mut Node] {
  let kept = nodes
  kept
}
fn main() {}`,
			want: []string{
				"collection-borrow pick: kept: [&mut Node]",
				"collection-borrow pick: nodes: [&mut Node]",
				"collection-borrow pick: result: [&mut Node]",
				"param-consumed pick: nodes: [&mut Node]",
			},
		},
		{
			name: "returning a fresh value through a pointer",
			src: nodeDecl + `
fn make() &mut Node {
  &mut Node{id: 1, tags: []}
}
fn make_bound() &mut Node {
  let node = &mut Node{id: 1, tags: []}
  node.id = 2
  node
}
fn main() {}`,
			want: []string{
				"return-fresh make: returns &mut Node to a value it creates",
				"return-fresh make_bound: returns &mut Node to a value it creates",
			},
		},
		{
			name: "returning the address of a local",
			src: nodeDecl + `
fn leak() &mut Node {
  mut node = Node{id: 1, tags: []}
  &mut node
}
fn main() {}`,
			want: []string{"return-local leak: returns the address of a local binding"},
		},
		{
			name: "returning a pointer derived from a parameter",
			src: nodeDecl + `
struct Holder {
  node: Node,
}
fn inner(holder: &mut Holder) &mut Node {
  &mut holder.node
}
fn same(node: &mut Node) &mut Node {
  node
}
fn main() {}`,
		},
		{
			name: "stored closure captures a pointer",
			src: nodeDecl + `
struct Registry {
  handlers: [fn()],
}
impl Registry {
  fn mut add(handler: fn()) {
    self.handlers.push(handler)
  }
}
fn main() {
  let node = &mut Node{id: 1, tags: []}
  let registry = &mut Registry{handlers: []}
  registry.add(fn() {
    node.id = 2
  })
}`,
			want: []string{"closure-borrow main: closure captures node: &mut Node"},
		},
		{
			name: "closure passed down and only called stays in the call",
			src: nodeDecl + `
fn each(visit: fn(Int)) {
  visit(1)
}
fn main() {
  let node = &mut Node{id: 1, tags: []}
  each(fn(n: Int) {
    node.id = n
  })
}`,
		},
		{
			name: "closure bound to a local before it is stored",
			src: nodeDecl + `
struct Slot {
  run: fn(),
}
fn main() {
  let node = &mut Node{id: 1, tags: []}
  let run = fn() {
    node.id = 2
  }
  let slot = Slot{run: run}
  slot.run()
}`,
			want: []string{"closure-borrow main: closure captures node: &mut Node"},
		},
		{
			name: "closure handed to a function value is assumed to outlive the call",
			src: nodeDecl + `
fn later(schedule: fn(fn())) {
  let node = &mut Node{id: 1, tags: []}
  schedule(fn() {
    node.id = 2
  })
}
fn main() {}`,
			want: []string{"closure-borrow later: closure captures node: &mut Node [assumed]"},
		},
		{
			name: "returned closure captures a pointer",
			src: nodeDecl + `
fn bump(node: &mut Node) fn() {
  fn() {
    node.id = node.id + 1
  }
}
fn main() {}`,
			want: []string{"closure-borrow bump: closure captures node: &mut Node"},
		},
		{
			name: "stored closure shares a mut binding its creator still uses",
			src: `
struct Slot {
  run: fn(),
}
fn main() {
  mut count = 0
  let slot = Slot{run: fn() {
    count = count + 1
  }}
  count = count + 1
  slot.run()
}`,
			want: []string{"closure-shared-slot main: closure shares `mut` binding count"},
		},
		{
			name: "stored closure takes a mut binding its creator is done with",
			src: `
struct Slot {
  run: fn(),
}
fn main() {
  mut count = 0
  let slot = Slot{run: fn() {
    count = count + 1
  }}
  slot.run()
}`,
		},
		{
			name: "fiber captures a pointer and a mut binding",
			src: "use ard/async\n" + nodeDecl + `
fn main() {
  let node = &mut Node{id: 1, tags: []}
  mut count = 0
  async::start(fn() {
    node.id = 2
    count = count + 1
  })
}`,
			want: []string{
				"fiber-borrow main: fiber captures node: &mut Node",
				"fiber-slot main: fiber captures `mut` binding count",
			},
		},
		{
			name: "pointer converted to Any",
			src: nodeDecl + `
struct Handle {
  state: Any,
}
fn main() {
  let node = &mut Node{id: 1, tags: []}
  let handle = Handle{state: node}
  let _ = handle
}`,
			want: []string{"any-borrow main: &mut Node converted to Any"},
		},
		{
			name: "list read out of a pointer and out of a field",
			src: nodeDecl + `
fn through(node: &mut Node) Node {
  node.*
}
fn field(node: &mut Node) [Str] {
  node.tags
}
fn main() {}`,
			want: []string{
				"copy-deref through: node.*: Node",
				"copy-field field: node.tags: [Str]",
			},
		},
		{
			name: "list builder read back is a move",
			src: `
fn build() [Int] {
  let items = &mut [1]
  items.push(2)
  items.*
}
fn main() {}`,
		},
		{
			name: "loop reads a list field in place",
			src: nodeDecl + `
fn count(node: &mut Node) Int {
  mut total = 0
  for tag in node.tags {
    total = total + tag.size()
  }
  total
}
fn main() {}`,
		},
		{
			name: "by-value parameter stored by the callee",
			src: nodeDecl + `
fn keep(tags: [Str]) Node {
  Node{id: 1, tags: tags}
}
fn size(tags: [Str]) Int {
  tags.size()
}
fn main() {}`,
			want: []string{"param-consumed keep: tags: [Str]"},
		},
		{
			name: "function value read out of a field where it is taken",
			src: `
struct Slot {
  run: fn(),
}
fn copy(slot: &mut Slot) Slot {
  Slot{run: slot.run}
}
fn call(slot: &mut Slot) {
  slot.run()
}
fn main() {}`,
			want: []string{"closure-copy copy: function value read from slot.run"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := findings(Analyze(lowerForTest(t, tt.src), Options{}))
			if strings.Join(got, "\n") != strings.Join(tt.want, "\n") {
				t.Errorf("findings:\n  %s\nwant:\n  %s", strings.Join(got, "\n  "), strings.Join(tt.want, "\n  "))
			}
		})
	}
}

func TestCollectorCountsSharedDeclarationsOnce(t *testing.T) {
	src := nodeDecl + `
fn make() &mut Node {
  &mut Node{id: 1, tags: []}
}
fn main() {}`
	collector := NewCollector(Options{})
	collector.Add(lowerForTest(t, src), Project{Name: "demo"})
	collector.Add(lowerForTest(t, src), Project{Name: "demo"})
	report := collector.Report()
	if got := report.Count(RuleReturnFresh); got != 1 {
		t.Errorf("return-fresh findings = %d, want 1", got)
	}
	if got := report.Stats.Functions; got != 2 {
		t.Errorf("functions analyzed = %d, want 2", got)
	}
	if got := report.Findings[0].Module; got != "demo/main" {
		t.Errorf("module = %q, want %q", got, "demo/main")
	}
}
