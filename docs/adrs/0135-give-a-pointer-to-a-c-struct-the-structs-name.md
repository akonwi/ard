# 0135: Give a Pointer to a C Struct the Struct's Name

## Status

Accepted

## Context

ADR 0092 maps a C pointer to a struct that C does not complete, such as
sqlite3's `sqlite3 *` and `sqlite3_stmt *`, to `c::Pointer`. Every such
pointer is then the same Ard type, so nothing stops a program passing a
statement where a database is expected:

```ard
mut db = c::null()
sqlite3::sqlite3_open("t.db", &mut db)
mut stmt = c::null()
sqlite3::sqlite3_prepare_v2(db, "select 1", -1, &mut stmt, c::null())
sqlite3::sqlite3_close(stmt)   // compiles, and closes a statement as a database
```

An earlier design for the native target gave such a pointer a type of its
own: "a pointer to a struct is a handle with the struct's name". It also
made a pointer that may be NULL a `Maybe`, which is not taken up here.

Programs written against ADR 0092 hold, pass, store and return these
pointers as `c::Pointer`. Every one of them must still compile and behave
the same.

## Decision

### The type

A pointer to a struct or union that C does not complete is a *typed
pointer*. It is named by the struct under the import: `sqlite3::sqlite3`,
`sqlite3::sqlite3_stmt`. The struct has no value of its own in Ard, so the
name is free for the pointer. On main, naming such a type was an error.

These are not `c::Handle<T>`, which is an Ard value C holds. This ADR calls
them typed pointers to keep the two apart.

The type is defined by C's declarations, so any reader of headers gives the
same one. The same rule names every C struct and union an import reaches,
complete or not, by value or through a pointer:

- **Identity** is the struct's or union's tag: `struct sqlite3`. A struct
  without a tag, `typedef struct { int r; } color_t, Color`, is identified
  by itself, which its typedefs name. Two types are the same exactly when
  they are the same struct in the same import. A typedef and the struct it
  names are therefore one type under every spelling: `store::ticket` and
  `store::struct_ticket` for `typedef struct ticket {...} ticket`.
- **Name**, used in messages and signatures, is chosen from the typedefs
  that name the struct *directly*:
  1. the typedef whose name is the tag's own, `sqlite3` for `typedef
     struct sqlite3 sqlite3`;
  2. otherwise the first of them in byte order: `Widget` for `typedef
     struct _Widget Widget`, `Color` for `color_t, Color`, `Node` for
     `typedef struct node node_t; typedef struct node Node`;
  3. otherwise the tag as Ard spells it: `struct_tag` for `struct tag`,
     `union_blob` for `union blob`.

  Byte order breaks ties because it depends only on the names, not on the
  order of declarations, which headers and readers do not agree on. Every
  other spelling, the tag and each other typedef, names the same type in
  source.
- A typedef names a struct directly when its type is the struct itself. A
  typedef of a pointer, `typedef struct cursor *cursor_ref`, or of another
  typedef, `typedef Widget Widget2`, does not. The pointer typedef is the
  typed pointer it names where C uses it, and its own name stays a
  `c::Pointer`, as on main. The typedef of a typedef, `typedef const Color
  Shade` included, is another spelling of the struct.
- A typedef named like a tag, `typedef struct odd {...} struct_pair`,
  neither names nor spells a struct: cgo reads `C.struct_pair` as `struct
  pair`, so `struct_pair` under the import is the tag, as on main.
- A typedef the program also uses as a constant, function or variable of
  the import, as a later `#define Widget 123` makes it, is skipped as a
  name, so that the binding never declares two things under one name.

`compiler/cimport/testdata/c-names` holds a header and the view of it these
rules give (`cimport.NamesView`). The cgo reader and the clang reader are
both tested against it, and any other reader of headers should be.

A typed pointer is a plain value that may be NULL, as a `c::Pointer` is.
`c::null()` makes one and `c::is_null(p)` tests one. NULL is not mapped to
`Maybe`. A typed pointer is not compared with `==`, which `c::Pointer`
does not support either.

### Where they appear

| C | Ard |
| --- | --- |
| `T *` parameter, `T` incomplete | `T`, or a `c::Pointer` |
| `T **` parameter | `&mut T`, `[T]`, `&mut [T]` (ADR 0094), or a `c::Pointer` to the array |
| `T *` result | `T` |
| `T *` struct field, and fixed arrays of them | `T`, `[N]T` |
| `T ***` and deeper | as before |
| `void *`, `char *`, function pointers | as before |
| pointer to a complete struct `S` | as before: `&mut S` and the rest of ADR 0094 for a parameter, `c::Pointer` for a result or field |

`c::list<sqlite3::sqlite3>(p, count)` reads an array of them, since C holds
them as it holds any pointer.

An `#export`ed function may take and return typed pointers. `ard_export.h`
declares them `void *`, as it does `c::Pointer`, since the header is written
before checking and C converts any `T *` to `void *` without a cast.

