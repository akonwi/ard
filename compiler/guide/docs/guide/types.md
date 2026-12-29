---
title: Types
description: Ard's built-in types, their Go counterparts, and the types Ard adds on top.
---

Ard's type system has two layers:

1. **Built-in types** that correspond directly to Go types. They follow Ard naming conventions but keep familiar Go semantics.
2. **Ard-native types** that Go does not have, like `Maybe`, `Result`, and type unions. These carry Ard's stricter semantics.

## Built-in Types

These types map directly onto Go:

| Ard | Go | Notes |
| --- | --- | --- |
| `Str` | `string` | Immutable UTF-8 text |
| `Int` | `int` | Platform-sized integer |
| `Float64` | `float64` | Default floating-point type |
| `Bool` | `bool` | |
| `Byte` | `byte` | Unsigned 8-bit value |
| `Rune` | `rune` | One Unicode scalar value |
| `[T]` | `[]T` | Growable list |
| `Slice<T>` | `[]T` | Fixed-length shared list view |
| `[T; N]` | `[N]T` | Fixed-size array |
| `[K:V]` | `map[K]V` | Map |
| `Chan<T>` | `chan T` | Typed channel |
| `Any` | `any` | Opaque boxed value |

Sized numeric types are also available when a specific width or signedness is needed: `Int8`, `Int16`, `Int32`, `Int64`, `Uint`, `Uint8`, `Uint16`, `Uint32`, `Uint64`, `Uintptr`, and `Float32`, each corresponding to the same-named Go type. Literals are range-checked at compile time:

```ard
let small: Int8 = 127
let port: Uint16 = 8080
let ratio: Float32 = 1.5
```

For ordinary code, prefer the default `Int` and `Float64`; reach for sized types when interfacing with Go APIs or when the width matters.

### Primitives

```ard
let text: Str = "Hello, World!"
let number: Int = 42
let decimal: Float64 = 3.14
let flag: Bool = true
let byte: Byte = 255
let rune: Rune = 'é'
let newline: Rune = '\n'
```

`Byte` represents an unsigned 8-bit value (`0..255`). `Rune` represents one Unicode scalar value. Single-quoted rune literals make scalar comparisons concise, such as `ch == '/'` while iterating a string. Rune literals support escapes like `'\n'`, `'\x00'`, and `'\u0080'`.

Convert text explicitly with:

```ard
let bytes: [Byte] = "text".bytes()
let runes: [Rune] = "text".runes()
let from_bytes: Str = Str::from(bytes)
let from_runes: Str = Str::from(runes)
```

`Str::from` also takes a [slice](/stdlib/slice-type) of bytes or runes, and makes text of that part alone: `Str::from(bytes.slice(start: 6, end: 11).expect("bounds"))`. The part is copied once, with no list made in between.

`Str::from([Byte])` mirrors Go's `string([]byte)` conversion; validate bytes first if your program needs to reject invalid UTF-8.

### Literals take the type that is expected

A number written in the source has no type of its own until it is used. Where
a type is expected, the number is of that type: in an annotated binding, a
struct field, an argument, a function's result, or beside a value of that type.

```ard
fn checksum(seed: Byte, bytes: [Byte]) Byte {
  mut sum = seed
  for b in bytes {
    sum = sum + b
  }
  sum
}

fn zero() Int32 {
  0
}

let sum = checksum(7, [1, 2, 3])
let first = "text".bytes().at(0).or(0)
```

The compiler checks that the number fits: `checksum(256, [])` is an error,
since a `Byte` holds `0..255`. Where no type is expected, a number is an `Int`.

A whole number may be written in base sixteen, eight or two, with `0x`,
`0o` or `0b` before it, and `_` may set its digits apart in any base:

```ard
let mask: Uint32 = 0xffff_0000
let mode = 0o644
let flags: Byte = 0b1010_0101
let million = 1_000_000
```

Only literals do this. A variable keeps its type, and is converted with `from`,
`try` or `fit` as below. A literal does not become a type that Go names, such as
`time::Month`, without a conversion either.

A character literal is a `Rune`, and a `Byte` where a `Byte` is expected, if it
is an ASCII character:

```ard
fn is_bracket(b: Byte) Bool {
  b == '[' or b == ']'
}

let line: &mut [Byte] = &mut []
line.push('\n')
```

### Limits

Every integer type has `max` and `min`, the largest and the smallest value
it holds:

```ard
let most = Int::max           // 9223372036854775807
let least = Int32::min        // -2147483648
let full: Byte = Byte::max    // 255
```

Each is a constant of its type, so the compiler knows `Int8::max + 1` does
not fit an `Int8`.

### Numbers and text

A number becomes text with `to_str()`, or by being written in a string:
`"{count} items"`. An integer is written in base 10. A float is written with
the fewest digits that read back as the same number: `2.5`, `100`, `0.001`,
`0.3333333333333333`.

`T::format` writes a number another way: an integer in a base from 2 to 36,
and a float with a set count of digits after the point.

