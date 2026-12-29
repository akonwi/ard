package manifest

import (
	"bytes"
	"fmt"
	"os"
	"path"
	"regexp"
	"sort"
	"strings"

	"github.com/akonwi/ard/compiler/parse"
	"github.com/akonwi/ard/compiler/platform"
	"github.com/pelletier/go-toml/v2"
	"golang.org/x/mod/module"
)

type BuildValueType string

const (
	BuildValueStr  BuildValueType = "Str"
	BuildValueInt  BuildValueType = "Int"
	BuildValueBool BuildValueType = "Bool"
)

type Document struct {
	Name         string
	Ard          string
	Target       string
	Go           GoConfig
	Dependencies map[string]Dependency
	Build        BuildConfig
	// Platforms holds per-platform settings from `[platforms.<os>]`, keyed
	// by Go operating system name (ADR 0091).
	Platforms map[string]PlatformConfig
	// C holds the `[c.<name>]` tables (ADR 0092), keyed by the name in
	// `use c:<name>`: a C library, or a project C directory under ffi/.
	C map[string]CConfig
}

// CConfig is a `[c.<name>]` table.
type CConfig struct {
	// PkgConfig is the pkg-config package that supplies a library's flags.
	PkgConfig string
	// Headers are the headers a library's import includes, in order. A
	// library with PkgConfig and no headers includes <name>.h. A project
	// directory includes its own headers and has none here.
	Headers []string
	// Flags apply on every platform.
	Flags CFlags
	// Platforms add flags on the platforms they name, keyed by the
	// platform names of ADR 0082.
	Platforms map[string]CFlags
}

// CFlags are C compiler and linker flags.
type CFlags struct {
	CFlags  []string
	LDFlags []string
}

// IsCDirectory reports whether name, from `use c:<name>`, is a project C
// directory rather than a library.
func IsCDirectory(name string) bool {
	return strings.Contains(name, "/")
}

