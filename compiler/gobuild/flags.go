package gobuild

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
)

// buildFlags are the go command's build flags that change how Ard compiles
// and links: GOFLAGS first, then the command line, as the go command applies
// them. The go command applies the same flags to the packages it builds.
type buildFlags struct {
	race      bool
	trimpath  bool
	tags      []string
	buildvcs  string // "auto", "true" or "false"
	buildmode string // "default", "exe" or "pie"
	gcflags   []perPackageFlags
	ldflags   []perPackageFlags
	// The last -gcflags, -ldflags and -asmflags values as written, which
	// the go command records in the program's build information.
	gcflagsRaw  string
	ldflagsRaw  string
	asmflagsRaw string
}

// perPackageFlags is one -gcflags or -ldflags value: flags for the packages
// its pattern matches.
type perPackageFlags struct {
	pattern string // "" for the packages named on the command line
	flags   []string
}

// pkgRef is what a -gcflags or -ldflags pattern is matched against.
type pkgRef struct {
	importPath string
	dir        string
	standard   bool
	cmdline    bool
}

// parseBuildFlags reads GOFLAGS fields followed by command-line flags. A
// flag that changes the build in a way Ard does not reproduce makes it return
// ErrUnsupported, so the caller can let the go command build the program.
func parseBuildFlags(goflags []string, args []string) (buildFlags, error) {
	flags := buildFlags{buildvcs: "auto", buildmode: "default"}
	for _, list := range [][]string{goflags, args} {
		for _, field := range list {
			if err := flags.set(field); err != nil {
				return flags, err
			}
		}
	}
	return flags, nil
}

func (f *buildFlags) set(field string) error {
	name, value, hasValue := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(field, "-"), "-"), "=")
	boolValue := func() (bool, error) {
		switch {
		case !hasValue, value == "true", value == "1":
			return true, nil
		case value == "false", value == "0":
			return false, nil
		}
		return false, fmt.Errorf("invalid boolean value %q for -%s", value, name)
	}
	var err error
	switch name {
	case "race":
		f.race, err = boolValue()
	case "trimpath":
		f.trimpath, err = boolValue()
	case "tags":
		f.tags = nil
		for _, tag := range strings.FieldsFunc(value, func(r rune) bool { return r == ',' || r == ' ' }) {
			f.tags = append(f.tags, tag)
		}
	case "buildvcs":
		if value == "auto" {
			f.buildvcs = "auto"
			break
		}
		var on bool
		on, err = boolValue()
		f.buildvcs = fmt.Sprint(on)
	case "buildmode":
		switch value {
		case "default", "exe", "pie":
			f.buildmode = value
		default:
			return fmt.Errorf("%w: -buildmode=%s", ErrUnsupported, value)
		}
	case "gcflags", "ldflags", "asmflags":
		entry, perr := parsePerPackage(value)
		if perr != nil {
			return fmt.Errorf("-%s: %v", name, perr)
		}
		switch name {
		case "gcflags":
			f.gcflags, f.gcflagsRaw = append(f.gcflags, entry), value
		case "ldflags":
			f.ldflags, f.ldflagsRaw = append(f.ldflags, entry), value
		case "asmflags":
			f.asmflagsRaw = value
		}
		// Ard asks the go command for its packages' archives by naming
		// them, which would make flags without a pattern, meant for the
		// main package, apply to them too.
		if entry.pattern == "" && name != "ldflags" {
			return fmt.Errorf("%w: -%s without a package pattern", ErrUnsupported, name)
		}
	case "compiler":
		if value != "gc" {
			return fmt.Errorf("%w: -compiler=%s", ErrUnsupported, value)
		}
	case "pgo":
		// The default, auto, uses default.pgo from the main package's
		// directory. Generated workspaces have none.
		if value != "auto" && value != "off" {
			return fmt.Errorf("%w: -pgo=%s", ErrUnsupported, value)
		}
	case "mod", "modcacherw", "modfile", "p", "v", "x", "n", "work", "a", "json", "gccgoflags":
		// Module, logging and parallelism settings, and flags for code
		// only the go command compiles, leave Ard's packages alone.
	default:
		return fmt.Errorf("%w: %s", ErrUnsupported, field)
	}
	return err
}

