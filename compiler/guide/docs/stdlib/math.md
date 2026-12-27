---
title: ard/math
description: The larger and smaller of two numbers, roots and powers, trigonometry, and rounding.
---

`ard/math` is the same on every target.

```ard
use ard/math

let hi = math::max(a, b)
let size = math::abs(delta)
let root = math::sqrt(2.0)
let shade = Int::fit(math::round(level * 255.0))
```

The largest and smallest value of an integer type are on the type, not in
this module: `Int::max`, `Int32::min`. See
[Types](/guide/types/#limits).

## Any number type

`min`, `max` and `abs` take any integer or float type.

| | |
|---|---|
| `math::min(a, b)` | the smaller of two numbers of one type |
| `math::max(a, b)` | the larger of two numbers of one type |
| `math::abs(x)` | `x` without its sign |

The two numbers have to be of the same type. One that is written out takes
the type of the other, so `math::max(0, n)` is of the type of `n`.

`math::abs` of the smallest value of a signed type is that value again: it
has no positive of its own.

## Float64

Every other function takes and returns `Float64`.

| | |
|---|---|
| `sqrt(x)`, `cbrt(x)` | the square and the cube root |
| `pow(x, y)` | `x` to the power `y` |
| `exp(x)` | `e` to the power `x` |
| `log(x)`, `log2(x)`, `log10(x)` | the power that `e`, 2 or 10 is raised to for `x` |
| `hypot(x, y)` | the long side of a right triangle with sides `x` and `y` |
| `mod(x, y)` | what is left of `x` after whole `y`s, with the sign of `x` |
| `sin(x)`, `cos(x)`, `tan(x)` | of an angle in radians |
| `asin(x)`, `acos(x)`, `atan(x)` | the angle, in radians |
| `atan2(y, x)` | the angle of the point (`x`, `y`), from `-pi` to `pi` |
| `floor(x)` | the nearest whole number that is not larger |
| `ceil(x)` | the nearest whole number that is not smaller |
| `round(x)` | the nearest whole number, a half going away from zero |
| `trunc(x)` | the whole part, toward zero |

A rounded number is still a `Float64`. `Int::fit(math::round(x))` makes an
`Int` of it.

## Constants

| | |
|---|---|
| `math::pi`, `math::e` | |
| `math::inf` | larger than every other number; `-math::inf` is smaller than every other |
| `math::nan` | what an operation with no answer gives, such as `math::sqrt(-1.0)` |

`math::nan` is equal to nothing, itself included. `math::is_nan(x)` tests for
it, and `math::is_inf(x)` for either infinity.

## Calls only

`min`, `max`, `abs` and the functions on `Float64` are operations the
compiler supplies. Each can be called, and cannot be passed as a value:
write `fn(x: Float64) Float64 { math::sqrt(x) }` where a function is wanted.
