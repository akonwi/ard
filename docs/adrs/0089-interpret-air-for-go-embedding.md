# 0089: Interpret AIR for Go embedding

## Status

Accepted. The initial Go embedding implementation landed in PR #651.

## Context

Go hosts need to compile and run Ard in-process without shipping a Go toolchain. A cache for `ard run` solves a different problem. ADR 0002 establishes AIR as the backend boundary.

## Decision

Lower checked AIR to an in-memory bytecode program. Keep the VM independent of the Go code generator and leave the existing compilation path unchanged. Bytecode is not a persistent format or an ABI. The supported surface is Go embedding, not CLI interpretation or a REPL.

Hosts opt into individual standard library packages and register additional bindings before compiling scripts. Registration supplies both checker metadata and runtime dispatch; imports never fall back to `go/packages` or the `go` command. Compile checks scripts against host signatures before execution. The host boundary must explicitly handle Ard `Maybe` and `Result` and the Go comma-ok and trailing-error conventions. Arbitrary unregistered Go modules, `unsafe`, and Ard-defined structs implementing compiled Go interfaces are unsupported and should produce clear diagnostics.

The intended API separates reusable compiled programs from execution state. Interpreted code should preserve Ard semantics, including source-order evaluation (ADR 0078), polymorphic calls, closure captures, value copies and mutable aliases, LIFO defers, and channel and select behavior. Differential tests against the Go target should verify parity. Panics must reach the host as controlled errors or recoverable Go panics. Step limits and context cancellation should interrupt runaway Ard code and interrupt VM-managed blocking operations; they cannot preempt an arbitrary host Go function. This is not a memory or security sandbox.

## Proving experiment

The fixture in `compiler/interp` exercises structs, unions, traits, pattern matching, closures, lists, maps, `Result` and `Maybe` with typed wrappers for selected `fmt`, `strings`, and `strconv` functions. It is not a complete backend or a stable embedding API.

Median of three runs, Go on linux/amd64, AMD EPYC 9554P, `GOMAXPROCS=1`:

- Mixed script: **4.77 ms** compile and run, **0.121 ms** run only; the compile-and-run target was under 2 ms.
- Sum loop (100,000 iterations): **3.87 ms** versus **0.125 ms** in Go, about **31×**.
- `fib(25)`: **11.04 ms** versus **0.497 ms** in Go, about **22×**. Both loop benchmarks report zero allocations for either implementation.
- Isolated median times: parse **0.95 ms**, check **1.76 ms**, AIR lower **1.59 ms**, bytecode emit **0.064 ms**. The isolated benchmarks reuse the previous phase's output and are not an exact additive decomposition of end-to-end time.

The proving experiment met the VM throughput goal but missed the original startup goal. The shared frontend dominated startup time, so improving dispatch alone would not have closed the gap.

The revised mixed-script startup target is sub-5 ms. The Stage 1 median meets
it; one sample was 5.03 ms, so there is little headroom.

## Initial Go API

`NewEngine` takes `WithStdlib` and `WithStepLimit` options. `RegisterPackage`
registers checked Go function signatures and runtime adapters together.
`Compile` returns a reusable `*Program`; callers use generic methods
`Call0`, `Call1`, and `Call2` on it. Each call starts with fresh VM globals,
uses its caller's `context.Context`, and shares the registered Go functions.

Initially, host functions accept built-in scalar parameters and can return
scalars, `error`, `(T, error)` or `(T, bool)`; the latter two map to Ard
`Result` and `Maybe`. Named host types are not part of the initial implementation.
Typed calls also accept the interpreter's `Maybe[T]` and `Result[T, E]`
containers, including nested containers with supported payload types.
Interpreted async tasks share the call's budget and context. Returning from a
call cancels and joins outstanding tasks; scripts should synchronize work that
must finish. A host callback must return before its task can stop. Cancellation
or a depleted instruction budget stops script cleanup too. This differs from
ordinary Go-style panic unwinding, where `defer` runs in LIFO order.

## Validation and remaining limits

The Go target's differential test runs eight existing samples with both
backends and compares stdout. Separate interpreter tests cover named generic
function references, generic zeros, defers on failure, channel selection and
cancellation, aggregate evaluation order, and mutations through field aliases.
This is a tested subset, not a claim of full AIR parity. Named Go types,
variadic spread across host calls, and other unsupported AIR operations still
need either implementation or explicit rejection before a stable release.

The initial interpreter accepts only `Int`, `Bool`, `Byte`, `Rune`, `Str`,
and enum map keys. Other key types (including structs, references, and
`Float`) are rejected at interpreter compile time rather than using an
incorrect equality rule. A map key that is a type parameter is also rejected,
even when all calls instantiate it with supported types; generic map values
remain supported. This restriction does not change the Go target.

