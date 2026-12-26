package gotarget

import "testing"

// forOwnProgram walks lists and maps with loops that take their items. It
// panics where a result is wrong, so it can be run as it is on any target.
const forOwnProgram = `
struct Node {
  name: Str,
  children: [Node],
  marks: [Str: Int],
}

struct Queue {
  waiting: [Str],
}

impl Queue {
  fn mut drain() Int {
    mut size = 0
    for own name in self.waiting {
      size = size + name.size()
    }
    size
  }
}

fn leaf(name: Str) Node {
  Node{name: name, children: [], marks: [:]}
}

fn renamed(own node: Node, prefix: Str) Node {
  mut changed = node
  changed.name = "{prefix}{changed.name}"
  let children: &mut [Node] = &mut []
  for own child in changed.children {
    children.push(renamed(move child, prefix))
  }
  changed.children = children.*
  changed
}

fn names(node: Node) Str {
  mut out = node.name
  for child in node.children {
    out = "{out} {names(child)}"
  }
  out
}

fn emptied(items: &mut [Str]) Int {
  mut size = 0
  for own item in items {
    size = size + item.size()
  }
  size
}

fn check(what: Str, got: Str, want: Str) {
  if got != want {
    panic("{what}: got {got}, want {want}")
  }
}

fn main() {
  let tree = Node{name: "a", children: [Node{name: "b", children: [leaf("c")], marks: [:]}, leaf("d")], marks: [:]}
  check("a tree made over", names(renamed(move tree, "x")), "xa xb xc xd")

  mut joined = ""
  for own word, i in ["one", "two", "three"] {
    joined = "{joined}{i}{word}"
  }
  check("items with their places", joined, "0one1two2three")

  mut seen = ""
  for own word in ["one", "two", "three"] {
    if word == "three" {
      break
    }
    seen = "{seen}{word}"
  }
  check("a loop left early", seen, "onetwo")

  let node = &mut leaf("n")
  node.marks.set("red", 2)
  node.marks.set("blue", 3)
  mut total = 0
  for own mark, count in node.marks {
    total = total + count + mark.size()
  }
  check("the entries of a map", "{total}", "12")
  check("a map is left empty", "{node.marks.size()}", "0")
  node.marks.set("green", 1)
  check("and can be filled again", "{node.marks.size()}", "1")

  node.children.push(leaf("m"))
  for own child in node.children {
    check("a child", child.name, "m")
  }
  check("a field is left empty", "{node.children.size()}", "0")

  let queue = &mut Queue{waiting: ["ab", "cde"]}
  check("a method that takes what it holds", "{queue.drain()}", "5")
  check("and holds nothing after", "{queue.waiting.size()}", "0")

  let words: &mut [Str] = &mut ["four", "five"]
  check("a list behind a reference", "{emptied(words)}", "8")
  check("is left empty", "{words.size()}", "0")
}
`

func TestLoopsThatTakeItems(t *testing.T) {
	program := lowerSource(t, forOwnProgram)
	if err := RunProgram(program, []string{"ard", "run", "sample.ard"}); err != nil {
		t.Fatalf("RunProgram error = %v", err)
	}
}
