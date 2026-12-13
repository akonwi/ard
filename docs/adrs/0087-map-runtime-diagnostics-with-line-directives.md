# 0087: Map Runtime Diagnostics With `//line` Directives

## Status

Accepted.

## Context

Compiled Ard programs execute as Go binaries. Without source-position mapping,
every Go runtime diagnostic — panic stack traces, `--race` reports (#351),
`runtime.Caller`, and pprof profiles — names the generated Go files under
`ard-out/go/...` rather than the Ard source files the user wrote.

Go's compiler natively supports `//line filename:line` directives. A directive
at column 0 sets the logical filename and starting line for subsequent lines in
`pclntab`, which the Go runtime symbolizer reads for panics, race reports,
`runtime.Caller`, and profiles. As recorded in ADR 0076, `pclntab` survives the
`-s -w` linker flags used in development builds, so `//line` directives work in
both development and `--release` builds without DWARF.

Two compiler constraints shape how positions are threaded and rendered:

- `air.Expr` has a strict 64-byte size budget (`TestExprSizeBudget`) to keep
  lowering memory usage bounded. Source positions cannot be added to `air.Expr`.
- The Go backend renders `go/ast` with its own `sourceRenderer`
  (`compiler/go/render.go`), which emits positionless Go ASTs directly without
  `go/printer`. It also synthesizes Go code that has no 1-to-1 statement in Ard
  source (temporaries, `ard.Read` wrappers, generic specializations, function
  adapters, `async::start` goroutines, and standalone runtime helpers).

## Decision

### 1. Statement-Level Source Positions in Checker and AIR

The checker records source positions at statement and declaration boundaries:

- `checker.Program.FilePath` carries the module's source file path.
- `checker.Statement.Location` and `checker.FunctionDef.Location` carry the
  `parse.Location` of each checked statement and function declaration.

AIR carries those positions without growing `air.Expr`:

- `air.Module.SourceFile` stores the module's source file path once per module.
- `air.SourcePos` (`Line`, `Col` as `int32`, 8 bytes) is stored on `air.Stmt`
  (`Pos`), `air.Block` (`ResultPos`, for a block's trailing result expression),
  `air.Function` (`Pos`), and `air.Global` (`Pos`).
- `air.Expr` is unchanged.

### 2. `//line` Directive Emission in the Go Backend

The Go backend records a per-file `lineTable` mapping generated `ast.Decl` and
`ast.Stmt` nodes to `(file, line)` targets and passes it to `sourceRenderer`.

- Relative user source paths from `frontend.LoadModule` are joined with
  `ProjectInfo.RootPath` in the emitted `//line` directives so Go's compiler
  does not resolve them against `ard-out/go/...`. At `go build` time, the
  backend passes `-gcflags=./...=-trimpath=<rules>` (scoped to generated
  packages so Go's standard library and third-party build cache stay intact)
  to strip `ProjectInfo.RootPath` down to project-relative paths (`main.ard`,
  `src/helper.ard`) and rewrite Ard dependency roots to their package names
  (`dep/mod.ard`). Build-machine paths are never exposed in compiled binaries.
  Embedded standard library modules (`ard/...`) keep their logical paths.
- `sourceRenderer` tracks both physical and virtual line numbers. It emits
  `//line <file>:<line>` at column 0 before declarations and before statements
  in blocks, `case`/`comm` clauses, and labeled statements.
- When consecutive generated lines advance in lockstep with sequential Ard
  lines, redundant directives are omitted. When multiple generated Go statements
  come from the same Ard statement, the directive is re-emitted before each
  statement so later temporaries or calls do not drift onto `line + 1`,
  `line + 2`, and so on.

### 3. Attribution Rules for Synthetic Code

- **Temporaries and `ard.Read` wrappers**: Operand-order temporaries,
  block-expression temporaries, `try`/`match` lowering statements, and
  `ard.Read` calls are part of evaluating an Ard statement. Every Go statement
  emitted for an Ard statement (or block result) is attributed to that Ard
  statement's line.
- **Desugared loop scaffolding**: Synthetic loop counters, iteration bindings,
  and increments generated for `for` loops are attributed to the `for`
  statement's line; user statements inside the loop body retain their own lines.
- **Generic functions and methods**: Attributed to their defining Ard module's
  `SourceFile` and lines, matching where the generic body is written.
- **Function value adapters**: Inline wrapper closures (such as discarding-void
  coercions or method-value adapters) are expressions inside their enclosing
  statement and inherit that statement's line; the target function's own body
  retains its Ard lines.
- **Closures and `async::start`**: The `go` statement emitted for `async::start`
  is attributed to the `async::start` statement's line (so goroutine creation
  frames point at the spawn site). Statements inside the closure body carry
  their own Ard lines.
- **Standalone compiler-generated declarations**: Synthetic top-level declarations
  with no Ard position (the synthesized `main()` wrapper, runtime prelude
  helpers, mutable trait-ref wrappers, and the test runner) trigger a reset
  directive (`//line <goFile>:<physicalLine>`) back to the generated Go file so
  they are never misattributed to a preceding Ard declaration.

### 4. Opt-Out Flag

`//line` directives are enabled by default in all build modes (`ard run`,
`ard build`, `ard build --release`, and `ard test`). Release builds keep them
because production panic traces and profiles should also name Ard source.

Compiler developers debugging generated Go directly can suppress all `//line`
directives with the `--no-source-map` flag on `ard run`, `ard build`, and
`ard test` (consistent with `--race`), or programmatically via
`gotarget.Options{NoSourceMap: true}`.

## Consequences

- Panic traces, `--race` reports, `runtime.Caller`, and pprof profiles report
  `.ard` files and statement lines instead of `ard-out/go/...`.
- `air.Expr` stays within its 64-byte size budget, and AIR gob serialization
  preserves source positions automatically.
- Sub-statement expressions that span multiple lines in Ard map to the starting
  line of their enclosing statement (or block result). Finer expression-level
  mapping would require a side table for expressions if ever needed.
- Debugging generated Go directly with delve or inspecting generated Go line
  numbers requires passing `--no-source-map`.

## Related

- `docs/adrs/0031-go-backend-lowering-contract.md`
- `docs/adrs/0076-strip-debug-sections-from-development-builds.md`
- Issue #351 (`--race`), Issue #592
