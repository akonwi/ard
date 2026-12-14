package interp

import "testing"

func TestCallSnapshotsEarlierValueArguments(t *testing.T) {
	prog, err := CompileSource("args.ard", `struct Box { count: Int }
fn change(box: &mut Box) Int {
  box.count = 99
  0
}
fn sum(box: Box, extra: Int) Int { box.count + extra }
fn direct() Int {
  mut box = Box{count: 7}
  sum(box, change(&mut box))
}
fn closure() Int {
  let add = fn(box: Box, extra: Int) Int { box.count + extra }
  mut box = Box{count: 7}
  add(box, change(&mut box))
}`, NewHostPackageResolver())
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"direct", "closure"} {
		t.Run(name, func(t *testing.T) {
			got, err := NewVM(prog).CallByName(name)
			if err != nil || got.Num != 7 {
				t.Fatalf("got %v, %v; want 7", got, err)
			}
		})
	}
}

func TestBreakDiscardsOnlyLoopOperands(t *testing.T) {
	prog, err := CompileSource("break.ard", `fn consume(a: Int, b: Void) {}
fn sum(a: Int, b: Int) Int { a + b }
fn run() Int {
  let ch = Chan::new<Int>()
  mut i = 0
  while i < 5000 {
    while true {
      let _ = consume(1, select {
        ch.recv() => (),
        _ => { break }
      })
    }
    i = i + 1
  }
  sum(10, select {
    ch.recv() => 0,
    _ => {
      while true {
        let _ = consume(1, select {
          ch.recv() => (),
          _ => { break }
        })
      }
      32
    }
  })
}`, NewHostPackageResolver())
	if err != nil {
		t.Fatal(err)
	}
	vm := NewVM(prog)
	before := len(vm.stack)
	got, err := vm.CallByName("run")
	if err != nil || got.Num != 42 {
		t.Errorf("got %v, %v; want 42", got, err)
	}
	if len(vm.stack) != before {
		t.Errorf("stack grew from %d to %d slots", before, len(vm.stack))
	}
}
