package gotarget

import (
	"strings"
	"testing"
)

func TestForInTryIterable(t *testing.T) {
	source := `use go:fmt

fn names(ok: Bool) [Str]!Str {
  if ok {
    Result::ok(["a", "b"])
  } else {
    Result::err("boom")
  }
}

fn limit() Int!Str {
  Result::ok(3)
}

fn count(ok: Bool) Int!Str {
  mut n = 0
  for name in try names(ok) {
    n = n + name.size()
  }
  Result::ok(n)
}

fn sum_range() Int!Str {
  mut total = 0
  for i in 0..try limit() {
    total = total + i
  }
  Result::ok(total)
}

fn main() {
  match count(true) {
    ok(v) => fmt::Println("ok:{v}"),
    err(e) => fmt::Println("err:{e}"),
  }
  match count(false) {
    ok(v) => fmt::Println("ok:{v}"),
    err(e) => fmt::Println("err:{e}"),
  }
  match sum_range() {
    ok(v) => fmt::Println("range:{v}"),
    err(e) => fmt::Println("err:{e}"),
  }
}
`

	got := strings.TrimSpace(runGoTargetSourceStdout(t, source))
	want := "ok:2\nerr:boom\nrange:6"
	if got != want {
		t.Fatalf("stdout = %q, want %q", got, want)
	}
}
