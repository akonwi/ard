# 0136: Call C Through `use c:` on the Native Target

## Status

Accepted

## Context

ADR 0092 lets a program call C through `use c:`, with ADR 0094 for arrays
and ADR 0135 for typed pointers. On the Go target a C import is a Go package
Ard generates (`cimport.GenerateBinding`): cgo reads the headers
(`cimport.Resolve`), the go command type-checks the package, and the checker
reads C's declarations as that package's Go types. The C is compiled and
linked by cgo.

The native target compiles Ard to C and must build without the Go toolchain
(`TestNativeTargetDoesNotFetchTheGoToolchain`). It refused `use c:` and
`#export`. A program that uses `use c:` has to mean the same thing on both
targets, so the native target follows ADR 0092's surface, not a surface of
its own.

What a C import needs, and where main's implementation assumes Go:

| Step | On main | Go assumed? |
| --- | --- | --- |
| Find the imports and the C names used | `CollectForeignImports` | no |
| Find headers and flags | `cimport.Preamble`, `manifest.CConfig` | written as a cgo preamble |
| Read the declarations | `cimport.Resolve`, a cgo probe through go/packages | yes, the toolchain |
| The checker's view | the binding, type-checked by go/packages, read as `*GoPackage` | Go's types, not the toolchain |
| AIR | foreign calls into `ard-c.invalid/...` | no |
| Calls, strings, arrays, handles | the binding and ard/c in Go and cgo | yes |
| `#export` | Go `//export` functions | yes |
| Compiling and linking | cgo and the go command | yes |

## Decision

### Read headers with clang, and check them as main does

clang reads the headers: their AST as JSON (`-ast-dump=json`), C's integer
sizes from the macros it defines, and the values of the macros a program
names from probes it evaluates. `cimport.ResolveClang` turns that into the
`cimport.Decls` cgo's reader gives. From there on, everything is main's:
`GenerateBinding` writes the same Go binding, and go/types, which the
compiler already links, type-checks it in process. The binding's `import
"C"` is answered by a package holding the import's constants, so that each
has its value. The checker reads the result with the same function it uses
for go/packages (`checker.GoPackageFromTypes`). It sees a C import as it
does on the Go target, so every rule of ADR 0092, 0094 and 0135 holds
unchanged, with the same wording.

The two readers are held to each other. `TestClangReadsWhatCgoReads` reads a
corpus of headers both ways, for every name they declare and for their
functions alone, and the clang reader passes the typed-pointer corpus of ADR
0135. Where cgo's view is a quirk, such as leaving a typedef of an unnamed
struct unnamed unless the program names it, the clang reader has the same
quirk.

Headers are read by the compiler the program is built with when it is clang
or zig. Otherwise, for a build for the system doing it, they are read by
clang or zig from the `PATH`. Without either, the import fails at its `use`
line and says what to install. A cross build through zig (ADR 0129) reads
the headers as the target sees them: `long` is an `Int32` on Windows.

### Call C from a file of the import's own

The program's own C never includes an import's headers, because their macros
would reach the code Ard writes and the runtime. Each import gets a C file of
its own, compiled with the import's flags. It includes the import's headers
and defines one function for each way the program calls one of the import's
functions. That function:

- takes values as the native target holds them;
- copies a `Str` to a NUL-terminated string that it frees after the call;
- makes the call through the runtime's `ard_c_call`;
- returns C's result.

A C pointer, whether `c::Pointer` or a typed pointer (which AIR sees as
`c::Pointer`), is held as a pointer-sized integer.

### Hold a C struct as its fields, and check that C agrees

The checker sees a C struct as the Go struct the binding declares for it,
whose fields are C's, in C's order. The native target holds the struct as a
struct of its own, with those fields in that order: the struct's mirror. A
number field is the number type the checker gives it, a pointer field is a
pointer-sized integer, an array field is a `[T; N]`, and a struct field is
that struct's mirror. The program's C lays out the mirror as C lays out a
struct of those fields, which is how C lays out most structs.

The clang reader gives the binding each struct as cgo does, laid out
from C's offsets, which clang works out for it. A bitfield is dropped, as
is a field the struct cannot hold where C does, misaligned as in a packed
struct, and a zero-sized last field, such as a flexible array. Where C
leaves more room before a field, or at the end, than Go would, the struct
has a padding field named `_`, an array of bytes, which the mirror holds
too. So a union field, which Ard holds as the union's bytes, as cgo does,
sits at C's offset, and a struct C returns keeps, in its padding, the
bytes of what it drops.

The mirror is still not laid out as C lays out an over-aligned struct, a
packed struct whose size is not a multiple of its fields' alignment, a
struct under a `#pragma pack` its header leaves in force, a struct with a
packed enum (which Ard reads as an `int`, as cgo does), or one with a
union field aligned more strictly than all its other fields. So the
import's C file
asserts, with `_Static_assert`, that C lays out each of the import's structs
the program holds as the program lays out its mirror: its size, its
alignment, and each field's offset and size. The program's layout is
written out as numbers, which the native target works out by C's rules on
the 64-bit systems it builds for. It is not a second definition of the
mirror, because the import's flags and a pragma its headers leave in force
would lay that out as they lay out the struct, and the program's own C sees
neither. A struct that fails fails the build, naming the import and the
struct:

