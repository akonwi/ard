package cimport

// Typedefs of structs and unions, for naming them (ADR 0135).
//
// cgo spells a struct by its tag in signatures and fields, and declares
// only the typedefs a program names, so it cannot say that `_Widget` is
// `Widget`. The C compiler can: compiled with debug information for every
// type, the headers' object file lists each typedef and the type it names.
// Ard compiles the import's headers once, with the flags cgo uses, and
// reads that list.

import (
	"bytes"
	"context"
	"debug/dwarf"
	"debug/elf"
	"debug/macho"
	"debug/pe"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"github.com/akonwi/ard/compiler/ctoolchain"
	"github.com/akonwi/ard/compiler/platform"
	"github.com/akonwi/ard/compiler/toolchain"
)

// CompileFlags are the C compiler and flags cgo compiles an import's
// headers with: the go command's CC, CGO_CPPFLAGS and the import's
// pkg-config cflags, then CGO_CFLAGS and the import's own cflags, as the
// go command orders them, then cgo's flags for the target machine.
type CompileFlags struct {
	CC []string
	// Base are the flags cgo gives every compile, before the package's:
	// those for clang, when CC is clang, among them.
	Base     []string
	CPPFlags []string
	CFlags   []string
	Machine  []string
}

// Args are the compiler's arguments before those of a compile, in cgo's
// order.
func (f CompileFlags) Args() []string {
	args := append(append([]string(nil), f.Base...), f.CPPFlags...)
	args = append(append(args, f.CFlags...), f.Machine...)
	return args
}

// cgoBase are the flags gccCmd in cmd/cgo gives every compile, besides
// those of the compile itself.
func cgoBase(clang bool) []string {
	base := []string{"-w", "-Wno-error"}
	if clang {
		base = append(base, "-ferror-limit=0", "-Wno-unknown-warning-option",
			"-Wno-unneeded-internal-declaration", "-Wno-unused-function",
			"-Qunused-arguments", "-fno-builtin")
	}
	return base
}

// isClang reports whether the C compiler is clang, as cgo finds out: by
// the macros it defines with the package's flags, after the package's
// source.
func isClang(ctx context.Context, dir string, env []string, flags CompileFlags, source string) bool {
	args := append(append([]string(nil), flags.CC[1:]...), "-E", "-dM", "-xc")
	args = append(append(args, flags.Machine...), flags.CPPFlags...)
	args = append(append(args, flags.CFlags...), "-")
	cmd := exec.CommandContext(ctx, flags.CC[0], args...)
	cmd.Dir = dir
	cmd.Env = env
	cmd.Stdin = strings.NewReader(source)
	out, _ := cmd.Output()
	for line := range strings.SplitSeq(string(out), "\n") {
		if fields := strings.Fields(line); len(fields) >= 2 && fields[0] == "#define" && fields[1] == "__clang__" {
			return true
		}
	}
	return false
}

// cgoProlog is what cgo writes before a package's preamble in every C
// file it compiles (builtinProlog in cmd/cgo).
const cgoProlog = `
#line 1 "cgo-builtin-prolog"
#include <stddef.h>

/* Define intgo when compiling with GCC.  */
typedef ptrdiff_t intgo;

#define GO_CGO_GOSTRING_TYPEDEF
typedef struct { const char *p; intgo n; } _GoString_;
typedef struct { char *p; intgo n; intgo c; } _GoBytes_;
_GoString_ GoString(char *p);
_GoString_ GoStringN(char *p, int l);
_GoBytes_ GoBytes(void *p, int n);
char *CString(_GoString_);
void *CBytes(_GoBytes_);
void *_CMalloc(size_t);

__attribute__ ((unused))
static size_t _GoStringLen(_GoString_ s) { return (size_t)s.n; }

__attribute__ ((unused))
static const char *_GoStringPtr(_GoString_ s) { return s.p; }
`

