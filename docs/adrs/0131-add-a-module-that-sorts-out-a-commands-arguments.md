# 0131: Add a module that sorts out a command's arguments

## Status

Accepted

## Context

A native program gets its arguments as a list of strings from
`env::args()`. Fifteen command-line tools were written against that, and
each needed the same thing first: to tell `-l` from `-n 5` from a file's
name. They shared a file of their own for it, which every other program
with arguments would have had to write again.

What the languages Ard draws on offer:

- Go: `flag` in the standard library. Flags are registered one at a
  time and each writes into a variable. It reads `-name` and `--name`
  alike and has no short flags that combine, which is why most Go
  commands of any size use something else.
- Rust: none in the standard library. `clap` derives a parser from a
  struct's fields and their attributes.
- Zig and Odin: none in the standard library; `std.process.args` and
  `os.args` give the list.
- Python: `argparse`, where options are added one at a time to a parser
  that also writes the usage.

Deriving the parser from a struct, as Ard does for JSON, was considered.
A struct says what type each option's value has, which is worth having.
It does not say that `-n` is short for `--lines`, or what to write
beside either in the usage, and Ard has no attributes to hang those on.

## Decision

`ard/cli`, written in Ard and the same on every target:

- **A `Command` is told its flags and options one at a time**:
  `flag(short, long, about)` and `option(short, long, value, about)`.
  Either name may be left empty.
- **`parse(args)` gives an `Args` or the first thing wrong**: an unknown
  flag, an option with no value, a value given to a flag. It prints
  nothing and does not end the program; the caller decides both.
- **It reads what the tools every system has read**: `-l`, `-lw`,
  `-n 5`, `-n5`, `--count 5`, `--count=5`, `--` to end the options, and
  a lone `-` as an operand. Flags and operands may be mixed.
- **What was given is asked for by either name**: `has`, `value`, the
  last when there were several, and `values` for all of them. The
  operands are `rest`.
- **`usage()` writes the usage from what the command was told**, so the
  two cannot disagree. `--help` is a flag like any other, for the
  command to add and to act on.
- **A value is text.** Turning it into a number is `Int::parse`, as for
  any text, and saying what was wrong with it is the command's.

It takes a list rather than reading `env::args()` itself, so it has no
need of the native target and can be tested with a list.

## Consequences

- A flag is named by a string where it is added and again where it is
  asked for. A name that is mistyped in `has` is false, not an error.
- There are no subcommands. A program that has them looks at its first
  argument and gives the rest to that command's own `Command`.
- The module follows the ownership rules (ADR 0095), so a program built
  without the collector frees what it makes.

## Related

- `docs/adrs/0095-adopt-single-owner-values-for-native-programs-without-a-collector.md`
- `docs/adrs/0100-give-native-programs-their-streams-arguments-and-signals.md`