// parsePerPackage reads a -gcflags or -ldflags value, "[pattern=]flags", as
// cmd/go's PerPackageFlag does.
func parsePerPackage(value string) (perPackageFlags, error) {
	value = strings.TrimSpace(value)
	entry := perPackageFlags{}
	if value != "" && !strings.HasPrefix(value, "-") {
		pattern, rest, found := strings.Cut(value, "=")
		if !found {
			return entry, fmt.Errorf("missing =<value> in <pattern>=<value>")
		}
		if pattern == "" {
			return entry, fmt.Errorf("missing <pattern> in <pattern>=<value>")
		}
		entry.pattern = strings.TrimSpace(pattern)
		value = rest
	}
	flags, err := splitQuoted(value)
	if err != nil {
		return entry, err
	}
	entry.flags = flags
	return entry, nil
}

// flagsFor returns the flags of the last entry whose pattern matches p.
func flagsFor(entries []perPackageFlags, p pkgRef, cwd string) []string {
	var flags []string
	for _, entry := range entries {
		if matchPackage(entry.pattern, p, cwd) {
			flags = entry.flags
		}
	}
	return flags
}

// matchPackage reports whether pattern selects p, as cmd/go's
// load.MatchPackage does.
func matchPackage(pattern string, p pkgRef, cwd string) bool {
	switch {
	case pattern == "":
		return p.cmdline
	case pattern == "all":
		return true
	case pattern == "std":
		return p.standard
	case pattern == "cmd":
		return p.standard && (p.importPath == "cmd" || strings.HasPrefix(p.importPath, "cmd/"))
	case pattern == "." || pattern == ".." || strings.HasPrefix(pattern, "./") || strings.HasPrefix(pattern, "../"):
		if p.standard {
			return false
		}
		return matchPattern(filepath.ToSlash(filepath.Join(cwd, pattern)))(filepath.ToSlash(p.dir))
	default:
		return matchPattern(pattern)(p.importPath)
	}
}

// matchPattern compiles a package pattern, where "..." matches any string
// and a trailing "/..." also matches the path before it.
func matchPattern(pattern string) func(string) bool {
	expr := regexp.QuoteMeta(pattern)
	expr = strings.ReplaceAll(expr, `\.\.\.`, `.*`)
	if rest, ok := strings.CutSuffix(expr, `/.*`); ok {
		expr = rest + `(/.*)?`
	}
	re := regexp.MustCompile(`^` + expr + `$`)
	return re.MatchString
}

// splitQuoted splits s into fields separated by spaces, where a field may be
// wrapped in single or double quotes to keep its spaces, as cmd/internal/quoted
// splits GOFLAGS and flag values.
func splitQuoted(s string) ([]string, error) {
	var fields []string
	for {
		s = strings.TrimLeft(s, " \t\n\r")
		if s == "" {
			return fields, nil
		}
		if quote := s[0]; quote == '\'' || quote == '"' {
			end := strings.IndexByte(s[1:], quote)
			if end < 0 {
				return nil, fmt.Errorf("unterminated %c string", quote)
			}
			fields = append(fields, s[1:1+end])
			s = s[end+2:]
			continue
		}
		end := strings.IndexAny(s, " \t\n\r")
		if end < 0 {
			end = len(s)
		}
		fields = append(fields, s[:end])
		s = s[end:]
	}
}

// quoteJoin joins fields so splitQuoted gives them back.
func quoteJoin(fields []string) string {
	quoted := make([]string, len(fields))
	for i, field := range fields {
		switch {
		case field != "" && !strings.ContainsAny(field, " \t\n\r'\""):
			quoted[i] = field
		case !strings.Contains(field, "'"):
			quoted[i] = "'" + field + "'"
		default:
			quoted[i] = `"` + field + `"`
		}
	}
	return strings.Join(quoted, " ")
}
