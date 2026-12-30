# 0092: Call C Through `use c:`

## Status

Accepted

Corrected: the table under "Names and types" said plain `char` is `Int8`
and `unsigned char` is `Uint8` on every platform. Plain `char` has always
followed the platform's C, as cgo and the clang reader do: `Int8` where
C's `char` is signed, `Byte` where it is unsigned, as on arm64 and other
ARM Linux. An 8-bit unsigned type is `Byte`. This is a correction of the
documentation, decided by Akonwi, not a change of behaviour.

## Context

Ard reaches C only through Go. A project that needs C writes a Go package
under `ffi/` with `import "C"`, a cgo preamble, and a Go function for every C
function it calls, converting each argument and result. C that calls back
into Ard goes through Go functions marked `//export`.

nanotech is the reference case. Its `ffi/host` package is about 700 lines of
Go between Ard and a 57-line C header, `host.h`, implemented in
Objective-C for macOS and iOS (about 2,300 lines of `.m`). The Go side:

- forwards about 20 calls from the core to the host (`nt_run`,
  `nt_request_frame`, `nt_set_cursor`, ...), converting `Str` to `char *`
  and back, and freeing what it allocated;
- exports 23 callbacks from the host to the core (`ntOnFrame`, `ntOnKey`,
  ...), which build a Go `Event` value and pass it to a handler set by
  `Run`;
- splits code by platform with build tags, and keeps state such as the
  handler and a clipboard fallback.

opus (tree-sitter and its grammars) and kit (tree-sitter, libghostty) have
the same layer for C libraries. A project that only wants to call an
installed library, such as sqlite3, has to write it too.

ADR 0091 gave Ard a C compiler for each platform it builds for and turns cgo
on when a program needs it. That is what `use c:` builds on: the go command
still compiles and links the C, but Ard writes the glue.

### What cgo can tell Ard

A spike (Go 1.27.5, Xcode clang) generated a Go package that includes a
header and calls each C function the program uses with no arguments, then
loaded it with `go/packages`, as the checker loads Go packages today. The
type errors from the calls are ignored; cgo still declares each function with
its full signature:

```
_Cfunc_nt_run     func(p0 *_Ctype_char, p1 _Ctype_double, p2 _Ctype_double) (r1 _Ctype_void)
_Cfunc_nt_center  func(p0 _Ctype_struct___0, p1 _Ctype_struct___0) (r1 _Ctype_struct___0)
_Cfunc_nt_sum     func(p0 *_Ctype_long, p1 _Ctype_int) (r1 _Ctype_int)
_Ctype_struct___0 struct{x _Ctype_double; y _Ctype_double}
_Ctype_nt_cursor  uint32         _Ciconst_NT_TEXT, _Ciconst_NT_VERSION  untyped int
_Cvar_nt_count    *_Ctype_int
```

This works with whatever C compiler ADR 0091 chose for the platform, gcc
included, because cgo asks the compiler itself. It loses `const`, parameter
names, comments, and the types of function pointers (`*[0]byte`). A name the
header does not declare fails the whole package, with an error naming it.

## Decision (proposed)

### Importing C

`use c:` imports C in one of two forms.

**A library**, by a name the project declares in `ard.toml`. Ard calls the
library's functions directly; no wrapper code or directory is needed:

```ard
use c:sqlite3
```

```toml
[c.sqlite3]
pkg_config = "sqlite3"
```

`pkg_config` names the pkg-config package that supplies the compiler and
linker flags, as cgo's `#cgo pkg-config:` does. A library without a `.pc` file names its headers
and flags instead:

```toml
[c.sqlite3]
headers = ["sqlite3.h"]
ldflags = ["-lsqlite3"]
```

With `pkg_config`, the headers default to `<name>.h`; `headers` overrides
them. Headers are included in the order listed, with `#include <...>`, so
they are found on the compiler's include path, extended by `cflags` such as
`-I/opt/homebrew/include`.

**Project C**, by a directory under the project's `ffi/`, the same boundary
ADR 0035 sets for Go:

```ard
use c:ffi/host
```

The directory holds headers and, optionally, C and Objective-C sources.
Every header directly in it is included, in name order, and its `.c`, `.m`
and `.cc` files are compiled into the program, as cgo compiles the files
beside a Go package. It needs no entry in `ard.toml` unless it needs flags.

A name with a `/` is a directory; a name without one is a library declared in
`ard.toml`. Either takes `as` to rename it, and the default name is the
library's name or the directory's last element (`sqlite3`, `host`).

### Flags

Each import's flags live in the same `ard.toml` table, keyed by the name in
the `use` line, and can be selected by platform with the names ADR 0082 uses:

```toml
[c."ffi/host"]
cflags = ["-fobjc-arc"]
ldflags = ["-framework QuartzCore", "-framework Metal"]

[c."ffi/host".platforms.darwin]
ldflags = ["-framework AppKit"]

[c."ffi/host".platforms.ios]
ldflags = ["-framework UIKit"]

[c.sqlite3.platforms.darwin]
cflags = ["-I/opt/homebrew/opt/sqlite/include"]
ldflags = ["-L/opt/homebrew/opt/sqlite/lib"]
```