A C function used as a value, rather than called, keeps `c::Pointer`
parameters. On main, `[sqlite3::sqlite3_close, sqlite3::sqlite3_finalize]`
is a list of `fn(c::Pointer) Int32`, and with typed parameters it would
mix two function types. A call checks its arguments against the typed
parameters.

### Conversions

- A typed pointer is a `c::Pointer` wherever one is expected:
  `c::is_null(db)`, `c::free(p)`, a `void *` parameter, or a Go API that
  takes `unsafe::Pointer`.
- A `c::Pointer` is a typed pointer wherever one is expected, unchecked, as
  C converts `void *` to any `T *`: `mut db: sqlite3::sqlite3 = c::null()`.
- A pointer to one struct is not a pointer to another (below). To convert
  one on purpose, as C programs cast `GtkWindow *` to `GtkWidget *`, go
  through `c::Pointer`: `let p: c::Pointer = window`, then
  `let widget: gtk::GtkWidget = p`.

`c::Pointer` points to no struct in particular, so the checker treats it as
the same type as every typed pointer, in either direction and inside other
types (`&mut c::Pointer`, `[c::Pointer]`, `Maybe<c::Pointer>`). A program
that passes `&mut c::Pointer` where C takes `sqlite3 **` still compiles.
The relation is not transitive: `c::Pointer` matches both `sqlite3` and
`sqlite3_stmt`, which do not match each other.

### Pointers to different structs: an error, or a warning

Results and fields are typed, so a program gets typed pointers without
writing their types:

```ard
mut db: sqlite3::sqlite3 = c::null()
sqlite3::sqlite3_open("t.db", &mut db)
let parser = ts::ts_parser_new()      // ts::TSParser
ts::ts_tree_delete(parser)            // warning: ts::TSParser where C expects ts::TSTree
```

On main every one of those values was a `c::Pointer`, so a program could
pass a pointer C returned as one struct where C takes another, or keep two
in one list. Some such programs are bugs. Others are casts C programs
make on purpose. Every one of them compiled, and still must.

Whether two typed pointers to different structs are an error depends on
where their types came from:

- **Declared** types are written in Ard source: an annotation, a parameter
  or field of an Ard function or struct, a type argument. If either side is
  declared, a pointer to another struct is an **error**. No program on main
  can write such a type.
- Types **from C** are those of C's results, fields and parameters, and of
  bindings inferred from them. If both sides are from C, the value passes as
  a `c::Pointer`, as it did on main, with a **warning**.

The warning is given where such values meet:

- an argument to a C function, including `&mut` of one or a list for
  `T **`, and a typed pointer where C takes `char *` or a pointer to an
  array;
- a field of a C struct, in a literal or written;
- a list literal, `match` arms and `if` branches, whose type is then
  `c::Pointer`;
- a `mut` binding reassigned;
- an argument to an Ard generic function whose parameter an earlier
  argument bound.

Elsewhere, such as in a map literal, they meet silently as `c::Pointer`. The
warning reads:

```
warning: Pointers to different C structs
  |   ts::ts_tree_delete(parser)
  |                      ^^^^^^ this points to `ts::TSParser`, not `ts::TSTree`
  = `ts::TSParser` is passed where C expects `ts::TSTree`; they point to
    different C structs, so it passes as a c::Pointer. Both types come from C
    declarations, so this is a warning; a later release will make it an
    error. To convert between them on purpose, annotate the value as
    `c::Pointer`, such as `let p: c::Pointer = ...`.
```

The names alone do not show where a type came from, so the message says
why it is only a warning, and how to mark a cast. Annotating as
`c::Pointer` silences it.

**The warnings are meant to become errors** in a later breaking release.
The fix each one needs is the annotation it names.

### How it is built

The binding (ADR 0092) declares one Go type per struct, under its name,
and an alias of it for each other spelling the program uses. For a struct
C does not complete, the type is an alias of a new alias in ard/c. It
writes signatures and fields with the name:

```go
// ard/c
type Opaque = C_Pointer

// the package for `use c:sqlite3`
type C_sqlite3 = ardc.Opaque
type C_struct_sqlite3 = C_sqlite3

func C_sqlite3_close(p0 C_sqlite3) int32 { ... }
func C_sqlite3_open[T0 ardc.Chars, T1 ardc.Array[C_sqlite3]](p0 T0, p1 T1) int32 { ... }
func C_sqlite3_db_handle(p0 C_sqlite3_stmt) C_sqlite3 { ... }

// a complete struct: `typedef struct ticket { int id; } ticket`
type C_ticket struct { C_id int32 }
type C_struct_ticket = C_ticket
```

An alias is the same type in Go, so the generated Go and the cgo calls are
unchanged. go/types keeps alias chains, export data included, so the
checker reads an alias that ends in `ardc.Opaque` as a typed pointer, and
takes a struct's name from the Go type at the end of the chain.

