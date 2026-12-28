package gotarget

import (
	"errors"
	"os/exec"
	"strings"
	"testing"
)

// `ok()` and `err()` give the side a Result has as a Maybe, and
// `expect_err` gives its error. The Result is evaluated once.
func TestGoTargetResultSides(t *testing.T) {
	got := runGoTargetSourceStdout(t, `use go:fmt
`+lazyOrExpectHelpers+`
fn nothing(fail: Bool) Void!Str {
  match fail {
    true => Result::err("failed"),
    false => Result::ok(()),
  }
}

fn main() {
  let good: Int!Str = Result::ok(7)
  let bad: Int!Str = Result::err("bad")
  fmt::Println(good.ok().or(0))
  fmt::Println(good.err().is_none())
  fmt::Println(bad.ok().is_none())
  fmt::Println(bad.err().or("none"))
  fmt::Println(bad.expect_err("an error"))
  fmt::Println(err("made once", "worse").err().or("none"))
  fmt::Println(ok("made once", 3).ok().or(0))
  fmt::Println(bad.expect_err(now_str("the message is not made", "unused")))
  fmt::Println(nothing(true).err().or("none"))
  fmt::Println(nothing(false).ok().is_some())
  fmt::Println(nothing(false).err().is_none())
  let sizes = [good, bad].size()
  fmt::Println(sizes)
}
`)
	want := "7\ntrue\ntrue\nbad\nbad\nmade once\nworse\nmade once\n3\nbad\nfailed\ntrue\ntrue\n2\n"
	if got != want {
		t.Fatalf("stdout = %q, want %q", got, want)
	}
}

func TestGoTargetExpectErrPanicsWithMessageWhenThereIsAValue(t *testing.T) {
	stdout, stderr, err := runGoTargetSourceOutput(t, `use go:fmt
`+lazyOrExpectHelpers+`
fn main() {
  ok("target", 1).expect_err(now_str("message", "wanted an error"))
  fmt::Println("unreachable")
}
`)
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("run error = %v, want a non-zero exit\nstdout:\n%s\nstderr:\n%s", err, stdout, stderr)
	}
	if stdout != "target\nmessage\n" {
		t.Fatalf("stdout = %q", stdout)
	}
	if !strings.Contains(stderr, "panic: wanted an error\n") {
		t.Fatalf("stderr = %q", stderr)
	}
}

// `expect_err` reads the error of a Result that is not boxed: a local that
// is only read by such methods, and a Go call's (value, error).
func TestGoTargetExpectErrOnUnboxedResults(t *testing.T) {
	got := runGoTargetSourceStdout(t, `use go:fmt
use go:strconv

fn fails(n: Int) Int!Str {
  match n > 0 {
    true => Result::ok(n),
    false => Result::err("bad {n}"),
  }
}

fn main() {
  let r = fails(0)
  fmt::Println(r.expect_err("wanted an error"))
  fmt::Println(fails(-2).expect_err("wanted an error"))
  fmt::Println(strconv::Atoi("x").expect_err("wanted an error"))
  let local = strconv::Atoi("y")
  fmt::Println(local.expect_err("wanted an error"))
}
`)
	want := "bad 0\nbad -2\nstrconv.Atoi: parsing \"x\": invalid syntax\nstrconv.Atoi: parsing \"y\": invalid syntax\n"
	if got != want {
		t.Fatalf("stdout = %q, want %q", got, want)
	}
}