```ard
Int::format(255, base: 16)           // "ff"
Float64::format(0.75, digits: 3)     // "0.750"
Float64::format(celsius, digits: 2)  // "-17.78"
```

`T::parse` reads a number of type `T` from text. It gives nothing when the
text is not a number of that type: when it is not a number at all, when it
has anything before or after the digits, or when the number does not fit.

```ard
let height = Int::parse(text).expect("a height")
let ratio = Float64::parse("0.75").or(1.0)
let code = Int::parse("ff", base: 16)   // 255
let small = Byte::parse("300")          // nothing: a Byte holds 0..255
```

An integer may begin with `-` or `+` if its type has a sign. There is no
prefix for a base: `0xff` is not a number in base 16, `ff` is. A float is
written in decimal, with or without an exponent.

A number is lined up in a column with a string's `pad_start` and `pad_end`:

```ard
Int::format(n, base: 16).pad_start(8, "0")   // "000000ff"
```

### Numeric conversions

Numbers convert through a static function on the **target** type. Which one you
use depends on whether the conversion can lose information, and the compiler
enforces the choice:

```ard
let wide: Float64 = Float64::from(ratio) // lossless
let count: Int? = Int::try(big)          // checked, none when it does not fit
let low: Byte = Byte::fit(hash)          // forced, wraps
```

`from` only compiles when every source value is exactly representable in the
target. When it is not, the error names the alternative:

```ard
Int::from(big)  // error: Int cannot hold every Int64 value
                // use `Int::try` for a checked conversion or `Int::fit`
```

`try` returns a `Maybe`, so a conversion that might not fit is handled like any
other optional:

```ard
let ms = Int::try(elapsed).or(0)
```

`fit` always succeeds: integers wrap, floats round, and a float converted to an
integer saturates at the target's bounds with `NaN` becoming `0`.

An integer expression made only of literals and Go constants is evaluated at
compile time, and every step must fit its type, so `9223372036854775807 + 1`
is a compile error rather than a wrapped value. Dividing an integer by a
constant zero is also an error. `fit` of such an expression wraps the same way
it would at run time: `Uint8::fit(0 - 1)` is 255.

`Int`, `Uint`, and `Uintptr` are 32 or 64 bits depending on the platform, so a
conversion involving them is only lossless when it holds on every platform.
That is why `Int::try(x: Int64)` is checked even though it always succeeds on a
64-bit machine, and why converting an `Int` to a `Float64` uses `fit` — an
`Int` can carry more precision than a `Float64` holds.

A `Rune` is always a valid Unicode scalar value, so it has no `fit`. Only a
`Byte` widens into it losslessly; anything else uses `Rune::try`.