// importCompileFlags are the flags cgo compiles req's import with, from the
// same parts Preamble writes and the go command's settings in req.Env.
func importCompileFlags(ctx context.Context, dir string, req Request) (CompileFlags, error) {
	tc, err := toolchain.Current()
	if err != nil {
		return CompileFlags{}, err
	}
	cmd := tc.Command(dir, req.Env, "env", "CC", "CGO_CPPFLAGS", "CGO_CFLAGS")
	out, err := cmd.Output()
	if err != nil {
		return CompileFlags{}, fmt.Errorf("go env: %w", err)
	}
	lines := strings.Split(strings.TrimRight(string(out), "\n"), "\n")
	for len(lines) < 3 {
		lines = append(lines, "")
	}
	flags := CompileFlags{
		CC:       ctoolchain.SplitCommand(lines[0]),
		CPPFlags: ctoolchain.SplitCommand(lines[1]),
		CFlags:   ctoolchain.SplitCommand(lines[2]),
	}
	if len(flags.CC) == 0 {
		return CompileFlags{}, fmt.Errorf("the go command has no C compiler")
	}
	if pkg := req.Import.Config.PkgConfig; pkg != "" {
		pkgConfig := ctoolchain.GoSetting(req.Env, "PKG_CONFIG")
		if pkgConfig == "" {
			pkgConfig = "pkg-config"
		}
		// As the go command runs it: options before "--", packages after,
		// in the package's directory.
		var options, pkgs []string
		for _, arg := range strings.Fields(pkg) {
			switch {
			case arg == "--":
			case strings.HasPrefix(arg, "--"):
				options = append(options, arg)
			default:
				pkgs = append(pkgs, arg)
			}
		}
		args := append(append(append([]string{"--cflags"}, options...), "--"), pkgs...)
		run := exec.CommandContext(ctx, pkgConfig, args...)
		run.Dir = dir
		run.Env = req.Env
		var stderr bytes.Buffer
		run.Stderr = &stderr
		out, err := run.Output()
		if err != nil {
			return CompileFlags{}, fmt.Errorf("%s %s: %v\n%s", pkgConfig, strings.Join(args, " "), err, stderr.String())
		}
		pcflags, err := splitPkgConfigOutput(out)
		if err != nil {
			return CompileFlags{}, fmt.Errorf("%s %s: %v", pkgConfig, strings.Join(args, " "), err)
		}
		flags.CPPFlags = append(flags.CPPFlags, pcflags...)
	}
	cflags, _ := Flags(req.Import.Config, req.Target)
	for _, flag := range cflags {
		// The go command expands ${SRCDIR} in #cgo lines to the package's
		// directory.
		flags.CFlags = append(flags.CFlags, strings.ReplaceAll(flag, "${SRCDIR}", dir))
	}
	if req.Import.Dir != "" {
		flags.CFlags = append(flags.CFlags, "-I"+req.Import.Dir)
	}
	flags.Machine = cgoMachine(req.Target, req.Env)
	includes, err := Includes(req.Import)
	if err != nil {
		return CompileFlags{}, err
	}
	flags.Base = cgoBase(isClang(ctx, dir, req.Env, flags, cgoProlog+strings.Join(includes, "\n")+"\n"))
	return flags, nil
}

// cgoMachine are the flags cgo gives the C compiler for the target machine
// (gccMachine in cmd/cgo).
func cgoMachine(target platform.Platform, env []string) []string {
	switch target.Arch {
	case "amd64":
		if target.OS == "darwin" {
			return []string{"-arch", "x86_64", "-m64"}
		}
		return []string{"-m64"}
	case "arm64":
		if target.OS == "darwin" {
			return []string{"-arch", "arm64"}
		}
	case "386":
		return []string{"-m32"}
	case "arm":
		return []string{"-marm"}
	case "s390":
		return []string{"-m31"}
	case "s390x":
		return []string{"-m64"}
	case "mips64", "mips64le":
		switch ctoolchain.GoSetting(env, "GOMIPS64") {
		case "", "hardfloat":
			return []string{"-mabi=64", "-mhard-float"}
		case "softfloat":
			return []string{"-mabi=64", "-msoft-float"}
		}
	case "mips", "mipsle":
		switch ctoolchain.GoSetting(env, "GOMIPS") {
		case "", "hardfloat":
			return []string{"-mabi=32", "-mfp32", "-mhard-float", "-mno-odd-spreg"}
		case "softfloat":
			return []string{"-mabi=32", "-msoft-float"}
		}
	case "loong64":
		return []string{"-mabi=lp64d"}
	}
	return nil
}

