---
title: Direct Go Interop
description: Use Go packages directly from Ard, including Go structs, fields, nil checks, and unsafe interop blocks.
---

Ard's active backend is Go, so Ard code can import Go packages directly for APIs that map cleanly to Ard values. Use direct Go interop for thin bindings and keep companion FFI wrappers when you need domain-specific adaptation.

To call C without writing Go, see [C Interop](/advanced/c-interop/).

:::caution
Direct Go interop preserves Go semantics. Ard's typechecker still checks Ard types, but it cannot prove every invariant or nil assumption made by arbitrary Go packages.
:::

## Importing Go Packages

Use `use go:` to import a Go package. The package is available as a namespace, not as an Ard module.

```ard
use go:image as image
use go:net/http as gohttp
```

Go standard-library imports work without a `go.mod`. Third-party and project-local Go imports require a source `go.mod`; add them with ordinary Go tooling such as `go mod init` and `go get` before building the Ard project. The synthetic module created for generated Go output does not provide the source module context used during checking.

## Project FFI Bindings

When a Go API needs adaptation before it is pleasant or safe to use from Ard, put a small Go package under your project's `ffi/` directory and import it with `use go:<project-name>/ffi`. Ard maps this stable project-name shorthand to the package's Go module path, including when the Ard package is consumed as a dependency. Nested FFI packages use the same form, such as `use go:my_app/ffi/env`.

```
my_app/
├── ard.toml
├── go.mod
├── main.ard
└── ffi/
    └── env.go
```

```go
// ffi/env.go
package ffi

import (
	"fmt"
	"os"
)

func RequiredEnv(name string) (string, error) {
	value, ok := os.LookupEnv(name)
	if !ok {
		return "", fmt.Errorf("missing environment variable: %s", name)
	}
	return value, nil
}
```

```ard
use go:my_app/ffi

fn home_dir() Str!Error {
  ffi::RequiredEnv("HOME")
}
```

Project-local Go packages exposed to Ard should live under `ffi/`. Keep these packages small and use them to translate Go-specific shapes into Ard-facing APIs when direct imports are not enough.

## Go Import Aliases

Long or frequently used Go import paths can be given stable aliases in `ard.toml`:

```toml
[go.imports]
vaxis = "go.rockorager.dev/vaxis"
lipgloss = "github.com/charmbracelet/lipgloss"
```

Use an alias as the first segment of a Go import. It expands to the configured path, including for nested packages:

```ard
use go:vaxis
use go:vaxis/widgets
use go:lipgloss as style
```

These resolve to `go.rockorager.dev/vaxis`, `go.rockorager.dev/vaxis/widgets`, and `github.com/charmbracelet/lipgloss`. The optional `as` clause still controls the namespace used in that Ard file; the manifest alias only abbreviates the import path.

Aliases are scoped to the Ard package that declares them. Dependencies therefore use aliases from their own manifests. A package's own project name is reserved for its `go:<project-name>/ffi` shorthand and cannot also be declared as an alias. Existing absolute Go import paths and standard-library imports continue to work. `go.mod` remains authoritative for module versions, replacements, and downloads.

## Go Struct Tags on Ard Structs

Reflection-based Go libraries often configure fields through struct tags. Attach an opaque tag to an Ard-owned struct field with `#go:<key>("<value>")`:

```ard
struct QMDConfig {
  #go:yaml("global_context,omitempty")
  global_context: Str,

  #go:validate("required")
  name: Str,
}
```

The generated Go declaration composes these entries with Ard's automatic JSON tags:

```go
type QMDConfig struct {
    GlobalContext string `json:"global_context" yaml:"global_context,omitempty"`
    Name          string `json:"name" validate:"required"`
}
```

