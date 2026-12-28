package gobuild

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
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

func TestNeedsCgoNamesPackagesConstrainedOnCgo(t *testing.T) {
	// No C here, but cgo decides which of these files is compiled, and so
	// what the package declares.
	opts := testOptions(t, workspace(t, map[string]string{
		"shared/with_cgo.go":    "//go:build cgo\n\npackage shared\n\nfunc Thing() string { return \"cgo\" }\n",
		"shared/without_cgo.go": "//go:build !cgo\n\npackage shared\n\nfunc Other() string { return \"no cgo\" }\n",
	}))
	got, err := NeedsCgo(context.Background(), opts)
	if err != nil || len(got.Packages) != 0 || !slices.Equal(got.Constrained, []string{"app/shared"}) || !got.Needed() {
		t.Fatalf("NeedsCgo = %+v, %v; want app/shared constrained on cgo", got, err)
	}
	plain, err := NeedsCgo(context.Background(), testOptions(t, workspace(t, nil)))
	if err != nil || plain.Needed() {
		t.Fatalf("NeedsCgo for a program without cgo = %+v, %v", plain, err)
	}
}

func TestNeedsCgoFollowsAnAlternateModfile(t *testing.T) {
	plain, withCgo := t.TempDir(), t.TempDir()
	writeFiles(t, plain, map[string]string{
		"go.mod": "module example.com/dep\n\ngo 1.27\n",
		"dep.go": "package dep\n\nconst Word = \"plain\"\n",
	})
	writeFiles(t, withCgo, map[string]string{
		"go.mod": "module example.com/dep\n\ngo 1.27\n",
		"dep.go": "package dep\n\n// int seven(void) { return 7; }\nimport \"C\"\n\nvar Word = string(rune('0' + C.seven()))\n",
	})
	alt := func(dir string) string {
		return "module app\n\ngo 1.27\n\nrequire example.com/dep v0.0.0\n\nreplace example.com/dep => " + dir + "\n"
	}
	dir := workspace(t, map[string]string{
		"ffi/ffi.go": "package ffi\n\nimport \"example.com/dep\"\n\nfunc Shout(s string) string { return dep.Word }\n",
		"alt.mod":    alt(plain),
	})
	opts := testOptions(t, dir, "-modfile=alt.mod")
	if got, _, err := needsCgo(context.Background(), opts); err != nil || got.Needed() {
		t.Fatalf("with the plain replacement: %+v, %v", got, err)
	}
	writeFiles(t, dir, map[string]string{"alt.mod": alt(withCgo)})
	got, ran, err := needsCgo(context.Background(), opts)
	if err != nil || ran != 1 || !slices.Equal(got.Packages, []string{"example.com/dep"}) {
		t.Fatalf("after editing alt.mod: %+v, ran %d, %v; want example.com/dep", got, ran, err)
	}
}

func TestModfileFlag(t *testing.T) {
	for _, tt := range []struct {
		goflags string
		args    []string
		want    string
	}{
		{"", nil, ""},
		{"", []string{"-modfile=a.mod"}, "a.mod"},
		{"", []string{"--modfile=b.mod"}, "b.mod"},
		{"-mod=mod -modfile=c.mod", nil, "c.mod"},
		{"-modfile=c.mod", []string{"-modfile=a.mod"}, "a.mod"},
		{"-modfile=first.mod -modfile=last.mod", nil, "last.mod"},
		{"'-modfile=/tmp/a b/alt.mod' -mod=mod", nil, "/tmp/a b/alt.mod"},
	} {
		if got := ModfileFlag(tt.goflags, tt.args); got != tt.want {
			t.Errorf("ModfileFlag(%q, %q) = %q, want %q", tt.goflags, tt.args, got, tt.want)
		}
	}
}

