package gotarget

import (
	"strings"
	"testing"
)

const maybeUnboxProgram = `use go:fmt

struct Token {
  kind: Int,
  text: Str,
}

fn single(kind: Int, text: Str) Token? {
  Maybe::new(Token { kind: kind, text: text })
}

fn maybe_none_token() Token? {
  Maybe::new<Token>()
}

fn take_match(ch: Rune) Token? {
  match ch {
    '(' => single(1, "("),
    ')' => single(2, ")"),
    '{' => single(3, "lbrace"),
    '}' => single(4, "rbrace"),
    '!' => Maybe::new(Token { kind: 5, text: "!" }),
    _ => Maybe::new<Token>(),
  }
}

fn take_match_joined(a: Bool, b: Bool) Token? {
  match (a, b) {
    (true, true) => single(1, "tt"),
    (false, true) => single(2, "ft"),
    _ => Maybe::new<Token>(),
  }
}

fn take_match_multi_joined(a: Bool, b: Bool, c: Bool) Token? {
  match (a, b, c) {
    (true, true, _) => single(1, "tt"),
    (_, true, false) => single(2, "tf"),
    _ => Maybe::new<Token>(),
  }
}

fn take_if(flag: Bool) Token? {
  if flag {
    single(1, "yes")
  } else {
    Maybe::new<Token>()
  }
}

fn take_closure(flag: Bool) Token? {
  let make = fn(k: Int) Token? {
    Maybe::new(Token { kind: k, text: "c" })
  }
  match flag {
    true => make(9),
    false => Maybe::new<Token>(),
  }
}

fn take_from_list(items: [Int], i: Int) Int? {
  items.at(i)
}

fn byte_at(items: [Int], i: Int) Int {
  items.at(i).or(-1)
}

fn list_has(items: [Int], i: Int) Bool {
  items.at(i).is_some()
}

fn list_missing(items: [Int], i: Int) Bool {
  items.at(i).is_none()
}

fn list_must(items: [Int], i: Int) Int {
  items.at(i).expect("missing")
}

fn call_or(ch: Rune) Int {
  take_match(ch).or(Token { kind: -1, text: "" }).kind
}

fn call_is_some(ch: Rune) Bool {
  take_match(ch).is_some()
}

fn call_is_none(ch: Rune) Bool {
  take_match(ch).is_none()
}

fn call_expect(ch: Rune) Int {
  take_match(ch).expect("missing token").kind
}

fn call_try(ch: Rune) Int? {
  let tok = try take_match(ch)
  Maybe::new(tok.kind)
}

fn list_try(items: [Int], i: Int) Int? {
  let v = try items.at(i)
  Maybe::new(v + 1)
}

fn call_match_maybe(ch: Rune) Int {
  match take_match(ch) {
    tok => tok.kind,
    _ => -1,
  }
}

fn call_match_maybe_unused(ch: Rune) Bool {
  match take_match(ch) {
    some(_) => true,
    none => false,
  }
}

fn list_match_maybe(items: [Int], i: Int) Int {
  match items.at(i) {
    v => v * 2,
    _ => -1,
  }
}

fn lazy_default_check(items: [Int], i: Int) Int {
  mut calls = 0
  let fallback = fn() Int {
    calls = calls + 1
    99
  }
  let v = items.at(i).or(fallback())
  v * 10 + calls
}

fn lazy_call_default_check(ch: Rune) Int {
  mut calls = 0
  let fallback = fn() Token {
    calls = calls + 1
    Token { kind: 7, text: "fb" }
  }
  let v = take_match(ch).or(fallback())
  v.kind * 10 + calls
}

fn slice_str_or(source: Str, start: Int, end: Int) Str {
  source.slice(start: start, end: end).or("")
}

fn slice_str_return(source: Str, start: Int, end: Int) Str? {
  source.slice(start: start, end: end)
}

fn slice_list_or(items: [Int], start: Int, end: Int) Slice<Int> {
  items.slice(start: start, end: end).or(items.slice(start: 0, end: 0).expect("empty slice"))
}

fn slice_list_return(items: [Int], start: Int, end: Int) Slice<Int>? {
  items.slice(start: start, end: end)
}

fn list_new_empty() Int {
  List::new<Int>().size()
}

fn list_new_sized(n: Int) Int {
  List::new<Int>(size: n).size()
}

fn list_new_dynamic_size(items: [Int], i: Int) Int {
  List::new<Int>(size: items.at(i)).size()
}

fn map_get_or(m: [Str:Int], k: Str) Int {
  m.get(k).or(-1)
}

fn map_get_has(m: [Str:Int], k: Str) Bool {
  m.get(k).is_some()
}

fn map_get_return(m: [Str:Int], k: Str) Int? {
  m.get(k)
}

fn map_get_match(m: [Str:Int], k: Str) Int {
  match m.get(k) {
    v => v * 3,
    _ => -1,
  }
}

fn discard_maybe_call(ch: Rune) {
  take_match(ch)
}

fn main() {
  let nums = [10, 20, 30]
  fmt::Println(take_match('(').or(Token { kind: 0, text: "" }).kind, take_match('!').or(Token { kind: 0, text: "" }).kind, take_match('z').is_none())
  fmt::Println(take_match_joined(true, true).or(Token { kind: 0, text: "" }).kind, take_match_joined(false, true).or(Token { kind: 0, text: "" }).kind, take_match_joined(true, false).is_none())
  fmt::Println(take_match_multi_joined(true, true, true).or(Token { kind: 0, text: "" }).kind, take_match_multi_joined(false, true, false).or(Token { kind: 0, text: "" }).kind, take_match_multi_joined(false, false, false).is_none())
  fmt::Println(take_if(true).or(Token { kind: 0, text: "" }).kind, take_if(false).is_none())
  fmt::Println(take_closure(true).or(Token { kind: 0, text: "" }).kind, take_closure(false).is_none())
  fmt::Println(take_from_list(nums, 1).or(-1), take_from_list(nums, 9).is_none(), take_from_list(nums, -1).is_none())
  fmt::Println(byte_at(nums, 2), byte_at(nums, 5), byte_at(nums, -1))
  fmt::Println(list_has(nums, 0), list_has(nums, 5), list_missing(nums, 5), list_missing(nums, 0))
  fmt::Println(list_must(nums, 1))
  fmt::Println(call_or('('), call_or('x'), call_is_some(')'), call_is_none('x'), call_expect('{'))
  fmt::Println(call_try('}').or(-1), call_try('x').is_none())
  fmt::Println(list_try(nums, 1).or(-1), list_try(nums, 9).is_none())
  fmt::Println(call_match_maybe('('), call_match_maybe('x'))
  fmt::Println(call_match_maybe_unused('('), call_match_maybe_unused('x'))
  fmt::Println(list_match_maybe(nums, 2), list_match_maybe(nums, 9))
  fmt::Println(lazy_default_check(nums, 1), lazy_default_check(nums, 9))
  fmt::Println(lazy_call_default_check('('), lazy_call_default_check('z'))
  fmt::Println(slice_str_or("abcdef", 1, 4), slice_str_or("abcdef", 4, 2) == "", slice_str_return("abcdef", 2, 5).or(""), slice_str_return("abcdef", 0, 99).is_none())
  fmt::Println(slice_list_or(nums, 1, 3).size(), slice_list_or(nums, 3, 1).size(), slice_list_return(nums, 0, 2).expect("slice").size(), slice_list_return(nums, -1, 2).is_none())
  fmt::Println(list_new_empty(), list_new_sized(4), list_new_dynamic_size(nums, 0), list_new_dynamic_size(nums, 9))
  let scores = ["a": 5, "b": 9]
  fmt::Println(map_get_or(scores, "a"), map_get_or(scores, "z"), map_get_has(scores, "b"), map_get_has(scores, "z"), map_get_return(scores, "a").or(-1), map_get_match(scores, "b"), map_get_match(scores, "z"))
  discard_maybe_call('(')
}
`

