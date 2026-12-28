# 0115: Report a file's kind, size, mode and time

## Status

Accepted

## Context

`ard/fs`, the native target's module for files, could say whether a path
was a file or a directory (`is_file`, `is_dir`, both following links) and
how many bytes an open file held (`File.size()`). Nothing else about a file
could be asked: not its size without opening it, not when it was changed,
not its permissions, and not whether it was a link. A `DirEntry` had
`is_file: Bool`, which was true for anything that was not a directory,
links, pipes and sockets among them.

The command-line tools written in Ard need more: `du` needs to see a link
rather than what it points to, `fd` filters on kind, size and time
changed, and `ls -l` shows kind, permissions, size, time changed and where
a link points.

The languages Ard draws on all have two calls, one that follows a link and
one that does not, and all give the kind with each name in a directory
listing, since the system reads it with the name:

- Go: `os.Stat` and `os.Lstat` give a `FileInfo` with `Size`, `Mode`,
  `ModTime` and `IsDir`; the inode, link count and owner are behind
  `Sys()`. `os.Readlink`. `DirEntry.Type()`.
- Rust: `fs::metadata` and `fs::symlink_metadata` give a `Metadata` with
  `len`, `file_type`, `permissions` and `modified`; Unix fields are in the
  Unix-only `MetadataExt`. `fs::read_link`. `DirEntry::file_type()`.
- Zig: `statFile` gives a `File.Stat` with `kind`, `size`, `mode`, `inode`
  and `mtime` in nanoseconds. `readLink`. `Dir.Entry.kind`.
- Odin: `os2.stat` and `os2.lstat` give a `File_Info` with `type`, `size`,
  `mode`, `inode` and `modification_time`. `os2.read_link`.

## Decision

`ard/fs` has:

```ard
enum Kind { File, Dir, Link, Pipe, Socket, Device, Other }

struct Info {
  kind: Kind,
  size: Int,
  mode: Int,
  modified: time::Time,
}

fn info(path: Str) Info!Str
fn link_info(path: Str) Info!Str
fn read_link(path: Str) Str!Str
File.info() Info!Str

struct DirEntry { name: Str, kind: Kind }
```

- `info` follows a link and `link_info` does not, as `Stat` and `Lstat`.
- `mode` is the permission bits only, such as 493 (755 in octal); the kind is
  `kind`. `Device` is a block or a character device.
- `DirEntry.kind` replaces `is_file`, and is the kind of the entry itself,
  so a link is `Link`.
- `File.info()` stores what the file holds back first, as `size()` does.

The inode, device, link count, blocks on disk and owner are left out until
a program needs them, as are setting permissions or times, walking a tree,
and the times a file was read or made.

### A `Time` may have no monotonic reading

A `Time` carried two readings: the system's clock and a clock that only
moves forward, and `sub`, `before` and `after` used the second. A file's
time has only the first. `Time.elapsed` is now `Int?`: `now` gives it a
value, and a file's time has none. `sub`, `before`, `after` and `since`
use the forward clock when both times have a reading on it and the
system's clock otherwise, which is Go's rule for `time.Time`.

## Implementation

The runtime has `ard_fs_info(path, follow)` and `ard_fs_file_info(handle)`,
which return the kind, size, mode and time changed as a list of four Ints,
and `ard_fs_read_link`. They run on a spare thread like the other file
calls (ADR 0094). `ard/rt` gains a signature code, `I`, for a list of
Ints. `ard_fs_list` puts a digit that is the entry's kind before each name,
where it put a `/` after a directory's.

## Consequences

- `du`, `fd` and `ls` can be written against `ard/fs`. `ls -l` still needs
  the names of users and groups and calendar dates in the local time zone,
  which are their own questions.
- A program that read `DirEntry.is_file` now compares `kind` with
  `fs::Kind::File`.
- A program that built a `Time` itself writes `Maybe::new(n)` for
  `elapsed`.

## Related

- ADR 0094: Make blocking file calls without stalling fibers
- ADR 0097: Read ahead and hold back writes in the native runtime
