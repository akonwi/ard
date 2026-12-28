package gobuild

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

const cgoFFI = "package ffi\n\n// static int twice(int x) { return 2 * x; }\nimport \"C\"\n\nimport \"app/shared\"\n\nfunc Shout(s string) string { return shared.Upper(s) + string(rune('0'+C.twice(2))) }\n"

func TestNeedsCgoListsPackagesOutsideTheStandardLibrary(t *testing.T) {
	// The program imports net, which has cgo files when cgo is on, but a
	// standard library package does not need cgo: it has a pure Go version.
	pure := workspace(t, map[string]string{"shared/net.go": "package shared\n\nimport _ \"net\"\n"})
	got, ran, err := needsCgo(context.Background(), testOptions(t, pure))
	if err != nil {
		t.Fatalf("NeedsCgo: %v", err)
	}
	if len(got.Packages) != 0 {
		t.Fatalf("NeedsCgo = %v for a program without cgo of its own", got)
	}
	if ran != 1 {
		t.Fatalf("first query ran the go command %d times, want 1", ran)
	}

	withCgo := workspace(t, map[string]string{"ffi/ffi.go": cgoFFI})
	got, _, err = needsCgo(context.Background(), testOptions(t, withCgo))
	if err != nil {
		t.Fatalf("NeedsCgo: %v", err)
	}
	if !slices.Equal(got.Packages, []string{"app/ffi"}) || len(got.CXX) != 0 {
		t.Fatalf("NeedsCgo = %v, want [app/ffi]", got)
	}
}

func TestNeedsCgoAsksTheGoCommandOnlyWhenItsInputsChange(t *testing.T) {
	dir := workspace(t, nil)
	opts := testOptions(t, dir)
	if _, ran, err := needsCgo(context.Background(), opts); err != nil || ran != 1 {
		t.Fatalf("first query: ran %d, %v", ran, err)
	}
	if got, ran, err := needsCgo(context.Background(), opts); err != nil || ran != 0 || len(got.Packages) != 0 {
		t.Fatalf("unchanged inputs: got %v, ran %d, %v; want the cached answer", got, ran, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ffi", "ffi.go"), []byte(cgoFFI), 0o644); err != nil {
		t.Fatal(err)
	}
	got, ran, err := needsCgo(context.Background(), opts)
	if err != nil || ran != 1 || !slices.Equal(got.Packages, []string{"app/ffi"}) {
		t.Fatalf("after adding cgo: got %v, ran %d, %v", got, ran, err)
	}
}

func TestNeedsCgoIgnoresTheCallersCgoSetting(t *testing.T) {
	opts := testOptions(t, workspace(t, map[string]string{"ffi/ffi.go": cgoFFI}))
	opts.Env = append(opts.Env, "CGO_ENABLED=0")
	got, err := NeedsCgo(context.Background(), opts)
	if err != nil || !slices.Equal(got.Packages, []string{"app/ffi"}) {
		t.Fatalf("NeedsCgo with CGO_ENABLED=0 = %v, %v; want [app/ffi]", got, err)
	}
}

func TestNeedsCgoWithoutACacheWritesNothing(t *testing.T) {
	opts := testOptions(t, workspace(t, map[string]string{"ffi/ffi.go": cgoFFI}))
	opts.CacheDir = ""
	t.Chdir(t.TempDir())
	for range 2 {
		got, ran, err := needsCgo(context.Background(), opts)
		if err != nil || ran != 1 || !slices.Equal(got.Packages, []string{"app/ffi"}) {
			t.Fatalf("NeedsCgo without a cache = %v, ran %d, %v", got, ran, err)
		}
	}
	if entries, _ := os.ReadDir("."); len(entries) != 0 {
		t.Fatalf("NeedsCgo wrote %v into the working directory", entries)
	}
}

func TestNeedsCgoNamesPackagesWithCxxFiles(t *testing.T) {
	opts := testOptions(t, workspace(t, map[string]string{
		"ffi/ffi.go":   "package ffi\n\n// int twice(int x);\nimport \"C\"\n\nimport \"app/shared\"\n\nfunc Shout(s string) string { return shared.Upper(s) + string(rune('0'+C.twice(2))) }\n",
		"ffi/twice.cc": "extern \"C\" int twice(int x) { return 2 * x; }\n",
	}))
	got, err := NeedsCgo(context.Background(), opts)
	if err != nil || !slices.Equal(got.Packages, []string{"app/ffi"}) || !slices.Equal(got.CXX, []string{"app/ffi"}) {
		t.Fatalf("NeedsCgo = %+v, %v; want app/ffi with C++", got, err)
	}
}