// splitPkgConfigOutput splits pkg-config's output into flags as the go
// command does (splitPkgConfigOutput in cmd/go): by spaces, with quotes
// and backslash escapes as a POSIX shell reads them.
func splitPkgConfigOutput(out []byte) ([]string, error) {
	var flags []string
	flag := make([]byte, 0, len(out))
	didQuote := false
	escaped := false
	quote := byte(0)
	for _, c := range out {
		if escaped {
			if quote == '"' {
				switch c {
				case '$', '`', '"', '\\', '\n':
				default:
					flag = append(flag, '\\', c)
					escaped = false
					continue
				}
			}
			if c != '\n' {
				flag = append(flag, c)
			}
			escaped = false
			continue
		}
		if quote != 0 && c == quote {
			quote = 0
			continue
		}
		switch quote {
		case '\'':
			flag = append(flag, c)
			continue
		case '"':
			switch c {
			case '`', '$', '\\':
			default:
				flag = append(flag, c)
				continue
			}
		}
		switch c {
		case '|', '&', ';', '<', '>', '(', ')', '$', '`':
			return nil, fmt.Errorf("unexpected shell character %q in pkgconf output", c)
		case '\\':
			escaped = true
			continue
		case '"', '\'':
			quote = c
			didQuote = true
			continue
		case ' ', '\t', '\n':
			if len(flag) > 0 || didQuote {
				flags = append(flags, string(flag))
			}
			flag, didQuote = flag[:0], false
			continue
		}
		flag = append(flag, c)
	}
	if quote != 0 {
		return nil, errors.New("unterminated quoted string in pkgconf output")
	}
	if escaped {
		return nil, errors.New("broken character escaping in pkgconf output")
	}
	if len(flag) > 0 || didQuote {
		flags = append(flags, string(flag))
	}
	return flags, nil
}

// structTypedefs are the typedefs an import's headers declare of structs
// and unions (Decls.Typedefs, Decls.Spellings), and the tags the C
// compiler made up for unnamed ones, each keyed to the struct's own key.
type structTypedefs struct {
	typedefs, spellings, untagged map[string]string
	// conflicts are tags the compiler made up that C declares too.
	conflicts []string
}

// TagConflictError is a C compiler naming an unnamed struct by its first
// typedef, as zig cc does for Windows, where C declares a struct with that
// tag too: cgo then reads the two as one struct, and Ard cannot tell
// which one a declaration means.
type TagConflictError struct {
	Tag string
}

func (e *TagConflictError) Error() string {
	// e.Tag is cgo's spelling, struct_x.
	spelling := cSpelling(e.Tag)
	return fmt.Sprintf("the headers declare %s and an unnamed struct with the typedef %s; the C compiler names both %s, as clang does when it writes CodeView for Windows, so cgo cannot tell them apart; give the unnamed struct a tag", spelling, tagName(e.Tag), spelling)
}