A platform table adds to the import's own flags. Minimum OS versions stay in
`[platforms]` (ADR 0091), not here.

A dependency's `[c]` table configures that dependency's own imports, unlike
its `[platforms]` table (ADR 0091): an Ard library that wraps sqlite3
declares the library once, and projects that use the wrapper don't repeat it.

A library is named in `ard.toml` rather than by its header in the `use` line
(`use c:<sqlite3.h>`): the name is shorter, covers libraries with several
headers, and keeps everything about the library in one place. Project C's
flags live in the same table, rather than in a file in its directory, so
every C import is configured the same way.

### Names and types

C declarations are used by their C names under the import's name:
`host::nt_run("nanotech", 800.0, 600.0)`, `sqlite3::sqlite3_open(path, db)`. The checker resolves only the
names a program uses, through the generated package above, so it needs no C
parser.

C types map to Ard types:

| C | Ard |
| --- | --- |
| `char` | `Int8` where C's `char` is signed, `Byte` where it is unsigned (arm64 and other ARM Linux) |
| `signed char`, `unsigned char` | `Int8`, `Byte` |
| `short`, `int`, `long`, `long long` and unsigned | `Int16`, `Int32`, `Int64`... by the platform's sizes |
| `float`, `double` | `Float32`, `Float64` |
| `_Bool` / `bool` | `Bool` |
| `size_t`, `uintptr_t` | `Uint`, `Uintptr` |
| enums | their integer type, with constants as values |
| structs, by value | an Ard struct with the same fields, copied across |
| `T *` parameter | `&mut T`, or `c::Pointer` for `void *`, `char *` and incomplete types; `&mut c::Pointer` for `T **` |
| `T *` result or field | `c::Pointer`, since C may return NULL and Ard cannot know what it points into |
| `char *` parameter | `Str`, copied to a temporary C string freed after the call, or `c::Pointer` |
| `void *` used as context, or `uintptr_t` | `c::Handle<T>` where the program says so (see below) |
| function pointer | an `#export`ed Ard function (below) |
| macros that are integer or float constants | constants |

`long` and `size_t` follow the target platform, as `Int` does today.

A constant from a macro has no C type, so, as an untyped constant does in Go,
it takes the integer type its context expects when its value fits:
`rc == sqlite3::SQLITE_OK` compares with `rc`'s `Int32`. This holds for
untyped Go constants too, such as `math::MaxInt8`.

`c::Pointer`, `c::Handle` and the functions below come from a module the
compiler provides, `ard/c` (`use ard/c`).

A `c::Pointer` is opaque to Ard: it can be stored, compared with
`c::is_null(p)`, and passed back to C. `c::null()` is NULL. In Go it is a
named `unsafe.Pointer`, and Ard reads Go's `unsafe.Pointer` as
`unsafe::Pointer`, so a pointer from C passes to a Go API that takes one,
and back, converted where one is passed for the other. nanotech hands the
Metal layer from `nt_metal_layer()` to wgpu this way:

```ard
gpu::SurfaceDescriptorFromMetalLayer{Layer: host::nt_metal_layer()}
```

C's types do not say who owns a returned `char *`: nanotech's `nt_clipboard`
and `nt_resource_dir` return strings the caller must free, and other
functions return strings the callee keeps. So a returned `char *` is a
`c::Pointer`, and the program says what to do with it:

```ard
let p = host::nt_clipboard()
let text = c::string(p)   // copies the NUL-terminated string; Maybe, None for NULL
c::free(p)
```

`c::string(p, length)` copies a given number of bytes instead.
`c::free` calls C's `free`. Nothing is freed implicitly, and Ard reads no
ownership annotations from headers.

### Calling Ard from C

A top-level Ard function marked `#export` is callable from C under its own
name, or under the name the attribute gives, with C types:

```ard
#export
fn nt_on_ready() {
  ...
}

#export("ntOnFrame")
fn on_frame(time: Float64) {
  ...
}
```

Ard's function names are already C names, so the name is needed only to
follow a C convention, as nanotech's camelCase callbacks do. C has one
namespace for the whole program, unlike Ard's modules, so two exports with
the same C name are an error, reported at both.

Its parameters and result must have C types from the table above, written
as such rather than through an alias. Ard declares every export to C in a
generated header, `ard_export.h`, that a project C directory's sources
include (`#include "ard_export.h"`). The header is written from the
exports as the source declares them, before checking, because checking
compiles those sources. This replaces the 23 `//export` functions in
nanotech's Go.

An exported function can also be passed where C takes a function pointer,
as C libraries take callbacks (`qsort`'s comparator, `sqlite3_exec`'s row
callback):

```ard
#export("ard_compare")
fn compare(a: c::Pointer, b: c::Pointer) Int32 { ... }

stdlib::qsort(items, count, size, compare)
```

A function pointer is a `c::Pointer` to Ard, and only a reference to an
exported function itself converts to one, as its C address: not a
function that is not exported, nor a value that holds an exported one. A
closure goes through a handle and an exported function that takes it, as
below. cgo does not keep the types of
function pointers, so the compiler cannot check that the export's signature
matches the one C expects; as with a handle's type, that is the program's
word.

