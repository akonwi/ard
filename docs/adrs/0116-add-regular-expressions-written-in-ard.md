# 0116: Add regular expressions written in Ard

## Status

Accepted

## Context

Ard had no regular expressions. The `sql` package found `@name` parameters
with Go's `regexp` through `go:regexp`, and Cooper's documentation pulled
headings out of HTML the same way; neither builds for the native target.
The command-line tools written in Ard need them for `grep`, `sed` and `awk`,
and `sd` could only replace text as it is written.

The languages Ard draws on:

- Go: `regexp`, RE2's syntax, with no backreferences or lookaround so that
  a search takes time in step with the text. `MatchString`,
  `FindStringIndex`, `FindAllString`, `FindStringSubmatch`,
  `ReplaceAllString` with `$1` and `${name}`, `Split`, `QuoteMeta`; each
  also for `[]byte`.
- Rust: `regex`, the same guarantee and nearly the same syntax; `is_match`,
  `find`, `find_iter`, `captures`, `captures_iter`, `replace_all`, `split`,
  `escape`; bytes in a separate `regex::bytes`.
- Blood: `pkg/regex`, the same default, with POSIX dialects and a PCRE
  engine besides; spans rather than strings.
- Odin: `core:text/regex`, with no backreferences.

Zig's standard library has none. All of them give the leftmost match, and
of those the one the pattern prefers (leftmost-first); POSIX tools give the
longest.

## Decision

`ard/regex` is part of the standard library every target shares, written in
Ard. Its syntax and its answers are those of Go's `regexp`.

```ard
fn compile(pattern: Str) Regex!Str
fn escape(text: Str) Str

impl Regex {
  fn matches(text: Str) Bool
  fn find(text: Str) Match?
  fn find_all(text: Str) [Match]
  fn captures(text: Str) Captures?
  fn captures_all(text: Str) [Captures]
  fn replace_all(text: Str, with: Str) Str
  fn split(text: Str) [Str]
  fn matches_bytes(data: Slice<Byte>) Bool
  fn find_bytes(data: Slice<Byte>) Span?
  fn find_all_bytes(data: Slice<Byte>) [Span]
  fn captures_bytes(data: Slice<Byte>) [Span?]?
}

struct Match { start: Int, end: Int, text: Str }
struct Span { start: Int, end: Int }
// Captures: get(index) Match?, named(name) Match?, size() Int
```

- The syntax is RE2's: classes (POSIX ones too), `\d \w \s \b`, greedy and
  lazy repeats up to 1000, numbered and named groups, `(?i)`, `(?m)`,
  `(?s)`, `(?U)`, `\Q...\E`. Backreferences, lookaround and Unicode classes
  such as `\p{L}` are refused when the pattern is compiled.
- Matching is leftmost-first. `find_all` passes over an empty match right
  after another match, `replace_all` expands `$1`, `${1}`, `$name`,
  `${name}` and `$$`, and `split` keeps Go's edge cases, all as Go does.
- `.` and classes take a whole character; `\d`, `\w`, `\s` and `\b` are
  ASCII, as in Go. `(?i)` folds case as `Str.to_lower` and `Str.to_upper`.
- A compile error names what is wrong and the byte: ``missing closing ) at
  byte 4 of `(?i)(ab` ``.
- The `_bytes` methods take bytes that need not be UTF-8: a byte that is not
  part of a character is one character that only `.` and negated classes
  match. A `Regex`'s `names` names the groups `captures_bytes` gives by
  number. Replacing and splitting bytes are left until something needs them.
- Left out: a replacement computed by a function, a replace-first,
  `find_at`, the leftmost-longest mode, and Unicode classes.

## Implementation

`std_lib/regex.ard` parses a pattern to a tree, compiles it to a flat
program (Thompson's construction) and runs a Pike VM over bytes, which finds
a match and its groups in one pass. As Go does, `x*` is compiled as `(x+)?`
when `x` can match nothing, so a group in it keeps its one empty pass. The
bytes every match starts with are searched for first, and a pattern that
must start at the start of the text is tried there only. One VM serves all
the searches of a `find_all` or `replace_all`.

The module follows the ownership rules (`native.sharedOwned`), so a program
with the collector off frees what it makes.

Tests: `internal/regexcases` writes a program of 400 random patterns and
texts with Go's answers for each, which both targets run
(`TestRegexAgreesWithGo`); `native/testdata/cases/regex.ard` covers the API,
templates, bytes, case folding and refused patterns on both targets; and
`native/testdata/nogc/regex.ard` runs it with the collector off. While it
was written, 22,000 random cases agreed with Go.

On 10 MB of log lines, against Go's `regexp` (ms, native / Go): a literal
`ERROR` 10 / 4, `(?i)timeout` 124 / 170, `\w+@\w+\.com` 249 / 274,
`id=(\d+)` found 37 / 37 and replaced 65 / 42. A lazy DFA, the step Rust and
Blood take next, waits for a program that needs more.

Found along the way, and fixed in their own commits:

- The ownership check let `xs[i]` be taken out of its collection (returned,
  or passed where it is kept), which freed the element twice with the
  collector off. It is now refused as `xs.at(i)` is.
- The interpreter called a function of the standard library when a script
  had one of the same name.

## Consequences

- `grep`, `sed` and `awk` can be written, taking RE2 syntax as `grep -E` and
  `sed -E` users mostly write it; a tool that wants POSIX BRE translates it.
- `sql` and Cooper can use `ard/regex` in place of `go:regexp`.
- A pattern's braces are written twice in an Ard string, `` `\d{{4}}` ``,
  since `{` starts an interpolation; the same holds for `${{name}}` in a
  replacement.
- The interpreter cannot yet run the module: its `slice` gives a copied list
  rather than a `Slice<T>?`.

## Related

- ADR 0072: Tier numeric conversions by lossiness
- ADR 0111: Add JSON written in Ard
- ADR 0114: Read and write elements by index