See [Go interop](/advanced/go-interop/#numeric-conversions) for the full rules,
including foreign named scalar types.

### Bitwise operators

Integers support `&` (and), `|` (or), `^` (xor), prefix `~` (not), `<<`
(shift left), and `>>` (shift right):

```ard
let flags = read | write
let can_write = flags & write != 0
let cleared = flags & ~write
let packed = Uint16::from(hi) << 8 | Uint16::from(lo)
let low = Byte::fit(packed & 255)
```

They work on `Int`, the sized integers, `Uintptr`, `Byte`, and Go named
integer types such as `os::FileMode`. `&`, `|`, and `^` need both operands to
have the same type, like `+`; a literal adopts the other operand's type. A
`Rune` must be converted first (`Int32::from(r)`), since it always holds a
valid Unicode scalar value.

A shift count can be any integer type, and the result has the left operand's
type. Shifts behave as in Go: values wrap at the type's width, `>>` keeps the
sign of a signed value, a count past the width shifts every bit out, and a
negative count panics. A shift of two constants is evaluated at compile time,
so `1 << 63` (which overflows `Int`) and `1 << 64` are errors.

The operators use Go's precedence. `<<`, `>>`, and `&` bind like `*`; `|` and
`^` bind like `+`; all of them bind tighter than comparisons, so
`flags & write != 0` compares the masked value:

```ard
a + b << 1   // a + (b << 1)
a | b & c    // a | (b & c)
a & b == 0   // (a & b) == 0
```

`&&` and `||` are errors: logic uses `and` and `or`.

Strings support checked Go-style byte slicing with optional bounds:

```ard
"hello".slice()                       // Str? containing "hello"
"hello".slice(start: 1)               // Str? containing "ello"
"hello".slice(end: 4)                 // Str? containing "hell"
"hello".slice(start: 1, end: 4)       // Str? containing "ell"
```

Bounds are UTF-8 byte offsets, matching Go string slicing and `Str.size()`. Invalid bounds return `none`. A byte range can split a multi-byte encoding and produce invalid UTF-8; use `runes()` when boundaries must follow Unicode scalar values. On the Go target, a small substring may retain the larger source string's storage.

### Collections

```ard
// Lists
let numbers: [Int] = [1, 2, 3, 4, 5]
let names: [Str] = ["Alice", "Bob", "Charlie"]

// Fixed-size arrays
let rgb: [Byte; 3] = [255, 128, 0]
let empty: [Int; 0] = []

// Maps
let scores: [Str:Int] = ["Alice": 95, "Bob": 87]
let config: [Int:Str] = [0: "zero", 1: "one", 2: "two"]
```

Lists and maps behave like Go slices and maps, with methods like `.size()`, `.push()`, and `.at()` in place of Go's built-in functions. `Slice<T>` is a fixed-length shared view created by a list or another slice's checked `.slice()` method. Use `.to_list()` when independent growable storage is required. Fixed-size arrays behave like Go arrays: the length is part of the type, so `[Byte; 3]` and `[Byte; 4]` are distinct types. Lists, slices, and arrays support `.at()`, which returns a `Maybe` instead of panicking or returning a zero value.

### Tuples

A tuple groups two or more values of possibly different types. Its type is written as the element types in parentheses:

```ard
fn min_max(values: [Int]) (Int, Int) {
  mut low = values.at(0).or(0)
  mut high = low
  for value in values {
    if value < low {
      low = value
    }
    if value > high {
      high = value
    }
  }
  (low, high)
}
```

Read a tuple by destructuring it into a comma-separated list of names, without parentheses. Use `_` for an element to ignore:

```ard
let low, high = min_max([3, 1, 4])
let _, largest = min_max([3, 1, 4])
```

`let` makes every name immutable and `mut` makes every name mutable. The number of names must match the number of elements, and destructuring is a statement inside a function, not a module-level declaration.

A tuple can also be the subject of a `match`, with a pattern per element (see [Matching on Tuples](/guide/pattern-matching/#matching-on-tuples)).

Tuples are for passing a few values together, most often the results of a Go function (see [Multiple Results](/advanced/go-interop/#multiple-results)). They are deliberately minimal: there is no `pair.0` access, no `==`, and a tuple cannot be a map key or be interpolated into a string. Destructure or match first, or define a struct when the values need names or behavior.

A tuple always has at least two elements. `()` is the `Void` value and `(value)` is a parenthesized expression.

### Any

`Any` is an opaque boxed value, corresponding to Go's `any`. Any Ard value can be assigned to it, but unlike Go there is no type assertion syntax: an `Any` cannot be inspected, called, or unboxed without an explicit API such as [`unsafe::cast`](/stdlib/unsafe/).

```ard
let boxed: Any = 42
```

## Ard-Native Types

These types have no direct Go equivalent. They are where Ard's opinionated semantics live.

### Void

`Void` represents non-existence. It is rarely written except in function signatures that explicitly return no value.

### Nullable Types (Maybe)

Ard has no `nil`. A value that may be absent is declared with the `?` suffix, or formally as `Maybe<T>`, and the compiler requires the absent case to be handled.

```ard
mut maybe_name: Str? = Maybe::new()
maybe_name = Maybe::new("Alice")

let formal: Maybe<Int> = Maybe::new(42)
```

A pointer prefix binds more loosely than `?`, so `&mut Widget?` is a pointer to a `Widget?`. Group the pointer type before adding `?` to make the pointer optional:

```ard
struct Widget {}
let maybe_ref: (&mut Widget)? = Maybe::new()
```

Working with `Maybe` values:

```ard
let maybe_name: Str? = Maybe::new("Alice")

// Pattern matching
match maybe_name {
  name => "Hello, {name}!"
  _ => "Hello, stranger!"
}

// Checking presence
let has_value: Bool = maybe_name.is_some()
let is_empty: Bool = maybe_name.is_none()

// Providing defaults
let name: Str = maybe_name.or("Anonymous")
```

See [Maybe](/stdlib/maybe/) for the full API.

### Results

Fallible operations return a `Result`, written `T!E`. Where Go returns `(T, error)` and trusts the caller to check it, Ard makes the error part of the type and the compiler enforces handling.

```ard
fn divide(a: Int, b: Int) Int!Str {
  if b == 0 {
    Result::err("division by zero")
  } else {
    Result::ok(a / b)
  }
}
```

See [Error Handling](/guide/error-handling/) and [ard/result](/stdlib/result/) for details.

### Type Unions

Type unions allow a value to be one of several types:

```ard
type Printable = Str | Int
type Value = Int | Float64 | Str

let item: Printable = "Hello"
let data: Value = 42
```

Use match expressions to handle each type in a union:

```ard
use go:fmt

type Content = Str | Int | Bool

fn describe(value: Content) Str {
  match value {
    Str => "Text: {it}"
    Int => "Number: {it}"
    Bool => "Flag: {it}"
  }
}

let items: [Content] = ["hello", 42, true]
for item in items {
  fmt::Println(describe(item))
}
```

The `it` variable is automatically bound to the matched value.

## Type Inference

The compiler infers types from context, so annotations are usually optional:

```ard
let count = 42
let items = [1, 2, 3]
let scores = ["Alice": 95, "Bob": 87]
```

## Generic Syntax

Use a `$` prefix on a type to indicate a generic (unspecified) type:

```ard
fn identity(value: $T) $T {
  value
}
```

See [Generics](/advanced/generics/) for more.
