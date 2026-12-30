package cimport

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/akonwi/ard/compiler/manifest"
	"github.com/akonwi/ard/compiler/platform"
	"github.com/akonwi/ard/compiler/toolchain"
)

// The compile that reads typedefs (ADR 0135) runs the C compiler with the
// flags cgo runs it with for the same import: the go command's CC,
// CGO_CPPFLAGS and CGO_CFLAGS, the import's pkg-config cflags (options
// first, run in the package's directory, its output split as the go
// command splits it), its own and its platform's cflags with ${SRCDIR}
// expanded, -I on its directory, and cgo's flags for the machine. Both
// compiles go through a C compiler that logs its arguments.
func TestTypedefCompileSeesCgosFlags(t *testing.T) {
	requireCC(t)
	if _, err := exec.LookPath("pkg-config"); err != nil {
		t.Skip("no pkg-config")
	}
	root := t.TempDir()
	dir := filepath.Join(root, "ffi", "api")
	writeFiles(t, dir, map[string]string{"api.h": "typedef struct _Widget Widget;\nint api(void);\n"})
	pcDir := filepath.Join(root, "pc")
	writeFiles(t, pcDir, map[string]string{"ardtest.pc": "Name: ardtest\nDescription: test\nVersion: 1\nCflags: -DFROM_PC=1 -I" + strings.ReplaceAll(filepath.Join(root, "pc inc"), " ", `\ `) + "\nCflags.private: -DPC_STATIC=1\n"})
	cc, err := exec.LookPath("cc")
	if err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(root, "cc.log")
	wrapper := filepath.Join(root, "logging-cc")
	script := "#!/bin/sh\nfor arg in \"$@\"; do printf '%s\\n' \"$arg\" >> " + log + "; done\necho '--end--' >> " + log + "\nexec " + cc + " \"$@\"\n"
	if err := os.WriteFile(wrapper, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	host := platform.Of(runtime.GOOS, runtime.GOARCH)
	imp := Import{Name: "ffi/api", Dir: dir, Config: manifest.CConfig{
		PkgConfig: "--static ardtest",
		Flags:     manifest.CFlags{CFlags: []string{"-DOWN=1", "-isystem " + filepath.Join(root, "sys"), "-I${SRCDIR}/inc"}},
		Platforms: map[string]manifest.CFlags{
			host.OS:    {CFlags: []string{"-DHOST=1"}},
			"plan9":    {CFlags: []string{"-DNOT_HOST=1"}},
			"anywhere": {CFlags: []string{"-DNOT_A_PLATFORM=1"}},
		},
	}}
	env := append(os.Environ(), "CC="+wrapper, "CGO_CFLAGS=-O1 -DENV_C=1", "CGO_CPPFLAGS=-DENV_CPP=1", "CGO_ENABLED=1", "PKG_CONFIG_PATH="+pcDir)

	preamble, err := Preamble(imp, host)
	if err != nil {
		t.Fatal(err)
	}
	module := filepath.Join(root, "probe")
	writeFiles(t, module, map[string]string{
		"go.mod":   "module ardprobe\n\ngo 1.27\n",
		"probe.go": "package probe\n\n/*\n" + preamble + "*/\nimport \"C\"\n\nvar _ = C.api\n",
	})
	tc, err := toolchain.Current()
	if err != nil {
		t.Fatal(err)
	}
	if out, err := tc.Command(module, env, "build", "-o", os.DevNull, ".").CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	if _, err := readTypedefs(context.Background(), module, Request{Import: imp, Target: host, Env: env}); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	var theirs, ours []string
	for _, call := range strings.Split(string(data), "--end--\n") {
		args := strings.Split(strings.TrimSuffix(call, "\n"), "\n")
		switch {
		case slices.Contains(args, "-fno-eliminate-unused-debug-types"):
			ours = compileFlags(args, "-gdwarf-4", "-fno-eliminate-unused-debug-types", "-c", "-o")
		case slices.Contains(args, "-gdwarf-2") && slices.Contains(args, "-DOWN=1") && !slices.Contains(args, "-O0"):
			// The compile cgo reads types from (gccDebug in cmd/cgo), less
			// what makes it a compile: its output, its input, its DWARF.
			theirs = compileFlags(args, "-gdwarf-2", "-c", "-xc", "-")
		}
	}
	if theirs == nil || ours == nil {
		t.Fatalf("compiles not found in the log:\n%s", data)
	}
	if got, want := strings.Join(ours, " "), strings.Join(theirs, " "); got != want {
		t.Fatalf("typedef compile flags:\n  %s\ncgo's:\n  %s", got, want)
	}
	for _, want := range []string{"-I" + filepath.Join(root, "pc inc"), "-I" + module + "/inc"} {
		if !slices.Contains(ours, want) {
			t.Errorf("flags %q lack %q", ours, want)
		}
	}
}

// compileFlags are a C compiler's arguments without the files, the go
// command's output directory, and drop.
func compileFlags(args []string, drop ...string) []string {
	var flags []string
	for i := 0; i < len(args); i++ {
		switch arg := args[i]; {
		case slices.Contains(drop, arg):
			if arg == "-o" {
				i++
			}
		case strings.HasPrefix(arg, "-o") && slices.Contains(drop, "-"):
			// cgo writes -o<file> as one argument.
		case arg == "-I" && i+1 < len(args) && strings.Contains(args[i+1], "go-build"):
			i++
		case strings.HasSuffix(arg, ".c"):
		default:
			flags = append(flags, arg)
		}
	}
	return flags
}

// Split DWARF would leave the typedefs in a companion file the object
// does not hold, so the compile that reads them asks for none.
func TestTypedefsAreReadDespiteSplitDWARF(t *testing.T) {
	requireCC(t)
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"api.h": "typedef struct _Widget Widget;\n"})
	host := platform.Of(runtime.GOOS, runtime.GOARCH)
	env := append(os.Environ(), "CGO_CFLAGS=-g -O2 -gsplit-dwarf")
	found, err := readTypedefs(context.Background(), dir, Request{Import: Import{Name: "ffi/api", Dir: dir}, Target: host, Env: env})
	if err != nil {
		t.Fatal(err)
	}
	if found.typedefs["Widget"] != "struct__Widget" {
		t.Errorf("Typedefs = %v", found.typedefs)
	}
}