// readTypedefs compiles the import's headers in dir, where the files they
// include by name are staged, and reads the typedefs that name its structs
// and unions from the object's debug information.
func readTypedefs(ctx context.Context, dir string, req Request) (structTypedefs, error) {
	includes, err := Includes(req.Import)
	if err != nil {
		return structTypedefs{}, err
	}
	flags, err := importCompileFlags(ctx, dir, req)
	if err != nil {
		return structTypedefs{}, err
	}
	compile := func(extra string) (*dwarf.Data, bool, error) {
		source := filepath.Join(dir, "ard_typedefs.c")
		object := filepath.Join(dir, "ard_typedefs.o")
		if err := os.WriteFile(source, []byte(cgoProlog+strings.Join(includes, "\n")+"\n"+extra), 0o644); err != nil {
			return nil, false, err
		}
		args := append([]string(nil), flags.CC[1:]...)
		for _, arg := range flags.Args() {
			// Debug information in a companion .dwo file would leave the
			// object without it.
			if !strings.HasPrefix(arg, "-gsplit-dwarf") {
				args = append(args, arg)
			}
		}
		// No LTO, as cgo asks, so that the object is machine code with
		// its debug information; then -I on the package's directory, as
		// cgo compiles a file it writes elsewhere. Then DWARF 4, which
		// every target writes when asked, where clang for Windows would
		// write CodeView, and which Go reads from an object without
		// applying its relocations.
		args = append(args, "-fno-lto", "-I", ".")
		args = append(args, "-gdwarf-4", "-fno-eliminate-unused-debug-types", "-c", source, "-o", object)
		cmd := exec.CommandContext(ctx, flags.CC[0], args...)
		cmd.Dir = dir
		cmd.Env = req.Env
		var output bytes.Buffer
		cmd.Stdout, cmd.Stderr = &output, &output
		if err := cmd.Run(); err != nil {
			return nil, false, fmt.Errorf("%s: %v\n%s", strings.Join(flags.CC, " "), err, strings.TrimSpace(output.String()))
		}
		return objectDWARF(object)
	}
	first, codeView, err := compile("")
	if err != nil {
		return structTypedefs{}, err
	}
	var found structTypedefs
	var named map[string]string
	found.typedefs, found.spellings, named, err = typedefsFromDWARF(first)
	if err != nil || !codeView {
		return found, err
	}
	// A compiler that writes CodeView too, as zig cc does for Windows,
	// gives an unnamed struct its first typedef's name as a tag, in DWARF
	// as in CodeView, and cgo spells it by that tag, which C has not
	// declared. A typedef of `struct name` then names another struct, which
	// is incomplete unless C declares that tag too.
	var tags []string
	for name, key := range named {
		if isTag(key) && tagName(key) == name {
			tags = append(tags, key)
		}
	}
	if len(tags) == 0 {
		return found, nil
	}
	sort.Strings(tags)
	var probe strings.Builder
	for i, tag := range tags {
		fmt.Fprintf(&probe, "typedef %s ard_tag_%d;\n", cSpelling(tag), i)
	}
	data, _, err := compile(probe.String())
	if err != nil {
		return structTypedefs{}, err
	}
	probed, err := typedefRecords(data)
	if err != nil {
		return structTypedefs{}, err
	}
	for i, tag := range tags {
		byTag, byTypedef := probed[fmt.Sprintf("ard_tag_%d", i)], probed[tagName(tag)]
		if byTag == nil || byTypedef == nil || byTag == byTypedef {
			continue
		}
		if !byTag.Incomplete || recordsNamed(first, byTag.Kind, byTag.StructName) > 1 {
			// Without the probe, a made-up tag names only the unnamed
			// struct; another struct by that name is C's.
			found.conflicts = append(found.conflicts, tag)
			continue
		}
		var direct, indirect []string
		for name, key := range found.typedefs {
			if key == tag {
				direct = append(direct, name)
			}
		}
		for name, key := range found.spellings {
			if key == tag {
				indirect = append(indirect, name)
			}
		}
		if len(direct) == 0 && len(indirect) == 0 {
			// Its only typedefs are names cgo reserves: it has no name, as
			// on any other target.
			found.untagged = withUntagged(found.untagged, tag, "")
			continue
		}
		// An unnamed struct is keyed by its direct typedefs, or, where
		// cgo reserves all of those, by its typedefs of them.
		key := UnnamedStructKey(append(direct, indirect...))
		if len(direct) > 0 {
			key = UnnamedStructKey(direct)
		}
		for _, name := range direct {
			found.typedefs[name] = key
		}
		for _, name := range indirect {
			found.spellings[name] = key
		}
		found.untagged = withUntagged(found.untagged, tag, key)
	}
	return found, nil
}

func withUntagged(untagged map[string]string, tag, key string) map[string]string {
	if untagged == nil {
		untagged = map[string]string{}
	}
	untagged[tag] = key
	return untagged
}

// typedefRecords is the struct or union each typedef names, through any
// qualifiers.
func typedefRecords(data *dwarf.Data) (map[string]*dwarf.StructType, error) {
	records := map[string]*dwarf.StructType{}
	reader := data.Reader()
	for {
		entry, err := reader.Next()
		if err != nil {
			return nil, err
		}
		if entry == nil {
			return records, nil
		}
		name, _ := entry.Val(dwarf.AttrName).(string)
		offset, ok := entry.Val(dwarf.AttrType).(dwarf.Offset)
		if entry.Tag != dwarf.TagTypedef || name == "" || !ok {
			continue
		}
		target, err := data.Type(offset)
		for err == nil {
			q, ok := target.(*dwarf.QualType)
			if !ok {
				break
			}
			target = q.Type
		}
		if record, ok := target.(*dwarf.StructType); ok && err == nil {
			records[name] = record
		}
	}
}

