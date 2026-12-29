package gotarget

import (
	"strings"
	"testing"
)

// storeHeader declares a C library whose handles are pointers to structs C
// does not complete, as sqlite3's are (ADR 0135).
const storeHeader = `typedef struct store store;
typedef struct cursor cursor;
struct tag;
int store_open(const char *name, store **out);
int store_query(store *s, const char *q, cursor **out);
int cursor_next(cursor *c);
store *cursor_store(cursor *c);
void cursor_close(cursor *c);
void store_close(store *s);
const char *store_name(store *s);
struct tag *tag_new(int id);
int tag_id(struct tag *t);
void tag_free(struct tag *t);
int store_rows(store **stores, int n);
store **store_pair(store *a, store *b);
void store_visit(store *s);
int is_store(void *p);
`

const storeSource = `#include <stdlib.h>
#include <string.h>
#include "store.h"
#include "ard_export.h"
struct store { char name[32]; int rows; };
struct cursor { store *owner; int at; };
struct tag { int id; };
static store *last;
int store_open(const char *name, store **out) {
  store *s = calloc(1, sizeof *s);
  strncpy(s->name, name, sizeof s->name - 1);
  s->rows = 3;
  last = s;
  *out = s;
  return 0;
}
int store_query(store *s, const char *q, cursor **out) {
  cursor *c = calloc(1, sizeof *c);
  c->owner = s;
  *out = c;
  return (int)strlen(q);
}
int cursor_next(cursor *c) { return c->at < c->owner->rows ? ++c->at : 0; }
store *cursor_store(cursor *c) { return c->owner; }
void cursor_close(cursor *c) { free(c); }
void store_close(store *s) { free(s); }
const char *store_name(store *s) { return s->name; }
struct tag *tag_new(int id) { struct tag *t = malloc(sizeof *t); t->id = id; return t; }
int tag_id(struct tag *t) { return t->id; }
void tag_free(struct tag *t) { free(t); }
int store_rows(store **stores, int n) { int r = 0; for (int i = 0; i < n; i++) r += stores[i]->rows; return r; }
store **store_pair(store *a, store *b) { store **p = malloc(2 * sizeof *p); p[0] = a; p[1] = b; return p; }
void store_visit(store *s) { on_store(s, s->rows); }
int is_store(void *p) { return p == last; }
`

func storeProject(t *testing.T, main string) string {
	t.Helper()
	return writeCProject(t, "", map[string]string{
		"ffi/store/store.h": storeHeader,
		"ffi/store/store.c": storeSource,
		"main.ard":          main,
	})
}

// A program written before typed pointers, which holds, passes, stores and
// returns pointers to C structs as c::Pointer, still compiles and runs the
// same (ADR 0135).
func TestCStructPointersStillPassAsCPointers(t *testing.T) {
	requireHostCCompiler(t)
	mainPath := storeProject(t, `use ard/c
use c:ffi/store
use go:fmt

#export
fn on_store(s: c::Pointer, rows: Int32) {
  fmt::Println("visit", c::string(store::store_name(s)).or("?"), rows)
}

struct Held {
  db: c::Pointer
}

fn open(name: Str) c::Pointer {
  mut db = c::null()
  store::store_open(name, &mut db)
  db
}

fn main() {
  let db = open("main")
  let held = Held{db: db}
  mut cur = c::null()
  fmt::Println(store::store_query(held.db, "rows", &mut cur))
  mut n = 0
  while store::cursor_next(cur) > 0 {
    n = n + 1
  }
  fmt::Println("rows", n)
  let owner = store::cursor_store(cur)
  fmt::Println(c::is_null(owner), store::is_store(owner))
  let t = store::tag_new(7)
  let mixed = [owner, t, c::null()]
  mut held_any = store::cursor_store(cur)
  held_any = t
  fmt::Println(mixed.size(), store::tag_id(held_any), store::is_store(t))
  let free_tag = match n > 0 {
    true => store::tag_free,
    false => store::cursor_close,
  }
  let closers = [store::store_close, store::cursor_close]
  fmt::Println(closers.size())
  fmt::Println(store::store_rows([db, db], 2))
  let pair = store::store_pair(db, db)
  for p in c::list<c::Pointer>(pair, 2) {
    fmt::Println(store::is_store(p))
  }
  c::free(pair)
  store::store_visit(db)
  store::cursor_close(cur)
  free_tag(t)
  store::store_close(db)
}
`)
	got := runCProject(t, mainPath)
	want := "4\nrows 3\nfalse 1\n3 7 0\n2\n6\n1\n1\nvisit main 3\n"
	if got != want {
		t.Fatalf("output =\n%s\nwant\n%s", got, want)
	}
}

// A pointer to a struct C does not complete has the struct's name, and
// converts to and from c::Pointer (ADR 0135).
func TestCStructPointersHaveTheirStructsNames(t *testing.T) {
	requireHostCCompiler(t)
	mainPath := storeProject(t, `use ard/c
use c:ffi/store
use go:fmt

#export
fn on_store(s: store::store, rows: Int32) {
  fmt::Println("visit", c::string(store::store_name(s)).or("?"), rows)
}

struct Db {
  handle: store::store
}

fn open(name: Str) Db {
  mut db: store::store = c::null()
  store::store_open(name, &mut db)
  Db{handle: db}
}

fn first(stores: [store::store]) store::store {
  stores.at(0).or(c::null())
}

fn main() {
  let db = open("typed").handle
  mut cur: store::cursor = c::null()
  fmt::Println(store::store_query(db, "rows", &mut cur), c::is_null(db))
  let owner: store::store = store::cursor_store(cur)
  fmt::Println(c::is_null(owner), store::is_store(owner))
  let raw: c::Pointer = db
  let back: store::store = raw
  let tag: store::struct_tag = store::tag_new(9)
  fmt::Println(store::tag_id(tag), store::is_store(back))
  let pair = store::store_pair(db, db)
  let both = c::list<store::store>(pair, 2)
  c::free(pair)
  fmt::Println(store::store_rows(both, 2), store::is_store(first(both)))
  mut many = [db, db, db]
  fmt::Println(store::store_rows(&mut many, 3))
  store::store_visit(db)
  store::tag_free(tag)
  store::cursor_close(cur)
  store::store_close(db)
}
`)
	got := runCProject(t, mainPath)
	want := "4 false\nfalse 1\n9 1\n6 1\n9\nvisit typed 3\n"
	if got != want {
		t.Fatalf("output =\n%s\nwant\n%s", got, want)
	}
}

func TestCStructPointersOfDifferentStructsDoNotMix(t *testing.T) {
	requireHostCCompiler(t)
	mainPath := storeProject(t, `use ard/c
use c:ffi/store

#export
fn on_store(s: store::store, rows: Int32) {}

fn main() {
  mut db: store::store = c::null()
  store::store_open("x", &mut db)
  mut cur: store::cursor = c::null()
  store::store_query(db, "q", &mut cur)
  store::store_close(cur)
  store::store_open("y", &mut cur)
  let same: store::store = cur
  let wrong: store::cursor = db
  store::store_name(&mut db)
  store::store_rows(db, 1)
  store::store_open(db, &mut db)
}
`)
	got := checkCProject(t, mainPath)
	for _, want := range []string{
		"main.ard:12:", "store::store", "store::cursor",
		"main.ard:13:",
		"main.ard:14:",
		"main.ard:15:",
		"main.ard:16:",
		"main.ard:17:",
		"main.ard:18:",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("diagnostics do not mention %q:\n%s", want, got)
		}
	}
}