// Structs are named by their tags, with the reason, when the headers'
// typedefs cannot be read, as with a C compiler that lacks a flag the
// compile needs; the declarations are found as before.
func TestResolveNamesStructsByTagsWhenTypedefsCannotBeRead(t *testing.T) {
	requireCC(t)
	cc, err := exec.LookPath("cc")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	wrapper := filepath.Join(bin, "cc-without-debug-types")
	script := "#!/bin/sh\ncase \"$*\" in *-fno-eliminate-unused-debug-types*) echo 'unknown argument: -fno-eliminate-unused-debug-types' >&2; exit 1;; esac\nexec " + cc + " \"$@\"\n"
	if err := os.WriteFile(wrapper, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	header := "typedef struct _Widget Widget;\nWidget *widget_new(void);\n"
	writeFiles(t, dir, map[string]string{"api.h": header})
	imp := Import{Name: "ffi/api", Dir: dir}
	host := platform.Of(runtime.GOOS, runtime.GOARCH)
	preamble, err := Preamble(imp, host)
	if err != nil {
		t.Fatal(err)
	}
	decls, err := Resolve(context.Background(), Request{Preamble: preamble, Names: []string{"widget_new"}, Env: append(os.Environ(), "CC="+wrapper), Import: imp, Target: host})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if decls.Functions["widget_new"] == nil {
		t.Fatalf("widget_new was not found: %+v", decls)
	}
	if !strings.Contains(decls.NamingProblem, "unknown argument") {
		t.Errorf("NamingProblem = %q, want the compiler's error", decls.NamingProblem)
	}
	if got := decls.StructName("struct__Widget"); got != "struct__Widget" {
		t.Errorf("StructName = %q, want the tag", got)
	}
	binding, err := GenerateBinding("api", preamble, decls)
	if err != nil {
		t.Fatal(err)
	}
	if binding.NamingProblem == "" || !strings.Contains(string(binding.Source), "type C_struct__Widget = ardc.Opaque") {
		t.Errorf("binding:\n%s\nNamingProblem = %q", binding.Source, binding.NamingProblem)
	}
}

// The typedefs are read from an object for the target, which zig writes
// as ELF, COFF or Mach-O. For Windows it writes CodeView too, and so
// names an unnamed struct by its first typedef: a tag C has not declared.
func TestTypedefsAreReadForTheTarget(t *testing.T) {
	if _, err := exec.LookPath("zig"); err != nil {
		t.Skip("no zig")
	}
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"api.h": "typedef struct _Widget Widget;\ntypedef struct { int r; } color_t, Color;\ntypedef struct ticket { int id; } ticket;\ntypedef Widget Widget2;\ntypedef const Color Shade;\n"})
	for target, goTarget := range map[string]platform.Platform{
		"x86_64-linux-musl":  {OS: "linux", Arch: "amd64"},
		"x86_64-windows-gnu": {OS: "windows", Arch: "amd64"},
		"aarch64-macos":      {OS: "darwin", Arch: "arm64"},
	} {
		t.Run(target, func(t *testing.T) {
			env := append(os.Environ(), "CC=zig cc -target "+target, "CGO_ENABLED=1", "GOOS="+goTarget.OS, "GOARCH="+goTarget.Arch)
			found, err := readTypedefs(context.Background(), dir, Request{Import: Import{Name: "ffi/api", Dir: dir}, Target: goTarget, Env: env})
			if err != nil {
				t.Fatal(err)
			}
			typedefs, untagged := found.typedefs, found.untagged
			if target == "x86_64-windows-gnu" && untagged["struct_color_t"] != "unnamed Color" || target != "x86_64-windows-gnu" && len(untagged) > 0 {
				t.Errorf("untagged = %v", untagged)
			}
			want := map[string]string{"Widget": "struct__Widget", "color_t": "unnamed Color", "Color": "unnamed Color", "ticket": "struct_ticket"}
			for name, key := range want {
				if typedefs[name] != key {
					t.Errorf("Typedefs[%s] = %q, want %q", name, typedefs[name], key)
				}
			}
			if _, ok := typedefs["Widget2"]; ok {
				t.Errorf("a typedef of a typedef names no struct directly")
			}
			for name, key := range map[string]string{"Widget2": "struct__Widget", "Shade": "unnamed Color"} {
				if found.spellings[name] != key {
					t.Errorf("Spellings[%s] = %q, want %q", name, found.spellings[name], key)
				}
			}
		})
	}
}

