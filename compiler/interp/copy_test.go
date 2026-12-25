package interp_test

import (
	"context"
	"testing"

	"github.com/akonwi/ard/compiler/interp"
)

func TestCopySharesNoStorage(t *testing.T) {
	const decls = `struct Point { x: Int, y: Int }
struct Path { points: [Point], tags: [Str: [Int]], first: [Int]? }
struct Tree { children: [Tree], weight: Int }
struct Bag { items: [Int] }
type Value = Int | Bag

fn twice(value: $T) [$T] {
  [value.copy(), value.copy()]
}

fn sum(xs: [Int]) Int {
  mut total = 0
  for x in xs {
    total =+ x
  }
  total
}
`
	tests := []struct {
		name string
		body string
		want int
	}{
		{
			name: "list",
			body: `mut a = [1, 2]
  let a_ref = &mut a
  let b = a_ref.copy()
  a_ref.set(0, 10)
  sum(a) * 100 + sum(b)`,
			want: 1203,
		},
		{
			name: "nested list",
			body: `mut inner = [1, 2]
  let inner_ref = &mut inner
  let rows = [inner, [3]]
  let copied = rows.copy()
  inner_ref.set(0, 10)
  sum(rows.at(0).expect("row")) * 100 + sum(copied.at(0).expect("row"))`,
			want: 1203,
		},
		{
			name: "map and its values",
			body: `mut inner = [1, 2]
  let inner_ref = &mut inner
  mut scores_map: [Str: [Int]] = [:]
  let scores = &mut scores_map
  scores.set("ada", inner)
  let copied = scores.copy()
  scores.set("bob", [3])
  inner_ref.set(0, 10)
  scores.size() * 1000 + copied.size() * 100 + sum(copied.get("ada").expect("ada"))`,
			want: 2103,
		},
		{
			name: "struct fields",
			body: `mut inner = [1, 2]
  let inner_ref = &mut inner
  mut tags_map: [Str: [Int]] = [:]
  let tags = &mut tags_map
  tags.set("t", inner)
  let path = Path{points: [Point{x: 1, y: 2}], tags: tags_map, first: Maybe::new(inner)}
  let copied = path.copy()
  inner_ref.set(0, 10)
  tags.set("u", [9])
  copied.tags.size() * 1000 + sum(copied.tags.get("t").expect("t")) * 100 + sum(copied.first.or([])) * 10 + copied.points.at(0).expect("point").y`,
			want: 1332,
		},
		{
			name: "struct that contains itself",
			body: `mut leaves = [Tree{children: [], weight: 2}]
  let leaves_ref = &mut leaves
  let tree = Tree{children: leaves, weight: 1}
  let copied = tree.copy()
  leaves_ref.set(0, Tree{children: [], weight: 50})
  tree.children.at(0).expect("child").weight * 100 + copied.children.at(0).expect("child").weight`,
			want: 5002,
		},
		{
			name: "tuple, result and union",
			body: `mut inner = [1, 2]
  let inner_ref = &mut inner
  let pair = (7, inner)
  let pair_copy = pair.copy()
  let ok: [Int]!Str = Result::ok(inner)
  let ok_copy = ok.copy()
  let value: Value = Bag{items: inner}
  let value_copy = value.copy()
  inner_ref.set(0, 10)
  let _, pair_list = pair_copy
  let from_union = match value_copy {
    Int(n) => n,
    Bag(bag) => sum(bag.items),
  }
  sum(pair_list) * 100 + sum(ok_copy.or([])) * 10 + from_union`,
			want: 333,
		},
		{
			name: "plain values",
			body: `let n = 7
  let p = Point{x: 1, y: 2}
  let none: [Int]? = Maybe::new()
  let copied = none.copy()
  match copied.is_none() {
    true => n.copy() * 10 + p.copy().y,
    false => 0,
  }`,
			want: 72,
		},
		{
			name: "value of a type parameter",
			body: `mut a = [1, 2]
  let a_ref = &mut a
  let copies = twice(a)
  a_ref.set(0, 10)
  sum(a) * 100 + sum(copies.at(1).expect("copy"))`,
			want: 1203,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, err := interp.NewEngine().Compile("copy.ard", decls+"\nfn run() Int {\n  "+tt.body+"\n}\n")
			if err != nil {
				t.Fatal(err)
			}
			got, err := p.Call0[int](context.Background(), "run")
			if err != nil {
				t.Fatal(err)
			}
			if got != tt.want {
				t.Fatalf("run() = %d, want %d", got, tt.want)
			}
		})
	}
}
