# The notes service under load, with the collector off

A spike: can a long-running native Ard service that serves concurrent
requests and calls a C library run with `[native] collector = false`? This
is what happened when one was written ([README.md](README.md)) and loaded.

**In short.** It stayed correct and flat. Over six million requests with the
collector off, every body checked, under 1 and 12 threads, 1 to 256 connections, with malformed
requests and clients hanging up mid-request: no wrong answer, no crash, and
the live object count at exit was 17 every time, after ten thousand requests
or a million. Resident size held at 20–50 MB, depending on concurrency.
With the collector on, the same program was slower (about 36% fewer
requests a second at 64 connections, release builds) and its peak resident
size was two to five times higher. The ownership rules got in the way five times at four places,
all small. The things that would bite in production are not the ownership
rules: a panic in one handler ends the whole process, and a server out of
file descriptors stopped listening for good (fixed here) and still says
nothing while it waits.

## Friction log

What the compiler refused while the service was written, in the order it
happened. The code is the code as first written.

### Ownership refusals: 5, at 4 places

| # | Code | Message | Told me what to do? | Wrote instead | Verdict |
|---|---|---|---|---|---|
| 1 | `let found: &mut store::Note? = &mut Maybe::new<store::Note>()`, to take a value out of `Mutex.use` as `ard/sync`'s guide shows | `` `&mut` of a value this statement does not own cannot be written through``; help: bind the value to a `mut` name and pass `&mut` of that | Yes, and the advice worked | `mut found: store::Note? = Maybe::new()`, assigned in the closure | **Compiler's limitation.** The same line with `Int?`, or with `Maybe::new(Note{..})`, is accepted, and the guide says a binding keeps the value a `&mut` makes. Reported, minimal program below (O1). |
| 2 | `json::decode_bytes<NoteInput>(body)`, `body` a parameter | ``Missing `move` ``: write `move body`: the function takes ownership of it | **No: the advice is wrong here** | — | Right to refuse, wrong first advice: it leads straight into #3. |
| 3 | `json::decode_bytes<NoteInput>(move body)` | `` `body` cannot be moved: it belongs to the caller``; help: write `body.copy()`, or declare the parameter `own` | Yes | `json::decode<NoteInput>(Str::from(body))` (a copy either way) | Right. |
| 4 | `found = c.notes.get(id)` in a `Mutex.use` callback, once a note had `tags: [Str]` | an element cannot be moved out of the collection it is read from; help: write `.copy()` on the element | Yes | `c.notes.get(id).copy()` | Right. The same line was accepted before notes had a list: a struct of strings and numbers is copied wherever it goes. |
| 5 | `c.notes.set(note.id, note)`, `note` a parameter | `` `note` cannot be moved: it belongs to the enclosing function``; help: write `note.copy()` | Yes | `note.copy()` | Right. |

