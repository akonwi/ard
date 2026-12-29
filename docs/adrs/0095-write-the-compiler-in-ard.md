# 0095: Write the Compiler in Ard

## Status

Accepted

## Context

Ard's compiler is written in Go. The overhaul that began with ADR 0090 has
four aims: a faster compiler, a better developer experience, control of the
whole compilation pipeline, and a compiler written in Ard, as pure Ard as
practical. ADRs 0090 to 0094 settled the build model the compiler will keep:

- Ard fetches a pinned Go toolchain, so users never install Go (0090).
- Ard runs Go's `compile` and `link` itself, with its own cache (0090).
- Ard configures the C compiler for the target (0091).
- `use c:` calls C directly, with lists passed as arrays (0092, 0094).

What remains is the compiler itself: about 106,000 lines of Go, and about
100,000 lines of Go tests.

| Package | Go lines | What it does |
|---|---|---|
| `checker` | 40,500 | Type checking, module and project loading, `use go:` resolution |
| `go` | 17,500 | Lowering AIR to Go source |
| `air` | 11,700 | AIR types and lowering from the checker |
| `parse` | 8,300 | Lexer and parser |
| `interp` | 6,300 | AIR interpreter for embedding Ard in a program (ADR 0089) |
| `lsp`, `lsp/analysis` | 5,800 | Language server |
| `formatter` | 3,000 | `ard format` |
| Build and tooling | 5,600 | `gobuild`, `toolchain`, `ctoolchain`, `cimport`, `manifest`, `platform` |
| Command handlers, `guide`, other | 6,000 | |

`parse` imports no other compiler package, and `formatter` imports only
`parse`.

The release binary is already an Ard program. `cli/main.ard` (about 1,200
lines of Ard) defines the commands, and calls the Go compiler packages
through `use go:`. CI builds it in two stages: `go build` makes a bootstrap
compiler from the Go source at the same commit, and the bootstrap builds
`cli/main.ard`.

Four facts shape how the compiler can move to Ard:

- **Interop runs one way.** Ard calls Go: it calls functions, builds Go
  structs, matches on Go interface types, and passes Ard functions as Go
  function values. Go cannot import an Ard library. Lowering drops public
  functions nothing calls, and the runtime is internal to each program. An
  earlier exploration of Go calling Ard ("library emit") was shelved.
- **The tests are Go.** Most compare Go values with `cmp.Diff`: parser tests
  compare AST structs, and checker tests compare diagnostics and checked
  statements. They cannot check an Ard implementation. Many start from Ard
  source, though: about 1,500 checker cases check what the checker reports
  for a program, and the Go-target tests compile and run programs and
  compare their output.
- **Some Go stays, as libraries.** Checking `use go:` needs `go/types` and
  Go's package loader. Building needs Go's toolchain, and cgo for C. A
  compiler in Ard reaches these through `use go:` like any Ard program does.
  "As pure Ard as practical" means the compiler's own logic is Ard. Go's
  standard library and `golang.org/x/tools` are libraries it uses.
- **The interpreter is a library for programs that run Ard.** ADR 0089
  built `interp` so a program can compile and run Ard in-process. Go hosts
  were its first users, but it is not only for Go: an Ard program can use
  it too. It has two halves. Its core compiles AIR to bytecode and runs it,
  reading only AIR, like the Go backend. Its host layer (about 800 lines)
  registers a host's functions through Go reflection, and describes them
  to the checker as Go packages, so it is built on the checker's types.
  Nothing outside this repository uses it, and inside it only a parity
  test does.
- **The compiler's Go module is public.** It is tagged `compiler/vX.Y.Z` so
  Go programs can import its packages. Only the release CLI does.

## Decision

### Self-hosted means the compiler's code is Ard

At the end, the `ard` binary is built from Ard source. Go code remains only
where Go is the target or a library: the runtime that generated programs
import (`compiler/runtime`), Go's toolchain, and Go packages the compiler
calls through `use go:`.

### Bootstrap from the previous release

- **Stage 0 is the previous Ard release.** The repository pins its version
  and a SHA-256 per platform. The build fetches and verifies it into
  `~/.ard/cache`, as ADR 0090 does for Go, and never uses the `ard` on the
  `PATH`.
- **The compiler on `main` must build with the pinned release.** The
  compiler can use a language feature or fix only once it has been released
  and the pin moved to that release. Blood follows the same rule.
- **CI checks for a fixed point.** Stage 0 builds stage 1 from the source,
  and stage 1 builds stage 2. Stage 1 and stage 2 then each compile the
  source again, and the Go they generate must be byte-identical. A
  difference means the compiler's output depends on which compiler built
  it.
- **No generated Go is committed.** The trust root is the last release
  whose compiler is all Go: anyone with Go can build it with `go build`, and
  each later release builds from the one before. A new platform needs no
  seed, because any release cross-compiles to it with `--platform`.

