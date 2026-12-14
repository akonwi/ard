package interp

import "testing"

func TestLiteralSnapshotsEarlierOperands(t *testing.T) {
	program, err := CompileSource("literals.ard", `struct Box { count: Int }
struct Pair { first: Box, second: Box }
fn change(box: &mut Box) Box {
  box.count = 99
  box.*
}
fn tuple() Int {
  mut box = Box{count: 7}
  let pair = (box, change(&mut box))
  let a, b = pair
  a.count * 100 + b.count
}
fn list() Int {
  mut box = Box{count: 7}
  let pair = [box, change(&mut box)]
  pair.at(0).expect("first").count * 100 + pair.at(1).expect("second").count
}
fn record() Int {
  mut box = Box{count: 7}
  let pair = Pair{first: box, second: change(&mut box)}
  pair.first.count * 100 + pair.second.count
}
fn dictionary() Int {
  mut box = Box{count: 7}
  let pair = [1: box, 2: change(&mut box)]
  pair.get(1).expect("first").count * 100 + pair.get(2).expect("second").count
}
fn references() Int {
  mut box = Box{count: 7}
  let pair = (&mut box, change(&mut box))
  let a, b = pair
  a.count * 100 + b.count
}`, NewHostPackageResolver())
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		want int64
	}{{"tuple", 799}, {"list", 799}, {"record", 799}, {"dictionary", 799}, {"references", 9999}} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := NewVM(program).CallByName(tc.name)
			if err != nil || got != IntVal(tc.want) {
				t.Fatalf("got %v, %v; want %d", got, err, tc.want)
			}
		})
	}
}