var validCLibrary = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.+-]*$`)

// PlatformConfig is a `[platforms.<os>]` table.
type PlatformConfig struct {
	// MinVersion is the oldest OS version the program runs on, such as
	// "14.0". Empty means the release's default.
	MinVersion string
}

// minVersionOS lists the operating systems `min_version` applies to.
// `ios` covers devices and the Simulator.
var minVersionOS = map[string]bool{"darwin": true, "ios": true}

var validMinVersion = regexp.MustCompile(`^[0-9]+(\.[0-9]+){0,2}$`)

type GoConfig struct {
	BuildTags []string
	Imports   map[string]string
}

type Dependency struct {
	Path   string
	Git    string
	Tag    string
	Commit string
	// Dir is the directory of a Git dependency's package within its
	// repository, as a clean slash-separated relative path, or "" for the
	// repository root.
	Dir string
}

type BuildConfig struct {
	Values map[string]BuildValue
}

type BuildValue struct {
	Type    BuildValueType
	Default any
	Release bool
}

func ParseFile(path string) (*Document, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Parse(data)
}

func Parse(data []byte) (*Document, error) {
	var root map[string]any
	decoder := toml.NewDecoder(bytes.NewReader(data))
	if err := decoder.Decode(&root); err != nil {
		return nil, fmt.Errorf("invalid TOML: %w", err)
	}
	doc := &Document{Dependencies: map[string]Dependency{}, Build: BuildConfig{Values: map[string]BuildValue{}}}
	var err error
	if doc.Name, err = optionalString(root, "name", "name"); err != nil {
		return nil, err
	}
	if doc.Ard, err = optionalString(root, "ard", "ard"); err != nil {
		return nil, err
	}
	if doc.Target, err = optionalString(root, "target", "target"); err != nil {
		return nil, err
	}
	if raw, ok := root["go"]; ok {
		if doc.Go, err = parseGo(raw); err != nil {
			return nil, err
		}
		if _, exists := doc.Go.Imports[doc.Name]; doc.Name != "" && exists {
			return nil, fmt.Errorf("Go import alias %q conflicts with the project name", doc.Name)
		}
	}
	if raw, ok := root["dependencies"]; ok {
		if doc.Dependencies, err = parseDependencies(raw); err != nil {
			return nil, err
		}
	}
	if raw, ok := root["build"]; ok {
		if doc.Build, err = parseBuild(raw); err != nil {
			return nil, err
		}
	}
	if raw, ok := root["platforms"]; ok {
		if doc.Platforms, err = parsePlatforms(raw); err != nil {
			return nil, err
		}
	}
	if raw, ok := root["c"]; ok {
		if doc.C, err = parseC(raw); err != nil {
			return nil, err
		}
	}
	return doc, nil
}

func parseC(raw any) (map[string]CConfig, error) {
	table, ok := raw.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("c must be a table")
	}
	imports := make(map[string]CConfig, len(table))
	for _, name := range sortedKeys(table) {
		label := "[c." + name + "]"
		directory := IsCDirectory(name)
		if directory || strings.ContainsAny(name, " .") {
			label = fmt.Sprintf("[c.%q]", name)
		}
		settings, ok := table[name].(map[string]any)
		if !ok {
			return nil, fmt.Errorf("%s must be a table", label)
		}
		var config CConfig
		var err error
		if directory {
			if clean := path.Clean(name); clean != name || !strings.HasPrefix(name, "ffi/") || strings.Contains(name, "..") {
				return nil, fmt.Errorf("%s must name a directory under ffi/, such as \"ffi/host\"", label)
			}
			if err := rejectUnknown(settings, label, "cflags", "ldflags", "platforms"); err != nil {
				return nil, err
			}
		} else {
			if !validCLibrary.MatchString(name) {
				return nil, fmt.Errorf("C library name %q must be letters, digits, '_', '.', '+' or '-'", name)
			}
			if err := rejectUnknown(settings, label, "pkg_config", "headers", "cflags", "ldflags", "platforms"); err != nil {
				return nil, err
			}
			if value, ok := settings["pkg_config"]; ok {
				text, ok := value.(string)
				if !ok || !validCLibrary.MatchString(text) {
					return nil, fmt.Errorf("%s.pkg_config must be a pkg-config package name, such as \"sqlite3\"", label)
				}
				config.PkgConfig = text
			}
			if config.Headers, err = stringList(settings, "headers", label); err != nil {
				return nil, err
			}
			for _, header := range config.Headers {
				if header == "" {
					return nil, fmt.Errorf("%s.headers must not be empty", label)
				}
			}
			if len(config.Headers) == 0 {
				if config.PkgConfig == "" {
					return nil, fmt.Errorf("%s needs pkg_config or headers to say what to include", label)
				}
				config.Headers = []string{name + ".h"}
			}
		}
		if config.Flags, err = parseCFlags(settings, label); err != nil {
			return nil, err
		}
		if raw, ok := settings["platforms"]; ok {
			platforms, ok := raw.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("%s.platforms must be a table", label)
			}
			config.Platforms = make(map[string]CFlags, len(platforms))
			for _, platformName := range sortedKeys(platforms) {
				platformLabel := strings.TrimSuffix(label, "]") + ".platforms." + platformName + "]"
				if err := platform.ValidateName(platformName); err != nil {
					return nil, fmt.Errorf("%s: %v", platformLabel, err)
				}
				flags, ok := platforms[platformName].(map[string]any)
				if !ok {
					return nil, fmt.Errorf("%s must be a table", platformLabel)
				}
				if err := rejectUnknown(flags, platformLabel, "cflags", "ldflags"); err != nil {
					return nil, err
				}
				if config.Platforms[platformName], err = parseCFlags(flags, platformLabel); err != nil {
					return nil, err
				}
			}
		}
		imports[name] = config
	}
	return imports, nil
}

func parseCFlags(table map[string]any, label string) (CFlags, error) {
	var flags CFlags
	var err error
	if flags.CFlags, err = stringList(table, "cflags", label); err != nil {
		return CFlags{}, err
	}
	if flags.LDFlags, err = stringList(table, "ldflags", label); err != nil {
		return CFlags{}, err
	}
	return flags, nil
}

// stringList reads table[key] as a list of strings, or nil when absent.
func stringList(table map[string]any, key string, label string) ([]string, error) {
	raw, ok := table[key]
	if !ok {
		return nil, nil
	}
	items, ok := raw.([]any)
	if !ok {
		return nil, fmt.Errorf("%s.%s must be a list of quoted strings", label, key)
	}
	list := make([]string, 0, len(items))
	for _, item := range items {
		text, ok := item.(string)
		if !ok {
			return nil, fmt.Errorf("%s.%s must be a list of quoted strings", label, key)
		}
		list = append(list, text)
	}
	return list, nil
}

func parsePlatforms(raw any) (map[string]PlatformConfig, error) {
	table, ok := raw.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("platforms must be a table")
	}
	platforms := make(map[string]PlatformConfig, len(table))
	for _, osName := range sortedKeys(table) {
		label := "[platforms." + osName + "]"
		settings, ok := table[osName].(map[string]any)
		if !ok {
			return nil, fmt.Errorf("%s must be a table", label)
		}
		if !minVersionOS[osName] {
			return nil, fmt.Errorf("%s is not supported: minimum versions are set only for darwin and ios", label)
		}
		if err := rejectUnknown(settings, label, "min_version"); err != nil {
			return nil, err
		}
		var config PlatformConfig
		if value, ok := settings["min_version"]; ok {
			text, ok := value.(string)
			if !ok {
				return nil, fmt.Errorf("%s.min_version must be a quoted version, such as \"14.0\"", label)
			}
			if !validMinVersion.MatchString(text) {
				return nil, fmt.Errorf("invalid %s.min_version %q: expected a version such as \"14.0\"", label, text)
			}
			config.MinVersion = text
		}
		platforms[osName] = config
	}
	return platforms, nil
}

func parseGo(raw any) (GoConfig, error) {
	table, ok := raw.(map[string]any)
	if !ok {
		return GoConfig{}, fmt.Errorf("go must be a table")
	}
	config := GoConfig{Imports: map[string]string{}}
	if value, ok := table["build_tags"]; ok {
		items, ok := value.([]any)
		if !ok {
			return GoConfig{}, fmt.Errorf("[go].build_tags must be a list of quoted strings")
		}
		validTag := regexp.MustCompile(`^[A-Za-z0-9_.]+$`)
		for _, item := range items {
			tag, ok := item.(string)
			if !ok {
				return GoConfig{}, fmt.Errorf("[go].build_tags must be a list of quoted strings")
			}
			if tag == "" || !validTag.MatchString(tag) {
				return GoConfig{}, fmt.Errorf("invalid Go build tag %q", tag)
			}
			config.BuildTags = append(config.BuildTags, tag)
		}
	}
	if value, ok := table["imports"]; ok {
		imports, ok := value.(map[string]any)
		if !ok {
			return GoConfig{}, fmt.Errorf("[go].imports must be a table")
		}
		for _, alias := range sortedKeys(imports) {
			if !parse.IsValidIdentifier(alias) {
				return GoConfig{}, fmt.Errorf("Go import alias %q is not a valid Ard identifier", alias)
			}
			path, ok := imports[alias].(string)
			if !ok {
				return GoConfig{}, fmt.Errorf("Go import alias %q path must be a string", alias)
			}
			if path == "" {
				return GoConfig{}, fmt.Errorf("Go import alias %q path must not be empty", alias)
			}
			if err := module.CheckImportPath(path); err != nil {
				return GoConfig{}, fmt.Errorf("Go import alias %q has invalid path %q: %w", alias, path, err)
			}
			config.Imports[alias] = path
		}
	}
	return config, nil
}

func parseDependencies(raw any) (map[string]Dependency, error) {
	table, ok := raw.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("dependencies must be a table")
	}
	dependencies := make(map[string]Dependency, len(table))
	for _, alias := range sortedKeys(table) {
		rawDependency, ok := table[alias].(map[string]any)
		if !ok {
			return nil, fmt.Errorf("dependency %q must be a table", alias)
		}
		dependency := Dependency{}
		var err error
		if dependency.Path, err = optionalString(rawDependency, "path", "dependency path"); err != nil {
			return nil, fmt.Errorf("dependency %q: %w", alias, err)
		}
		if dependency.Git, err = optionalString(rawDependency, "git", "dependency git"); err != nil {
			return nil, fmt.Errorf("dependency %q: %w", alias, err)
		}
		if dependency.Tag, err = optionalString(rawDependency, "tag", "dependency tag"); err != nil {
			return nil, fmt.Errorf("dependency %q: %w", alias, err)
		}
		if dependency.Commit, err = optionalString(rawDependency, "commit", "dependency commit"); err != nil {
			return nil, fmt.Errorf("dependency %q: %w", alias, err)
		}
		if dependency.Dir, err = optionalString(rawDependency, "dir", "dependency dir"); err != nil {
			return nil, fmt.Errorf("dependency %q: %w", alias, err)
		}
		if _, ok := rawDependency["dir"]; ok {
			if dependency.Git == "" {
				return nil, fmt.Errorf("dependency %q: dir is only for git dependencies", alias)
			}
			if dependency.Dir, err = CleanDependencyDir(dependency.Dir); err != nil {
				return nil, fmt.Errorf("dependency %q: %w", alias, err)
			}
		}
		dependencies[alias] = dependency
	}
	return dependencies, nil
}

// CleanDependencyDir returns dir as a clean relative path inside a
// repository, or "" for the repository root.
func CleanDependencyDir(dir string) (string, error) {
	if strings.Contains(dir, `\`) {
		return "", fmt.Errorf("dir %q must use forward slashes", dir)
	}
	cleaned := path.Clean(dir)
	if path.IsAbs(dir) || cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return "", fmt.Errorf("dir %q must be a relative path inside the repository", dir)
	}
	if cleaned == "." {
		return "", nil
	}
	return cleaned, nil
}

func parseBuild(raw any) (BuildConfig, error) {
	table, ok := raw.(map[string]any)
	if !ok {
		return BuildConfig{}, fmt.Errorf("build must be a table")
	}
	if err := rejectUnknown(table, "build", "values"); err != nil {
		return BuildConfig{}, err
	}
	config := BuildConfig{Values: map[string]BuildValue{}}
	rawValues, ok := table["values"]
	if !ok {
		return config, nil
	}
	values, ok := rawValues.(map[string]any)
	if !ok {
		return BuildConfig{}, fmt.Errorf("build.values must be a table")
	}
	for _, name := range sortedKeys(values) {
		if !parse.IsValidIdentifier(name) {
			return BuildConfig{}, fmt.Errorf("build value %q is not a valid Ard identifier", name)
		}
		declaration, ok := values[name].(map[string]any)
		if !ok {
			return BuildConfig{}, fmt.Errorf("build value %q must be a table", name)
		}
		if err := rejectUnknown(declaration, "build value "+fmt.Sprintf("%q", name), "type", "default", "release"); err != nil {
			return BuildConfig{}, err
		}
		rawType, ok := declaration["type"]
		if !ok {
			return BuildConfig{}, fmt.Errorf("build value %q is missing type", name)
		}
		typeName, ok := rawType.(string)
		if !ok {
			return BuildConfig{}, fmt.Errorf("build value %q type must be a string", name)
		}
		valueType := BuildValueType(typeName)
		if valueType != BuildValueStr && valueType != BuildValueInt && valueType != BuildValueBool {
			return BuildConfig{}, fmt.Errorf("build value %q has unsupported type %q", name, typeName)
		}
		defaultValue, ok := declaration["default"]
		if !ok {
			return BuildConfig{}, fmt.Errorf("build value %q is missing default", name)
		}
		if err := validateDefault(name, valueType, defaultValue); err != nil {
			return BuildConfig{}, err
		}
		release := false
		if rawRelease, ok := declaration["release"]; ok {
			var valid bool
			release, valid = rawRelease.(bool)
			if !valid {
				return BuildConfig{}, fmt.Errorf("build value %q release must be Bool", name)
			}
		}
		config.Values[name] = BuildValue{Type: valueType, Default: defaultValue, Release: release}
	}
	return config, nil
}

func validateDefault(name string, valueType BuildValueType, value any) error {
	valid := false
	switch valueType {
	case BuildValueStr:
		_, valid = value.(string)
	case BuildValueInt:
		_, valid = value.(int64)
	case BuildValueBool:
		_, valid = value.(bool)
	}
	if !valid {
		return fmt.Errorf("build value %q default must be %s", name, valueType)
	}
	return nil
}

func optionalString(table map[string]any, key, label string) (string, error) {
	value, ok := table[key]
	if !ok {
		return "", nil
	}
	text, ok := value.(string)
	if !ok {
		return "", fmt.Errorf("%s must be a string", label)
	}
	return text, nil
}

func rejectUnknown(table map[string]any, label string, allowed ...string) error {
	known := make(map[string]bool, len(allowed))
	for _, key := range allowed {
		known[key] = true
	}
	for _, key := range sortedKeys(table) {
		if !known[key] {
			return fmt.Errorf("%s has unknown field %q", label, key)
		}
	}
	return nil
}

func sortedKeys[V any](items map[string]V) []string {
	keys := make([]string, 0, len(items))
	for key := range items {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}
