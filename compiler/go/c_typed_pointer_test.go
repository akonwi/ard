package gotarget

import (
	"bytes"
	"regexp"
	"strings"
	"testing"

	"github.com/akonwi/ard/compiler/diagnostics"
	"github.com/akonwi/ard/compiler/frontend"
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
cursor *cursor_open(store *s);
typedef struct ticket { store *owner; int id; } ticket;
ticket ticket_for(store *s);
int ticket_rows(ticket t);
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
cursor *cursor_open(store *s) { cursor *c = calloc(1, sizeof *c); c->owner = s; return c; }
ticket ticket_for(store *s) { ticket t = {s, 1}; return t; }
int ticket_rows(ticket t) { return t.owner->rows; }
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
// same (ADR 0135). Where it passes a pointer C gave as one struct for
// another, or mixes them, as a C cast does, it now has a warning.
func TestCStructPointersStillPassAsCPointers(t *testing.T) {
	requireHostCCompiler(t)
	mainPath := storeProject(t, compatProgram)
	sameWarnings(t, cWarnings(t, mainPath), []string{
		"35: Pointers to different C structs: this points to `store::struct_tag`, not `store::store`",
		"37: Pointers to different C structs: this points to `store::struct_tag`, not `store::store`",
		"38: Pointers to different C structs: this points to `store::store`, not `store::struct_tag`",
		"40: Pointers to different C structs: store::store points to a C struct, not to chars",
		"42: Pointers to different C structs: C takes an array of store::cursor, not of store::store",
		"43: Pointers to different C structs: this points to `store::store`, not `store::cursor`",
	})
	got := runCProject(t, mainPath)
	want := "4\nrows 3\nfalse 1\n3 7 0\n4 2\n3 3\n2\n6\n1\n1\nvisit main 3\n"
	if got != want {
		t.Fatalf("output =\n%s\nwant\n%s", got, want)
	}
}

const compatProgram = `use ard/c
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
  let kept: c::Pointer = owner
  fmt::Println(c::is_null(owner), store::is_store(kept))
  let t = store::tag_new(7)
  let tags: [c::Pointer] = [owner, t]
  let mixed = [owner, t, c::null()]
  mut held_any = store::cursor_store(cur)
  held_any = t
  fmt::Println(mixed.size(), store::tag_id(held_any), store::is_store(t))
  mut other = c::null()
  fmt::Println(store::store_query(db, store::cursor_store(cur), &mut other), tags.size())
  mut wrong = store::cursor_store(cur)
  store::store_query(db, "q", &mut wrong)
  store::cursor_close(wrong)
  store::cursor_close(other)
  let tk = store::struct_ticket{owner: db, id: 3}
  fmt::Println(store::ticket_rows(tk), tk.id)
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
`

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

var warningAt = regexp.MustCompile(`(?m)^warning: (.*)\n --> .*main\.ard:(\d+):\d+\n(?:.*\n)*?.*\^+ (.*)$`)

// cWarnings checks the project at mainPath, which must have no errors, and
// returns its warnings as "line: title: label".
func cWarnings(t *testing.T, mainPath string) []string {
	t.Helper()
	var out bytes.Buffer
	if _, err := frontend.LoadModuleWithOptions(mainPath, frontend.LoadOptions{
		DiagnosticWriter:        &out,
		DiagnosticRenderOptions: diagnostics.RenderOptions{Color: diagnostics.ColorNever},
	}); err != nil {
		t.Fatalf("check: %v\n%s", err, out.String())
	}
	var warnings []string
	for _, match := range warningAt.FindAllStringSubmatch(out.String(), -1) {
		warnings = append(warnings, match[2]+": "+match[1]+": "+match[3])
	}
	return warnings
}

func sameWarnings(t *testing.T, got []string, want []string) {
	t.Helper()
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("warnings =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// sitePrelude starts each program of TestCStructPointersFromCMismatchWarn.
// The body that follows it starts on line 13.
const sitePrelude = `use ard/c
use c:ffi/store

#export
fn on_store(s: c::Pointer, rows: Int32) {}

fn main() {
  mut db: c::Pointer = c::null()
  store::store_open("x", &mut db)
  let cur = store::cursor_open(db)
  let tag = store::tag_new(1)
  let owner = store::cursor_store(cur)
`

// Pointers that C gave as pointers to different structs pass as c::Pointer
// with a warning wherever they meet, since a program written before typed
// pointers may mix them (ADR 0135).
func TestCStructPointersFromCMismatchWarn(t *testing.T) {
	requireHostCCompiler(t)
	const mismatch = "Pointers to different C structs: "
	for _, test := range []struct {
		name  string
		body  string
		after string
		want  []string
	}{
		{
			name: "a C argument",
			body: "  store::store_close(cur)\n",
			want: []string{"13: " + mismatch + "this points to `store::cursor`, not `store::store`"},
		},
		{
			name: "a C struct's field as a C argument",
			body: "  store::cursor_close(store::ticket_for(owner).owner)\n",
			want: []string{"13: " + mismatch + "this points to `store::store`, not `store::cursor`"},
		},
		{
			name: "a reference where C takes an array",
			body: "  mut s = owner\n  store::store_query(db, \"q\", &mut s)\n",
			want: []string{"14: " + mismatch + "C takes an array of store::cursor, not of store::store"},
		},
		{
			name: "a struct where C takes chars",
			body: "  store::store_query(db, owner, &mut db)\n",
			want: []string{"13: " + mismatch + "store::store points to a C struct, not to chars"},
		},
		{
			name: "a list C takes as an array",
			body: "  store::store_rows([owner, cur], 2)\n",
			want: []string{"13: " + mismatch + "this points to `store::cursor`, not `store::store`"},
		},
		{
			name: "a list",
			body: "  let all = [owner, tag]\n  store::tag_free(all.at(1).or(c::null()))\n",
			want: []string{"13: " + mismatch + "this points to `store::struct_tag`, not `store::store`"},
		},
		{
			name: "match arms",
			body: "  let either = match store::is_store(owner) == 1 {\n    true => owner,\n    false => tag,\n  }\n  store::is_store(either)\n",
			want: []string{"15: " + mismatch + "this points to `store::struct_tag`, not `store::store`"},
		},
		{
			name: "if branches",
			body: "  let pick = fn(first: Bool) {\n    if first {\n      owner\n    } else {\n      tag\n    }\n  }\n  pick(true)\n",
			want: []string{"17: " + mismatch + "this points to `store::struct_tag`, not `store::store`"},
		},
		{
			name: "a mut binding",
			body: "  mut p = owner\n  p = tag\n",
			want: []string{"14: " + mismatch + "this points to `store::struct_tag`, not `store::store`"},
		},
		{
			name: "a C struct literal's field",
			body: "  let ticket = store::ticket{owner: cur, id: 2}\n",
			want: []string{"13: " + mismatch + "this points to `store::cursor`, not `store::store`"},
		},
		{
			name: "a C struct's field written",
			body: "  mut ticket = store::ticket_for(owner)\n  ticket.owner = cur\n",
			want: []string{"14: " + mismatch + "this points to `store::cursor`, not `store::store`"},
		},
		{
			name:  "a generic parameter bound by an earlier argument",
			body:  "  both(owner, tag)\n",
			after: "\nfn both(a: $T, b: $T) {}\n",
			want:  []string{"13: " + mismatch + "this points to `store::struct_tag`, not `store::store`"},
		},
		{
			name: "nowhere, through c::Pointer",
			body: "  let p: c::Pointer = cur\n  store::store_close(p)\n  let all: [c::Pointer] = [owner, tag]\n  mut q: c::Pointer = owner\n  q = tag\n",
		},
		{
			// Map literals are not among the places that warn: the
			// pointers pass as c::Pointer, silently, as before.
			name: "nowhere, in a map literal",
			body: "  let m = [\"a\": owner, \"b\": tag]\n",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			mainPath := storeProject(t, sitePrelude+test.body+"}\n"+test.after)
			sameWarnings(t, cWarnings(t, mainPath), test.want)
		})
	}
}

// A typed pointer written in Ard source is checked strictly: a pointer to
// another struct is an error there, whether it came from C or from source,
// since no program written before typed pointers names one.
func TestCStructPointersDeclaredInArdDoNotMix(t *testing.T) {
	requireHostCCompiler(t)
	mainPath := storeProject(t, sitePrelude+`  let s: store::store = tag
  keep(cur)
  let tickets: [store::cursor] = [owner]
}

fn keep(s: store::store) {}
`)
	got := checkCProject(t, mainPath)
	for _, want := range []string{
		"main.ard:13:", "main.ard:14:", "main.ard:15:",
		"store::struct_tag", "store::cursor",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("diagnostics do not mention %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "warning") {
		t.Errorf("diagnostics warn where they should fail:\n%s", got)
	}
}