func TestNeedsCgoFollowsAModfileFromTheGoEnvFile(t *testing.T) {
	plain, withCgo := t.TempDir(), t.TempDir()
	writeFiles(t, plain, map[string]string{
		"go.mod": "module example.com/dep\n\ngo 1.27\n",
		"dep.go": "package dep\n\nconst Word = \"plain\"\n",
	})
	writeFiles(t, withCgo, map[string]string{
		"go.mod": "module example.com/dep\n\ngo 1.27\n",
		"dep.go": "package dep\n\n// int seven(void) { return 7; }\nimport \"C\"\n\nvar Word = string(rune('0' + C.seven()))\n",
	})
	alt := func(dir string) string {
		return "module app\n\ngo 1.27\n\nrequire example.com/dep v0.0.0\n\nreplace example.com/dep => " + dir + "\n"
	}
	dir := workspace(t, map[string]string{
		"ffi/ffi.go":      "package ffi\n\nimport \"example.com/dep\"\n\nfunc Shout(s string) string { return dep.Word }\n",
		"alt dir/alt.mod": alt(plain),
	})
	goenv := filepath.Join(t.TempDir(), "env")
	if err := os.WriteFile(goenv, []byte("GOFLAGS='-modfile="+filepath.Join(dir, "alt dir", "alt.mod")+"'\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	opts := testOptions(t, dir)
	env := opts.Env[:0:0]
	for _, kv := range opts.Env {
		if !strings.HasPrefix(kv, "GOFLAGS=") && !strings.HasPrefix(kv, "GOENV=") {
			env = append(env, kv)
		}
	}
	opts.Env = append(env, "GOENV="+goenv)
	opts.Args = []string{"-mod=mod"}
	if got, _, err := needsCgo(context.Background(), opts); err != nil || got.Needed() {
		t.Fatalf("with the plain replacement: %+v, %v", got, err)
	}
	writeFiles(t, dir, map[string]string{"alt dir/alt.mod": alt(withCgo)})
	got, ran, err := needsCgo(context.Background(), opts)
	if err != nil || ran != 1 || !slices.Equal(got.Packages, []string{"example.com/dep"}) {
		t.Fatalf("after editing alt.mod: %+v, ran %d, %v; want example.com/dep", got, ran, err)
	}
}

func TestNeedsCgoIgnoresConstraintsThePlatformRulesOut(t *testing.T) {
	// The cgo-only file is for Linux, so on Windows cgo changes nothing.
	dir := workspace(t, map[string]string{
		"shared/extra_linux.go": "//go:build cgo\n\npackage shared\n\nfunc Extra() {}\n",
	})
	opts := testOptions(t, dir)
	opts.Env = append(opts.Env, "GOOS=windows", "GOARCH=amd64")
	got, err := NeedsCgo(context.Background(), opts)
	if err != nil || got.Needed() {
		t.Fatalf("NeedsCgo for windows = %+v, %v; want nothing", got, err)
	}
	opts.Env = append(opts.Env, "GOOS=linux")
	got, err = NeedsCgo(context.Background(), opts)
	if err != nil || !slices.Equal(got.Constrained, []string{"app/shared"}) {
		t.Fatalf("NeedsCgo for linux = %+v, %v; want app/shared", got, err)
	}
}

func TestNeedsCgoCountsAPackageWithOnlyCgoConstrainedFiles(t *testing.T) {
	// Without cgo the package has no files at all.
	dir := workspace(t, map[string]string{
		"shared/shared.go": "//go:build cgo\n\npackage shared\n\nimport \"strings\"\n\nfunc Upper(s string) string { return strings.ToUpper(s) }\n",
	})
	got, err := NeedsCgo(context.Background(), testOptions(t, dir))
	if err != nil || !slices.Equal(got.Constrained, []string{"app/shared"}) {
		t.Fatalf("NeedsCgo = %+v, %v; want app/shared", got, err)
	}
}

func TestNeedsCgoFollowsOverlaidFiles(t *testing.T) {
	dir := workspace(t, nil)
	replacement := filepath.Join(t.TempDir(), "shared.go")
	writeFiles(t, filepath.Dir(replacement), map[string]string{
		"shared.go": "package shared\n\nimport \"strings\"\n\nfunc Upper(s string) string { return strings.ToUpper(s) }\n",
	})
	overlay := filepath.Join(t.TempDir(), "overlay.json")
	data, _ := json.Marshal(map[string]any{"Replace": map[string]string{filepath.Join(dir, "shared", "shared.go"): replacement}})
	if err := os.WriteFile(overlay, data, 0o644); err != nil {
		t.Fatal(err)
	}
	opts := testOptions(t, dir, "-overlay="+overlay)
	if got, _, err := needsCgo(context.Background(), opts); err != nil || got.Needed() {
		t.Fatalf("with a pure replacement: %+v, %v", got, err)
	}
	// The overlay file stays the same; the file it names gains cgo.
	writeFiles(t, filepath.Dir(replacement), map[string]string{
		"shared.go": "package shared\n\n// int seven(void) { return 7; }\nimport \"C\"\n\nfunc Upper(s string) string { return s }\n",
	})
	got, ran, err := needsCgo(context.Background(), opts)
	if err != nil || ran != 1 || !slices.Equal(got.Packages, []string{"app/shared"}) {
		t.Fatalf("after editing the replacement: %+v, ran %d, %v; want app/shared", got, ran, err)
	}
}

func TestNeedsCgoReadsTheFilesAnOverlayPutsInPlace(t *testing.T) {
	dir := workspace(t, nil)
	// No cgo in the workspace's own file; the overlay's adds a constraint.
	replacement := filepath.Join(t.TempDir(), "shared.go")
	writeFiles(t, filepath.Dir(replacement), map[string]string{
		"shared.go": "//go:build cgo\n\npackage shared\n\nimport \"strings\"\n\nfunc Upper(s string) string { return strings.ToUpper(s) }\n",
	})
	overlay := filepath.Join(t.TempDir(), "overlay.json")
	data, _ := json.Marshal(map[string]any{"Replace": map[string]string{filepath.Join(dir, "shared", "shared.go"): replacement}})
	if err := os.WriteFile(overlay, data, 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := NeedsCgo(context.Background(), testOptions(t, dir, "-overlay="+overlay))
	if err != nil || !slices.Equal(got.Constrained, []string{"app/shared"}) {
		t.Fatalf("NeedsCgo = %+v, %v; want app/shared", got, err)
	}
}

func TestNeedsCgoComparesARaceBuildWithoutTheDetector(t *testing.T) {
	// The race detector needs cgo on Linux, so listing with cgo off must not
	// ask for it; the race tag still selects the race build's files.
	dir := workspace(t, map[string]string{
		"shared/race.go": "//go:build race && cgo\n\npackage shared\n\nfunc Racing() {}\n",
	})
	opts := testOptions(t, dir, "-race")
	opts.Env = append(opts.Env, "GOOS=linux", "GOARCH=amd64")
	got, err := NeedsCgo(context.Background(), opts)
	if err != nil || !slices.Equal(got.Constrained, []string{"app/shared"}) {
		t.Fatalf("NeedsCgo = %+v, %v; want app/shared", got, err)
	}
	opts.Args = nil
	if got, err := NeedsCgo(context.Background(), opts); err != nil || got.Needed() {
		t.Fatalf("NeedsCgo without -race = %+v, %v; want nothing", got, err)
	}
}

func TestRaceAsTag(t *testing.T) {
	env, args := raceAsTag([]string{"GOFLAGS=-tags=a -race", "GOENV=off"}, []string{"-mod=mod", "-tags=b"})
	if got := strings.Join(env, " "); got != "GOENV=off GOFLAGS=-buildvcs=false" {
		t.Errorf("env = %q", got)
	}
	if got := strings.Join(args, " "); got != "-mod=mod -tags=b,race" {
		t.Errorf("args = %q", got)
	}
	env, args = raceAsTag([]string{"GOFLAGS=-tags=a", "GOENV=off"}, []string{"-tags=b"})
	if strings.Join(env, " ") != "GOFLAGS=-tags=a GOENV=off" || strings.Join(args, " ") != "-tags=b" {
		t.Errorf("without -race: %q %q", env, args)
	}
}

func TestRaceFlagReadsBooleansLikeGo(t *testing.T) {
	for _, tt := range []struct {
		goflags string
		args    []string
		want    bool
	}{
		{"", nil, false},
		{"-race", nil, true},
		{"-race=True", nil, true},
		{"-race=t", nil, true},
		{"-race=0", nil, false},
		{"-race", []string{"-race=false"}, false},
		{"-race=nonsense", nil, false},
	} {
		if got := RaceFlag(tt.goflags, tt.args); got != tt.want {
			t.Errorf("RaceFlag(%q, %q) = %v, want %v", tt.goflags, tt.args, got, tt.want)
		}
	}
	env, args := raceAsTag([]string{"GOFLAGS=-race=True"}, nil)
	if strings.Join(env, " ") != "GOFLAGS=-buildvcs=false" || strings.Join(args, " ") != "-tags=race" {
		t.Errorf("raceAsTag(-race=True) = %q, %q", env, args)
	}
}
