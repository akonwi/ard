package manifest

import (
	"reflect"
	"strings"
	"testing"
)

func TestParseReadsCompleteManifest(t *testing.T) {
	input := []byte(`name = "demo"
ard = ">= 0.40.0"
target = "go"

[go]
build_tags = ["sqlite"]

[go.imports]
vaxis = "go.rockorager.dev/vaxis"

[dependencies]
ui = { path = "../ui" }
remote = { git = "https://example.com/remote.git", tag = "v1.2.3" }

[build.values]
version = { type = "Str", default = "dev", release = true }
build_number = { type = "Int", default = 0 }
experimental = { type = "Bool", default = false }
`)

	got, err := Parse(input)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if got.Name != "demo" || got.Ard != ">= 0.40.0" || got.Target != "go" {
		t.Fatalf("manifest identity = %#v", got)
	}
	if len(got.Go.BuildTags) != 1 || got.Go.BuildTags[0] != "sqlite" {
		t.Fatalf("build tags = %#v", got.Go.BuildTags)
	}
	if got.Go.Imports["vaxis"] != "go.rockorager.dev/vaxis" {
		t.Fatalf("Go imports = %#v", got.Go.Imports)
	}
	if got.Dependencies["ui"].Path != "../ui" || got.Dependencies["remote"].Tag != "v1.2.3" {
		t.Fatalf("dependencies = %#v", got.Dependencies)
	}
	if value := got.Build.Values["version"]; value.Type != BuildValueStr || value.Default != "dev" || !value.Release {
		t.Fatalf("version = %#v", value)
	}
	if value := got.Build.Values["build_number"]; value.Type != BuildValueInt || value.Default != int64(0) || value.Release {
		t.Fatalf("build_number = %#v", value)
	}
	if value := got.Build.Values["experimental"]; value.Type != BuildValueBool || value.Default != false {
		t.Fatalf("experimental = %#v", value)
	}
}

func TestParseRejectsInvalidGoImports(t *testing.T) {
	tests := []struct {
		name    string
		decl    string
		wantErr string
	}{
		{name: "imports must be a table", decl: `imports = "example.com/pkg"`, wantErr: "[go].imports must be a table"},
		{name: "alias must be an identifier", decl: "[go.imports]\nbad-alias = \"example.com/pkg\"", wantErr: `Go import alias "bad-alias" is not a valid Ard identifier`},
		{name: "path must be a string", decl: "[go.imports]\npkg = 42", wantErr: `Go import alias "pkg" path must be a string`},
		{name: "path cannot be empty", decl: "[go.imports]\npkg = \"\"", wantErr: `Go import alias "pkg" path must not be empty`},
		{name: "path must be valid", decl: "[go.imports]\npkg = \"example.com/bad path\"", wantErr: `Go import alias "pkg" has invalid path`},
		{name: "project name is reserved", decl: "[go.imports]\ndemo = \"example.com/other\"", wantErr: `Go import alias "demo" conflicts with the project name`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			input := []byte("name = \"demo\"\nard = \">= 0.40.0\"\n\n[go]\n" + tt.decl + "\n")
			_, err := Parse(input)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("Parse error = %v, want containing %q", err, tt.wantErr)
			}
		})
	}
}

func TestParseRejectsInvalidBuildValues(t *testing.T) {
	tests := []struct {
		name    string
		decl    string
		wantErr string
	}{
		{name: "missing type", decl: `version = { default = "dev" }`, wantErr: `build value "version" is missing type`},
		{name: "missing default", decl: `version = { type = "Str" }`, wantErr: `build value "version" is missing default`},
		{name: "unsupported type", decl: `version = { type = "Float", default = 1.0 }`, wantErr: `unsupported type "Float"`},
		{name: "wrong string default", decl: `version = { type = "Str", default = 1 }`, wantErr: `default must be Str`},
		{name: "wrong int default", decl: `number = { type = "Int", default = "1" }`, wantErr: `default must be Int`},
		{name: "wrong bool default", decl: `enabled = { type = "Bool", default = "false" }`, wantErr: `default must be Bool`},
		{name: "bad release", decl: `version = { type = "Str", default = "dev", release = "yes" }`, wantErr: `release must be Bool`},
		{name: "unknown field", decl: `version = { type = "Str", default = "dev", secret = true }`, wantErr: `unknown field "secret"`},
		{name: "keyword", decl: `match = { type = "Str", default = "dev" }`, wantErr: `not a valid Ard identifier`},
		{name: "leading digit", decl: `123version = { type = "Str", default = "dev" }`, wantErr: `not a valid Ard identifier`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			input := []byte("name = \"demo\"\nard = \">= 0.40.0\"\n\n[build.values]\n" + tt.decl + "\n")
			_, err := Parse(input)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("Parse error = %v, want containing %q", err, tt.wantErr)
			}
		})
	}
}

