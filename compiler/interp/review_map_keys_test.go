package interp

import (
	"strings"
	"testing"
)

func TestInterpreterRejectsUnsupportedMapKeys(t *testing.T) {
	for _, tc := range []struct{ name, source, key string }{
		{"struct literal", `struct Key { id: Int }
fn run() Int {
  let entries = [Key{id: 1}: 10, Key{id: 2}: 20]
  entries.get(Key{id: 1}).expect("first")
}`, "Key"},
		{"struct in signature", `struct Key { id: Int }
fn lookup(entries: [Key: Int], key: Key) Int { entries.get(key).or(0) }`, "Key"},
		{"generic key instantiated with a struct", `struct Key { id: Int }
fn singleton(key: $K) [$K: Int] { [key: 1] }
fn run() Int { singleton(Key{id: 2}).size() }`, ""},
		{"generic key instantiated with an int", `fn singleton(key: $K) [$K: Int] { [key: 1] }
fn run() Int { singleton(2).size() }`, "K"},
		{"float", `fn run() Int { [0.0: 1].size() }`, "Float"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := CompileSource("map_keys.ard", tc.source, NewHostPackageResolver())
			if err == nil || !strings.Contains(err.Error(), "interpreter: unsupported map key type") || !strings.Contains(err.Error(), tc.key) {
				t.Fatalf("expected interpreter map key diagnostic for %q, got %v", tc.key, err)
			}
		})
	}
}

func TestInterpreterSupportsScalarMapKeys(t *testing.T) {
	program, err := CompileSource("map_keys.ard", `enum Key {
  First,
  Second,
}
fn pick(values: [Int: $V], key: Int) $V { values.get(key).expect("key") }
fn run() Int {
  let ints = [1: 10, 2: 20]
  let strings = ["first": 1, "second": 2]
  let bools = [true: 3, false: 4]
  let enums = [Key::First: 5, Key::Second: 6]
  pick(ints, 2) + strings.get("first").expect("str") + bools.get(false).expect("bool") + enums.get(Key::Second).expect("enum")
}`, NewHostPackageResolver())
	if err != nil {
		t.Fatal(err)
	}
	got, err := NewVM(program).CallByName("run")
	if got != IntVal(31) || err != nil {
		t.Fatalf("run = %v, %v; want 31", got, err)
	}
}
