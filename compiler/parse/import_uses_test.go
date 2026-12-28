package parse

import (
	"reflect"
	"testing"
)

func TestImportUses(t *testing.T) {
	source := `use c:ffi/host
use c:sqlite3 as db

struct Window {
  size: host::nt_size,
}

fn open(path: Str) host::nt_point {
  host::nt_run("demo", 800.0, 600.0)
  let cursor = host::NT_TEXT
  match cursor {
    host::NT_ARROW => (),
    _ => (),
  }
  let p = host::nt_point{x: 1.0, y: 2.0}
  let handle = db::sqlite3_open(path, list::new<host::nt_handle>())
  p
}`
	result := Parse([]byte(source), "main.ard")
	if len(result.Errors) > 0 {
		t.Fatalf("parse errors: %v", result.Errors)
	}
	got := ImportUses(result.Program)
	want := map[string]map[string]bool{
		"host": {"nt_size": true, "nt_point": true, "nt_run": true, "NT_TEXT": true, "NT_ARROW": true, "nt_handle": true},
		"db":   {"sqlite3_open": true},
		"list": {"new": true},
	}
	if !reflect.DeepEqual(got, map[string]map[string]bool(want)) {
		t.Fatalf("ImportUses:\n got %v\nwant %v", got, want)
	}
}
