package cimport

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/akonwi/ard/compiler/manifest"
	"github.com/akonwi/ard/compiler/platform"
)

func TestFlagsSelectWhatPreambleSelects(t *testing.T) {
	config := manifest.CConfig{
		Flags: manifest.CFlags{CFlags: []string{"-DARD=1"}, LDFlags: []string{"-lz"}},
		Platforms: map[string]manifest.CFlags{
			"darwin": {LDFlags: []string{"-framework Metal"}},
			"linux":  {LDFlags: []string{"-lm"}},
			"unix":   {CFlags: []string{"-DUNIX"}},
		},
	}
	cflags, ldflags := Flags(config, platform.Platform{OS: "darwin", Arch: "arm64"})
	if got, want := fmt.Sprint(cflags, ldflags), "[-DARD=1 -DUNIX] [-lz -framework Metal]"; got != want {
		t.Fatalf("Flags = %s, want %s", got, want)
	}
}

func TestIncludesListAProjectDirectorysHeadersInNameOrder(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"b.h", "a.h", "a.c"} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	lines, err := Includes(Import{Name: "ffi/x", Dir: dir})
	if err != nil || fmt.Sprint(lines) != `[#include "a.h" #include "b.h"]` {
		t.Fatalf("Includes = %q, %v", lines, err)
	}
	lines, err = Includes(Import{Name: "z", Config: manifest.CConfig{Headers: []string{"zlib.h"}}})
	if err != nil || fmt.Sprint(lines) != "[#include <zlib.h>]" {
		t.Fatalf("Includes = %q, %v", lines, err)
	}
	if _, err := Includes(Import{Name: "ffi/empty", Dir: t.TempDir()}); err == nil {
		t.Fatal("a directory with no headers should be an error")
	}
}
