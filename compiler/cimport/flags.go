package cimport

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/akonwi/ard/compiler/manifest"
	"github.com/akonwi/ard/compiler/platform"
)

// Flags are an import's compiler and linker flags on target: its own, then
// those of each `platforms` table that matches, in name order, split into
// arguments as cgo splits a #cgo line ("-framework Metal" is two).
// Preamble writes the same flags for cgo; a build that runs the C compiler
// itself, as the native target's does (ADR 0136), passes these.
func Flags(config manifest.CConfig, target platform.Platform) (cflags, ldflags []string) {
	split := func(flags []string) []string {
		var out []string
		for _, flag := range flags {
			out = append(out, strings.Fields(flag)...)
		}
		return out
	}
	cflags = split(config.Flags.CFlags)
	ldflags = split(config.Flags.LDFlags)
	names := make([]string, 0, len(config.Platforms))
	for name := range config.Platforms {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if platform.Matches(name, target) {
			cflags = append(cflags, split(config.Platforms[name].CFlags)...)
			ldflags = append(ldflags, split(config.Platforms[name].LDFlags)...)
		}
	}
	return cflags, ldflags
}

// Includes are the lines that include an import's headers, as Preamble
// includes them: a project directory's headers by name, in name order, to
// be found with -I on the directory; a library's headers on the include
// path, in the order the manifest lists them.
func Includes(imp Import) ([]string, error) {
	if imp.Dir == "" {
		var lines []string
		for _, header := range imp.Config.Headers {
			lines = append(lines, "#include <"+header+">")
		}
		return lines, nil
	}
	entries, err := os.ReadDir(imp.Dir)
	if err != nil {
		return nil, fmt.Errorf("read C directory %s: %w", imp.Name, err)
	}
	var lines []string
	for _, entry := range entries {
		if !entry.IsDir() && filepath.Ext(entry.Name()) == ".h" {
			lines = append(lines, fmt.Sprintf("#include %q", entry.Name()))
		}
	}
	if len(lines) == 0 {
		return nil, fmt.Errorf("C directory %s has no headers", imp.Name)
	}
	return lines, nil
}
