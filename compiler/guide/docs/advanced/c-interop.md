---
title: C Interop
description: Call C libraries and your project's C code with use c:, pass pointers and strings, and let C call Ard functions with #export.
---

Ard calls C directly. Import a C library or a directory of your own C with `use c:`, and call its functions by their C names. Ard writes the glue that Go's cgo would otherwise need, so a project needs no Go code to reach C.

:::caution
C is not memory safe, and Ard cannot check what a C function does with the values it is given. Ard checks the types it can see in the headers; who owns a pointer, and how long it lives, is up to the program.
:::

C imports need a C compiler for the platform being built; see [C code and Apple platforms](/guide/platforms/#c-code-and-apple-platforms).

## Importing a C Library

Declare a library in `ard.toml` with a `[c.<name>]` table, then import it by that name:

```toml
[c.sqlite3]
pkg_config = "sqlite3"
```

```ard
use ard/c
use c:sqlite3
use go:fmt

fn main() {
  mut db = c::null()
  let rc = sqlite3::sqlite3_open(":memory:", &mut db)
  if rc == sqlite3::SQLITE_OK {
    fmt::Println("SQLite", c::string(sqlite3::sqlite3_libversion()).or("?"))
  }
  sqlite3::sqlite3_close(db)
}
```

`pkg_config` names the pkg-config package that supplies the compiler and linker flags. With it, the header defaults to `<name>.h`. A library without a `.pc` file lists its headers and flags instead:

```toml
[c.sqlite3]
headers = ["sqlite3.h"]
cflags = ["-I/opt/homebrew/opt/sqlite/include"]
ldflags = ["-L/opt/homebrew/opt/sqlite/lib", "-lsqlite3"]
```

Headers are included in the order listed, as `#include <...>`, so they are found on the compiler's include path. A table can have:

| Key | Meaning |
| --- | --- |
| `pkg_config` | the pkg-config package to take flags from |
| `headers` | the headers to include; needed when there is no `pkg_config` |
| `cflags` | flags for the C compiler, such as `-I` and `-D` |
| `ldflags` | flags for the linker, such as `-L`, `-l` and `-framework` |
| `platforms` | more flags for particular platforms (see [Flags for Each Platform](#flags-for-each-platform)) |

The C standard library is a library like any other:

```toml
[c.libc]
headers = ["stdlib.h", "string.h"]
```

```ard
use c:libc

let n = libc::strlen("hello")
```

## Project C

Put your own C in a directory under the project's `ffi/` and import it by its path:

```
my_app/
├── ard.toml
├── main.ard
└── ffi/
    └── point/
        ├── point.h
        └── point.c
```

```ard
use c:ffi/point
```

Every header directly in the directory is included, in name order, and its `.c`, `.m` (Objective-C) and `.cc` files are compiled into the program. A project C directory needs no `ard.toml` table unless it needs flags, and then its table is named by its path:

```toml
[c."ffi/host"]
cflags = ["-fobjc-arc"]
ldflags = ["-framework QuartzCore"]
```

A name with a `/` is a directory under `ffi/`; a name without one is a library declared in `ard.toml`. An import is named by the library's name or the directory's last element (`sqlite3`, `point`), and `as` renames it:

```ard
use c:sqlite3 as sql
```

A dependency's `[c]` tables configure that dependency's own imports, so a project that uses an Ard library wrapping sqlite3 does not declare sqlite3 again.

## Flags for Each Platform

A `platforms` table adds flags for one platform, using the names [`#platform`](/guide/platforms/) uses:

```toml
[c."ffi/host".platforms.darwin]
ldflags = ["-framework AppKit"]

[c."ffi/host".platforms.ios]
ldflags = ["-framework UIKit"]
```

A `use c:` line can carry `#platform` like any import, with code for other platforms beside it:

```ard
#platform(darwin)
use c:ffi/host
```

## Names and Types

C declarations are used by their C names under the import's name: `sqlite3::sqlite3_open`, `point::mid`. Ard resolves only the names a program uses, by asking the C compiler, so a misspelled name is reported where it is used.

C types map to Ard types:

| C | Ard |
| --- | --- |
| `char` | `Int8` where C's `char` is signed, `Byte` where it is unsigned |
| `signed char`, `unsigned char` | `Int8`, `Byte` |
| `short`, `int`, `long`, `long long`, and unsigned | `Int16`, `Int32`, `Int64`, ... by the platform's sizes |
| `int8_t` ... `uint64_t` | `Int8`, `Byte`, `Int16` ... `Uint64` |
| `float`, `double` | `Float32`, `Float64` |
| `bool` | `Bool` |
| `size_t`, `uintptr_t` | `Uint`, `Uintptr` |
| enums | their integer type |
| structs, by value | a struct with the same fields, copied across |
| `char *` parameter | `Str` or `c::Pointer` |
| `T *` parameter, for a number, struct or pointer `T` | `&mut T`, `[T]`, `&mut [T]` or `c::Pointer` (see [Arrays](#arrays)) |
| `T *` parameter, for a struct `T` C does not complete | `T`, a [typed pointer](#typed-pointers), or `c::Pointer` |
| `void *` and other pointers | `c::Pointer` |
| a pointer result or struct field to a struct C does not complete | its [typed pointer](#typed-pointers) |
| any other pointer result or struct field | `c::Pointer` |
| integer and float macros, enum constants | constants |

`char`, `long` and `size_t` follow the platform being built for: `char` is unsigned on arm64 and other ARM Linux, so a `char` there is a `Byte`, and the `(char)200` that is `-56` on x86 and Apple's platforms is `200`. To check that code using them compiles for another platform, check for it with a C compiler for it, such as `ard check --platform linux/arm64 --cc "zig cc -target aarch64-linux-gnu" main.ard`; `--all-platforms` checks only the platforms `#platform` attributes tell apart, and cannot be given a C compiler. A struct is used through its typedef or its tag (see [Struct Names](#struct-names)), and its fields by their C names:

```c
typedef struct { double x, y; } pt;
pt mid(pt a, pt b);
void scale(pt *p, double by);
```

```ard
let m = point::mid(point::pt{x: 1.0, y: 2.0}, point::pt{x: 3.0, y: 6.0})

mut p = point::pt{x: 2.0, y: 3.0}
point::scale(&mut p, 2.0)
```

A constant from a macro has no C type, so, like an untyped constant in Go, it takes the integer type its context expects when its value fits: `rc == sqlite3::SQLITE_OK` compares with `rc`'s `Int32`.

`const` is not kept: a `const T *` parameter takes the same arguments as a `T *` one, and a `const char *` result is a `c::Pointer` like any other. A `T **` parameter takes `&mut c::Pointer` or a list of `c::Pointer`, or, for a typed pointer `T`, `&mut T` or a list of `T`.

### Struct Names

A struct or union has one type under all its spellings, whether it is complete or not: its tag and every typedef of it. `store::ticket` and `store::struct_ticket` are the same type for `typedef struct ticket { int id; } ticket`, and `gtk::GtkWidget` and `gtk::struct__GtkWidget` for `typedef struct _GtkWidget GtkWidget`. Messages and signatures use one of them as its name:

1. the typedef with the tag's own name, as `typedef struct sqlite3 sqlite3` has;
2. otherwise the first, in byte order, of the typedefs of the struct itself: `GtkWidget` for `typedef struct _GtkWidget GtkWidget`, `Color` for `typedef struct { int r; } color_t, Color`;
3. otherwise the tag: `store::struct_tag` for `struct tag`.

A typedef of a pointer, such as `typedef struct cursor *cursor_ref`, is a `c::Pointer`, and a typedef of another typedef is one more spelling of the struct. Since the spellings are one type, a union can list a struct only once for `match` to tell its members apart.

## Pointers and Strings

`ard/c` holds Ard's side of C:

```ard
use ard/c
```

A `c::Pointer` is a C pointer Ard does not look into. It can be stored, passed back to C, and checked for NULL:

```ard
let p = c::null()      // NULL
c::is_null(p)          // true
```

A `Str` passed for a `char *` parameter is copied to a C string that is freed when the call returns, so C never writes to Ard's memory. C must not keep that pointer or return it: a pointer the function returns into its argument dangles. Pass a `c::Pointer` to memory C allocated instead, for a string C keeps, returns or writes to.

An `&mut T` argument points into Ard's memory, and only for the call: C may read and write through it until it returns, but must not keep it.

A returned `char *` is a `c::Pointer`, because C's types do not say who frees it. Copy it into a `Str` with `c::string`, which is `None` for NULL, and free it with `c::free` if the caller owns it:

```ard
let greeting = point::greet("ard")
let text = c::string(greeting).or("")
c::free(greeting)
```

`c::string(p, length)` copies `length` bytes instead of stopping at the first NUL. `c::free` calls C's `free`. Ard never frees a C pointer on its own.

A `c::Pointer` is a Go `unsafe.Pointer` underneath, so it passes to a Go API that takes `unsafe::Pointer` and back:

```ard
use c:ffi/host
use go:my_app/ffi/gpu

let surface = gpu::Surface(gpu::Descriptor{Layer: host::metal_layer()})
```

## Typed Pointers

Many C libraries hand out pointers to structs they do not complete in their headers, such as sqlite3's `sqlite3 *` and `sqlite3_stmt *`. Such a pointer has the struct's [name](#struct-names) under the import, `sqlite3::sqlite3` and `sqlite3::sqlite3_stmt`, whether C takes it, returns it or keeps it in a struct field. A pointer to one struct is not a pointer to another:

```ard
use ard/c
use c:sqlite3

mut db: sqlite3::sqlite3 = c::null()
sqlite3::sqlite3_open("app.db", &mut db)
mut stmt: sqlite3::sqlite3_stmt = c::null()
sqlite3::sqlite3_prepare_v2(db, "select 1", -1, &mut stmt, c::null())
sqlite3::sqlite3_finalize(stmt)
sqlite3::sqlite3_close(stmt)   // error: expected sqlite3::sqlite3, found sqlite3::sqlite3_stmt
```

A typed pointer is a `c::Pointer` underneath, and converts to and from one wherever one is expected: `c::null()` makes one, `c::is_null(db)` tests one, and a `c::Pointer` passes where C takes a `sqlite3 *`, without a check. To convert a pointer to one struct into a pointer to another on purpose, as C casts one, go through `c::Pointer`:

```ard
let p: c::Pointer = window
let widget: gtk::GtkWidget = p
```

### Warnings

Pointers to C structs used to be `c::Pointer`s, so a program could pass one C returned as one struct where C takes another. That still compiles when both types come from C, as a result, a field or a binding inferred from one, with a warning:

```ard
let parser = ts::ts_parser_new()   // ts::TSParser
ts::ts_tree_delete(parser)         // warning: this points to `ts::TSParser`, not `ts::TSTree`
```

The value passes as a `c::Pointer`. Values like these mixed in one list, `match` or `if`, or reassigned to one `mut` binding, also warn, and are `c::Pointer`s together. If the cast is meant, annotate the value as `c::Pointer`, which silences the warning. A later release will make these warnings errors.

Once a type is written in Ard source, in an annotation or a parameter or field of your own, a pointer to another struct there is an error.

## Arrays

C passes an array as a pointer to its first element, usually with a count beside it. A `T *` parameter takes a list of `T` as that array, and the count is passed as an ordinary argument:

```c
double sum(const double *xs, int n);
void squares(double *out, int n);
```

```ard
let xs = [1.0, 2.0, 3.5]
maths::sum(xs, 3)                     // 6.5

mut out: [Float64] = [0.0, 0.0, 0.0, 0.0]
maths::squares(&mut out, 4)           // out is [0.0, 1.0, 4.0, 9.0]
```

A list is copied for the call, as a `Str` is, so C never changes a list Ard holds as unchanged. An `&mut` list is shared instead: C reads and writes the list's own elements, which suits a buffer C fills. In both cases C must not keep the pointer, or a pointer into the list, after the call returns, and cannot change the list's length. An empty list passes a pointer C must not read, and `c::null()` passes NULL. A read-only `&x` or `&list` does not pass, because C may write through any `T *`.

The list's element type must be the pointer's: a list literal takes it, so `[3, 1, 2]` passes where C takes `int *`, but a `[Int]` variable does not. Only types C can hold pass as arrays: numbers, `Bool`, `c::Pointer` and types from a C import. A `[Str]` for a `char **` parameter is not supported yet.

A `c::Pointer` in a list, or in a struct in one, is passed as it is: it should be NULL or point to memory C owns, as when it is passed alone.

`c::list<T>(p, count)` copies `count` elements of a C array into a new list. Like `c::string`, it frees nothing:

```ard
let range = maths::make_range(4)      // double *make_range(int n);
let values = c::list<Float64>(range, 4)
c::free(range)
```

`c::list` panics on a negative count, or on NULL with a count other than zero. Otherwise it trusts the pointer: it must point to at least `count` elements of the type given, so the type must match C's exactly. Use the type the [table](#names-and-types) gives for C's: `Int32` for `int`, not `Int`.

## Calling Ard from C

Mark a top-level function `#export` to let C call it. It is exported under its own name, or under the name the attribute gives:

```ard
use go:fmt

#export
fn on_code(code: Int32) {
  fmt::Println("code", code)
}

#export("ardMeasure")
fn measure(width: &mut Float64) Int32 {
  width.* = 2.5
  let n: Int32 = 4
  n
}
```

Ard declares every export in a generated header, `ard_export.h`, which a project C directory's sources include:

```c
#include "ard_export.h"

void fire(int32_t code) { on_code(code); }
```

```c
// ard_export.h, generated
void on_code(int32_t code);
int32_t ardMeasure(double *width);
```

C has one namespace for the whole program, so two exports with the same C name are an error, even from different modules. A module with exports is built into the program even if no Ard code calls into it.

`ard_export.h` declares the exports of the modules a program includes, so C code can call only those. Define the exports a C directory calls in the module that imports it, or in modules that module imports, so the module checks and builds on its own. A module that imports it, such as one that handles the events C reports, is not part of a program that starts below it.

An export's parameters and result must have these types, written directly rather than through a type alias, because the header is written before the program is checked:

| Ard | C |
| --- | --- |
| `Int8` ... `Int64`, `Uint8` ... `Uint64`, `Byte` | `int8_t` ... `uint64_t` |
| `Uint`, `Uintptr` | `size_t`, `uintptr_t` |
| `Float32`, `Float64` | `float`, `double` |
| `Bool` | `bool` |
| `&mut T`, for one of the above, as a parameter | `T *` |
| `c::Pointer` | `void *` |
| a [typed pointer](#typed-pointers), such as `sqlite3::sqlite3` | `void *` |
| `c::Handle<T>` | `void *` |

An exported function cannot be generic or a test, and cannot return a reference, which would give C a pointer into Ard's memory.

## Function Pointers

Pass an exported function where C takes a function pointer, such as a comparator or a callback, and C gets its address:

```c
void sort_values(int (*compare)(const void *, const void *));
```

```ard
use ard/c
use c:ffi/callback

#export("ard_compare")
fn compare(a: c::Pointer, b: c::Pointer) Int32 {
  callback::read_int(a) - callback::read_int(b)
}

fn main() {
  callback::sort_values(compare)
}
```

A function pointer is a `c::Pointer` to Ard. Only an exported function converts, and only when it is named directly: a function that is not exported has no C address, and neither does a variable holding one. To give C a closure, pass it through a [handle](#handles) to an exported function that calls it.

C cannot check that the export's parameters match the ones it calls the pointer with, so make them agree.

## Handles

C can hold an Ard value, such as a closure to call back later, through a `c::Handle`. A handle keeps the value alive and stands for it in C as a pointer, which C passes where it takes a `void *` context, or a `uintptr_t`. An export takes it back as a `void *`:

```c
typedef void (*visit_fn)(void *context, int value);
void each_value(visit_fn visit, void *context);
```

```ard
use ard/c
use c:ffi/callback
use go:fmt

#export
fn visit(context: c::Handle<fn(Int32)>, value: Int32) {
  context.value()(value)
}

fn main() {
  let print = c::handle<fn(Int32)>(fn(value: Int32) {
    fmt::Println("visit", value)
  })
  callback::each_value(visit, print)  // C calls visit with print
  print.delete()                      // once C will not call back again
}
```

`value()` returns the value, and `delete()` releases it. In a [native](/advanced/native-target/) project without the collector, the handle owns its value, and `value()` lends it until the statement ends: see [Handles for C](/advanced/ownership/#handles-for-c). A handle that is never deleted keeps its value alive for the life of the program. Using a deleted handle, from Ard or from C, panics. C cannot check a handle's type: an export that says it takes a `c::Handle<fn(Int32)>` trusts that C passes one.

## Setup Before main

Some C libraries must be called from the main thread, such as macOS and iOS user interfaces. On the Go target, lock `main` to it with an [`#init` function](/guide/functions/#running-setup-before-main), which runs before `main` starts:

```ard
use go:runtime

#init
fn lock_main_thread() {
  runtime::LockOSThread()
}
```

The native target always runs `main` on the main thread in a program that imports C.

## On the Native Target

A [native](/advanced/native-target/) project calls C with the same `use c:`,
and a program means the same thing on both targets. The native target
reads headers with clang or zig instead of cgo, and runs C on its threads'
own stacks. See [Calling C](/advanced/native-target/#calling-c).

## Current Limits

C interop is incremental. Current limitations include:

- C global variables, unions, bit fields and variadic functions (such as `printf`) are not supported;
- a list of strings does not pass as a `char **`;
- the language server does not complete C names.