The rule applies from the first Ard stage, even while a Go bootstrap could
still build the source, so it is in place before it is needed.

### Shared tests before ported code

Before any stage is ported, behavior tests move to fixtures that any
implementation can pass:

- A fixture is an Ard program or project with expected outputs: formatted
  source, rendered diagnostics, or a program's output and exit code.
- The runner drives an `ard` binary as a subprocess, so it tests whichever
  compiler built that binary. The runner is written in Ard.
- Go tests that are source in and text out convert mechanically. Tests of
  internal Go values stay with their Go package, and are replaced by Ard
  tests when that package is ported.

Each port is also checked differentially. Over the fixtures and the
ecosystem projects (cooper, kit, nanotech, opus, dram, dope, yoga), the Go
implementation and the Ard implementation must produce byte-identical
formatted source, diagnostics, and generated Go. The generated Go is the
strongest check, because the whole pipeline ends in text.

### Port the pipeline from the front

Because Ard can call Go but Go cannot call Ard, ported stages sit in front
of Go stages. A ported stage calls the Go stages after it through `use go:`,
and builds the Go values they take as input.

1. **Parser and formatter** (11,000 Go lines). `ard format` runs on the Ard
   parser. The Go parser stays for the Go checker until stage 2, so syntax
   changes go into both parsers meanwhile. The Go formatter stays too: the
   checker prints declaration signatures with it, for platform diagnostics.
   CI keeps the Go and Ard formatters' output identical until stage 2
   deletes the Go one. This stage also measures Ard's speed for compiler
   work (see the performance gate below).