Global exports suit callbacks C makes to the program as a whole, as
nanotech's host does. For callbacks tied to a value, such as a closure that
C code calls back later, C holds the closure through a handle and passes it
to an export, which calls it:

```ard
use ard/c
use c:ffi/events

let handler = fn(code: Int32) { ... }
let handle = c::handle(handler)  // c::Handle<fn(Int32)>
events::listen(handle)           // C keeps it, and calls on_event with it

#export
fn on_event(code: Int32, context: c::Handle<fn(Int32)>) {
  context.value()(code)
}

// When C will not call back again:
handle.delete()
```

A `c::Handle<T>` keeps an Ard value of type `T` alive and stands for it in
C, which may store it and pass it back any time. A handle is passed where C
takes `void *` used as an opaque context, or `uintptr_t`, and an export
takes and returns one as `void *`, the type C's callbacks give a context.
`value()` returns the Ard value, and `delete()` releases it; a handle that
is never deleted keeps its value alive for the life of the program. The
type `T` is the program's word, which C cannot check.

A handle's identity is an address in a block of address space Ard
reserves with no memory behind it (`mmap` with `PROT_NONE`, or
`VirtualAlloc` with `MEM_RESERVE`), one byte per handle, with the value in
a table keyed by that address. Go's own `runtime/cgo.Handle` numbers
handles from 1, and Go must not hold such an integer as a pointer: the
garbage collector and stack copier reject a pointer-typed value such as 1.
A reserved address is a valid pointer in Go, outside its heap, and a valid
integer in C, so the same handle passes as either. Addresses are never
reused, so a handle that was deleted, whether Ard or C still holds it,
stays invalid rather than standing for a later handle's value; it costs a
byte of address space, not memory.

### Platforms

A C import, like any `use` line, can be limited with `#platform` (ADR 0082).
nanotech's Apple host would be imported only on Apple platforms, with Ard
code for other platforms beside it:

```ard
#platform(darwin)
use c:ffi/host
```

### How it builds

For each C import Ard generates a Go package in its cache: a cgo
preamble with the flags (including `#cgo pkg-config:`) and `#include`s, a
project directory's sources, a Go function per C function the program calls,
converting values as above, and Go `//export` functions for Ard's exports. cgo
allows only declarations in the preamble of a file with `//export`, so the C
the package defines, such as the functions that return the addresses of
exports, goes in a file of its own. The checker sees the C names as the import's members; in
the Go package each is the C name after `C_`, so that Go exports it, and the
generated code uses those names. The ard/c package and each import's package
are Go modules written once, to directories named by their content, and given
to the go command as replaced dependencies, as dependencies' Go modules are.
Everything else is the Go build of ADRs 0090 and 0091, which turns cgo on for
the package and chooses its C compiler. The checker resolves names and types
from the same package, so the check and the build agree.

### Not in this decision

- **`use objc:`.** Objective-C classes, messages, blocks and autorelease pools
  are the next ADR. This one makes nanotech's host callable from Ard without
  Go, with its Objective-C still behind a C header.
- **Go 1.28's `cgobindings`.** It binds prebuilt C libraries without a C
  compiler, but not C or Objective-C sources, and Ard pins Go 1.27. It may
  later let library imports (`use c:sqlite3`) skip the C compiler, since they
  have no sources to compile.
- **Listing a header's declarations,** for completions in the language
  server. Resolving through cgo needs the names first; listing them needs a
  C parser or clang. Completions can come later.
- **Unions, bit fields, variadic C functions** (`printf`) and C arrays in
  structs beyond fixed-size ones, which cgo itself handles poorly.
- **Checking function-pointer signatures.** Reading them needs a C parser or
  clang, as listing declarations does.

## Consequences

- Projects call C without writing Go. A C library is one `ard.toml` entry and
  a `use` line. nanotech's `ffi/host` Go package becomes Ard code over
  `use c:ffi/host`, and its callbacks become `#export` functions.
- C reached through `use c:` needs a C compiler for the platform, as ADR
  0091 already requires of cgo.
- Checking a program with C imports runs cgo, which runs the C compiler; this
  is cached with the package graph, as Go imports are.
- The type mapping is only as precise as cgo's: `const` is lost, so a `const
  T *` is `&mut T`, and every `char *` parameter takes a `Str` or a
  `c::Pointer`, since Ard cannot tell `const char *` (a string) from
  `char *` (perhaps a buffer C writes to). A `Str` is always copied, so C
  never writes to Ard's memory.
- A typo in a C name is reported by cgo; Ard locates it at the use.

## Alternatives considered

- **Read headers with clang's JSON AST.** Precise (const, names, comments)
  and can list every declaration, but needs clang at check time; Linux hosts
  often have only gcc, and the AST for system headers is large.
- **A C parser in Go** (such as `modernc.org/cc`). Needs no compiler to read
  headers, but must reproduce each platform's predefined macros and system
  headers to get sizes and declarations right, which cgo gets from the
  compiler for free.
- **Keep C behind hand-written Go.** Works today; the cost is the glue layer
  this ADR removes.
