package gotarget

import (
	"strings"
	"testing"
)

const unboxLocalsProgram = `use go:fmt
use go:strconv

struct Item {
  name: Str,
  value: Int,
}

fn find_item(items: [Item], name: Str) Item? {
  let found = &mut Maybe::new<Item>()
  for item in items {
    if item.name == name {
      found.* = Maybe::new(item)
    }
  }
  found.*
}

fn maybe_local_or(items: [Item], name: Str) Int {
  let found = find_item(items, name)
  if found.is_some() {
    found.expect("present").value
  } else {
    -1
  }
}

fn maybe_local_match(items: [Item], name: Str) Int {
  let found = find_item(items, name)
  match found {
    item => item.value * 2,
    _ => -1,
  }
}

fn maybe_local_copy_return(items: [Item], name: Str) Item? {
  let a = find_item(items, name)
  let b = a
  b
}

fn parse_num_local(s: Str) Int {
  let res = strconv::Atoi(s)
  match res {
    ok(n) => n + 1,
    err(_) => -1,
  }
}

fn parse_num_local_try(s: Str) Int!Error {
  let res = strconv::Atoi(s)
  let n = try res
  Result::ok(n * 3)
}

fn make_res_str(ok_flag: Bool) Int!Str {
  match ok_flag {
    true => Result::ok(42),
    false => Result::err("bad"),
  }
}

fn make_res_void(ok_flag: Bool) Void!Str {
  match ok_flag {
    true => Result::ok(()),
    false => Result::err("bad"),
  }
}

fn result_str_local(ok_flag: Bool) Str {
  let res = make_res_str(ok_flag)
  match res {
    ok(n) => n.to_str(),
    err(e) => e,
  }
}

fn result_void_local(ok_flag: Bool) Bool {
  let res = make_res_void(ok_flag)
  res.is_ok()
}

// Escaping cases must continue to work cleanly.
fn accept_maybe(x: Int?) Int {
  x.or(-1)
}

fn escaped_to_call(items: [Item], name: Str) Int {
  let found = find_item(items, name)
  let wrapped: Item? = found
  wrapped.or(Item { name: "", value: -5 }).value
}

fn escaped_via_copy_to_call(n: Int) Int {
  let a = Maybe::new(n)
  let b = a
  accept_maybe(b)
}

fn escaped_via_closure(n: Int) Int {
  let a = Maybe::new(n)
  let f = fn() Int {
    a.or(-1)
  }
  f()
}

fn escaped_via_eq(a: Int?, b: Int?) Bool {
  let x = a
  let y = b
  x == y
}

fn list_at_local(items: [Item], idx: Int) Int {
  let found = items.at(idx)
  found.or(Item { name: "", value: -7 }).value
}

fn main() {
  let items = [Item { name: "a", value: 10 }, Item { name: "b", value: 20 }]
  fmt::Println(find_item(items, "b").or(Item { name: "", value: -1 }).value, find_item(items, "z").is_none())
  fmt::Println(maybe_local_or(items, "a"), maybe_local_or(items, "z"))
  fmt::Println(maybe_local_match(items, "b"), maybe_local_match(items, "z"))
  fmt::Println(maybe_local_copy_return(items, "a").or(Item { name: "", value: -1 }).value, maybe_local_copy_return(items, "z").is_none())
  fmt::Println(list_at_local(items, 1), list_at_local(items, 99))
  fmt::Println(parse_num_local("9"), parse_num_local("xx"))
  fmt::Println(parse_num_local_try("4").or(-1), parse_num_local_try("xx").is_err())
  fmt::Println(result_str_local(true), result_str_local(false))
  fmt::Println(result_void_local(true), result_void_local(false))
  fmt::Println(escaped_to_call(items, "a"), escaped_to_call(items, "z"))
  fmt::Println(escaped_via_copy_to_call(7), escaped_via_closure(8))
  fmt::Println(escaped_via_eq(Maybe::new(1), Maybe::new(1)), escaped_via_eq(Maybe::new(1), Maybe::new<Int>()))
}
`

func TestGoTargetUnboxLocalsBehavior(t *testing.T) {
	got := runGoTargetSourceStdout(t, unboxLocalsProgram)
	want := `20 true
10 -1
40 -1
10 true
20 -7
10 -1
12 true
42 bad
true false
10 -5
7 8
true false
`
	if got != want {
		t.Fatalf("output mismatch\ngot:\n%s\nwant:\n%s", got, want)
	}
}

func TestGoTargetUnboxLocalsAvoidsWrappers(t *testing.T) {
	source := generatedReadBeforeCallSource(t, unboxLocalsProgram)
	functions := []string{
		"FindItem",
		"MaybeLocalOr",
		"MaybeLocalMatch",
		"MaybeLocalCopyReturn",
		"ListAtLocal",
		"ParseNumLocal",
		"ParseNumLocalTry",
		"ResultStrLocal",
		"ResultVoidLocal",
	}
	for _, fn := range functions {
		body := generatedFunctionBody(t, source, fn)
		for _, forbidden := range []string{"ard.Maybe", "ard.Some", "ard.None", "ard.Result"} {
			if strings.Contains(body, forbidden) {
				t.Errorf("%s still emits %s:\n%s", fn, forbidden, body)
			}
		}
	}
}
