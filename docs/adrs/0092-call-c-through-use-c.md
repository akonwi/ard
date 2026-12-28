# 0092: Call C Through `use c:`

## Status

Proposed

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
the same layer for C libraries.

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

### Importing a C directory

`use c:<dir>` imports C from a directory under the project's `ffi/`, the same
boundary ADR 0035 sets for Go:

```ard
use c:ffi/host
use c:ffi/sqlite as sqlite
```

The directory holds headers and, optionally, C and Objective-C sources.
Every header directly in it is included, in name order; its `.c`, `.m` and
`.cc` files are compiled into the program, as cgo compiles files beside a Go
package. The default name is the directory's last element (`host`).

> **Open question 1.** A directory, or a header (`use c:"ffi/host/host.h"`)?
> A directory matches `use go:` and keeps sources with their header. A
> header is closer to C and allows several imports from one directory. System
> headers and libraries (`<sqlite3.h>`, `-lsqlite3`) need one of these forms
> plus link flags either way.

### Flags

Compiler and linker flags for a C directory are declared in `ard.toml`,
selectable by platform with the names ADR 0082 uses:

```toml
[c."ffi/host"]
cflags = ["-fobjc-arc"]
ldflags = ["-framework QuartzCore", "-framework Metal"]

[c."ffi/host".platforms.darwin]
ldflags = ["-framework AppKit"]

[c."ffi/host".platforms.ios]
ldflags = ["-framework UIKit"]
```

Minimum OS versions stay in `[platforms]` (ADR 0091), not here.

> **Open question 2.** Flags in `ard.toml`, or in a small file in the C
> directory (closer to the code, and it travels with the directory when a
> dependency provides it)?

### Names and types

C declarations are used by their C names under the import's name:
`host::nt_run("nanotech", 800.0, 600.0)`. The checker resolves only the
names a program uses, through the generated package above, so it needs no C
parser.

C types map to Ard types:

| C | Ard |
| --- | --- |
| `char`, `signed char`, `unsigned char` | `Int8`, `Int8`, `Uint8` |
| `short`, `int`, `long`, `long long` and unsigned | `Int16`, `Int32`, `Int64`... by the platform's sizes |
| `float`, `double` | `Float32`, `Float64` |
| `_Bool` / `bool` | `Bool` |
| `size_t`, `uintptr_t` | `Uint`, `Uintptr` |
| enums | their integer type, with constants as values |
| structs, by value | an Ard struct with the same fields, copied across |
| `T *` | `&mut T`, or an opaque `c::Pointer` for `void *` and incomplete types |
| `const char *` parameter | `Str`, copied to a temporary C string freed after the call |
| function pointer | opaque; Ard functions reach C only through exports (below) |
| macros that are integer or float constants | constants |

`long` and `size_t` follow the target platform, as `Int` does today.

> **Open question 3.** Strings. Taking `Str` for `const char *` parameters
> covers most calls. A returned `char *` has no ownership in its type: nanotech's
> `nt_clipboard` returns a string the caller frees, and `nt_resource_dir` does too.
> Options: return a `c::Pointer` and give Ard `c::string(p)` and `c::free(p)`;
> or let the header mark ownership with an attribute Ard reads. The first is
> explicit and needs nothing new from C.

### Calling Ard from C

A top-level Ard function marked `#export` is callable from C under the given
name, with C types:

```ard
#export("ntOnFrame")
fn on_frame(time: Float64) {
  ...
}
```

Its parameters and result must have C types from the table above. Ard
declares it to C in a generated header the import's sources include. This
replaces the 23 `//export` functions in nanotech's Go.

> **Open question 4.** The exported functions are global; nanotech dispatches
> to a handler set by `Run`. Keep that pattern in Ard (a module-level mutable
> handler), or add a way for C to hold an Ard closure (a handle plus a
> callback), as cgo's `runtime/cgo.Handle` does?

### Platforms

A C import, like any `use` line, can be limited with `#platform` (ADR 0082).
nanotech's Apple host would be imported only on Apple platforms, with Ard
code for other platforms beside it:

```ard
#platform(darwin)
use c:ffi/host
```

### How it builds

For each C import Ard generates a Go package in the build workspace: a cgo
preamble with the flags and `#include`s, the directory's sources, a Go
function per C function the program calls, converting values as above, and
Go `//export` functions for Ard's exports. Everything else is the Go build of
ADRs 0090 and 0091, which turns cgo on for the package and chooses its C
compiler. The checker resolves names and types from the same package, so the
check and the build agree.

### Not in this decision

- **`use objc:`.** Objective-C classes, messages, blocks and autorelease pools
  are the next ADR. This one makes nanotech's host callable from Ard without
  Go, with its Objective-C still behind a C header.
- **Go 1.28's `cgobindings`.** It binds prebuilt C libraries without a C
  compiler, but not C or Objective-C sources, and Ard pins Go 1.27. It may
  later let pure-library imports skip the C compiler.
- **Listing a header's declarations,** for completions in the language
  server. Resolving through cgo needs the names first; listing them needs a
  C parser or clang. Completions can come later.
- **Unions, bit fields, variadic C functions** (`printf`) and C arrays in
  structs beyond fixed-size ones, which cgo itself handles poorly.

## Consequences

- Projects call C without writing Go. nanotech's `ffi/host` Go package
  becomes Ard code over `use c:ffi/host`, and its callbacks become `#export`
  functions.
- C reached through `use c:` needs a C compiler for the platform, as ADR
  0091 already requires of cgo.
- Checking a program with C imports runs cgo, which runs the C compiler; this
  is cached with the package graph, as Go imports are.
- The type mapping is only as precise as cgo's: `const` is lost, so a `const
  T *` other than `const char *` is `&mut T`.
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