func TestParseRejectsMalformedCompleteManifest(t *testing.T) {
	_, err := Parse([]byte("name = \"demo\"\nard = [\n"))
	if err == nil {
		t.Fatal("Parse succeeded for malformed TOML")
	}
}

func TestParseToleratesUnknownTopLevelFields(t *testing.T) {
	if _, err := Parse([]byte("name = \"demo\"\nard = \">= 0.40.0\"\nmystery = true\n")); err != nil {
		t.Fatalf("Parse: %v", err)
	}
}

func TestParseReadsPlatformMinimumVersions(t *testing.T) {
	input := []byte(`name = "demo"

[platforms.darwin]
min_version = "14.0"

[platforms.ios]
min_version = "16.4"
`)
	got, err := Parse(input)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if got.Platforms["darwin"].MinVersion != "14.0" || got.Platforms["ios"].MinVersion != "16.4" {
		t.Fatalf("platforms = %#v", got.Platforms)
	}
}

func TestParseRejectsInvalidPlatformSettings(t *testing.T) {
	tests := []struct {
		name    string
		decl    string
		wantErr string
	}{
		{name: "platforms must be a table", decl: `platforms = "darwin"`, wantErr: "platforms must be a table"},
		{name: "platform must be a table", decl: "[platforms]\ndarwin = \"14.0\"", wantErr: "[platforms.darwin] must be a table"},
		{name: "only Apple platforms", decl: "[platforms.linux]\nmin_version = \"5.0\"", wantErr: `[platforms.linux] is not supported: minimum versions are set only for darwin and ios`},
		{name: "version must be a string", decl: "[platforms.ios]\nmin_version = 16.4", wantErr: "[platforms.ios].min_version must be a quoted version"},
		{name: "version must be numeric", decl: "[platforms.ios]\nmin_version = \"sixteen\"", wantErr: `invalid [platforms.ios].min_version "sixteen"`},
		{name: "version has at most three parts", decl: "[platforms.darwin]\nmin_version = \"14.0.1.2\"", wantErr: `invalid [platforms.darwin].min_version "14.0.1.2"`},
		{name: "unknown field", decl: "[platforms.darwin]\nsdk = \"macosx\"", wantErr: `[platforms.darwin] has unknown field "sdk"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Parse([]byte("name = \"demo\"\n" + tt.decl + "\n"))
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("Parse error = %v, want containing %q", err, tt.wantErr)
			}
		})
	}
}

func TestParseReadsCImports(t *testing.T) {
	input := []byte(`name = "demo"

[c.sqlite3]
pkg_config = "sqlite3"

[c.sqlite3.platforms.darwin]
cflags = ["-I/opt/homebrew/opt/sqlite/include"]
ldflags = ["-L/opt/homebrew/opt/sqlite/lib"]

[c.zlib]
headers = ["zlib.h"]
ldflags = ["-lz"]

[c."ffi/host"]
cflags = ["-fobjc-arc"]
ldflags = ["-framework QuartzCore", "-framework Metal"]

[c."ffi/host".platforms.ios]
ldflags = ["-framework UIKit"]
`)
	got, err := Parse(input)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	want := map[string]CConfig{
		"sqlite3": {
			PkgConfig: "sqlite3",
			Headers:   []string{"sqlite3.h"},
			Platforms: map[string]CFlags{"darwin": {CFlags: []string{"-I/opt/homebrew/opt/sqlite/include"}, LDFlags: []string{"-L/opt/homebrew/opt/sqlite/lib"}}},
		},
		"zlib": {Headers: []string{"zlib.h"}, Flags: CFlags{LDFlags: []string{"-lz"}}},
		"ffi/host": {
			Flags:     CFlags{CFlags: []string{"-fobjc-arc"}, LDFlags: []string{"-framework QuartzCore", "-framework Metal"}},
			Platforms: map[string]CFlags{"ios": {LDFlags: []string{"-framework UIKit"}}},
		},
	}
	if !reflect.DeepEqual(got.C, want) {
		t.Fatalf("C = %#v\nwant %#v", got.C, want)
	}
}

func TestParseRejectsInvalidCImports(t *testing.T) {
	tests := []struct {
		name    string
		decl    string
		wantErr string
	}{
		{name: "c must be a table", decl: `c = "sqlite3"`, wantErr: "c must be a table"},
		{name: "import must be a table", decl: "[c]\nsqlite3 = \"sqlite3\"", wantErr: "[c.sqlite3] must be a table"},
		{name: "library needs headers", decl: "[c.sqlite3]\nldflags = [\"-lsqlite3\"]", wantErr: "[c.sqlite3] needs pkg_config or headers"},
		{name: "library name", decl: "[c.\"sql ite\"]\nheaders = [\"x.h\"]", wantErr: `C library name "sql ite"`},
		{name: "directory under ffi", decl: "[c.\"lib/host\"]\ncflags = [\"-O2\"]", wantErr: `[c."lib/host"] must name a directory under ffi/`},
		{name: "directory stays in ffi", decl: "[c.\"ffi/../host\"]\ncflags = [\"-O2\"]", wantErr: `[c."ffi/../host"] must name a directory under ffi/`},
		{name: "directory takes no headers", decl: "[c.\"ffi/host\"]\nheaders = [\"host.h\"]", wantErr: `[c."ffi/host"] has unknown field "headers"`},
		{name: "flags are strings", decl: "[c.zlib]\nheaders = [\"zlib.h\"]\nldflags = \"-lz\"", wantErr: "[c.zlib].ldflags must be a list of quoted strings"},
		{name: "header is a name", decl: "[c.zlib]\nheaders = [\"\"]", wantErr: "[c.zlib].headers must not be empty"},
		{name: "unknown platform", decl: "[c.zlib]\nheaders = [\"zlib.h\"]\n[c.zlib.platforms.macos]\nldflags = [\"-lz\"]", wantErr: `[c.zlib.platforms.macos]: unknown platform "macos"`},
		{name: "unknown field", decl: "[c.zlib]\nheaders = [\"zlib.h\"]\nlibs = [\"z\"]", wantErr: `[c.zlib] has unknown field "libs"`},
		{name: "platform flags only", decl: "[c.zlib]\nheaders = [\"zlib.h\"]\n[c.zlib.platforms.linux]\nheaders = [\"z.h\"]", wantErr: `[c.zlib.platforms.linux] has unknown field "headers"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Parse([]byte("name = \"demo\"\n" + tt.decl + "\n"))
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("Parse error = %v, want containing %q", err, tt.wantErr)
			}
		})
	}
}

