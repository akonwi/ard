# Self-hosting stage 1: parser and formatter

Implementation plan for stage 1 of [ADR 0095](../adrs/0095-write-the-compiler-in-ard.md).

## Goal

`ard format` runs on a lexer, parser and formatter written in Ard, in the
`compiler` package. The stage is done when:

- the 650 format fixtures pass against the release binary;
- the Ard and Go implementations agree byte for byte on every file in the
  comparison corpus (below): tokens, syntax trees, parse errors and
  formatted output;
- the Ard formatter meets the performance gate;
- `ard format` and the language server's formatting use the Ard formatter.

## What we measured first

- **Size.** `parse` is 8,100 lines of Go (`parser.go` 5,500, `lexer.go`
  1,100, `ast.go` 1,100) and `formatter` 3,000 (`printer.go` 2,500). Their
  tests add 8,700 and 3,700 lines.
- **Consumers.** Nearly every Go package imports `parse`. `formatter` has
  three users: the `format` command, the language server's formatting
  (`lsp/diagnostics.go`), and the checker, whose platform diagnostics print
  declaration signatures with the full printer
  (`formatter.DeclarationSignature`, ADR 0082).
- **Layout.** An Ard package `compiler` rooted at `compiler/`, with a module
  in `compiler/parse/` beside the Go files, builds with the pinned v0.52.0
  release, and another program imports it with `use compiler`. The Go
  `parse` package and its tests are unaffected.
- **Byte loops run at Go speed.** Counting newlines in a file with
  `bytes.at(i)` or `for b in bytes` takes 9 to 13 µs per pass over 26 KB, the
  same as the plain Go loop. Go optimizes away the `Maybe` that `at` builds.
  The performance risk is in allocation (the syntax tree, tokens, strings),
  not in scanning.
- **Go can call the Ard formatter.** An Ard function returning `T!Error`
  compiles to a Go `func(...) (T, error)` that can be stored where Go
  expects one, which is how the language server will call the Ard
  formatter. Calling such a function straight from a Go struct field
  passes check but fails to build (#684); reading the field into a local
  first works.
- **Go baseline**, per pass over cooper's `examples/dashboard.ard` (966
  lines): lexing 0.6 ms and 1.6 MB allocated, parsing 2.7 ms, formatting
  20 ms. Formatting parses its input, parses its own output again as a
  safety check, and compares comments.
- **ADR 0095's corpus figure is wrong.** It calls `dashboard.ard` 75,000
  lines. The file is 966 lines; 75,500 is all 210 of cooper's `.ard` files.
  The gate uses cooper's whole source, and ADR 0095 now says so.

## Scope

In stage 1:

- the Ard lexer, syntax tree, parser and formatter;
- `ard format` in the release CLI, implemented in Ard;
- the language server's formatting, through the Ard formatter;
- a comparison tool and a CI job that runs it.

Staying in Go until stage 2, when the Go checker is deleted:

- **The Go parser**, as ADR 0095 says. A syntax change goes into both
  parsers.
- **The Go formatter**, for the checker's `DeclarationSignature`. ADR 0095
  makes the same exception for it as for the parser. The CI comparison keeps the two formatters
  identical, so a formatting change made in one fails CI until it is made
  in the other.
- `parse.HighlightSpans` (the guide), `parse.IsValidIdentifier`
  (`manifest`), `parse.CommentTexts` and `parse.ImportUses`. Their callers
  are Go.

## Design

### Modules

```text
compiler/
├── ard.toml              name = "compiler"
├── compiler.ard          root module: format(source, path), parse(source, path)
├── parse/
│   ├── token.ard         token kinds and tokens
│   ├── lexer.ard
│   ├── ast.ard           syntax tree
│   ├── parser.ard
│   └── dump.ard          canonical text form of tokens and trees
└── format/
    ├── doc.ard           the document model and its printer
    ├── printer.ard       syntax tree to document
    └── format.ard        entry point and safety checks
```

`format/` sits beside the Go `formatter/`; the names differ, so the
directories do. `parse/` holds both languages until stage 2.

