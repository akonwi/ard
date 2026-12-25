package air

import "testing"

func TestLowerMarksOwnParameters(t *testing.T) {
	program := lowerSource(t, `struct Bag {
  items: [Int],
}

impl Bag {
  fn mut keep(own xs: [Int], n: Int) {
    self.items = xs
  }
}

fn keep(n: Int, own xs: [Int]) Int {
  xs.size() + n
}

fn main() {
  let hold = fn(own xs: [Int]) Int { xs.size() }
  hold([1])
}
`)
	want := map[string]map[string]bool{
		"keep":     {"n": false, "xs": true},
		"Bag.keep": {"self": false, "xs": true, "n": false},
	}
	seen := map[string]bool{}
	closures := 0
	for i := range program.Functions {
		fn := &program.Functions[i]
		if len(fn.Captures) == 0 && fn.Name != "keep" && fn.Name != "Bag.keep" && fn.Name != "main" {
			// The anonymous function in main.
			closures++
			if params := fn.Signature.Params; len(params) != 1 || !params[0].Own {
				t.Errorf("%s parameters = %+v, want one own parameter", fn.Name, params)
			}
			continue
		}
		params, ok := want[fn.Name]
		if !ok {
			continue
		}
		seen[fn.Name] = true
		for _, param := range fn.Signature.Params {
			own, known := params[param.Name]
			if !known {
				t.Errorf("%s has unexpected parameter %q", fn.Name, param.Name)
			} else if param.Own != own {
				t.Errorf("%s parameter %s: Own = %v, want %v", fn.Name, param.Name, param.Own, own)
			}
		}
	}
	for name := range want {
		if !seen[name] {
			t.Errorf("function %s was not lowered", name)
		}
	}
	if closures != 1 {
		t.Errorf("found %d anonymous functions, want 1", closures)
	}
}

// AIR gives `&T` and `&mut T` one type, so a parameter records which it was
// declared as.
func TestLowerMarksReadOnlyPointerParameters(t *testing.T) {
	program := lowerSource(t, `struct Bag {
  items: [Int],
}

impl Bag {
  fn mut merge(from: &Bag, into: &mut [Int]) {
    self.items.push(from.items.size() + into.size())
  }
}

fn measure(xs: &[Int], ys: &mut [Int], n: Int) Int {
  xs.size() + ys.size() + n
}

fn main() {
  let count = fn(xs: &[Int]) Int { xs.size() }
  count(&[1])
}
`)
	want := map[string]map[string]bool{
		"measure":   {"xs": true, "ys": false, "n": false},
		"Bag.merge": {"self": false, "from": true, "into": false},
	}
	seen := map[string]bool{}
	closures := 0
	for i := range program.Functions {
		fn := &program.Functions[i]
		if len(fn.Captures) == 0 && fn.Name != "measure" && fn.Name != "Bag.merge" && fn.Name != "main" {
			// The anonymous function in main.
			closures++
			if params := fn.Signature.Params; len(params) != 1 || !params[0].ReadOnly {
				t.Errorf("%s parameters = %+v, want one read-only parameter", fn.Name, params)
			}
			continue
		}
		params, ok := want[fn.Name]
		if !ok {
			continue
		}
		seen[fn.Name] = true
		for _, param := range fn.Signature.Params {
			readOnly, known := params[param.Name]
			if !known {
				t.Errorf("%s has unexpected parameter %q", fn.Name, param.Name)
			} else if param.ReadOnly != readOnly {
				t.Errorf("%s parameter %q read-only = %v, want %v", fn.Name, param.Name, param.ReadOnly, readOnly)
			}
		}
	}
	for name := range want {
		if !seen[name] {
			t.Errorf("function %s not found", name)
		}
	}
	if closures != 1 {
		t.Errorf("found %d anonymous functions, want 1", closures)
	}
}
