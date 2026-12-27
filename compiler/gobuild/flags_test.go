package gobuild

import (
	"errors"
	"reflect"
	"testing"
)

func TestSplitQuoted(t *testing.T) {
	tests := []struct {
		in   string
		want []string
	}{
		{"", nil},
		{"-s -w", []string{"-s", "-w"}},
		{"  -X  a=b  ", []string{"-X", "a=b"}},
		{`'-ldflags=-X main.v=1 -s' -race`, []string{"-ldflags=-X main.v=1 -s", "-race"}},
		{`-X "main.name=a b"`, []string{"-X", "main.name=a b"}},
	}
	for _, test := range tests {
		got, err := splitQuoted(test.in)
		if err != nil {
			t.Fatalf("splitQuoted(%q): %v", test.in, err)
		}
		if !reflect.DeepEqual(got, test.want) {
			t.Errorf("splitQuoted(%q) = %q, want %q", test.in, got, test.want)
		}
		if back, _ := splitQuoted(quoteJoin(got)); !reflect.DeepEqual(back, got) {
			t.Errorf("quoteJoin(%q) does not split back: %q", got, back)
		}
	}
	if _, err := splitQuoted(`-X 'unterminated`); err == nil {
		t.Error("splitQuoted accepted an unterminated quote")
	}
}

func TestParseBuildFlagsAppliesGOFLAGSThenArguments(t *testing.T) {
	flags, err := parseBuildFlags(
		[]string{"-race", "-trimpath", "-tags=a,b", "-buildvcs=false", "-mod=mod", "-gcflags=all=-N", "-ldflags=-X main.v=1"},
		[]string{"-tags=c", "-gcflags=./...=-l", "-ldflags=-s -w", "-buildmode=pie"},
	)
	if err != nil {
		t.Fatal(err)
	}
	if !flags.race || !flags.trimpath || flags.buildvcs != "false" || flags.buildmode != "pie" {
		t.Fatalf("flags = %+v", flags)
	}
	if !reflect.DeepEqual(flags.tags, []string{"c"}) {
		t.Fatalf("tags = %q, want the command line's", flags.tags)
	}
	want := []perPackageFlags{{pattern: "all", flags: []string{"-N"}}, {pattern: "./...", flags: []string{"-l"}}}
	if !reflect.DeepEqual(flags.gcflags, want) {
		t.Fatalf("gcflags = %+v", flags.gcflags)
	}
	main := pkgRef{importPath: "app", dir: "/w", cmdline: true}
	if got := flagsFor(flags.ldflags, main, "/w"); !reflect.DeepEqual(got, []string{"-s", "-w"}) {
		t.Fatalf("ldflags for main = %q, want the command line's to replace GOFLAGS'", got)
	}
}

func TestParseBuildFlagsRejectsWhatArdDoesNotRun(t *testing.T) {
	for _, field := range []string{"-toolexec=x", "-cover", "-gcflags=-N", "-asmflags=-I x", "-buildmode=c-shared", "-asan", "-msan", "-compiler=gccgo", "-overlay=o.json", "-pgo=cpu.pprof", "-linkshared"} {
		if _, err := parseBuildFlags([]string{field}, nil); !errors.Is(err, ErrUnsupported) {
			t.Errorf("parseBuildFlags(%q) = %v, want ErrUnsupported", field, err)
		}
	}
}

func TestRelativeWildcardMatchesItsOwnDirectory(t *testing.T) {
	entries := []perPackageFlags{{pattern: "./...", flags: []string{"-tree"}}}
	for _, p := range []pkgRef{{importPath: "app", dir: "/w", cmdline: true}, {importPath: "app/a/b", dir: "/w/a/b"}} {
		if got := flagsFor(entries, p, "/w"); len(got) != 1 {
			t.Errorf("./... does not match %s in %s", p.importPath, p.dir)
		}
	}
	if got := flagsFor(entries, pkgRef{importPath: "other", dir: "/wx"}, "/w"); len(got) != 0 {
		t.Errorf("./... matches a sibling directory")
	}
}

func TestFlagsForMatchesPatternsLikeTheGoCommand(t *testing.T) {
	entries := []perPackageFlags{
		{pattern: "all", flags: []string{"-all"}},
		{pattern: "std", flags: []string{"-std"}},
		{pattern: "./...", flags: []string{"-tree"}},
		{pattern: "", flags: []string{"-cmdline"}},
		{pattern: "app/lib/...", flags: []string{"-lib"}},
		{pattern: "./ffi", flags: []string{"-ffi"}},
	}
	tests := []struct {
		name string
		pkg  pkgRef
		want string
	}{
		{"main package", pkgRef{importPath: "app", dir: "/w", cmdline: true}, "-cmdline"},
		{"package under the workspace", pkgRef{importPath: "app/other", dir: "/w/other"}, "-tree"},
		{"import path wildcard", pkgRef{importPath: "app/lib/deep", dir: "/w/lib/deep"}, "-lib"},
		{"wildcard matches its prefix", pkgRef{importPath: "app/lib", dir: "/w/lib"}, "-lib"},
		{"relative directory", pkgRef{importPath: "app/ffi", dir: "/w/ffi"}, "-ffi"},
		{"standard library", pkgRef{importPath: "fmt", dir: "/goroot/src/fmt", standard: true}, "-std"},
		{"module outside the workspace", pkgRef{importPath: "example.com/m", dir: "/mod/m"}, "-all"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := flagsFor(entries, test.pkg, "/w")
			if len(got) != 1 || got[0] != test.want {
				t.Errorf("flagsFor = %q, want %q", got, test.want)
			}
		})
	}
}
