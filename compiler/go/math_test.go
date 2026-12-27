package gotarget

import "testing"

// mathProgram uses `ard/math` and the limits of the integer types. It
// panics where a result is wrong, so it can be run as it is on any target.
const mathProgram = `
use ard/math

fn check(what: Str, got: Str, want: Str) {
  if got != want {
    panic("{what}: got {got}, want {want}")
  }
}

fn near(what: Str, got: Float64, want: Float64) {
  if math::abs(got - want) > 0.000000001 {
    panic("{what}: got {got}, want {want}")
  }
}

fn counted(calls: &mut Int, value: Int) Int {
  calls.* = calls.* + 1
  value
}

fn main() {
  check("the largest Int", "{Int::max}", "9223372036854775807")
  check("the smallest Int", "{Int::min}", "-9223372036854775808")
  check("the limits of Int8", "{Int8::min} {Int8::max}", "-128 127")
  check("the limits of Int32", "{Int32::min} {Int32::max}", "-2147483648 2147483647")
  check("the limits of Byte", "{Byte::min} {Byte::max}", "0 255")
  check("the largest Uint64", "{Uint64::max}", "18446744073709551615")

  check("the larger Int", "{math::max(3, 7)} {math::max(-3, -7)}", "7 -3")
  check("the smaller Int", "{math::min(3, 7)} {math::min(-3, -7)}", "3 -7")
  let small: Int32 = -5
  check("a number beside one of another width", "{math::max(0, small)} {math::min(small, 9)}", "0 -5")
  let byte: Byte = 200
  check("numbers with no sign", "{math::max(byte, 201)} {math::abs(byte)}", "201 200")
  check("floats", "{math::max(1.5, 2.5)} {math::min(1.5, 2.5)}", "2.5 1.5")
  check("without the sign", "{math::abs(-4)} {math::abs(4)} {math::abs(small)} {math::abs(-2.5)}", "4 4 5 2.5")

  // Each argument is worked out once, in the order it is written.
  let calls = &mut 0
  check("arguments", "{math::max(counted(calls, 2), counted(calls, 9))} {math::abs(counted(calls, -6))} {calls.*}", "9 6 3")

  // A number written in the program is that number, to its last digit.
  check("a float written out", "{3.141592653589793} {0.1234567890123456} {1.0000000001}", "3.141592653589793 0.1234567890123456 1.0000000001")
  check("pi and e", "{math::pi} {math::e}", "3.141592653589793 2.718281828459045")
  let third: Float32 = 0.33333334
  check("a Float32 written out", "{third}", "0.33333334")
  near("a square root", math::sqrt(2.0), 1.4142135623730951)
  near("a cube root", math::cbrt(27.0), 3.0)
  near("a power", math::pow(2.0, 10.0), 1024.0)
  near("e to a power", math::exp(1.0), math::e)
  near("a logarithm", math::log(math::e), 1.0)
  near("a logarithm in twos", math::log2(8.0), 3.0)
  near("a logarithm in tens", math::log10(1000.0), 3.0)
  near("a long side", math::hypot(3.0, 4.0), 5.0)
  near("what is left over", math::mod(7.5, 2.0), 1.5)
  near("what is left of a negative", math::mod(-7.5, 2.0), -1.5)
  near("a sine", math::sin(math::pi / 2.0), 1.0)
  near("a cosine", math::cos(math::pi), -1.0)
  near("a tangent", math::tan(math::pi / 4.0), 1.0)
  near("an arcsine", math::asin(1.0), math::pi / 2.0)
  near("an arccosine", math::acos(1.0), 0.0)
  near("an arctangent", math::atan(1.0), math::pi / 4.0)
  near("an angle", math::atan2(1.0, -1.0), 3.0 * math::pi / 4.0)

  check("down", "{math::floor(2.7)} {math::floor(-2.7)}", "2 -3")
  check("up", "{math::ceil(2.2)} {math::ceil(-2.2)}", "3 -2")
  check("to the nearest", "{math::round(2.5)} {math::round(-2.5)} {math::round(2.4)}", "3 -3 2")
  check("toward zero", "{math::trunc(2.9)} {math::trunc(-2.9)}", "2 -2")
  check("to an Int", "{Int::fit(math::round(0.6 * 255.0))}", "153")

  check("beyond every number", "{math::inf > 1000000.0} {-math::inf < -1000000.0}", "true true")
  check("what is infinite", "{math::is_inf(math::inf)} {math::is_inf(-math::inf)} {math::is_inf(1.0)}", "true true false")
  check("what is no number", "{math::is_nan(math::nan)} {math::is_nan(math::sqrt(-1.0))} {math::is_nan(1.0)}", "true true false")
  check("no number is equal to nothing", "{math::nan == math::nan}", "false")
}
`

func TestMath(t *testing.T) {
	program := lowerSource(t, mathProgram)
	if err := RunProgram(program, []string{"ard", "run", "sample.ard"}); err != nil {
		t.Fatalf("RunProgram error = %v", err)
	}
}
