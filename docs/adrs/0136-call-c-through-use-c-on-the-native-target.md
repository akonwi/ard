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

### The first slice

This decision covers:

- `use c:ffi/<dir>` with C sources;
- `use c:<library>` with `headers`, `cflags`, `ldflags` and per-platform
  tables;
- calls over every integer type, floats and `Bool`;
- enumerators, and macros for numbers and strings;
- `Str` for `char *`;
- `&mut` of a number for `T *`;
- `c::Pointer` and typed pointers;
- `c::null`, `c::is_null`, `c::string` and `c::free`.

Everything else is refused by name. Refusing is better than building a
program that is wrong:

| Refused | Why |
| --- | --- |
| C structs, by value or through a pointer | their Ard values need a layout shared with C |
| lists for `T *`, and `c::list` (ADR 0094) | they need array passing |
| `c::Handle` | its ownership with the collector off is not decided |
| `#export`, and Ard functions as function pointers | they need C calling Ard, and that has open questions about threads |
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
- Structs, arrays, handles and C calling Ard come in later slices. C
  calling Ard needs answers first: whether the main fiber stays on the
  process's main thread (AppKit needs it), which stack C runs on, and how a
  callback from a thread C made reaches a fiber.
- Main's code gains a second reader of headers, which its own tests keep in
  step with cgo's.

## Related

- ADR 0091: Configure the C compiler for the target platform
- ADR 0092: Call C through `use c:`
- ADR 0094: Pass lists to C as arrays
- ADR 0129: Build native programs for another system with zig
- ADR 0132: Run native programs on Windows
- ADR 0135: Give a pointer to a C struct the struct's name
