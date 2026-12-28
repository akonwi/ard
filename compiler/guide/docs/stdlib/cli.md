---
title: ard/cli
description: The arguments of a command, sorted into flags, options and the rest.
---

`ard/cli` is the same on every target. It sorts out the arguments a command
was given and writes the command's usage. It reads a list of strings, so
where the arguments come from is the program's business: on the native
target that is [`env::args()`](/stdlib/env/).

```ard
use ard/cli
use ard/env
use ard/io
use ard/process

fn main() {
  let command = &mut cli::Command::new("count", "count the lines of files")
  command.operands("[file ...]")
  command.flag("v", "verbose", "name each file as it is read")
  command.option("n", "limit", "lines", "stop after this many lines")
  command.flag("h", "help", "show this")

  match command.parse(env::args()) {
    err(problem) => {
      io::print_error("count: {problem}")
      process::exit(2)
    },
    ok(given) => {
      if given.has("help") {
        io::print(command.usage())
      }
      let limit = given.value("limit").or("10")
      for path in given.rest {
        // ...
      }
    },
  }
}
```

## What is read

| Written | Read as |
|---|---|
| `-v`, `--verbose` | a flag |
| `-vq` | the flags `-v` and `-q` |
| `-n 5`, `-n5`, `--limit 5`, `--limit=5` | an option and its value |
| `-vn5`, `-vn 5` | a flag, then an option and its value |
| anything else | an operand |
| `-` | an operand, by custom the input |
| everything after `--` | operands, dashes and all |

A value may begin with a dash: `-e -x` gives `-e` the value `-x`. Flags and
operands may be mixed in any order.

## A command

| | |
|---|---|
| `cli::Command::new(name, about)` | a command, with a line about what it does |
| `command.flag(short, long, about)` | adds a flag; a name left `""` is one it does not have |
| `command.option(short, long, value, about)` | adds an option; `value` is what the usage calls its value |
| `command.operands(what)` | how the usage writes the operands: `"[file ...]"` |
| `command.parse(args)` | what was given, or what is wrong with the first argument that is |
| `command.usage()` | how the command is used, as text |

`parse` fails on a flag the command does not know (`unknown option -z`), an
option at the end with no value (`option --limit needs a value`), and a
value given to a flag (`option --verbose takes no value`).

`usage` writes the name, the line about the command, and a line for each
flag and option, in the order they were added:

```text
usage: count [options] [file ...]

count the lines of files

  -v, --verbose         name each file as it is read
  -n, --limit <lines>   stop after this many lines
  -h, --help            show this
```

Nothing is done for `--help` unless the command adds it: `parse` neither
prints nor ends the program.

## What was given

A flag or an option is asked for by either of its names.

| | |
|---|---|
| `given.has(name)` | whether the flag or option was given |
| `given.value(name)` | the value of an option, the last if it was given more than once |
| `given.values(name)` | every value an option was given, in order |
| `given.rest` | the operands, in order |

A value is text. A number is read from it as from any other text, with
`Int::parse`.