// Where C declares a struct with the tag zig cc makes up for an unnamed
// one, cgo reads the two as one struct, so a program that reaches it is an
// error rather than one struct's layout used for the other. One that does
// not reach it resolves as before.
func TestAMadeUpTagThatCDeclaresIsAnError(t *testing.T) {
	if _, err := exec.LookPath("zig"); err != nil {
		t.Skip("no zig")
	}
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"api.h": `struct color_t { double x; };
typedef struct { int r; } color_t, Color;
struct struct_reserved { double other; };
typedef struct { int n; } struct_reserved, Good;
struct good { int g; };
typedef struct { int n; } struct_lone;
typedef struct_lone Lone;
struct color_t real(void);
Color made(void);
struct good fine(void);
`})
	target := platform.Platform{OS: "windows", Arch: "amd64"}
	imp := Import{Name: "ffi/api", Dir: dir}
	env := append(os.Environ(), "CC=zig cc -target x86_64-windows-gnu", "CGO_ENABLED=1", "GOOS=windows", "GOARCH=amd64")
	found, err := readTypedefs(context.Background(), dir, Request{Import: imp, Target: target, Env: env})
	if err != nil {
		t.Fatal(err)
	}
	// A typedef named like a tag names nothing, but its made-up tag is
	// found all the same.
	if got := strings.Join(found.conflicts, " "); got != "struct_color_t struct_struct_reserved" {
		t.Errorf("conflicts = %q", got)
	}

	// A made-up tag whose direct typedefs cgo reserves is keyed by a
	// typedef of one of them.
	if found.untagged["struct_struct_lone"] != "unnamed Lone" || found.spellings["Lone"] != "unnamed Lone" {
		t.Errorf("untagged = %v, spellings = %v", found.untagged, found.spellings)
	}

	// Resolve fails only for declarations that reach such a tag, or that
	// reach a made-up tag as incomplete, which only C's struct can be.
	forward := &Decls{Functions: map[string]*Function{"forward": {Result: &Type{Kind: Pointer, Elem: &Type{Kind: Opaque, Tag: "struct_struct_lone"}}}}}
	if tag := forward.madeUpConflict(found); tag != "struct_struct_lone" {
		t.Errorf("madeUpConflict = %q, want struct_struct_lone", tag)
	}
	fine := &Decls{Functions: map[string]*Function{"fine": {Result: &Type{Kind: Struct, Tag: "struct_good"}}}}
	if tag := fine.reachedTag(found.conflicts); tag != "" {
		t.Errorf("reachedTag = %q for a program that reaches none", tag)
	}
	conflicting := &Decls{Functions: map[string]*Function{"real": {Result: &Type{Kind: Pointer, Elem: &Type{Kind: Struct, Cgo: "struct_color_t"}}}}}
	if tag := conflicting.reachedTag(found.conflicts); tag != "struct_color_t" {
		t.Errorf("reachedTag = %q, want struct_color_t", tag)
	}
}

// cgo compiles the headers after its prolog, which includes stddef.h, so
// a header may use size_t without including it.
func TestTypedefsAreReadAfterCgosProlog(t *testing.T) {
	requireCC(t)
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"api.h": "typedef struct _Buf { size_t n; } Buf;\n"})
	host := platform.Of(runtime.GOOS, runtime.GOARCH)
	found, err := readTypedefs(context.Background(), dir, Request{Import: Import{Name: "ffi/api", Dir: dir}, Target: host, Env: os.Environ()})
	if err != nil {
		t.Fatal(err)
	}
	if found.typedefs["Buf"] != "struct__Buf" {
		t.Errorf("Typedefs = %v", found.typedefs)
	}
}