cgo spells a struct by its tag, `struct sqlite3 *`, even where the header
wrote a typedef, and declares only the typedefs a program names. So Ard
compiles the import's headers once more, with the C compiler and flags cgo
uses to read types (`CC`; cgo's own flags, with those it adds for clang;
`CGO_CPPFLAGS`; pkg-config's cflags, run as the go command runs it;
`CGO_CFLAGS`; the import's own and platform flags with `${SRCDIR}`
expanded; `-I` on its directory; cgo's flags for the target machine; `-I
.` in the package directory) and after cgo's prolog, with DWARF debug
information for every type, and reads each typedef and the type it names
from the object. It turns off LTO, as cgo does, and split DWARF, so the object
holds the information. A test runs both compiles through a C compiler
that logs its arguments and compares them. That compile replaces the cgo
pass main ran to ask for the typedef with the tag's own name. It runs
only when the import's declarations reach a struct or union.

- If that compile or the reading fails where cgo succeeded, the import's
  structs are named by their tags, as before this rule, and the checker
  warns once at the `use` saying why. Checking does not fail.
- A compiler that writes CodeView beside DWARF, as `zig cc` does for
  Windows, names a struct without a tag by its first typedef, and cgo then
  spells it by a tag C never declared. Ard compiles a probe for each such
  tag, finds the ones that do not exist, and treats their structs as
  untagged, so they are named as on every other target. Where C also
  declares a struct with that tag, cgo has already read the two as one,
  so a program whose declarations reach either is an error that says to
  give the unnamed struct a tag, rather than one struct's layout used for
  the other. A program that reaches neither resolves as before.

The clang reader, used by the native target, reads the same typedefs from
clang's AST and applies the same rule.

In the checker a typed pointer is the `c::Pointer` type with the struct it
points to attached (`ForeignType.CPointee`), and whether Ard source declared
it. The lowering to AIR drops both, so AIR and every backend see a
`c::Pointer`. A target that reads C without Go builds the same checker type
from the header itself, by the rules above.

## Consequences

- Pointers to C structs are checked without annotations. A statement where
  a database is expected is reported at the call, as a warning between
  values C typed and as an error once one side is declared.
- Every program written against ADR 0092 compiles and runs as before. Where
  it mixes pointers to different structs, it now prints warnings, each
  naming the annotation that marks the cast.
- The same type name can be an error in one place and a warning in another.
  The message explains why.
- Messages name the C struct: `expected sqlite3::sqlite3, found
  sqlite3::sqlite3_stmt`.
- Checking a program that reaches C structs compiles the import's headers
  once more, to find their typedefs (twice on a toolchain that writes
  CodeView).
- **One program shape stops compiling.** A union that lists two spellings
  of one C struct and matches on each:

  ```ard
  type Either = store::ticket | store::struct_ticket
  match e {
    store::ticket => "typedef",
    store::struct_ticket => "tag",
  }
  ```

  On main the two spellings were different types, so this compiled and
  ran. Now they are one type, as an Ard struct and its alias are, so each
  pattern is ambiguous: `Invalid match pattern`, "qualify the union member
  type". The old behaviour cannot be kept without making the spellings two
  types again, which is the bug this rule fixes: a `store::ticket{...}`
  literal would not pass where C takes `struct ticket`. This is a
  deliberate exception to "every program on main still compiles", decided
  by Akonwi. `TestAUnionOfTwoSpellingsOfOneCStructCannotMatchOnThem` pins
  it. The fix is to list the struct once.

## Alternatives considered

- **Typed parameters only (A).** Results and fields stay `c::Pointer`, and
  a program gets typed pointers by annotating them. Strictly compatible and
  simpler, with no warnings, but an unannotated program is checked no more
  than on main, and APIs that return handles, such as tree-sitter's, need an
  annotation per value.
- **Typed results and fields, with errors (B).** Checks unannotated code
  strictly, but rejects programs that compile on main: those that mix
  pointers C returned for different structs, the fix for each being a
  `c::Pointer` annotation. This is where D leads once its warnings become
  errors.
- **Opt into typed results per import in `ard.toml` (C).** Compatible, but
  it makes two dialects of the same import and puts a type-system switch in
  the manifest.
- **A `Maybe` for a pointer that may be NULL,** as the earlier native design
  did. Every call that takes or returns a pointer would convert, and a
  program on main passes `c::Pointer` values that would no longer fit.
- **One generic type, `c::Ptr<T>`,** for pointers to any struct, complete
  or not. It would cover complete structs too, but `T` would have to name
  a type Ard has no value of, and `sqlite3::sqlite3` reads as C does. It may
  still come for results and fields of complete structs.
- **Distinct Go types instead of aliases.** Go would check the types too,
  but a `[]C_sqlite3` is not a `[]C_Pointer`, so a list of one could not
  pass for a list of the other without a copy, and `c::Pointer` could not
  match a typed pointer inside other types.
