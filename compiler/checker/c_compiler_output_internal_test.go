package checker

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCCompilerErrorsKeepOnlyTheCompilersErrors(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"ffi/m/m.h", "ffi/m/m.c", "ffi/m/inner.h"} {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	probeCopy := "../ard-cimport-1/x/ffi/m/m.h"
	cases := []struct {
		name, output, want string
	}{
		{
			name: "warnings and their notes are left out; an error's notes stay",
			output: "# ard-c.invalid/p1/ffi/m\n" +
				"m.c:1:5: warning: unused variable 'x' [-Wunused-variable]\n" +
				"    1 | int x;\n" +
				"m.c:1:1: note: declared here\n" +
				"m.c:2:9: error: use of undeclared identifier 'y'\n" +
				"    2 | int z = y;\n" +
				"      |         ^\n" +
				"m.c:9:1: note: did you mean 'z'?\n" +
				"1 warning and 1 error generated.\n",
			want: "ffi/m/m.c:2:9: error: use of undeclared identifier 'y'\n" +
				"    2 | int z = y;\n" +
				"      |         ^\n" +
				"ffi/m/m.c:9:1: note: did you mean 'z'?",
		},
		{
			name: "includes through the probe are left out, the project's stay",
			output: "# ardcimport\n" +
				"In file included from ./probe.go:5:\n" +
				"In file included from " + probeCopy + ":3:\n" +
				"../ard-cimport-1/x/ffi/m/inner.h:1:2: error: \"needs FOO\"\n" +
				"/tmp/ard-cimport-1/probe.go:7:8: could not import C (no metadata for C)\n",
			want: "In file included from ffi/m/m.h:3:\n" +
				"ffi/m/inner.h:1:2: error: \"needs FOO\"",
		},
		{
			name:   "an error with no file, such as a bad flag",
			output: "# ard-c.invalid/p1/ffi/m\nclang: error: unknown argument: '-fnope'\n",
			want:   "clang: error: unknown argument: '-fnope'",
		},
		{
			name:   "a file outside the import is left as it is",
			output: "/usr/include/stdio.h:3:1: error: oops\n",
			want:   "/usr/include/stdio.h:3:1: error: oops",
		},
		{
			name:   "no compiler errors",
			output: "no C directory ffi/m in /somewhere",
			want:   "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := cCompilerErrors(tc.output, "ffi/m", root, true); got != tc.want {
				t.Fatalf("got\n%s\nwant\n%s", got, tc.want)
			}
		})
	}
	if got, want := cCompilerErrors("m.c:2:9: error: e\n", "ffi/m", root, false), filepath.Join(root, "ffi", "m", "m.c")+":2:9: error: e"; got != want {
		t.Fatalf("a dependency's file = %q, want %q", got, want)
	}
}