The key uses Ard identifier syntax. The attribute accepts exactly one positional static string, and different keys may be stacked on one field. A key may appear only once. `#go:json` is reserved; use [`#json`](/guide/structs#json-field-metadata) to change JSON behavior.

Tag values are deliberately opaque. Ard safely quotes and emits them but does not validate options such as YAML `flow`, validator `required`, or ORM directives. The consuming Go library owns those semantics and errors. These tags do not add encoding behavior for Ard runtime types; use a project FFI adapter when a library needs representation changes in addition to field metadata.

## Direct Go Types

Exported Go named types can appear directly in Ard signatures and fields.

```ard
use go:net/http as gohttp

struct RequestBox {
  raw: &mut gohttp::Request,
}

fn status(resp: &mut gohttp::Response) Int {
  resp.StatusCode
}
```

Ard pointer types lower to Go pointers:

- `gohttp::Response` lowers to `http.Response`
- `&mut gohttp::Response` and `&gohttp::Response` both lower to `*http.Response`

A Go function that returns or accepts `*T` imports with `&mut T`, because Go code may write through the pointer. A `&mut T` can be passed where Ard expects `&T`.

## Go Arrays, Slices, and Maps

Go slices map to Ard lists (`[T]`), Go maps map to Ard maps (`[K:V]`), and Go fixed-size arrays map to Ard fixed-size arrays (`[T; N]`). The length is part of a fixed array's type, just like in Go.

```ard
use go:crypto/sha256

let bytes = "hello".bytes()
let digest: [Byte; 32] = sha256::Sum256(bytes)
let zero: Byte = 0
let first = digest.at(0).or(zero)
```

Named Go slice and map types, such as `sort::IntSlice` or `http::Header`, keep their Go name but behave like the list or map they are defined as, following Go's assignability rules. An Ard list or map with the same shape is accepted where the named type is expected, and a named value is accepted where the Ard list or map is expected. Named values also support the ordinary list and map methods and `for ... in`:

```ard
use go:sort

fn total(values: [Int]) Int {
  mut sum = 0
  for value in values {
    sum = sum + value
  }
  sum
}

fn main() {
  let nums: sort::IntSlice = [3, 1, 2]
  let sum = total(nums)
  for n, i in nums {
    // ...
  }
}
```

Ard does not implicitly convert through containers. If a Go API needs `[Byte]` and you have `[Int]`, write the transformation explicitly with `Byte::fit(...)` so allocation and truncation are visible in source.

## Pointer arguments and exact Go ABI

Go `[]T` and `map[K]V` parameters accept ordinary Ard lists and maps:

```ard
use go:sort
use go:strings

let words = ["a", "b"]
let joined = strings::Join(words, ",")

let numbers = [3, 1, 2]
sort::Ints(numbers)
```

Go has no read-only slices or maps, so the Go function may write elements or entries. Those writes are visible through the Ard list or map and any copies sharing its storage. Passing a pointer, such as `sort::Ints(&mut numbers)`, is also accepted and documents the intended mutation at the call site.

Go `*T` parameters require a `&mut T` pointer, because Go can write through them. Create Go structs that are passed by pointer as pointers:

```ard
use go:strings

let builder = &mut strings::Builder{}
try builder.WriteString("hello") -> err { panic(err) }
```

At the Go boundary:

- a representable single-level Go `*T` receives the current `*T` pointer;
- exact Go `*Interface` parameters remain unsupported;
- multi-level pointers can flow only from an already compatible foreign pointer value; Ard cannot create a pointer to a pointer;
- a Go `[]T` or `map[K]V` receives the current descriptor value, from a list, a map, or a pointer to one;
- a Go `*[]T` or `*map[K]V` requires a `&mut [T]` or `&mut [K: V]` pointer and receives the pointer to the Ard list or map descriptor;
- Go functions and channels remain ordinary values.

Each boundary copies the selected current pointer or descriptor. Later rebinding of an Ard pointer variable does not retarget a value already passed to or retained by Go. Foreign code receiving a pointer may replace its pointee; this is part of the explicit FFI trust boundary.

A `Slice<T>` view projects to a compatible Go `[]T` parameter, with capacity restricted to the view's visible length. It does not satisfy Go `*[]T`: replacing that descriptor would violate the fixed-length `Slice<T>` contract. Convert the view with `to_list()` when a pointer-to-slice API must be used.

## Numeric Conversions

Numeric conversions are spelled as static functions on the **target** type, and
the spelling depends on whether the conversion can lose information. `from`
compiles only for lossless pairs, so a conversion that can lose information
always announces itself with `try` (checked) or `fit` (forced). Most lossy
pairs accept either; integer → float conversions only accept `fit`, and
conversions into `Rune` only accept `try`:

| spelling | meaning | result |
| --- | --- | --- |
| `T::from(x)` | lossless — every source value is exactly representable | `T` |
| `T::try(x)` | checked — reports `none` when the value does not fit | `T?` |
| `T::fit(x)` | forced — wraps, rounds, or saturates | `T` |

Targets include the bare sized scalars (`Int64`, `Uint32`, `Float32`, …), the
default scalars (`Int`, `Float64`, `Rune`), and foreign named scalar types (a
Go named type whose underlying type is numeric, like `time::Duration`).

```ard
use go:time

fn every(ms: Int) time::Duration {
  // Int -> Int64 is lossless.
  time::Duration::from(ms) * time::Millisecond
}

// Int -> Uint32 may not fit, so it must say which behavior it wants.
let page: Uint32 = Uint32::fit(count)
let checked: Uint32? = Uint32::try(count)
```

Using the wrong spelling is a compile error that names the right one:

```ard
Uint32::from(count) // error: Uint32 cannot hold every Int value
                    // use `Uint32::try` for a checked conversion
                    // or `Uint32::fit` to convert anyway
```

### What each tier guarantees

`try` reports `some` only when the value survives unchanged. A float source
must also be finite and integral, so `Int::try(2.5)`, `Int::try(nan)`, and an
out-of-range value are all `none`.

`fit` always produces a value: integers wrap like Go's `T(x)`, floats round,
and a float converted to an integer **saturates** at the target's bounds with
`NaN` becoming `0`. Go leaves that last case implementation-defined; Ard
defines it.

Converting an integer to a float can round but never fails, so it has no `try`:

```ard
let ratio = Float64::fit(total) // Int -> Float64 rounds above 2^53
```

### Platform-sized types

`Int`, `Uint`, and `Uintptr` are 32 or 64 bits depending on the platform. A
conversion is only lossless if it holds everywhere, so `Int` counts as 64 bits
when it is the source and 32 bits when it is the target. That is why
`Int64::from(n: Int)` compiles while `Int32::from(n: Int)` does not, and why
`Int::try(x: Int64)` is checked even though it never fails on a 64-bit host.

### Runes

A `Rune` is always a valid Unicode scalar value, so nothing may manufacture an
invalid one. `Rune` has no `fit`: only `Byte` widens into it losslessly, and
every other source must be checked.

```ard
let a = Rune::from(byte)          // lossless
let maybe = Rune::try(code_point) // none for surrogates or values past 0x10FFFF
```

Because every `Rune` is a valid scalar, a `Rune` widens losslessly into any
type that holds its range, including `Uint32` and `Float64`.

### Literals

A numeric literal adopts the target and is range-checked at compile time, so it
is always lossless and always uses `from`:

```ard
Uint8::from(200) // ok
Uint8::from(300) // error: Integer literal 300 overflows Uint8
Uint8::fit(300)  // error: a literal is range-checked at compile time; use `Uint8::from`
```

Numeric literals already adopt a foreign scalar type directly in arithmetic and
annotated bindings (`let d: time::Duration = 5 * time::Millisecond`); the
conversions are for **runtime** values.

Integer Go constants are constants in Ard too. An expression made only of
literals and Go constants is evaluated at compile time and must fit its type
at every step, as Go requires:

```ard
time::Second * 10000000000000 // error: Constant value 10000000000000000000000 overflows time::Duration
Int32::fit(time::Hour * 1000) // wraps, like Int32::fit of a variable
```

### Bit flags

The [bitwise operators](/guide/types/#bitwise-operators) work on foreign named
integer types without conversion, and typed Go constants keep their named
type, so Go flag sets read as they do in Go:

```ard
use go:os
use go:vaxis

fn has_modifier(mods: vaxis::ModifierMask, flag: vaxis::ModifierMask) Bool {
  mods & flag != 0
}

fn is_dir(mode: os::FileMode) Bool {
  mode & os::ModeDir != 0
}

let mode = os::ModeDir | 493 // drwxr-xr-x
```

Both operands of `&`, `|`, and `^` must have the same type, so an untyped Go
constant (which arrives as `Int`) is converted first:
`mods & vaxis::ModifierMask::from(flag)`.

## Variadic Calls

Direct Go variadic functions and methods can be called with repeated trailing arguments. Ard expands those arguments at the Go call site.

```ard
use go:fmt

fmt::Println()
fmt::Println("hello")
fmt::Println("hello", 42, true)
```

Forward an existing list by spreading it as the final argument:

```ard
use go:os/exec as exec

let args = ["-l", "/tmp"]
exec::Command("ls", args...)

let args_pointer = &args
exec::Command("ls", args_pointer...)
```

Spread forwards the current Go slice descriptor without copying. `List<T>`, `Slice<T>`, compatible named Go slices, and pointers to those values are supported when the complete slice is assignable to the variadic tail without element conversion. For example, `[Any]` can spread into `...Any`, but `[Str]` cannot.

The Go function may retain the slice or mutate its elements; those element writes remain visible through the Ard list even when the list itself was passed without a pointer. Spread does not grant access to rebind the Ard variable or replace its descriptor.

A spread call supplies every fixed parameter positionally, followed by one final spread. It cannot use named arguments or mix individual variadic values with a spread.

Variadic elements that themselves require slice/map descriptor adaptation, such as Go `...[]T`, cannot be spread yet because that ABI distinction does not survive every first-class callable path. Pass those elements individually. Ard-native variadic function declarations remain unsupported.

## Go Interfaces

Named Go interfaces can be used as direct Go types. Ard checks assignability with Go's interface rules for direct-Go values, similar to Ard trait compatibility, while generated code keeps native Go interface values.

```ard
use go:io
use go:strings

fn read_all(reader: io::Reader) [Byte]!Error {
  io::ReadAll(reader)
}

let bytes = read_all(strings::NewReader("hello")).expect("read")
```

Interface-to-interface assignability also follows Go's rules, so a value such as `io::ReadCloser` can be used where `io::Reader` or `io::Closer` is expected when the required methods match. Go slices and maps remain invariant: `[&mut strings::Reader]` is not automatically converted to `[]io.Reader`.

At an interface destination—including Ard `Any` and named empty Go interfaces—an ordinary Ard value contributes a value copy, while a pointer contributes its pointer identity. Use `pointer.*` to deliberately select the ordinary shallow-value path instead. Every conversion copies the selected current pointer or value, so later rebinding of the Ard pointer variable is not visible through an interface value already created.

A `&T` or `&mut T` appears to Go as dynamic `*T`. `Trait` and `mut Trait` use the same native Go interface; mutable trait values widened from `&mut T` pointers therefore carry dynamic `*T` directly. Copying a trait captures its current interface value, and later rebinding of the source trait variable is not observed. Mutable trait values pass through compatible Go generic arguments, results, containers, and method constraints without a wrapper representation.

A pointer to foreign-interface storage is different: it contributes a pointer-to-interface to `Any` and requires `interface_pointer.*` when the destination needs the interface value itself.

A bare imported Go generic such as `func Identity[T any](T) T` infers a pointer argument as a pointer. If `T` is explicitly fixed to an ordinary value type, use `.*`:

```ard
let echoed_pointer = ffi::Identity(pointer)
let copied_value = ffi::Identity<User>(pointer.*)
```

Exclusively slice/map-shaped generic parameters project the exact descriptor value required by the instantiated Go signature.

Ard-defined structs can satisfy nonempty Go interfaces when their `impl` methods have Go-compatible method names and signatures. The Go backend emits receiver methods for those impls, including methods that are only needed by Go interface dispatch. Functions and closure adapters still need companion FFI wrappers.

### Go errors

Go's predeclared `error` interface maps to builtin `Error` in parameters, fields, and other value positions:

```ard
struct AppError {
  message: Str,
}

impl Error for AppError {
  fn error() Str {
    self.message
  }
}

let error: Error = AppError{message: "request failed"}
```

`Error::new("message")` creates a simple Go-compatible error. An explicit `impl Error` emits Go's `Error() string` method, so the Ard struct can be passed directly to Go APIs accepting `error`.

A Go value whose method set implements `error` is an `Error` under Go's assignability rules. As at any Go interface destination, a `&T` or `&mut T` pointer contributes Go's pointer method set, so a pointer to `os::PathError`, whose `Error` method has a pointer receiver, is an `Error`, while a plain `os::PathError` value is not:

```ard
use go:io/fs
use go:os

fn missing(path: Str) Error {
  &mut os::PathError{Op: "open", Path: path, Err: fs::ErrNotExist}
}
```

The resulting `Error` is the original Go value, with its concrete type and pointer identity, so `errors.Is` and `errors.As` see through it.

Conventional Go error returns preserve the original interface value: Go `error` becomes `Void!Error`, and `(T, error)` becomes `T!Error`. Error-returning Go callbacks use the corresponding `!Error` Ard function types. Ard functions returning `Void!Error` or `T!Error` use Go's idiomatic error return ABI and forward the underlying error value directly.

This preservation keeps sentinel identity, concrete error types, and unwrap chains available to APIs such as Go's `errors.Is`:

```ard
use go:errors
use go:io/fs
use go:os

match os::Open("missing") {
  err(error) => errors::Is(error, fs::ErrNotExist),
  ok(_) => false,
}
```

Go's sole-`error` signature is inherently ambiguous. Ard consistently treats it as `Void!Error`, so an idiosyncratic value-returning function such as `errors.Unwrap(error) error` yields a non-nil returned error through the `err(error)` arm and nil through `ok(())`. A pure Ard wrapper can expose that operation as `Error?` when desired.

Pure Ard functions returning ordinary `Error` still return an ordinary value; only an explicit `T!Error` has Result semantics. Use `error.error()` or `Result.map_err` when a message value is specifically required. String interpolation observes `Error` automatically without making it assignable to `Str`.

## Multiple Results

Go functions can return several results. Ard maps them by shape:

| Go results | Ard return type |
| --- | --- |
| `T` | `T` |
| `(T, error)` | `T!Error` |
| `(T, bool)` | `T?` |
| `(A, B, ..., error)` | `(A, B, ...)!Error` |
| any other two or more results | `(A, B, ...)` |

Everything beyond the first three rows is a [tuple](/guide/types/#tuples), which is read by destructuring:

```ard
use go:path/filepath
use go:strings

let dir, file = filepath::Split("/var/log/app.log")
let key, value, found = strings::Cut("name=ard", "=")
```

A trailing `error` is always the failure channel, so the remaining results arrive as a tuple inside a `Result`:

```ard
use go:net

fn host_of(address: Str) Str!Error {
  let host, _ = try net::SplitHostPort(address)
  Result::ok(host)
}
```

A trailing `bool` is treated as "found" only in the two-result `(T, bool)` shape. After two or more values it stays an ordinary `Bool` element, as in `strings::Cut` above, because Go does not reserve it to mean that the other results are valid.

The same mapping applies to Go methods, callbacks, and interface methods. An Ard function that returns a tuple is a Go function with multiple results, so an Ard closure can be passed where Go expects a multi-result callback, and an Ard type can implement an interface such as `io.RuneReader`:

```ard
use go:io

struct Letters {
  text: Str,
}

impl io::RuneReader for Letters {
  fn read_rune() (Int32, Int)!Error {
    Result::ok((65, 1))
  }
}
```

A tuple stored in a variable, field, or collection is a Go anonymous struct with fields `V0`, `V1`, and so on. Only a function's return spreads it into separate Go results.

## Struct Field Reads

Exported Go struct fields use ordinary dot syntax. Field names match Go exactly, including casing.

```ard
use go:image as image

fn min_x(rect: image::Rectangle) Int {
  rect.Min.X
}
```

Pointer-typed hops preserve Go behavior. If an intermediate pointer is nil, the generated Go selector may panic.

```ard
use go:net/http as gohttp

fn request_path(req: &mut gohttp::Request) Str {
  req.URL.Path
}
```

## Struct Field Writes

Assignments to exported Go fields also use ordinary field syntax. The target must be writable: a `mut` binding, or a value reached through a `&mut` pointer. Methods with Go pointer receivers need a `&mut T` receiver.

```ard
use go:net/http as gohttp

fn mark_ok(resp: &mut gohttp::Response) {
  resp.StatusCode = gohttp::StatusOK
}
```

Scalar values use the same direct-Go conversion and range-check rules used at Go call boundaries.

## Struct Construction

Construct direct Go structs with keyed literals.

```ard
use go:image as image

let point = image::Point{X: 10, Y: 20}
let partial = image::Point{X: 7} // Y receives its Go zero value, 0
let rect = image::Rectangle{
  Min: image::Point{X: 0, Y: 0},
  Max: image::Point{X: 80, Y: 24},
}
```

Generic Go structs support explicit type arguments and inference from supplied fields. Given a Go type such as:

```go
type Box[T any] struct {
  Value T
}
```

Ard can construct it either way:

```ard
let explicit = ffi::Box<Str>{Value: "hello"}
let inferred = ffi::Box{Value: "hello"}
```

Use explicit type arguments when omitted fields leave a type parameter uninferred. Supplied type arguments and fields must satisfy the Go type's constraints.

Rules:

- any subset of exported, Ard-visible fields may be provided;
- omitted fields receive their Go zero values;
- field names must match exported Go field names exactly;
- unexported fields cannot be set;
- exported embedded fields use their declared field name; promoted child-field shorthand is not supported;
- unsupported field types reject the literal.

Prefer Go constructors or companion wrappers for structs whose zero value is unsafe or whose invariants live in unexported fields.

## Optional References

Optional pointers are written with grouping:

```ard
use go:net/http as gohttp

let missing: (&mut gohttp::Request)? = Maybe::new()
```

Use `(&mut T)?` when an Ard API intentionally models an optional pointer. Direct-Go pointer fields and pointer-returning calls are not automatically wrapped in `Maybe`; Go pointer values remain `&mut go::T` and preserve Go nil behavior.

Use `pointer.*` when an ordinary Go value is required. This makes a shallow value copy and panics with Go's normal behavior when the foreign pointer is nil. In contrast, `unsafe::cast<T>(boxed_pointer)` is a fallible checked conversion and returns `none` for nil.

## Checking for Nil

Use `ard/unsafe::is_nil` when you need to test a Go value for nil without adding a new Ard `nil` literal.

```ard
use ard/unsafe
use go:net/http as gohttp

fn request_path(req: &mut gohttp::Request) Str {
  match unsafe::is_nil(req.URL) {
    true => "",
    false => req.URL.Path,
  }
}
```

`unsafe::is_nil` is a compiler-backed stdlib intrinsic. It returns `false` for values whose Go representation cannot be nil.

The argument expression is evaluated before `is_nil` runs. For example, `unsafe::is_nil(req.URL)` can still panic first if `req` itself is nil.

## Unsafe Interop Blocks

Use `unsafe { ... }` as an explicit escape hatch around direct Go operations that may panic. If the block's final value has type `T`, the unsafe block has type `T!Str`.

```ard
use go:net/http as gohttp

fn request_path_or_default(req: &mut gohttp::Request) Str {
  try unsafe {
    req.URL.Path
  } -> _ {
    ""
  }
}
```

`unsafe` recovers panics in the same goroutine and converts them to `Str` errors. It does not undo partial mutation, and `break` is currently rejected inside unsafe blocks.

## Current Limits

Direct Go interop is intentionally incremental. Current limitations include:

- embedded/promoted Go fields are not resolved through promotion;
- Ard functions and closures cannot implement Go callback-shaped interfaces directly yet;
- exact Go `*Interface` parameters are unsupported;
- pure Ard cannot construct multi-level Go pointers—an exact compatible foreign pointer must already exist.