func TestGoTargetMaybeUnboxBehavior(t *testing.T) {
	got := runGoTargetSourceStdout(t, maybeUnboxProgram)
	want := `1 5 true
1 2 true
1 2 true
1 true
9 true
20 true true
30 -1 -1
true false true false
20
1 -1 true true 3
4 true
21 true
1 -1
true false
60 -1
200 991
10 71
bcd true cde true
2 0 2 true
0 4 10 0
5 -1 true false 5 27 -1
`
	if got != want {
		t.Fatalf("output mismatch\ngot:\n%s\nwant:\n%s", got, want)
	}
}

func TestGoTargetMaybeUnboxAvoidsWrapper(t *testing.T) {
	source := generatedReadBeforeCallSource(t, maybeUnboxProgram)
	functions := []string{
		"TakeMatch",
		"TakeMatchJoined",
		"TakeMatchMultiJoined",
		"TakeIf",
		"TakeClosure",
		"TakeFromList",
		"ByteAt",
		"ListHas",
		"ListMissing",
		"ListMust",
		"CallOr",
		"CallIsSome",
		"CallIsNone",
		"CallExpect",
		"CallTry",
		"ListTry",
		"CallMatchMaybe",
		"CallMatchMaybeUnused",
		"ListMatchMaybe",
		"LazyDefaultCheck",
		"LazyCallDefaultCheck",
		"SliceStrOr",
		"SliceStrReturn",
		"SliceListOr",
		"SliceListReturn",
		"ListNewEmpty",
		"ListNewSized",
		"ListNewDynamicSize",
		"MapGetOr",
		"MapGetHas",
		"MapGetReturn",
		"MapGetMatch",
		"DiscardMaybeCall",
	}
	for _, fn := range functions {
		body := generatedFunctionBody(t, source, fn)
		for _, forbidden := range []string{"ard.Maybe", "ard.Some", "ard.None"} {
			if strings.Contains(body, forbidden) {
				t.Errorf("%s still emits %s:\n%s", fn, forbidden, body)
			}
		}
	}
}
