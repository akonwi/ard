# 0123: Set a file's mode and time, and make links and temporary files

## Status

Accepted

## Context

ADR 0119 let a native program read a file's kind, size, permission bits
and time changed, and read a link. It could change none of them. The
tests of that very work ran `chmod` and `ln` as programs to set up what
they read, and a program that needed a scratch file made up a name and
hoped.

The tools written in Ard need these: `sed -i` writes a temporary file
beside the one it edits and gives it the original's mode, an archive
restores modes and times, and anything that installs makes links.

Go has `os.Chmod`, `os.Chtimes`, `os.Symlink`, `os.Link`, `os.TempDir`,
`os.CreateTemp` and `os.MkdirTemp`. Rust has `fs::set_permissions`,
`File::set_modified`, `os::unix::fs::symlink`, `fs::hard_link` and
`env::temp_dir`, and leaves temporary files to a library.

## Decision

`ard/fs` has:

```ard
fn set_mode(path: Str, mode: Int) Void!Str
fn set_modified(path: Str, at: time::Time) Void!Str
fn link(target: Str, path: Str) Void!Str
fn hard_link(from: Str, to: Str) Void!Str
fn temp_dir() Str
fn create_temp_file(prefix: Str, dir: Str?) Str!Str
fn create_temp_dir(prefix: Str, dir: Str?) Str!Str
```

- **`set_mode` and `set_modified` are the setters of the two things `Info`
  reports that a program can set**, and take what `Info` gives: the bits as
  an `Int` and the time as a `time::Time`. They follow a link, as `info`
  does. The time a file was last read is not in `Info` and is left alone.
- **`link` makes a symbolic link**, the kind `Kind::Link` and `read_link`
  are about, and takes its arguments in the order of `ln -s`. A second
  name for one file is the rarer thing and has the longer name,
  `hard_link`.
- **A temporary file is returned as a path**, not as an open `File`. The
  file is made, empty and its maker's alone, by the call, so opening it by
  name afterwards opens that file and no other. A path can be handed to
  `write`, `open_append`, `rename` or another program, and an open `File`
  to none of them.
- **`prefix` is the start of the name**, which is where a person looks for
  it in a listing. The system chooses the rest. A prefix with a `/` in it
  is refused.
- **Nothing removes what was made.** A program that wants it gone says so,
  often with `defer`.

## Consequences

- A program can replace a file safely: write a temporary file in the same
  directory, set its mode, and `rename` it over the original.
- The tests of file metadata no longer need `chmod` and `ln` to be
  installed.
- An owner and group cannot be set, and neither can the time a file was
  last read. Both are Unix matters that `Info` does not report either.