func TestParseReadsGitDependencyDirectory(t *testing.T) {
	input := []byte("name = \"demo\"\nard = \">= 0.40.0\"\n\n[dependencies]\n" +
		"compiler = { git = \"https://github.com/akonwi/ard.git\", tag = \"v1.0.0\", dir = \"compiler\" }\n" +
		"nested = { git = \"https://example.com/repo.git\", commit = \"abc1234\", dir = \"./pkgs/nested/\" }\n" +
		"whole = { git = \"https://example.com/whole.git\", tag = \"v1\", dir = \".\" }\n")
	got, err := Parse(input)
	if err != nil {
		t.Fatal(err)
	}
	if dir := got.Dependencies["compiler"].Dir; dir != "compiler" {
		t.Fatalf("compiler dir = %q, want %q", dir, "compiler")
	}
	if dir := got.Dependencies["nested"].Dir; dir != "pkgs/nested" {
		t.Fatalf("nested dir = %q, want it cleaned to %q", dir, "pkgs/nested")
	}
	if dir := got.Dependencies["whole"].Dir; dir != "" {
		t.Fatalf("whole dir = %q, want the repository root as %q", dir, "")
	}
}

func TestParseRejectsInvalidGitDependencyDirectories(t *testing.T) {
	tests := []struct {
		name    string
		decl    string
		wantErr string
	}{
		{name: "path dependency", decl: `{ path = "../ui", dir = "ui" }`, wantErr: `dependency "dep": dir is only for git dependencies`},
		{name: "absolute", decl: `{ git = "https://example.com/r.git", tag = "v1", dir = "/abs" }`, wantErr: `dependency "dep": dir "/abs" must be a relative path inside the repository`},
		{name: "outside the repository", decl: `{ git = "https://example.com/r.git", tag = "v1", dir = "pkgs/../../x" }`, wantErr: `dependency "dep": dir "pkgs/../../x" must be a relative path inside the repository`},
		{name: "backslashes", decl: `{ git = "https://example.com/r.git", tag = "v1", dir = 'pkgs\x' }`, wantErr: `dependency "dep": dir "pkgs\\x" must use forward slashes`},
		{name: "not a string", decl: `{ git = "https://example.com/r.git", tag = "v1", dir = 3 }`, wantErr: `dependency "dep": dependency dir must be a string`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			input := []byte("name = \"demo\"\nard = \">= 0.40.0\"\n\n[dependencies]\ndep = " + tt.decl + "\n")
			_, err := Parse(input)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("Parse error = %v, want containing %q", err, tt.wantErr)
			}
		})
	}
}