```
native: use c:ffi/layout: Ard cannot lay out C's wide: C does not lay it out as its fields in order, at their sizes, as it does a packed or an over-aligned struct
```

The Go target refuses an over-aligned struct when it checks the binding,
with the same "Ard cannot lay out C's" wording. The native target refuses
it later, when it builds, since it checks the binding with go/types, which
cannot ask C.
The import's file checks every struct the program holds, whether or not the
program calls the import's functions, since `c::list` reads C's memory as
the mirror.

The native target uses the mirror for C's struct in these places:

- **A struct by value**: the import's file takes the mirror's address and
  copies its bytes into C's struct for the call.
- **A struct C returns**: the import's file copies C's struct into a mirror
  whose address the program passes. It copies, not assigns, because a
  struct with a `const` field cannot be assigned.
- **`&mut` of a struct**: AIR holds a `&mut` of a C struct as a Go pointer
  to its Go struct. The native target reads that pointer as the reference
  it is, so a `&mut` parameter's fields are read and written as any
  reference's are.

A struct owns nothing the program frees, so a program frees no C struct,
whether or not the collector is on.

### Pass a list as a C array

A `T *` parameter takes a list as ADR 0094 says:

- **A list** is copied into C memory for the call and freed after it.
- **A `&mut` list** passes the list's own elements, which C reads and writes
  in place. The list keeps them alive for the call, as the calling fiber's
  stack keeps the list. Its elements are never in memory the collector
  scans, since no type C holds has a pointer the collector follows.
- **An empty list** is never NULL. C gets a zeroed element of its own,
  which is what the Go target passes.
- **`&mut` of one value**, a number or a struct, passes the value's own
  address, as the Go target does, so two `&mut` of one value are one
  pointer to C.

The import's file also asserts that the type each pointer parameter points
at has the size the program holds its elements at, and needs no stricter
alignment, so a list of packed enums, or a pointer to an over-aligned
typedef, is refused as their structs are.

C writes to memory the collector may read while C runs. The collector
scans a `&mut` value's box, or the struct it is a field of, and the
fiber's stack, where the import's file keeps the call's arguments and its
result. The collector only reads that memory, and it reads it
conservatively, so a word it reads as C writes it can only keep an object
alive for one more collection. The alternative is to copy a `&mut` value
to C memory and back. That would make two `&mut` of one value two
pointers, which means something different from the Go target.

`c::list<T>(p, n)` copies `n` elements from `p` into a new list, with the
Go target's checks: it panics on a negative count, or on NULL with a count
other than zero. It also panics on a count whose bytes are more than half
of what the system can address. Elements are laid out as the program holds them, so a list of
structs is a list of mirrors.

A C call keeps its worker, as a cgo call does, and the worker counts as
stopped for the collector while C runs, so a long call never holds up a
collection. C is given only memory the collector does not manage, or that
the calling fiber's stack keeps alive. A virtual clock stands still during
the call, and a program waiting on C is not reported as deadlocked. There is
no new manifest key.

