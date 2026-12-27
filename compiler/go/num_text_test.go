package gotarget

import "testing"

// numTextProgram reads numbers from text and writes them as text. It panics
// where a result is wrong, so it can be run as it is on any target.
const numTextProgram = `
fn check(what: Str, got: Str, want: Str) {
  if got != want {
    panic("{what}: got [{got}], want [{want}]")
  }
}

fn int(found: Int?) Str {
  match found {
    n => "{n}",
    _ => "none",
  }
}

fn float(found: Float64?) Str {
  match found {
    n => "{n}",
    _ => "none",
  }
}

fn main() {
  check("an Int", int(Int::parse("42")), "42")
  check("a negative Int", int(Int::parse("-42")), "-42")
  check("an Int with its sign said", int(Int::parse("+7")), "7")
  check("the largest Int", int(Int::parse("9223372036854775807")), "9223372036854775807")
  check("one more than the largest", int(Int::parse("9223372036854775808")), "none")
  check("not a number", int(Int::parse("forty")), "none")
  check("nothing", int(Int::parse("")), "none")
  check("space before", int(Int::parse(" 1")), "none")
  check("space after", int(Int::parse("1 ")), "none")
  check("a point", int(Int::parse("1.5")), "none")
  check("digits grouped", int(Int::parse("1_000")), "none")

  check("in sixteens", int(Int::parse("ff", base: 16)), "255")
  check("in sixteens, in capitals", int(Int::parse("FF", 16)), "255")
  check("in twos", int(Int::parse("-101", base: 2)), "-5")
  check("in thirty-sixes", int(Int::parse("z", base: 36)), "35")
  check("a digit the base has not got", int(Int::parse("12", base: 2)), "none")
  check("a prefix is not part of a number", int(Int::parse("0xff", base: 16)), "none")
  check("no such base", "{int(Int::parse("1", base: 1))} {int(Int::parse("1", base: 37))}", "none none")

  let byte = Byte::parse("255")
  check("a Byte", "{byte.or(0)} {Byte::parse("256").is_none()} {Byte::parse("-1").is_none()}", "255 true true")
  let small = Int8::parse("-128")
  check("an Int8", "{small.or(0)} {Int8::parse("128").is_none()}", "-128 true")
  let wide = Uint64::parse("18446744073709551615")
  check("the largest Uint64", "{wide.or(0)}", "18446744073709551615")
  let narrow = Int32::parse("7fffffff", base: 16)
  check("an Int32 in sixteens", "{narrow.or(0)}", "2147483647")

  check("a float", float(Float64::parse("1.5")), "1.5")
  check("a negative float", float(Float64::parse("-0.25")), "-0.25")
  check("a whole float", float(Float64::parse("3")), "3")
  check("with an exponent", float(Float64::parse("1e3")), "1000")
  check("with a small exponent", float(Float64::parse("2.5E-1")), "0.25")
  check("not a float", float(Float64::parse("one")), "none")
  check("a float with more after it", float(Float64::parse("1.5x")), "none")
  check("an empty float", float(Float64::parse("")), "none")
  check("a float too large", float(Float64::parse("1e400")), "none")
  let single = Float32::parse("0.5")
  check("a Float32", "{single.or(0.0)} {Float32::parse("1e39").is_none()}", "0.5 true")

  check("a float as it is", "{2.5} {100.0} {0.001} {-0.1}", "2.5 100 0.001 -0.1")
  check("a large float in full", "{1000000.0} {123456789.0} {12345678901234567890.0}", "1000000 123456789 12345678901234567000")
  check("a float too large or small to write in full", "{1000000000000000000000.0} {0.00001} {0.0001}", "1e+21 1e-05 0.0001")
  check("a float with nothing lost", "{1.0 / 3.0}", "0.3333333333333333")
  check("a float's own method", 2.5.to_str(), "2.5")

  check("written in sixteens", Int::format(255, base: 16), "ff")
  check("written in twos", Int::format(-5, 2), "-101")
  check("written in tens", Int::format(1234, base: 10), "1234")
  check("the largest Uint64 in sixteens", Uint64::format(Uint64::max, base: 16), "ffffffffffffffff")
  let level: Byte = 200
  check("a Byte in sixteens", Byte::format(level, base: 16), "c8")

  check("three digits after the point", Float64::format(0.75, digits: 3), "0.750")
  check("rounded to the digits", Float64::format(1234.5678, 2), "1234.57")
  check("no digits after the point", Float64::format(2.6, digits: 0), "3")
  check("a whole number with digits", Float64::format(2.0, digits: 2), "2.00")
  check("a negative with digits", Float64::format(-17.7777, digits: 2), "-17.78")
  let half: Float32 = 0.5
  check("a Float32 with digits", Float32::format(half, digits: 1), "0.5")

  check("padded at the start", Int::format(255, base: 16).pad_start(8, "0"), "000000ff")
  check("padded at the end", "name".pad_end(8, " ") + "|", "name    |")
  check("long enough already", "long enough".pad_start(4, "0"), "long enough")
  check("a fill of several characters", "{"a".pad_start(6, "xy")} {"a".pad_end(6, "xy")}", "xyxyxa axyxyx")
  check("a width counted in characters", "é".pad_start(3, "·"), "··é")
  check("nothing to fill with", "a".pad_start(5, ""), "a")
}
`

func TestNumText(t *testing.T) {
	program := lowerSource(t, numTextProgram)
	if err := RunProgram(program, []string{"ard", "run", "sample.ard"}); err != nil {
		t.Fatalf("RunProgram error = %v", err)
	}
}