The Ard code compiles with the pinned release. Language gaps found while
writing it become language issues. A fix can be used once it is released
and the pin moves to that release.

### Syntax tree

The tree is written as Ard, not translated: unions where Go uses interfaces,
`Maybe` where Go uses nil, and no shared mutable nodes. It keeps the Go
tree's node set, locations (line and column) and comment placement, because
the comparison checks trees node for node and the formatter depends on
where comments attach.

### Errors

Parse errors are user-visible: `ard format` prints each one with its
position. The Ard parser reports the same messages at the same positions,
including where error recovery resumes.

## Verification

### Comparison against the Go implementation

The comparison tool is an Ard program in `tests/differential/`. It imports
the Go parser and formatter through `use go:` and the Ard ones through
`use compiler`, runs both on each file in one process, and reports the first
difference per file. It compares, in order:

1. the token stream;
2. the syntax tree, as text from each side's `dump`, with locations;
3. parse errors: message and position;
4. formatted output, or the format error's text.

The Go side's dump is a small exported `parse.Dump`, deleted with the Go
parser.

The corpus is every `.ard` file in the repository (2,376 files, including
the 2,343 fixtures, which cover invalid sources), and the seven ecosystem
projects at pinned commits (cooper, kit, nanotech, opus, dram, dope, yoga).
The five checked out locally add 336 files and 125,000 lines. CI fetches
all seven.

The CI job runs on every change until stage 2 deletes the Go parser and
formatter, so the two stay identical while both exist.

### Tests

- The 650 format fixtures run against the release binary, once `ard
  format` switches. Before that, an Ard test runs the Ard formatter over the
  same fixture files.
- The Go parser's tests compare Go syntax trees, so they cannot test the
  Ard parser. Ard tests in `compiler/parse/` cover the same cases, written
  as source and expected dump. The Go tests stay with the Go parser.

## Performance gate

The gate measures the formatter, which is what this stage switches. It
times formatting a corpus in one process, with Go and Ard on the same
input, as the median of repeated runs. The Ard formatter may take at most
110% of the Go formatter's time:

- on cooper's whole source (210 files, 75,500 lines), and
- on the median of the ecosystem projects.

The lexer and parser are measured the same way as they land, so a miss
shows up early rather than at the end. Both sides keep the safety checks
(reparsing the output and comparing comments), so the comparison is fair.

A miss is fixed in Ard's code generation or language, as ADR 0095 says, and
the stage waits for that fix. Lowering that produces less intermediate Go
is the likely lever, since the Go toolchain is now part of Ard's pipeline.

## Milestones

Each milestone is a reviewable change.

1. **Lexer.** The package skeleton, tokens, the lexer, `dump` for tokens,
   the comparison tool's token check, and the lexer benchmark. If the
   lexer is far from the gate, stop and fix code generation first.
2. **Parser.** The syntax tree, the parser with error recovery, `dump` for
   trees, Ard parser tests, the tree and error checks, the parser
   benchmark, and the CI comparison job.
3. **Formatter.** The document model, the printer, the safety checks, the
   fixture test, the formatting check, and the gate.
4. **Switch.** The release CLI implements `format` in Ard, including
   `--check` and directory walking. The language server's formatting goes
   through a Go function value, `Format`, which defaults to the Go
   formatter. The release CLI sets it to an Ard function that calls the Ard
   formatter before it starts the server, the way it already gives cobra
   Ard functions as `RunE`. The Go
   bootstrap CLI keeps its Go formatter, whose output the comparison keeps
   identical. `AGENTS.md` and ADR 0095 are updated.

## Risks

- **Allocation.** Unions lower to Go interfaces, and a tree of them
  allocates per node. The Go parser allocates 9,000 times per pass over
  `dashboard.ard`. Milestones 1 and 2 measure this before the formatter is
  written.
- **Language bugs.** Each gap that blocks the port waits for a release.
  Releasing more often, as ADR 0095 expects, keeps the wait short.
- **Two implementations of a moving language.** Syntax and formatting
  changes during stages 1 and 2 are made twice. The CI comparison catches
  a change made only once.
