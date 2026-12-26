package gotarget

import "testing"

// listShrinkProgram exercises the list methods that take items away and add
// many at once. It panics where one does not do what it should, so it can be
// run as it is on any target.
const listShrinkProgram = `
struct Holder {
  items: [Str],
}

fn check(what: Str, got: Int, want: Int) {
  if got != want {
    panic("{what}: got {got}, want {want}")
  }
}

fn total(items: [Int]) Int {
  mut sum = 0
  for item in items {
    sum = sum + item
  }
  sum
}

fn main() {
  let items: &mut [Int] = &mut []
  items.push(1)
  items.push(2)
  items.push(3)

  // pop takes the last item, and there is none in an empty list.
  check("popped", items.pop().or(-1), 3)
  check("size after pop", items.size(), 2)
  check("popped again", items.pop().or(-1), 2)
  check("popped last", items.pop().or(-1), 1)
  check("popped from nothing", items.pop().or(-1), -1)
  check("size when empty", items.size(), 0)

  // Truncated to nothing, the list is as good as new.
  items.push(7)
  items.push(8)
  items.truncate()
  check("size after truncate", items.size(), 0)
  check("first after truncate", items.at(0).or(-1), -1)
  items.push(9)
  check("pushed after truncate", items.at(0).or(-1), 9)
  items.truncate()

  // append adds all of another list, or the part of it that is asked for.
  let more = [10, 20, 30, 40]
  check("size from append", items.append(more), 4)
  check("total", total(items.*), 100)
  check("size from a part", items.append(more, 1, 3), 6)
  check("total with a part", total(items.*), 150)
  check("from a start", items.append(more, 2), 8)
  check("total from a start", total(items.*), 220)
  items.truncate()
  check("up to an end", items.append(more, 0, 1), 1)
  check("total up to an end", total(items.*), 10)

  // Bounds past either end are brought in, and a part that ends before it
  // starts is nothing.
  items.truncate()
  check("bounds brought in", items.append(more, -5, 99), 4)
  check("nothing", items.append(more, 3, 1), 4)
  check("nothing past the end", items.append(more, 9), 4)

  // A list can be added to itself.
  check("itself", items.append(items.*), 8)
  check("total of itself twice", total(items.*), 200)

  // The same on a list that a struct holds, of values that are not numbers.
  mut holder = Holder{items: ["a", "b"]}
  let held = &mut holder.items
  held.append(["c", "d", "e"], 1)
  check("held size", holder.items.size(), 4)
  if holder.items.at(3).or("") != "e" {
    panic("held: last is not e")
  }
  if held.pop().or("") != "e" {
    panic("held: popped is not e")
  }
  held.truncate()
  check("held size after truncate", holder.items.size(), 0)

  // reserve makes room and changes nothing that can be seen.
  items.truncate()
  items.push(5)
  items.reserve(1000)
  check("size after reserve", items.size(), 1)
  check("first after reserve", items.at(0).or(-1), 5)
  mut n = 0
  while n < 1000 {
    items.push(n)
    n = n + 1
  }
  check("size after filling", items.size(), 1001)
  check("last after filling", items.at(1000).or(-1), 999)
  items.reserve(0)
  items.reserve(-3)
  check("size after reserving nothing", items.size(), 1001)
  let roomy: [Str] = List::new(cap: 8)
  check("size with capacity", roomy.size(), 0)
  let filled = &mut List::new<Int>(cap: 2)
  filled.push(1)
  filled.push(2)
  filled.push(3)
  check("size past capacity", filled.size(), 3)

  // What was added is the other list's items and not the list itself.
  let source: &mut [Int] = &mut []
  source.push(1)
  items.truncate()
  items.append(source.*)
  source.push(2)
  check("apart from its source", items.size(), 1)
}
`

func TestListsShrinkAndAppend(t *testing.T) {
	program := lowerSource(t, listShrinkProgram)
	if err := RunProgram(program, []string{"ard", "run", "sample.ard"}); err != nil {
		t.Fatalf("RunProgram error = %v", err)
	}
}
