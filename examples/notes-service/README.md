# notes-service

A small JSON-over-HTTP service of notes kept in SQLite, built for the native
target with the collector off (`[native] collector = false`). It is a spike:
the code and [LOAD.md](LOAD.md), which says how it held up under load and
what the ownership rules made hard, are the deliverable.

```sh
cd examples/notes-service
ard test                                  # the store and the handlers, no socket
ard build main.ard --release --out notes
NOTES_DB=/tmp/notes.db ./notes            # listens at 127.0.0.1:20480
```

| | |
|---|---|
| `POST /notes` | `{"title": .., "body": .., "tags": [..]}` → 201 and the note, with `Location` |
| `GET /notes/{id}` | 200 and the note, or 404 |
| `GET /notes?limit=&after=&tag=` | a page, `{"notes": [..], "next": id or null}`; `limit` 1–100, 20 unless said |
| `PUT /notes/{id}` | replaces title, body and tags: 200 and the note, or 404 |
| `DELETE /notes/{id}` | 204, or 404 |
| `GET /stats` | counts of requests, writes, cache hits and misses, failures, and the cache's size |

A body that is not a note is a 400, a method a route does not take a 405
with `Allow`, a full database a 507, a busy one a 503, a body over ten
mebibytes a 413 (from `ard/http`).

Settings, from the environment: `NOTES_ADDR` (`127.0.0.1:20480`), `NOTES_DB`
(`notes.db`), `NOTES_POOL` (SQLite connections, 4), `NOTES_MAX_PAGES` (caps the
database, to test a full one). SIGINT or SIGTERM stops listening; the program
then closes its database and ends.

## Layout

- `sqlite.ard`: a thin typed layer over SQLite's C API (open, exec, prepared
  statements, bound parameters, columns, errors with SQLite's code).
- `ffi/sqlite/`: the C import. Its header includes `<sqlite3.h>`, so every
  `sqlite3_*` function is reached as `sqlite::…`, and it adds one function,
  `notes_bind_text`, which binds text with `SQLITE_TRANSIENT`.
- `store.ard`: notes in SQLite: one connection and its prepared statements.
- `api.ard`: the routes, as functions of a request, a response and a store.
  The request counters and the read cache are shared by every connection's
  fiber, each in a `sync::Mutex` held by a module binding that is not `mut`.
- `main.ard`: settings, a pool of stores on a channel, the server, shutdown.

SQLite is Homebrew's `libsqlite3` (`/opt/homebrew/opt/sqlite`), named in
`ard.toml`'s `[c."ffi/sqlite"]` table. Elsewhere, point its `cflags` and
`ldflags` at the system's SQLite.