// recordsNamed counts the structs or unions of kind named name.
func recordsNamed(data *dwarf.Data, kind, name string) int {
	tag := dwarf.TagStructType
	if kind == "union" {
		tag = dwarf.TagUnionType
	}
	n := 0
	reader := data.Reader()
	for {
		entry, err := reader.Next()
		if err != nil || entry == nil {
			return n
		}
		if entry.Tag == tag && entry.Val(dwarf.AttrName) == name {
			n++
		}
	}
}

// objectDWARF is the debug information of an ELF, Mach-O or COFF object,
// and whether the object holds CodeView too.
func objectDWARF(path string) (*dwarf.Data, bool, error) {
	if f, err := elf.Open(path); err == nil {
		defer f.Close()
		data, err := f.DWARF()
		return data, false, err
	}
	if f, err := macho.Open(path); err == nil {
		defer f.Close()
		data, err := f.DWARF()
		return data, false, err
	}
	if f, err := pe.Open(path); err == nil {
		defer f.Close()
		data, err := f.DWARF()
		return data, f.Section(".debug$T") != nil, err
	}
	return nil, false, errors.New("the C compiler wrote an object Ard cannot read")
}

// typedefsFromDWARF finds each typedef that names a struct or union
// directly, rather than through a pointer or another typedef, and each
// that names one through other typedefs (spellings), keyed to its key. It
// also returns every typedef, named like a tag or not, that names a struct
// with a tag directly, keyed to the tag.
func typedefsFromDWARF(data *dwarf.Data) (typedefs, spellings, named map[string]string, err error) {
	typedefs, spellings, named = map[string]string{}, map[string]string{}, map[string]string{}
	// unnamed groups the typedefs of each unnamed struct (data caches one
	// Type for each); through holds those that name one through other
	// typedefs.
	unnamed := map[*dwarf.StructType][]string{}
	through := map[string]*dwarf.StructType{}
	reader := data.Reader()
	for {
		entry, err := reader.Next()
		if err != nil {
			return nil, nil, nil, err
		}
		if entry == nil {
			break
		}
		if entry.Tag != dwarf.TagTypedef {
			continue
		}
		name, _ := entry.Val(dwarf.AttrName).(string)
		offset, ok := entry.Val(dwarf.AttrType).(dwarf.Offset)
		if name == "" || !ok {
			continue
		}
		target, err := data.Type(offset)
		if err != nil {
			continue
		}
		direct := true
	walk:
		for {
			switch t := target.(type) {
			case *dwarf.QualType:
				target = t.Type
			case *dwarf.TypedefType:
				target, direct = t.Type, false
			default:
				break walk
			}
		}
		record, ok := target.(*dwarf.StructType)
		if !ok || (record.Kind != "struct" && record.Kind != "union") {
			continue
		}
		if record.StructName != "" && direct {
			named[name] = record.Kind + "_" + record.StructName
		}
		if isCgoReserved(name) {
			continue
		}
		switch {
		case record.StructName != "" && direct:
			typedefs[name] = record.Kind + "_" + record.StructName
		case record.StructName != "":
			spellings[name] = record.Kind + "_" + record.StructName
		case direct:
			unnamed[record] = append(unnamed[record], name)
		default:
			through[name] = record
		}
	}
	for _, names := range unnamed {
		key := UnnamedStructKey(names)
		for _, name := range names {
			typedefs[name] = key
		}
	}
	for name, record := range through {
		if names := unnamed[record]; len(names) > 0 {
			spellings[name] = UnnamedStructKey(names)
		}
	}
	return typedefs, spellings, named, nil
}

// isCgoReserved reports whether a typedef's name is one cgo reads as
// something else: C.struct_x is always `struct x` and C.uint `unsigned
// int`, never a typedef by that name, so such a typedef neither names nor
// spells a struct.
func isCgoReserved(name string) bool {
	for _, prefix := range []string{"struct_", "union_", "enum_"} {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	switch name {
	case "schar", "uchar", "ushort", "uint", "ulong", "longlong", "ulonglong", "complexfloat", "complexdouble":
		return true
	}
	return false
}

// UnnamedStructKey is the key of an unnamed struct or union that the
// typedefs names name directly: the first of them in byte order, marked as
// no tag can be.
func UnnamedStructKey(names []string) string {
	sorted := append([]string(nil), names...)
	sort.Strings(sorted)
	return "unnamed " + sorted[0]
}
