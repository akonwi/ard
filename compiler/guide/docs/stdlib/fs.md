---
title: ard/fs
description: Files and directories, on the native target.
---

`ard/fs` reads, writes and manages files and directories. It is part of the
[native target](/advanced/native-target/).

Most functions name a file by its path and deal with all of it at once. A
[`File`](#open-files) reads or writes a piece at a time.

```ard
use ard/fs
use ard/io

fn main() {
  fs::write("notes.txt", "first line\n").expect("write")
  fs::append("notes.txt", "second line\n").expect("append")
  io::write(fs::read("notes.txt").expect("read")).expect("output")
  fs::delete("notes.txt").expect("delete")
}
```

A call returns when it is done. A fiber waiting for the disk does not hold up
the others.

## Whole files

| Function | What it does |
| --- | --- |
| `read(path: Str) Str!Str` | The text of a file. It fails for a file that is not UTF-8 |
| `read_bytes(path: Str) [Byte]!Str` | The bytes of a file |
| `write(path: Str, content: Str) Void!Str` | Makes `content` all the file holds, making the file if it is not there |
| `write_bytes(path: Str, data: [Byte]) Void!Str` | The same, with bytes |
| `append(path: Str, content: Str) Void!Str` | Adds `content` after what the file holds, making the file if it is not there |
| `append_bytes(path: Str, data: [Byte]) Void!Str` | The same, with bytes |
| `create_file(path: Str) Void!Str` | Makes an empty file, emptying one that is there |
| `copy(from: Str, to: Str) Void!Str` | Copies a file. What is at `to` is replaced |
| `rename(from: Str, to: Str) Void!Str` | Gives a file or directory another path. A file at `to` is replaced |
| `delete(path: Str) Void!Str` | Removes a file, or a directory that holds nothing |

## Paths and directories

| Function | What it does |
| --- | --- |
| `exists(path: Str) Bool` | Whether there is anything at `path` |
| `is_file(path: Str) Bool` | Whether `path` is a file |
| `is_dir(path: Str) Bool` | Whether `path` is a directory |
| `info(path: Str) Info!Str` | What the system knows of the file at `path`, or of what a link there points to |
| `link_info(path: Str) Info!Str` | The same, but of a link at `path` itself |
| `read_link(path: Str) Str!Str` | The path a link holds, as it was written |
| `create_dir(path: Str) Void!Str` | Makes a directory and the missing directories above it. It is no failure for it to be there already |
| `delete_dir(path: Str) Void!Str` | Removes a directory and all it holds. It is no failure for there to be nothing at `path` |
| `list_dir(path: Str) [DirEntry]!Str` | What a directory holds, in order of name |
| `cwd() Str!Str` | The directory that paths without a leading `/` start from |
| `abs(path: Str) Str!Str` | The path from the root, with every `.`, `..` and repeated `/` taken out |

`exists`, `is_file`, `is_dir` and `info` follow links. A `DirEntry` has a
`name: Str` and a `kind: Kind`, and the kind of a link there is `Link`,
whatever it points to.

`Kind` is one of `File`, `Dir`, `Link`, `Pipe`, `Socket`, `Device` (block or
character) and `Other`. An `Info` has:

- `kind: Kind`
- `size: Int`, in bytes
- `mode: Int`, the permission bits: `493`, which is 755 in octal, for `rwxr-xr-x`
- `modified: time::Time`, when what the file holds was last changed
- `links: Int`, how many names the file has: 1, and one more for each hard
  link
- `owner: Int` and `group: Int`, the numbers of the user and the group that
  own the file, whose names [`env::user_name` and `env::group_name`](/stdlib/env/)
  give
- `disk_size: Int`, how many bytes the file takes on the disk. It is less
  than `size` for a file with holes in it and more for most others, since
  a disk gives out room a block at a time
- `inode: Int` and `device: Int`, which together tell the file from every
  other. Two paths with the same pair name one file

```ard
use ard/fs
use ard/io

fn main() {
  for entry in fs::list_dir(".").expect("list") {
    match entry.kind {
      fs::Kind::Link => {
        let target = fs::read_link(entry.name).expect("link")
        io::print("{entry.name} -> {target}")
      },
      fs::Kind::File => {
        let info = fs::info(entry.name).expect("info")
        io::print("{entry.name} {info.size}")
      },
      _ => (),
    }
  }
}
```

## Permissions, times and links

| Function | What it does |
| --- | --- |
| `set_mode(path: Str, mode: Int) Void!Str` | Sets the permission bits: `420`, which is 644 in octal, for `rw-r--r--` |
| `set_modified(path: Str, at: time::Time) Void!Str` | Sets when what the file holds was last changed |
| `link(target: Str, path: Str) Void!Str` | Makes a symbolic link at `path` that holds `target` |
| `hard_link(from: Str, to: Str) Void!Str` | Gives the file at `from` a second name, `to` |

`set_mode` and `set_modified` follow a link and change the file it points
to. A link holds `target` as it is written: one that does not start with `/`
is looked for from the link's directory, and nothing need be there. The two
names of a hard link are one file, which is there until both are removed.

## Temporary files

| Function | What it does |
| --- | --- |
| `temp_dir() Str` | Where files that need not last are put: what `TMPDIR` names, or `/tmp` |
| `create_temp_file(prefix: Str, dir: Str?) Str!Str` | Makes a new, empty file and returns its path |
| `create_temp_dir(prefix: Str, dir: Str?) Str!Str` | Makes a new, empty directory and returns its path |

The name starts with `prefix` and ends as the system chooses, so that
nothing was there before. It is made in `dir`, or in `temp_dir()` when none
is given, and only the user who made it can read or write it. Nothing
removes it: that is the program's to do.

```ard
use ard/fs

fn main() {
  let work = fs::create_temp_dir("build-").expect("a place to work")
  fs::write("{work}/out.txt", "done").expect("write")
  fs::delete_dir(work).expect("clean up")
}
```

## Open files

A `File` is a file that is open, with a place in it where the next read or
write happens. It stays open until `close`, and a program that loses a `File`
without closing it leaks it.

```ard
use ard/fs
use ard/io

fn main() {
  let log = fs::open("server.log").expect("open")
  mut errors = 0
  mut more = true
  while more {
    match log.read_line().expect("read") {
      line => {
        if line.contains("ERROR") {
          errors =+ 1
        }
      },
      _ => { more = false },
    }
  }
  log.close().expect("close")
  io::print("{errors} errors")
}
```

| Function | What it does |
| --- | --- |
| `open(path: Str) File!Str` | Opens a file to read it, from its start |
| `create(path: Str) File!Str` | Opens a file to write and read it. The file is made if it is not there and emptied if it is |
| `open_append(path: Str) File!Str` | Opens a file to add to its end, making it if it is not there |

A `File` is an [`io::Reader` and an `io::Writer`](/stdlib/io/#readers-and-writers),
so it can be given to whatever reads or writes one: `io::read_all(&mut file)`.

### Reading

A file reads more than it is asked for and keeps the rest for the next call,
so reading a line or a few bytes at a time costs little.

- `read(max: Int) [Byte]!Str` reads on from where the file is at and returns
  the bytes, at most `max`. An empty list means the end of the file.
- `read_line() Str?!Str` reads on to the end of the line and returns it
  without its line ending. There is no value at the end of the file. A line
  that is not UTF-8 fails, and the next call reads the line after it.

### Writing

- `write(data: [Byte]) Void!Str` writes all of `data` where the file is at,
  over what is there.
- `write_text(text: Str) Void!Str` does the same with text.
- `buffer_writes()` has the file hold back what is written to it from here
  on and store it a good deal at a time. Many small writes are much quicker
  this way. What is held is stored when there is enough of it, on `flush` and
  `close`, before the file is read or moved in, and when the program ends. A
  write that could not be stored is reported by the call that found out,
  which may be a later one.
- `flush() Void!Str` stores what the file holds back.

### Place and size

- `seek(to: Int) Void!Str` moves to `to` bytes from the start of the file.
- `position() Int!Str` is how many bytes from the start the file is at.
- `size() Int!Str` is how many bytes the file holds.
- `info() Info!Str` is what the system knows of the file.
- `close() Void!Str` closes the file. It fails if something written could not
  be stored, and every call on the file afterwards fails.

A `File` can be used from several fibers at once.