Felt right: 4 (#2–#5, though #2's advice is wrong). Felt like the
compiler's limitation: 1 (#1). Nothing I wrote was refused that I could not
get past in under a minute, and no refusal forced a change of design. Two
things helped: a struct of strings and numbers is a plain value, so the
service's first version needed no `.copy()` at all, and a `Mutex` in a
module binding is exactly the pattern the fiber warning steers to.

The fiber warning, tried on purpose with `mut served = 0` and `served =+ 1`
in a handler, gives two warnings for that one line (one that a fiber reads
the binding, one that it assigns it), both with the same, good, help: keep
it in a `sync::Mutex` held by a binding that is not `mut`. (When this was
written `ard check` did not show it and `ard build` did; since f1504811 both
do.)

### Other compiler friction: 7

| | What | Workaround |
|---|---|---|
| D1 | `let found: &mut Int? = &mut Maybe::new()` passes `ard check`, then the build fails: `lower function main: unresolved generic type variable $T`. Collector on or off. The checker types only a list or map literal from a `&mut` destination. A bug, in the checker; reported, not fixed. | `Maybe::new<Int>()` |
| C1 | `sqlite3::SQLITE_TRANSIENT` (a macro that casts `-1` to a function pointer): "Go function `sqlite3::SQLITE_TRANSIENT` cannot be represented in Ard; it is not a number or a string". It says Go on the native target, and Ard has no way to make the pointer. | `ffi/sqlite/sqlite.c`: one C function that binds with `SQLITE_TRANSIENT` |
| C2 | The same C struct reached through two imports (`c:sqlite3` and the project C directory that includes `<sqlite3.h>`) is two types: "expected `sqlshim::sqlite3_stmt`, but this argument has type `sqlite3::sqlite3_stmt`". | One import: the project C directory's header includes `<sqlite3.h>` and its table carries SQLite's flags, so every `sqlite3_*` name comes through it |
| C3 | `let flags: Int32 = SQLITE_OPEN_READWRITE + SQLITE_OPEN_CREATE + ..`: macro constants take their type from context one at a time, but their sum is an `Int` | `Int32::fit(..)` |
| T1 | `Int::from(sqlite3_column_int64(..))`: `Int` "may be 32 or 64 bits depending on the platform" | `Int::fit` |
| F1 | The formatter writes a multi-line string literal (the SQL schema) as one line of `\n`s, and `\{` as `{{` | The schema is a list of one-line statements |
| P1 | A panic, `panic: asked to panic`, names no place in the program | — |

One mistake of mine the compiler could not have caught: `0..size` includes
`size`, and opened one SQLite connection too many. A test caught it.

### Missing or awkward in the standard library: 6

- **A handler that panics ends the process** (see Failure paths). The
  native target cannot carry on from a panic, so there is nothing a server
  can do but be restarted by a supervisor.
- **`Server.serve` stopped for good on any failed `accept`**, so a server
  that ran out of descriptors stopped listening. Fixed here (see Defects).
  The guide's accept loops in `ard/net` and `ard/http` taught the same bug
  and are fixed too.
- **Nothing tells an operator that a server is out of descriptors.** While
  `serve` waits to accept again it writes nothing, counts nothing and
  returns nothing; the only sign is clients that wait (up to 28 s in the run
  below) or are reset. I would give `serve` and `listen` an optional
  `on_error: fn(Str)` (called once when accepting starts to fail and once
  when it recovers, so a log is not flooded), or have `Server` count failed
  accepts for a `/stats` to report. Not added: that is API.
- **The only way to tell "closed" from "out of descriptors" is the error's
  text**, `"the socket is closed"`; `accept` returns `Str` errors.
- **`Mutex.use` returns nothing**, so taking a value out of the shared
  cache needs a `mut` binding the callback assigns (and #1 above). A `use`
  that returned what its callback returns would remove the pattern.
- **`http::reason(507)` is `"Status"`**: the status line reads
  `HTTP/1.1 507 Status`. Small, but a full database is the case that sends it.

`json::decode_bytes` takes its bytes, so a handler, which is lent its
request, copies the body to read it (#2, #3). That is the rule working as
designed, but it means the zero-copy reader is not usable from a handler.

## How SQLite is reached

Homebrew's `libsqlite3` (3.54.1, `SQLITE_THREADSAFE=1`) is linked through a
project C directory, [ffi/sqlite](ffi/sqlite), whose header includes
`<sqlite3.h>` and whose `ard.toml` table carries the include and library
flags. That rather than `[c.sqlite3]`, because a second import for the shim
would make every `sqlite3_stmt` two types (C2), and the shim is needed for
`SQLITE_TRANSIENT` (C1). Vendoring the amalgamation would also have worked,
but the system library needed no more than this, and keeps the build fast.

Each `Store` is one connection (WAL, `NOMUTEX`) with its statements prepared
once; four of them wait on a channel, and a request takes one and gives it
back. A statement is never shared by two fibers. Results come back typed:
`Note`, `Page`, `sqlite::Error{code, message}`.

## Method

Apple M3 Pro, 12 cores, macOS 27.3.1, Apple clang 21. The machine was
shared and busy: its load average was between 50 and 118 throughout, so
throughput and latency are noisy and only comparable within one table.

The checker is [scripts/notes-load](../../scripts/notes-load), in Go. Each
worker runs one note's life again and again and checks every status and
body: create (201, the fields, `Location`), read, read again (from the
cache), update, read, list (by id, or by a tag only that worker's note has),
delete (204, empty), read (404 and its message). Titles and bodies are
random, up to 2 kB, with quotes, backslashes, tabs, new lines and
multi-byte characters. `-abusers` adds workers that send bad JSON, bodies
over the limits, a body larger than 10 MiB, text that is not HTTP, a body
cut short then a hang-up, headers cut short then a hang-up, a whole request
then a hang-up before the answer, and a connection that says nothing.

`run.sh` starts the server on a fresh database with `ARD_GC_TRACE=1`, samples
its resident size every second, runs the load, stops the server with
SIGTERM (it stops listening, closes its database and returns from `main`)
and reports. "After warm-up" leaves out the first fifth of the samples.

```sh
cd compiler && go build -o /tmp/notes-svc/ard .
cd ../examples/notes-service
/tmp/notes-svc/ard build main.ard --out /tmp/notes-svc/notes                   # debug
/tmp/notes-svc/ard build main.ard --release --out /tmp/notes-svc/notes-rel
# the same with collector = true in a copy of the project: notes-gc, notes-gc-rel
cd ../../scripts/notes-load && go build -o /tmp/notes-svc/load .
ulimit -n 4096                     # macOS starts shells at 256; see below
THREADS=1 SETTLE=1 ./run.sh /tmp/notes-svc/notes off-dbg-t1-c64 20484 -c 64 -d 60s
SETTLE=1 ./run.sh /tmp/notes-svc/notes mem-1m 20487 -c 32 -n 1000000
SETTLE=2 ./run.sh /tmp/notes-svc/notes abuse-c16 20487 -c 16 -d 120s -abusers 4
./fulldb.sh
```

**File descriptors.** macOS gives a shell `ulimit -n 256`. A server with 256
clients needs more than that (plus its listener and three files for each
SQLite connection); raise it with `ulimit -n 4096` in the shell that starts
the server. `run.sh` does, unless `FDS` says otherwise.

A debug build of a program without the collector overwrites what it frees
(`ARD_POISON_FREED`), so a read of freed memory gives a wrong body rather
than a lucky right one: the checker would see it. The runtime also stops the
program on a double free. Neither happened.

## Correctness under concurrency

Collector off, debug build, 60 s a cell. Latencies are per request.

| Run | Requests | Wrong | Req/s | p50 | p90 | p99 | Max | RSS after warm-up (MB) | Peak (MB) | Live at exit |
|---|---|---|---|---|---|---|---|---|---|---|
| 1 thread, c=1 | 197,272 | 0 | 3,282 | 0.12 ms | 0.39 ms | 2.6 ms | 192 ms | 8–8 | 8 | 17 |
| 1 thread, c=16 | 324,184 | 0 | 5,386 | 1.2 ms | 4.8 ms | 37 ms | 356 ms | 19–20 | 26 | 17 |
| 1 thread, c=64 | 123,768 | 0 | 2,059 | 15 ms | 79 ms | 179 ms | 455 ms | 27–28 | 28 | 17 |
| 1 thread, c=256 | 134,072 | 0 | 2,215 | 98 ms | 223 ms | 331 ms | 608 ms | 47–48 | 48 | 17 |
| 12 threads, c=1 | 45,152 | 0 | 752 | 0.67 ms | 2.3 ms | 12 ms | 140 ms | 18–33 | 33 | 17 |
| 12 threads, c=16 | 168,840 | 0 | 2,811 | 2.5 ms | 12 ms | 50 ms | 276 ms | 27–44 | 44 | 17 |
| 12 threads, c=64 | 159,744 | 0 | 2,659 | 14 ms | 55 ms | 138 ms | 489 ms | 30–44 | 44 | 17 |
| 12 threads, c=256 | 354,456 | 0 | 5,899 | 30 ms | 81 ms | 202 ms | 497 ms | 46–52 | 66 | 17 |
| 12 threads, c=64, new connection each request, 10 s | 39,384 | 0 | 3,808 | 8.6 ms | 31 ms | 137 ms | 585 ms | 56–89 | 89 | 17 |
| 12 threads, c=64, 300 s soak | 1,386,560 | 0 | 4,620 | 8.2 ms | 24 ms | 106 ms | 872 ms | 21–32 | 43 | 17 |

The cells ran one after another while other work on the machine came and
went, which is why one thread at c=16 beat twelve: these numbers say the
service is correct at every level, not how it scales.

The run with a new connection for every request first ran for 60 s and
failed after 25 s with `connect: can't assign requested address`: the
client had used up its ephemeral ports (macOS keeps each in TIME_WAIT). Its
cycles that failed left 120-odd notes in the cache, which held 626 objects
at exit; 17 + 5 per cached note (title, body, tag list, tags) is that, so
nothing leaked. The 10 s run above stays inside the port range.

## Memory

| Requests | Live objects at exit | RSS after warm-up (MB) | Peak (MB) |
|---|---|---|---|
| 0 (started and stopped) | 15 | — | — |
| 10,128 | 17 | 22–38 | 38 |
| 1,000,144 | 17 | 24–32 | 39 |
| 1,386,560 (300 s soak) | 17 | 21–32 | 43 |

Every one of the 17 is held by a module binding (checked one by one with
programs that import each module and do nothing):

- 3 in the standard library: `ard/time`'s `month_names` and
  `weekday_names`, and `ard/crypto/x509`'s `bundles`, which `ard/http`
  reaches through `ard/tls`;
- 4 the compiler makes for `json::decode<NoteInput>`: a list of its three
  field names, and the names;
- 1, `store::schema`, a list of three statements;
- 2 for `main::pool` (a channel and its buffer), 2 for `api::stats` (a
  `Mutex` is a channel with room for one), 3 for `api::cache` (its channel,
  buffer and map);
- 2 more once the cache's map has held a note: it keeps its tables when it
  is emptied.

Resident size over the 300 s soak, one sample every 15 s, in MB:
`43 28 31 31 31 29 31 26 31 31 32 26 27 30 29 27 30 26 28 31`. It goes up
and down as the allocator gives memory back, and does not climb. (The 1M run
crept from 25 to 32 MB over its 210 s, within the same band.) `leaks` on a
running server after 50,000 requests found 0 leaks in 3,642 malloc blocks.
An AddressSanitizer build (`CC` set to a wrapper that adds
`-fsanitize=address`) served 103,000 requests and 4,058 abusive ones with no
report; the runtime allocates Ard objects from its own blocks, so ASan
watches the C side (SQLite, the runtime, the shim) more than Ard's frees.

## Collector off and on

The same source; only `collector` differs. 60 s a cell.

| Build | Collector | Req/s | p50 | p90 | p99 | Max | RSS after warm-up (MB) | Peak (MB) |
|---|---|---|---|---|---|---|---|---|
| **12 threads, c=64** | | | | | | | | |
| debug | off | 4,431 | 8.4 ms | 28 ms | 102 ms | 562 ms | 29–42 | 42 |
| debug | on | 3,414 | 9.8 ms | 42 ms | 137 ms | 491 ms | 109–120 | 120 |
| release | off | **10,759** | 3.7 ms | 9.8 ms | 45 ms | 255 ms | 30–42 | **42** |
| release | on | 6,836 | 5.4 ms | 18 ms | 67 ms | 722 ms | 32–112 | **112** |
| **1 thread, c=16** | | | | | | | | |
| debug | off | 3,541 | 1.7 ms | 7.6 ms | 54 ms | 673 ms | 12–21 | 23 |
| debug | on | 2,994 | 2.0 ms | 10 ms | 61 ms | 464 ms | 44–91 | 91 |
| release | off | 5,234 | 1.0 ms | 5.2 ms | 37 ms | 537 ms | 10–17 | 18 |
| release | on | 3,248 | 1.5 ms | 10 ms | 54 ms | 780 ms | 44–87 | 87 |

None of the eight runs gave a wrong answer. Without the collector the
release build served 57% more requests a second at 64 connections and 61%
more on one thread, with lower latency at every percentile in the release
builds, and between a fifth and a third of the peak memory. With it, `ARD_GC_TRACE`
counted 650–1,500 collections a minute.

## Failure paths

All under load from the checker at the same time; the server was alive
after each, and its live objects at exit were 17.

| What | What the server did |
|---|---|
| Malformed JSON: cut short, an array, wrong types, no title, an empty title, a 201-byte title, an empty tag, 17 tags, tags as a string, bytes that are not UTF-8, a 70 kB body | 400 with `{"error": ..}` saying what is wrong, e.g. `not a note: invalid JSON: expected a value at byte 9`, `a note has at most 16 tags` |
| A `Content-Length` of 11 MB | 413 from `ard/http`, before reading the body |
| A request line that is not HTTP | 400 |
| A body cut short, then the client goes | nothing to answer; the connection's fiber ends |
| Headers cut short, then the client goes | the same |
| A whole request, and the client gone before the answer | the note is made; writing the answer fails quietly |
| A connection that says nothing for 200 ms | closed when the client goes |

Those ran as 18,595 abusive requests during 120 s and 668,808 checked
requests (`abuse-c16`): no wrong answer, RSS 23–38 MB, 17 objects at exit.

**A full database** (`NOTES_MAX_PAGES=64`, 256 kB): eight notes of 30 kB
filled it, and the ninth was `507 {"error":"the database is full"}`. Reads
and lists went on answering 200. Under 15 s of load while full, creates and
updates failed with 507 (the checker counted those as failures, as it
should; the reads after a failed update showed the note as it was), and
nothing else failed. One delete later, a create was 201 again. Live objects
at exit: 17.

**A handler that panics** (a copy with a `/debug/panic` route, not in the
example): the whole process ended at once, status 2, `panic: asked to panic`
on stderr and no more. The other connections were reset mid-request: the
checker's eight workers saw `EOF` and `connection reset by peer`. The native
target cannot carry on from a panic, so a handler must not panic, and the
service needs something to restart it.

**Out of file descriptors** (the server limited to 256, 256 clients): before
the fix below, the first `accept` that failed with EMFILE ended
`Server.serve`; `main` went on to shut down as though it had been told to,
and printed `stopped`. After the fix it kept serving: 140,761 requests in
39.5 s, 63 of them reset (macOS drops a connection that fails to be
accepted) and the slowest waited 28 s while the server backed off. It said
nothing about any of it.

## Defects found

| | Where | What | Status |
|---|---|---|---|
| 1 | `compiler/native/lib/http.ard` | `Server.serve` ended on any failed `accept`, so a server out of descriptors stopped listening for good | Fixed, test first: `compiler/native/http_serve_test.go` runs a server under `ulimit -n 64`, uses up its descriptors, and checks that a later client is answered |
| 2 | `compiler/guide/docs/stdlib/{net,http}.md` | The accept loops the guides show stop at the first failed accept: the same bug, in every server written from them | Fixed |
| 3 | ownership (O1) | `&mut Maybe::new<Note>()` refused where `&mut Maybe::new<Int>()` and `&mut Maybe::new(Note{..})` are not | Reported, not fixed |
| 4 | checker (D1) | `&mut Maybe::new()` at a `&mut T?` binding passes the checker and fails to build | Reported, not fixed |

No program built with the collector off read freed memory, freed twice or
leaked.

## Would I run it in production?

Not yet, and not because of the ownership rules. They cost minutes, the
service needed no unusual shape to satisfy them, and under every load here
it was correct and its memory flat, with less of it and more throughput than
with the collector. What has to change first:

1. **A panic must not take down every connection.** Either the native
   target recovers a panic at the fiber (or at `conn.serve`) and answers 500,
   or the language makes the panics a handler can reach (`expect`, an index
   out of range) hard to write by accident. Until then it needs a supervisor
   and a handler written never to panic.
2. **A server has to say when it is in trouble.** Out of descriptors it
   now recovers, but silently. An error hook or counters on `Server` (above).
3. **Graceful shutdown.** `server.close()` stops accepting, but connections
   that are kept alive stay open until they have been idle for 60 s, and
   `main` returning ends them mid-request. A `Server.shutdown(timeout)` that
   waits for open connections would close the gap.
4. Smaller: typed errors from `ard/net`, a reason for 507, and `Mutex.use`
   returning its callback's result.
