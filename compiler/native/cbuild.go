package native

// Building the C of a program's C imports (ADR 0136).

import (
	"crypto/sha256"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/akonwi/ard/compiler/checker"
)

// cImportObjects compiles the C of each of the program's C imports: a
// project directory's C files and the file made for the import's calls,
// each with the import's own flags. It returns their objects, the flags
// the program is linked with for them, and the caches the objects were
// kept in.
//
// An object is kept as the program's are, under a key that holds every C
// file in the import's directory, at any depth, so that a change to a
// header a source includes from a subdirectory builds it again.
func cImportObjects(cc string, forTarget []string, options BuildOptions, work string) (objects, ldflags []string, caches []*objectCache, err error) {
	units := map[string]*CUnit{}
	for _, unit := range options.cUnits {
		units[unit.Import.Path] = unit
	}
	exportHeader := options.CImports.exportHeader()
	for i, imp := range options.CImports.All() {
		args := append(slices.Clone(forTarget), imp.CFlags...)
		if options.Debug {
			args = append(args, "-O0", "-g")
		} else {
			args = append(args, "-O2")
		}
		inputs := sha256.New()
		fmt.Fprintf(inputs, "%s\x00%d\x00", checker.ExportHeaderName, len(exportHeader))
		inputs.Write(exportHeader)
		if imp.Dir != "" {
			if err := hashCFiles(inputs, imp.Dir); err != nil {
				return nil, nil, nil, err
			}
		}
		cache := newObjectCache(cc, args, inputs.Sum(nil))
		caches = append(caches, cache)
		if cache.dir == "" {
			cache.work = work
			if err := os.WriteFile(filepath.Join(work, checker.ExportHeaderName), exportHeader, 0o644); err != nil {
				return nil, nil, nil, err
			}
		}
		if err := cache.keepHeaders(map[string][]byte{checker.ExportHeaderName: exportHeader}, []string{checker.ExportHeaderName}); err != nil {
			return nil, nil, nil, err
		}
		for _, source := range imp.Sources {
			object, err := cache.fileObject(source)
			if err != nil {
				return nil, nil, nil, err
			}
			objects = append(objects, object)
		}
		if unit := units[imp.Path]; unit != nil {
			name, source := cUnitName(i), cUnitSource(unit)
			if work != "" {
				if err := os.WriteFile(filepath.Join(work, name), source, 0o644); err != nil {
					return nil, nil, nil, err
				}
			}
			object, err := cache.object(name, source)
			if err != nil {
				return nil, nil, nil, layoutError(imp, err)
			}
			objects = append(objects, object)
		}
		ldflags = append(ldflags, imp.LDFlags...)
	}
	return objects, ldflags, caches, nil
}

// hashCFiles adds every C file under dir, at any depth, to sum.
func hashCFiles(sum interface{ Write([]byte) (int, error) }, dir string) error {
	return filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		switch filepath.Ext(path) {
		case ".c", ".h":
		default:
			return nil
		}
		if entry.IsDir() {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, path)
		fmt.Fprintf(sum, "%s\x00%d\x00", filepath.ToSlash(rel), len(data))
		sum.Write(data)
		return nil
	})
}

func (c *CImports) exportHeader() []byte {
	if c == nil || c.ExportHeader == nil {
		return checker.ExportHeader(nil)
	}
	return c.ExportHeader
}

// layoutAssertion finds what a failed assertion of writeCLayouts says, as
// clang prints it, or as gcc does, with its apostrophe escaped.
var layoutAssertion = regexp.MustCompile(`Ard cannot lay out C\\?'s ([^\n"'\\]+)`)

// layoutError is err, from compiling the file made for imp, said in Ard's
// terms when it is the file's assertion that a struct is laid out as its
// fields in order (writeCLayouts).
func layoutError(imp *CImport, err error) error {
	var names []string
	for _, match := range layoutAssertion.FindAllStringSubmatch(err.Error(), -1) {
		if !slices.Contains(names, match[1]) {
			names = append(names, match[1])
		}
	}
	if len(names) == 0 {
		return err
	}
	return fmt.Errorf("native: use c:%s: Ard cannot lay out C's %s: C does not lay it out as its fields in order, at their sizes, as it does a packed or an over-aligned struct", imp.Name, strings.Join(names, ", "))
}