Final verification (same host, single Go scheduler thread, three samples per
batch): the mixed script compiled and ran in **2.60–3.41 ms** across batch
medians. In the full benchmark batch it ran in **0.071 ms** after compilation.
The final VM sum loop was **3.74 ms** vs **0.093 ms** Go (about **40×**), and
`fib(25)` was **15.72 ms** vs **0.390 ms** Go (about **40×**); all four loop
benchmarks remained allocation-free. Loop benchmarks time the low-level VM,
not an embedding call with an active execution limit.

## Compile failures and string ordering

Parse and checker failures from `Engine.Compile` and `CompileSource` can be
inspected with `errors.As(err, &compileError)` where `compileError` is an
`*interp.CompileError`. Its `Diagnostics` contain codes, severity, and source
labels for the failed phase. `Error()` is still a short first-error summary.
Other failures, such as invalid engine configuration or unsupported bytecode
operations, are ordinary Go errors. Compile does not execute host functions;
user module imports fail without loading files when there is no module resolver.

Host errors support `err.error()` and string interpolation in Ard. To order
strings without changing Ard operator semantics, opt into
`interp.WithStdlib("strings")`, import `use go:strings`, and use
`strings::Compare(a, b) < 0`. This is lexicographic byte order, not collation.

## Typed records and callbacks

`RegisterPackage` discovers exported named Go structs in function signatures;
`RegisterPackageWithTypes` can also expose named structs not used by any
callback. For a package registered as `host/search`, `use go:host/search`
exposes a Go `Match` as the Ard record `search::Match`. It is a record, not a
live Go object; it does not expose Go methods. An optional leading
`context.Context` parameter is not part of the Ard signature; the VM supplies
its execution context, including cancellation and inherited values.

Structs, slices and maps are copied in both directions. Nil slices/maps arrive
as empty collections, and empty Ard collections become non-nil Go collections;
use `interp.Maybe[T]` for absence. `interp.Maybe` and `interp.Result` can nest
with these types, as can the existing Go `(T, bool)` and `(T, error)` return
conventions. Scalars (including supported named Go scalars) use their Ard
primitive; map keys are limited to the supported comparable primitive types.
The `json` tag name specifies the Ard field name; options don't affect the
record's shape. Untagged fields retain their Go names. Unexported and `json:"-"`
fields are not exposed and are zeroed on return to Go. Embedded fields,
recursive schemas, pointers, arbitrary interfaces, and custom serializers are
not supported. Unusable field names and collisions fail registration.

`Call0`, `Call1`, and `Call2` support Ard-owned records using a Go struct with
matching field names and types (including `#json` names). Registered records
require their exact registered Go type. Calls validate the boundary schemas
before executing the script, including globals and host callbacks.

## Embedded JSON

`WithStdlib("json")` enables the virtual `use go:json` package in the
interpreter only. `json::decode<Answer>(text)` returns `Answer!Str`;
`json::encode(answer)` returns `Str`. The codec supports records, lists,
`Str`-keyed maps, `Maybe`, and `Bool`, `Str`, `Int`, `Float64`, `Byte` and
`Rune` (the last two use JSON integers). The schema must be concrete and
non-recursive. `Result`, `Any` and other unsupported types fail compilation.

Decoding is strict about JSON syntax, field names, types, missing required
fields, and duplicate or unknown keys. Errors name the path. Missing or null
`Maybe` values decode as none. `#json` controls naming and omission; skipped
fields get their type's zero when decoding and are not accepted in the input.
Encoding skips `none` only where requested and rejects unrepresentable values
such as non-finite floats or `some(none)` with an execution error.

Both directions cap JSON at 1 MiB and 64 object/array levels and charge the
execution's instruction budget for work and bytes. A depleted instruction
budget terminates the invocation instead of yielding a catchable JSON error.

## Engine options

`WithAsync(false)` rejects `use ard/async` (including aliases). Async is
otherwise enabled, as before. This option does not disable channel operations.
`WithStdout(w)` configures the opt-in `fmt` print bindings per engine. The
default is `os.Stdout`; pass `io.Discard` to suppress output. Supply a writer
safe for concurrent use if your programs can print concurrently.

`WithMemoryLimit(bytes)` bounds cumulative logical allocation charged during
one typed invocation, including its async tasks and typed boundary copies.
Zero is unlimited. Charged work includes VM stacks and container growth,
aggregate copies, string construction, and embedded JSON buffers and values.
VM allocations are charged before they occur; an exhausted budget terminates
the invocation with `ErrMemoryLimit`. It is not an exact Go heap count or a
security sandbox: the charge does not depend on garbage collection, does not
cover compilation, and cannot constrain allocations inside registered Go
callbacks or the delegated `fmt`, `strings`, and `strconv` wrappers. JSON
parser scratch space is estimated. Use process isolation when a hard memory
cap is required.