2. **Checker and AIR lowering**, with module loading, diagnostics, and the
   language server (about 59,000 Go lines). The Ard checker builds Go
   `air.Program` values for the Go backend. Before it lands, the Go code
   that stays must stop depending on the Go parser and checker:
   - Project, manifest and lock-file loading move out of the `checker`
     package. The Go backend and the command handlers use them, not the
     type checker.
   - AIR's types are split from its lowering.
   - The parser helpers other packages use (`guide`'s highlighting,
     `manifest`'s identifier check) move to a package that stays, or are
     ported.
   - The interpreter's host layer moves to Ard with the checker: a host
     declares its functions to the Ard frontend, as Ard functions, and the
     Go interpreter core calls them as Go function values.

   The Go parser and checker are deleted when this stage lands. It is the
   largest stage, and its plan will divide it.
3. **The Go backend and the interpreter's core** (about 23,000 Go lines).
   Both read only AIR, which becomes Ard types.
4. **Build orchestration and the rest**: `gobuild`, `toolchain`,
   `ctoolchain`, `cimport`, `manifest`, `platform`, the command handlers,
   and `guide`.

Each stage switches in one change, once the fixtures and the differential
check pass, and that change deletes the Go implementation it replaces. The
Go parser and formatter are the exception: the Go checker needs them until
stage 2. A stage gets an implementation plan. A new ADR is needed only if
the plan changes a decision here.

### Performance gate

A ported stage may be no more than 10% slower than the Go stage it
replaces, on the median of the ecosystem projects and on cooper's whole
source (210 files, 75,500 lines), measured as ADR 0090 measured builds.
A stage that misses the gate waits. The fix goes into Ard's code
generation or language, which speeds up every Ard program, not only the
compiler.

### Where the code lives

The compiler is an Ard package of its own, named `compiler`, and the
release CLI in `cli/` depends on it by path. Other Ard programs depend on it the
same way to embed the interpreter. A Git dependency must be a repository
root today, so Git dependencies gain a field naming a directory in the
repository:

```toml
[dependencies]
compiler = { git = "https://github.com/akonwi/ard.git", commit = "...", dir = "compiler" }
```

A program then imports it as `use compiler`, and the compiler's own modules
import each other as `use compiler/check`. The package is not named `ard`,
because `ard/` is the standard library's import root. Each stage adds its
modules to the package, beside the Go code it replaces, so `compiler/`
holds both until the port ends. An Ard package
keeps its Go dependencies in a `go.mod` at its root, and `compiler/go.mod`
is the Go compiler's module today. Stage 1's plan checks that the two can
share it. If they cannot, the Ard modules start in a sibling directory and
move into `compiler/` when the last Go stage is deleted.

When self-hosting is complete, the repository looks like this:

```text
ard/
├── compiler/                 Ard package compiler: the compiler as a library
│   ├── ard.toml, ard.lock
│   ├── go.mod, go.sum        Go libraries the compiler calls (golang.org/x/tools, ...)
│   ├── compiler.ard          root module (use compiler): check, build, format and embed
│   ├── parse/                lexer, parser, syntax tree, highlighting
│   ├── format/               canonical formatting
│   ├── project/              manifest, lock file, dependencies, module loading, platforms
│   ├── check/                type checking; use go: and use c: resolution
│   ├── diagnostics/          diagnostics and their rendering
│   ├── air/                  AIR types, and lowering checked modules to AIR
│   ├── go_target/            lowering AIR to Go source
│   ├── interp/               AIR to bytecode, the VM, and the host layer
│   ├── build/                Go toolchain, compiling and linking, C compiler, C imports, cache
│   ├── lsp/                  language server
│   ├── std/                  standard library source (ard/*), embedded
│   └── runtime/              Go source copied into generated programs, embedded; tested with go test
├── cli/                      Ard package ard_cli: the ard binary
│   ├── main.ard, commands.ard, watch.ard, guide.ard, ...
│   ├── guide/                the guide's Markdown, embedded; the website reads it here
│   └── skill/                copy of skills/ard/SKILL.md, embedded
├── tests/
│   ├── runner/               Ard package: the fixture runner
│   └── fixtures/             format, check and run fixtures
├── docs/adrs/
├── examples/
├── skills/ard/SKILL.md
├── scripts/
├── tree-sitter-ard/
├── website/
└── zed-plugin/
```

| Go package today | Ard module at the end |
|---|---|
| `parse` | `parse` |
| `formatter` | `format` |
| `manifest`, `platform`, project and lock-file loading in `checker`, `frontend` | `project` |
| `checker` (type checking) | `check` |
| `diagnostics` | `diagnostics` |
| `air` | `air` |
| `go`, `goname` | `go_target` |
| `interp` | `interp` |
| `toolchain`, `gobuild`, `ctoolchain`, `cimport`, `ardcache` | `build` |
| `lsp`, `lsp/analysis` | `lsp` |
| `std_lib` | `std` |
| `runtime` | `runtime` (stays Go) |
| `cli`, `guide`, `skill`, `version`, `main.go` | `cli/` |
| `samples` | `examples/` and `tests/` |

The only Go left in the repository is `compiler/runtime/`, which is the Go
target's code rather than the compiler's. Files embedded by a package must
be inside it, which is why the runtime and the standard library sit in
`compiler/`, and the guide and the skill in `cli/`.

## Consequences

- The compiler becomes Ard's largest program, and it exercises the
  language. Gaps it finds become language work, and speedups in code
  generation also speed up the compiler.
- Releases come more often, because the compiler can use a feature only
  after a release that contains it.
- For the length of a stage, a change to that stage's behavior is made in
  both implementations. Stage 1 duplicates the parser until stage 2 lands.
  Keeping each stage short keeps this cost down.
- Building the compiler needs the pinned release. Development commands in
  `AGENTS.md` move from `go run main.go` to a stage-0 build as stages land.
  `go test ./...` covers less over time, and the fixture runner becomes the
  main suite.
- CI builds the compiler three times for the fixed-point check, with Ard's
  build cache between builds.
- **Embedding becomes an Ard library.** Ard programs can embed the
  interpreter through `use go:` today. From stage 2 they depend on the
  compiler package instead, and from stage 3 the interpreter is plain Ard.
  Go hosts lose embedding in stage 2, when compiling source moves to Ard,
  which Go cannot call. A library-emit mode could give Go an importable Ard
  compiler later, if a Go host needs one.
- The `compiler/vX.Y.Z` Go module loses packages as they are ported. Ard
  stops tagging it when stage 2 lands.
- The guide's Markdown moves from `compiler/guide/docs` to `cli/guide`, so
  the website's content path moves with it. The repository structure in
  `AGENTS.md` follows the layout as each stage lands.

## Alternatives Considered

- **Port leaf packages first, with Go importing them.** Porting the parser
  first and having the Go checker import it needs library emit first. The
  Go checker would also consume Ard's runtime types. Porting from the front
  needs only interop that works today.
- **Write a second compiler in parallel and switch at the end.** Nothing
  would ship until the end, every language change would be made twice for
  the whole port, and the switch would be large.
- **Translate the Go mechanically,** as Go translated its C compiler. The
  idioms differ (unions, `Maybe` and `Result`, no nil, immutable bindings),
  so the result would not read as Ard. A stage may still start from a
  translation.
- **Commit the generated Go as the seed,** as the roadmap first suggested.
  It would add a large second copy of the compiler to every change. The
  release chain and cross-compiling cover every case the seed covered.

## Related

- ADR 0002: AIR as the backend boundary
- ADR 0089: interpreting AIR to embed Ard
- ADR 0090: fetching a pinned Go toolchain and running its compiler
- ADR 0091: configuring the C compiler for the target platform
- ADR 0092: calling C through `use c:`
- `cli/README.md`: how the release binary is built