A project directory's `.c` files, and the import's own file, are compiled
with the import's `cflags`, not with the flags of Ard's own C. The program
is linked with the import's `ldflags`, and with `pkg_config`'s flags when the
build is for the system doing it. Their objects are kept as the program's
are, under a key that holds every C file in the directory at any depth, so a
change to a nested header compiles them again.

### What the target calls C with

The first slice covered:

- `use c:ffi/<dir>` with C sources;
- `use c:<library>` with `headers`, `cflags`, `ldflags` and per-platform
  tables;
- calls over every integer type, floats and `Bool`;
- enumerators, and macros for numbers and strings;
- `Str` for `char *`;
- `&mut` of a number for `T *`;
- `c::Pointer` and typed pointers;
- `c::null`, `c::is_null`, `c::string` and `c::free`.

The second slice adds:

- C structs by value, returned, through `&mut`, and as fields of structs;
- lists and `&mut` lists for `T *`;
- `c::list`.

ADR 0137 adds `#export`, Ard functions as function pointers, and
`c::Handle`.

Everything else is refused by name. Refusing is better than building a
program that is wrong:

| Refused | Why |
| --- | --- |
| a struct C lays out other than as its fields in order | the program's C cannot lay out its mirror as C does |
| C++, Objective-C and assembly sources | the native build does not yet compile them |
| `pkg_config` in a build for another system | its flags are for the system doing the build |

The cgo-imposed limits of ADR 0092 stay on both targets, though clang could
lift some: no variadic functions, no `const`, no function-pointer
signatures, and no `C.malloc`. The same program means the same thing on
either target.

### What changes in main's code

All of these are additions. None changes what a Go-target build does:

- `cimport/clang.go`: the clang reader;
- `cimport/flags.go`: an import's flags and include lines, as `Preamble`
  chooses them, for a build that runs the C compiler itself;
- `checker/go_package_types.go`: `GoPackageFromTypes`, `ExportHeader`, and
  `ForeignImportPrimer`, an interface a resolver of its own implements to be
  primed with the program's foreign imports;
- `checker/checker.go`: `primeGoResolver` primes such a resolver. Resolvers
  that do not implement it, including the go/packages resolver and the
  language server's, are left as they were.

## Alternatives considered

- **Read declarations as cgo does**: compile probes and read their DWARF
  and the compiler's errors. This works with gcc as well as clang, and
  matches cgo's quirks by construction. The reader would be several times
  larger, and every check would compile probes. Since `Decls` is the
  boundary, this reader can replace the clang one later if machines with
  only gcc matter.
- **A checker representation of C that does not go through Go's types.**
  This would be cleaner in the long run, and could keep `const` and
  function-pointer signatures. But it would either duplicate ADR 0092 and
  0094's rules in a path only the native target takes, or rework main's
  checker for both targets.
- **Include the headers in the program's C.** This is simpler, but the
  headers' macros would reach the code Ard writes.
- **The surface this branch had before** (ADR 0105 there): `Maybe` for
  pointers and `c::Str`. Programs would mean different things on the two
  targets.

## Consequences

- A native project calls its C, or a library's, with no Go toolchain, and
  the checker tells it what the Go target would.
- Checking a native program that uses `use c:` needs clang or zig. Building
  one that does not still needs only a C compiler.
- Handles and C calling Ard came in a later slice (ADR 0137), which
  answers whether the main fiber stays on the process's main thread (AppKit
  needs it), which stack C runs on, and how a callback from a thread C made
  reaches a fiber.
- Main's code gains a second reader of headers, which its own tests keep in
  step with cgo's.

## Related

- ADR 0091: Configure the C compiler for the target platform
- ADR 0092: Call C through `use c:`
- ADR 0094: Pass lists to C as arrays
- ADR 0129: Build native programs for another system with zig
- ADR 0132: Run native programs on Windows
- ADR 0135: Give a pointer to a C struct the struct's name
- ADR 0137: Let C call Ard on the native target
