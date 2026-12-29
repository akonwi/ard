package gotarget

import (
	"strings"
	"testing"
)

const resultUnboxProgram = `use go:fmt
use go:strconv

struct Parsed {
  code: Int,
  text: Str,
}

fn make_ok(code: Int, text: Str) Parsed!Str {
  Result::ok(Parsed { code: code, text: text })
}

fn make_err(msg: Str) Parsed!Str {
  Result::err(msg)
}

fn take_result_match(ch: Rune) Parsed!Str {
  match ch {
    'a' => make_ok(1, "a"),
    'b' => make_ok(2, "b"),
    '!' => Result::ok(Parsed { code: 3, text: "bang" }),
    _ => Result::err("bad"),
  }
}

fn take_result_joined(a: Bool, b: Bool) Parsed!Str {
  match (a, b) {
    (true, true) => make_ok(1, "tt"),
    (false, true) => make_ok(2, "ft"),
    _ => Result::err("nope"),
  }
}

fn take_result_if(flag: Bool) Parsed!Str {
  if flag {
    make_ok(7, "yes")
  } else {
    Result::err("no")
  }
}

fn take_result_closure(flag: Bool) Parsed!Str {
  let make = fn(k: Int) Parsed!Str {
    Result::ok(Parsed { code: k, text: "c" })
  }
  match flag {
    true => make(9),
    false => Result::err("off"),
  }
}

fn res_or(ch: Rune) Int {
  take_result_match(ch).or(Parsed { code: -1, text: "" }).code
}

fn res_is_ok(ch: Rune) Bool {
  take_result_match(ch).is_ok()
}

fn res_is_err(ch: Rune) Bool {
  take_result_match(ch).is_err()
}

fn res_expect(ch: Rune) Int {
  take_result_match(ch).expect("missing").code
}

fn res_try(ch: Rune) Int!Str {
  let p = try take_result_match(ch)
  Result::ok(p.code + 10)
}

fn res_try_catch(ch: Rune) Int {
  let p = try take_result_match(ch) -> e { e.size() * -1 }
  p.code
}

fn res_match_str(ch: Rune) Str {
  match take_result_match(ch) {
    ok(p) => p.text,
    err(e) => e,
  }
}

fn res_match_unused(ch: Rune) Bool {
  match take_result_match(ch) {
    ok(_) => true,
    err(_) => false,
  }
}

fn go_atoi_or(s: Str) Int {
  strconv::Atoi(s).or(-1)
}

fn go_atoi_try(s: Str) Int!Error {
  let n = try strconv::Atoi(s)
  Result::ok(n * 2)
}

fn go_atoi_is_ok(s: Str) Bool {
  strconv::Atoi(s).is_ok()
}

fn go_atoi_match(s: Str) Int {
  match strconv::Atoi(s) {
    ok(n) => n,
    err(_) => -9,
  }
}

fn void_result_match(flag: Bool) Void!Str {
  match flag {
    true => Result::ok(()),
    false => Result::err("boom"),
  }
}

fn void_result_is_ok(flag: Bool) Bool {
  void_result_match(flag).is_ok()
}

fn void_result_is_err(flag: Bool) Bool {
  void_result_match(flag).is_err()
}

fn void_result_try(flag: Bool) Int!Str {
  try void_result_match(flag)
  Result::ok(42)
}

fn lazy_res_default(ch: Rune) Int {
  mut calls = 0
  let fallback = fn() Parsed {
    calls = calls + 1
    Parsed { code: 5, text: "fb" }
  }
  let p = take_result_match(ch).or(fallback())
  p.code * 10 + calls
}

fn discard_println() {
  fmt::Println("discarded")
}

fn discard_result_call(ch: Rune) {
  take_result_match(ch)
}

fn discard_in_branch(flag: Bool) {
  if flag {
    fmt::Println("branch")
  }
}

fn main() {
  fmt::Println(take_result_match('a').or(Parsed { code: 0, text: "" }).code, take_result_match('!').or(Parsed { code: 0, text: "" }).code, take_result_match('z').is_err())
  fmt::Println(take_result_joined(true, true).or(Parsed { code: 0, text: "" }).code, take_result_joined(false, true).or(Parsed { code: 0, text: "" }).code, take_result_joined(true, false).is_err())
  fmt::Println(take_result_if(true).or(Parsed { code: 0, text: "" }).code, take_result_if(false).is_err())
  fmt::Println(take_result_closure(true).or(Parsed { code: 0, text: "" }).code, take_result_closure(false).is_err())
  fmt::Println(res_or('b'), res_or('z'), res_is_ok('a'), res_is_err('z'), res_expect('!'))
  fmt::Println(res_try('a').or(-1), res_try('z').is_err())
  fmt::Println(res_try_catch('b'), res_try_catch('z'))
  fmt::Println(res_match_str('a'), res_match_str('z'))
  fmt::Println(res_match_unused('a'), res_match_unused('z'))
  fmt::Println(go_atoi_or("12"), go_atoi_or("xx"), go_atoi_is_ok("7"), go_atoi_is_ok("x"))
  fmt::Println(go_atoi_try("6").or(-1), go_atoi_try("xx").is_err())
  fmt::Println(go_atoi_match("8"), go_atoi_match("xx"))
  fmt::Println(void_result_is_ok(true), void_result_is_ok(false), void_result_is_err(false))
  fmt::Println(void_result_try(true).or(-1), void_result_try(false).is_err())
  fmt::Println(lazy_res_default('a'), lazy_res_default('z'))
  discard_println()
  discard_result_call('a')
  discard_in_branch(true)
}
`

func TestGoTargetResultUnboxBehavior(t *testing.T) {
	got := runGoTargetSourceStdout(t, resultUnboxProgram)
	want := `1 3 true
1 2 true
7 true
9 true
2 -1 true true 3
11 true
2 -3
a bad
true false
12 -1 true false
12 true
8 -9
true false true
42 true
10 51
discarded
branch
`
	if got != want {
		t.Fatalf("output mismatch\ngot:\n%s\nwant:\n%s", got, want)
	}
}

func TestGoTargetResultUnboxAvoidsWrapper(t *testing.T) {
	source := generatedReadBeforeCallSource(t, resultUnboxProgram)
	functions := []string{
		"TakeResultMatch",
		"TakeResultJoined",
		"TakeResultIf",
		"TakeResultClosure",
		"ResOr",
		"ResIsOk",
		"ResIsErr",
		"ResExpect",
		"ResTry",
		"ResTryCatch",
		"ResMatchStr",
		"ResMatchUnused",
		"GoAtoiOr",
		"GoAtoiTry",
		"GoAtoiIsOk",
		"GoAtoiMatch",
		"VoidResultMatch",
		"VoidResultIsOk",
		"VoidResultIsErr",
		"VoidResultTry",
		"LazyResDefault",
		"DiscardPrintln",
		"DiscardResultCall",
		"DiscardInBranch",
	}
	for _, fn := range functions {
		body := generatedFunctionBody(t, source, fn)
		if strings.Contains(body, "ard.Result") {
			t.Errorf("%s still emits ard.Result:\n%s", fn, body)
		}
	}
}
