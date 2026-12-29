# 0094: Pass Lists to C as Arrays

## Status

Accepted

## Context

ADR 0092 maps a C `T *` parameter to `&mut T`: one value, which C may read
and write. Many C functions take an array as a pointer to its first element
and a count beside it:

```c
void nt_set_glass(int count, const double *panes);
void nt_access_commit(const long *top, int top_count);
int sqlite3_bind_blob(sqlite3_stmt *, int, const void *, int, void (*)(void *));
```

Ard has no way to pass a list there. nanotech works around it with C
helpers that take one value per call and call the real function at the end
(`ffi/host/lists.c`, nanotech's ADR 0049): more C, a call per element, and global
buffers that must survive callbacks into Ard. The same gap appears for C
that returns an array, which Ard can only hold as a `c::Pointer`.

An Ard list is a Go slice, and `&mut [T]` a pointer to one, so C can read a
list's elements in place: Go's `unsafe.SliceData` gives a pointer to the
first, and cgo allows passing Go memory to C for the length of a call when
that memory holds no Go pointers.

## Decision

### A list where C takes `T *`

Where a C parameter is `T *`, Ard accepts a list of `T`, `&mut [T]`, `&mut T`
or a `c::Pointer`:

```ard
use c:ffi/maths

// double sum(const double *xs, int n);
let xs = [1.0, 2.0, 3.5]
maths::sum(xs, 3)   // 6.5
```

- **`[T]` is copied** for the call, as a `Str` is, so C never writes to a
  list Ard thinks is unchanged. Use it for input arrays. A list literal takes
  the C element type, as a lone number does: `[3, 1, 2]` passes as
  `[Int32]` where C takes `int *`.
- **`&mut [T]` is passed in place.** C reads and writes the list's own
  elements during the call, as with `&mut T`. Use it for buffers C fills:

  ```ard
  // void fill_squares(double *out, int count);
  mut squares: [Float64] = [0.0, 0.0, 0.0, 0.0]
  maths::fill_squares(&mut squares, 4)   // squares is now [0.0, 1.0, 4.0, 9.0]
  ```

  C cannot change the list's length, and must not keep the pointer after
  the call returns, which cgo forbids.
- A read-only reference, `&T` or `&[T]`, does not pass: C may write through
  any `T *`, since cgo does not keep `const`.
- The count is an ordinary argument: Ard does not guess which parameter
  holds it. A list too long for the count's C type is the program's to
  check, as with any integer conversion.
- An empty list passes a pointer C must not read. A `c::Pointer`, such as
  an array C allocated, passes as it is, and `c::null()` passes NULL where C
  allows it.
- `T` must be a type C can hold without Go pointers: a number, `Bool`, a C
  struct from a `use c:` import, or `c::Pointer`. A `[Str]`, a list of Ard
  structs, or a list of lists is an error at the call, as is a list of
  another number type: `[Int]` does not pass where C takes `int *`.

### Reading an array from C

`c::list<T>(p, count)` copies `count` elements from the C array at `p` into
a new list, as `c::string(p, length)` copies bytes:

```ard
// double *make_range(int n);
let range = maths::make_range(4)
let values = c::list<Float64>(range, 4)   // [0.0, 1.0, 2.0, 3.0]
c::free(range)
```

It panics when `p` is NULL and `count` is not zero, or when `count` is
negative. As with strings, nothing is freed implicitly. Its type argument
must be a type C can hold, as above; `c::list<Str>` is an error.

### Exports

An `#export`ed function cannot take a list, since C passes a pointer and a
count. It takes a `c::Pointer` and an integer and copies with `c::list`.

### Not included

- **`char **` from `[Str]`,** such as `argv`. Each string would need its own
  temporary C string; it can follow the same copy rule later.
- **Fixed-size arrays in structs** stay as ADR 0092 left them.
- **Inferring the count** from a list, or pairing a pointer and count
  parameter into one Ard parameter. The C signature gives no reliable way to
  tell which parameter counts which pointer.

## Consequences

- nanotech's `lists.c` and its global buffers go away; `host.ard` passes
  lists directly.
- A `[T]` argument costs one copy per call. A program that passes the same
  large array often can pass `&mut` to share it instead.
- The generated Go binding takes a `T *` parameter as a type parameter
  constrained by `ard/c`'s `Array[E]` (`*E | []E | *[]E | C_Pointer`), as
  `char *` already takes `Chars`. Its `CArray` helper passes a value's or a
  `&mut` list's own memory, and a copy of a plain list; cgo allows Go memory
  with no Go pointers in it for the length of the call. The checker needs no
  new rule for the call: Go's constraint decides what passes. It only words
  the error for ard/c's constraints in Ard's terms, rejects read-only
  references, which Go sees as the same `*T`, binds a list literal's type to
  a list of the element type so the call's argument check checks the literal
  against it, and checks `c::list`'s type argument, which no Go constraint
  can express.
- A C function with a `T *` parameter is generic in Go, so it can no longer
  be used as a function value, as one with a `char *` parameter already
  could not.

## Alternatives considered

- **Always pass in place.** No copy, but C could change a `let` list, which
  Ard's types promise does not change. `Str` already copies for the same
  reason.
- **Always copy, and copy back after the call.** Gives `&mut [T]` the same
  effect without sharing memory during the call, at two copies per call;
  sharing is what C expects of a buffer, and cgo permits it for the call.
- **A dedicated `c::Array<T>` type** owning C memory. Useful for arrays C
  keeps after the call, but heavier than the common case needs; `c::Pointer`
  with `c::list` covers reading them.
