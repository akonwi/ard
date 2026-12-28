package ctoolchain

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/akonwi/ard/compiler/platform"
)

var (
	macArm   = platform.Platform{OS: "darwin", Arch: "arm64"}
	macIntel = platform.Platform{OS: "darwin", Arch: "amd64"}
	linuxAMD = platform.Platform{OS: "linux", Arch: "amd64"}
	linuxArm = platform.Platform{OS: "linux", Arch: "arm64"}
	iosArm   = platform.Platform{OS: "ios", Arch: "arm64"}
	simArm   = platform.Platform{OS: "ios", Arch: "arm64", Simulator: true}
	simIntel = platform.Platform{OS: "ios", Arch: "amd64", Simulator: true}
	winAMD   = platform.Platform{OS: "windows", Arch: "amd64"}
)

// fakeMachine replaces Xcode, the go command's default C compiler and PATH
// for one test. Xcode's tools live under /X and each SDK at /SDK/<name>.
func fakeMachine(t *testing.T, sdks []string, onPath []string) {
	t.Helper()
	oldXcode, oldCC, oldLook, oldConfig := xcodeTools, goDefaultCC, lookPath, userConfigDir
	t.Cleanup(func() { xcodeTools, goDefaultCC, lookPath, userConfigDir = oldXcode, oldCC, oldLook, oldConfig })
	config := t.TempDir()
	userConfigDir = func() (string, error) { return config, nil }
	xcodeTools = func(sdk string) (XcodeTools, bool) {
		for _, have := range sdks {
			if have == sdk {
				return XcodeTools{Clang: "/X/clang", ClangXX: "/X/clang++", SDK: "/SDK/" + sdk}, true
			}
		}
		return XcodeTools{}, false
	}
	goDefaultCC = func() string { return "gcc" }
	lookPath = func(name string) (string, error) {
		for _, have := range onPath {
			if have == name {
				return "/usr/bin/" + name, nil
			}
		}
		return "", errors.New("not found")
	}
}

func TestChooseUsesXcodeClangForApplePlatforms(t *testing.T) {
	fakeMachine(t, []string{"macosx", "iphoneos", "iphonesimulator"}, []string{"clang"})
	tests := []struct {
		target platform.Platform
		min    map[string]string
		cc     string
		cxx    string
	}{
		{macArm, nil, "/X/clang -isysroot /SDK/macosx -target arm64-apple-macos -mmacosx-version-min=13.0", "/X/clang++ -isysroot /SDK/macosx -target arm64-apple-macos -mmacosx-version-min=13.0"},
		{macIntel, map[string]string{"darwin": "14.0"}, "/X/clang -isysroot /SDK/macosx -target x86_64-apple-macos -mmacosx-version-min=14.0", "/X/clang++ -isysroot /SDK/macosx -target x86_64-apple-macos -mmacosx-version-min=14.0"},
		{iosArm, nil, "/X/clang -isysroot /SDK/iphoneos -target arm64-apple-ios -mios-version-min=15.0", "/X/clang++ -isysroot /SDK/iphoneos -target arm64-apple-ios -mios-version-min=15.0"},
		{simArm, map[string]string{"ios": "16.4"}, "/X/clang -isysroot /SDK/iphonesimulator -target arm64-apple-ios-simulator -mios-simulator-version-min=16.4", "/X/clang++ -isysroot /SDK/iphonesimulator -target arm64-apple-ios-simulator -mios-simulator-version-min=16.4"},
		{simIntel, nil, "/X/clang -isysroot /SDK/iphonesimulator -target x86_64-apple-ios-simulator -mios-simulator-version-min=15.0", "/X/clang++ -isysroot /SDK/iphonesimulator -target x86_64-apple-ios-simulator -mios-simulator-version-min=15.0"},
		// Go's ios/amd64 is only ever the Simulator, so a platform from a
		// #platform representative without the Simulator flag builds as one.
		{platform.Platform{OS: "ios", Arch: "amd64"}, nil, "/X/clang -isysroot /SDK/iphonesimulator -target x86_64-apple-ios-simulator -mios-simulator-version-min=15.0", "/X/clang++ -isysroot /SDK/iphonesimulator -target x86_64-apple-ios-simulator -mios-simulator-version-min=15.0"},
	}
	for _, tt := range tests {
		t.Run(tt.target.String(), func(t *testing.T) {
			got, err := Choose(Request{Target: tt.target, Host: macArm, MinVersions: tt.min})
			if err != nil {
				t.Fatalf("Choose: %v", err)
			}
			if got.CC != tt.cc || got.CXX != tt.cxx || !got.SetCC || !got.SetCXX {
				t.Fatalf("Choose = %+v\nwant CC %q\n     CXX %q", got, tt.cc, tt.cxx)
			}
		})
	}
}

func TestChoosePrefersTheFlagThenTheEnvironment(t *testing.T) {
	fakeMachine(t, []string{"macosx"}, []string{"clang"})
	flagged, err := Choose(Request{Target: linuxAMD, Host: macArm, CC: "zig cc -target x86_64-linux-gnu", CXX: "zig c++ -target x86_64-linux-gnu", Environ: []string{"CC=gcc"}})
	if err != nil {
		t.Fatalf("Choose with --cc: %v", err)
	}
	if flagged.CC != "zig cc -target x86_64-linux-gnu" || flagged.CXX != "zig c++ -target x86_64-linux-gnu" || !flagged.SetCC || !flagged.SetCXX || !flagged.FromFlag {
		t.Fatalf("--cc was not used unchanged: %+v", flagged)
	}

	// --cc wins over Ard's own choice for Apple platforms too, unchanged.
	apple, err := Choose(Request{Target: simArm, Host: macArm, CC: "my-cc"})
	if err != nil || apple.CC != "my-cc" || !apple.SetCC || apple.SetCXX {
		t.Fatalf("Choose(--cc for ios-sim) = %+v, %v", apple, err)
	}

	fromEnv, err := Choose(Request{Target: simArm, Host: macArm, Environ: []string{"CC=env-cc"}})
	if err != nil {
		t.Fatalf("Choose with CC: %v", err)
	}
	if fromEnv.CC != "env-cc" || fromEnv.SetCC {
		t.Fatalf("CC from the environment should be left in place: %+v", fromEnv)
	}
}

func TestChooseUsesTheHostDefaultOtherwise(t *testing.T) {
	fakeMachine(t, nil, []string{"gcc"})
	got, err := Choose(Request{Target: linuxAMD, Host: linuxAMD})
	if err != nil {
		t.Fatalf("Choose: %v", err)
	}
	if got.SetCC || got.CC != "gcc" {
		t.Fatalf("Choose = %+v, want the go command's default left in place", got)
	}
}

func TestChooseReportsAMissingCompiler(t *testing.T) {
	tests := []struct {
		name   string
		sdks   []string
		path   []string
		target platform.Platform
		host   platform.Platform
		want   []string
	}{
		{"foreign Linux", []string{"macosx"}, []string{"clang"}, linuxAMD, macArm, []string{"no C compiler for linux/amd64", `--cc "zig cc -target x86_64-linux-gnu"`}},
		{"foreign Linux arm64", nil, []string{"gcc"}, linuxArm, linuxAMD, []string{"no C compiler for linux/arm64", `--cc "zig cc -target aarch64-linux-gnu"`}},
		{"foreign Windows", nil, []string{"gcc"}, winAMD, linuxAMD, []string{"no C compiler for windows/amd64", `--cc "zig cc -target x86_64-windows-gnu"`}},
		{"host without one", nil, nil, linuxAMD, linuxAMD, []string{"no C compiler for linux/amd64", "install gcc or clang", "--cc"}},
		{"Apple from Linux", nil, []string{"gcc"}, simArm, linuxAMD, []string{"no C compiler for ios-sim/arm64", "needs Xcode on a Mac"}},
		{"iOS without Xcode", []string{"macosx"}, []string{"clang"}, iosArm, macArm, []string{"no C compiler for ios/arm64", "install Xcode"}},
		{"macOS without the tools", nil, nil, macArm, macArm, []string{"no C compiler for darwin/arm64", "xcode-select --install"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fakeMachine(t, tt.sdks, tt.path)
			_, err := Choose(Request{Target: tt.target, Host: tt.host})
			var missing *MissingError
			if !errors.As(err, &missing) {
				t.Fatalf("Choose error = %v, want *MissingError", err)
			}
			text := missing.Error() + "\n" + missing.Hint()
			for _, want := range tt.want {
				if !strings.Contains(text, want) {
					t.Errorf("message %q does not contain %q", text, want)
				}
			}
		})
	}
}

func TestEnvSetsTheTargetCgoAndCompiler(t *testing.T) {
	base := []string{"PATH=/bin", "GOOS=linux", "GOARCH=amd64", "CC=old", "CXX=old++"}
	env := strings.Join(Env(base, simArm, true, Compiler{CC: "new", CXX: "new++", SetCC: true, SetCXX: true}), " ")
	for _, want := range []string{"PATH=/bin", "GOOS=ios", "GOARCH=arm64", "CGO_ENABLED=1", "CC=new", "CXX=new++"} {
		if !strings.Contains(env, want) {
			t.Errorf("Env = %s, missing %s", env, want)
		}
	}
	for _, gone := range []string{"GOOS=linux", "GOARCH=amd64", "CC=old", "CXX=old++"} {
		if strings.Contains(env, gone) {
			t.Errorf("Env = %s, kept %s", env, gone)
		}
	}

	off := strings.Join(Env([]string{"CC=keep"}, linuxAMD, false, Compiler{}), " ")
	if !strings.Contains(off, "CGO_ENABLED=0") || !strings.Contains(off, "CC=keep") {
		t.Errorf("Env without cgo = %s", off)
	}
}

func TestEnvLeavesTheUsersCgoSetting(t *testing.T) {
	for _, setting := range []string{"CGO_ENABLED=0", "CGO_ENABLED=1"} {
		env := Env([]string{setting}, linuxAMD, setting != "CGO_ENABLED=1", Compiler{})
		count := 0
		for _, kv := range env {
			if strings.HasPrefix(kv, "CGO_ENABLED=") {
				count++
				if kv != setting {
					t.Errorf("Env replaced the user's %s with %s", setting, kv)
				}
			}
		}
		if count != 1 {
			t.Errorf("Env = %v, want exactly the user's %s", env, setting)
		}
	}
}

func TestUserCgoSetting(t *testing.T) {
	if _, ok := UserCgo([]string{"PATH=/bin"}); ok {
		t.Error("UserCgo found a setting in an environment without one")
	}
	if on, ok := UserCgo([]string{"CGO_ENABLED=1"}); !ok || !on {
		t.Errorf("UserCgo(CGO_ENABLED=1) = %v, %v", on, ok)
	}
	if on, ok := UserCgo([]string{"CGO_ENABLED=0"}); !ok || on {
		t.Errorf("UserCgo(CGO_ENABLED=0) = %v, %v", on, ok)
	}
}

func TestPlatformRequiresCgo(t *testing.T) {
	for _, p := range []platform.Platform{iosArm, simArm, simIntel} {
		if !PlatformRequiresCgo(p) {
			t.Errorf("PlatformRequiresCgo(%s) = false", p)
		}
	}
	for _, p := range []platform.Platform{macArm, linuxAMD, winAMD, {OS: "android", Arch: "arm64"}} {
		if PlatformRequiresCgo(p) {
			t.Errorf("PlatformRequiresCgo(%s) = true", p)
		}
	}
}

func TestDescribeCgoUse(t *testing.T) {
	tests := []struct {
		packages []string
		want     string
	}{
		{[]string{"a"}, "a uses cgo"},
		{[]string{"a", "b"}, "a and b use cgo"},
		{[]string{"a", "b", "c"}, "a, b and 1 other package use cgo"},
		{[]string{"a", "b", "c", "d", "e"}, "a, b and 3 other packages use cgo"},
	}
	for _, tt := range tests {
		if got := DescribeCgoUse(tt.packages); got != tt.want {
			t.Errorf("DescribeCgoUse(%v) = %q, want %q", tt.packages, got, tt.want)
		}
	}
}

func TestChooseTakesTheCxxCompilerOnItsOwn(t *testing.T) {
	fakeMachine(t, []string{"macosx"}, []string{"gcc"})
	// --cxx alone keeps Ard's C compiler.
	apple, err := Choose(Request{Target: macArm, Host: macArm, CXX: "my-c++"})
	if err != nil || !strings.HasPrefix(apple.CC, "/X/clang ") || !apple.SetCC || apple.CXX != "my-c++" || !apple.SetCXX {
		t.Fatalf("Choose(--cxx) on macOS = %+v, %v", apple, err)
	}
	host, err := Choose(Request{Target: linuxAMD, Host: linuxAMD, CXX: "my-c++"})
	if err != nil || host.SetCC || host.CXX != "my-c++" || !host.SetCXX {
		t.Fatalf("Choose(--cxx) on the host = %+v, %v", host, err)
	}
	// CXX from the environment goes with --cc and with Ard's choice.
	withEnv, err := Choose(Request{Target: macArm, Host: macArm, CC: "my-cc", Environ: []string{"CXX=env-c++"}})
	if err != nil || withEnv.CXX != "env-c++" || withEnv.SetCXX || !withEnv.HasCXX([]string{"CXX=env-c++"}) {
		t.Fatalf("Choose(--cc, CXX) = %+v, %v", withEnv, err)
	}
	if flagOnly, _ := Choose(Request{Target: linuxAMD, Host: macArm, CC: "zig cc"}); flagOnly.HasCXX(nil) {
		t.Fatalf("--cc alone should leave the C++ compiler unchosen: %+v", flagOnly)
	}
}

func TestChooseAsksTheGoCommandForTheHostCompiler(t *testing.T) {
	fakeMachine(t, nil, []string{"cc-from-go-env"})
	goDefaultCC = func() string { return "cc-from-go-env -O1" }
	got, err := Choose(Request{Target: linuxAMD, Host: linuxAMD})
	if err != nil || got.CC != "cc-from-go-env -O1" || got.SetCC {
		t.Fatalf("Choose = %+v, %v; want the go command's compiler, left in place", got, err)
	}
}

func TestChooseQuotesXcodePathsWithSpaces(t *testing.T) {
	fakeMachine(t, nil, nil)
	xcodeTools = func(sdk string) (XcodeTools, bool) {
		return XcodeTools{Clang: "/Applications/Xcode 27.app/clang", ClangXX: "/Applications/Xcode 27.app/clang++", SDK: "/Applications/Xcode 27.app/SDKs/MacOSX.sdk"}, true
	}
	got, err := Choose(Request{Target: macArm, Host: macArm})
	if err != nil || got.CC != "'/Applications/Xcode 27.app/clang' -isysroot '/Applications/Xcode 27.app/SDKs/MacOSX.sdk' -target arm64-apple-macos -mmacosx-version-min=13.0" {
		t.Fatalf("Choose = %q, %v", got.CC, err)
	}
}

func TestEnvReplacesACgoSettingGoWouldNotAccept(t *testing.T) {
	for _, value := range []string{"", "yes", "true"} {
		if _, ok := UserCgo([]string{"CGO_ENABLED=" + value}); ok {
			t.Errorf("UserCgo(CGO_ENABLED=%q) counted as a setting", value)
		}
		env := Env([]string{"CGO_ENABLED=" + value}, linuxAMD, true, Compiler{})
		if strings.Join(env, " ") != "GOOS=linux GOARCH=amd64 CGO_ENABLED=1" {
			t.Errorf("Env with CGO_ENABLED=%q = %v", value, env)
		}
	}
}

func TestQuoteSurvivesSplitCommand(t *testing.T) {
	for _, path := range []string{"/usr/bin/clang", "/Apps/Xcode 27.app/clang", "/Apps/Bob's Xcode/clang"} {
		if got := SplitCommand(quote(path) + " -target x"); len(got) != 3 || got[0] != path {
			t.Errorf("SplitCommand(quote(%q)) = %q", path, got)
		}
	}
}

func TestCommandIdentityFollowsTheProgramAndItsFiles(t *testing.T) {
	dir := t.TempDir()
	clang, sdk := filepath.Join(dir, "clang"), filepath.Join(dir, "SDK 1")
	for _, path := range []string{clang, sdk} {
		if err := os.WriteFile(path, []byte("v1"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(dir, "Current.sdk")
	if err := os.Symlink(sdk, link); err != nil {
		t.Fatal(err)
	}
	command := quote(clang) + " -isysroot " + link
	before := CommandIdentity(command)
	sdk2 := filepath.Join(dir, "SDK 2")
	if err := os.WriteFile(sdk2, []byte("v1"), 0o644); err != nil {
		t.Fatal(err)
	}
	os.Remove(link)
	if err := os.Symlink(sdk2, link); err != nil {
		t.Fatal(err)
	}
	if after := CommandIdentity(command); after == before {
		t.Fatalf("CommandIdentity did not change when the SDK link moved: %s", after)
	}
}

func TestTheGoEnvFileCountsAsTheUsersSetting(t *testing.T) {
	fakeMachine(t, []string{"macosx"}, nil)
	file := filepath.Join(t.TempDir(), "env")
	if err := os.WriteFile(file, []byte("CGO_ENABLED=0\nCC=written-cc\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	environ := []string{"GOENV=" + file}
	if on, ok := UserCgo(environ); !ok || on {
		t.Errorf("UserCgo = %v, %v; want the file's 0", on, ok)
	}
	// An empty variable leaves the file's value, as for the go command.
	if on, ok := UserCgo(append(environ, "CGO_ENABLED=")); !ok || on {
		t.Errorf("UserCgo with an empty CGO_ENABLED = %v, %v", on, ok)
	}
	if on, ok := UserCgo(append(environ, "CGO_ENABLED=1")); !ok || !on {
		t.Errorf("UserCgo with CGO_ENABLED=1 = %v, %v", on, ok)
	}
	got, err := Choose(Request{Target: macArm, Host: macArm, Environ: environ})
	if err != nil || got.CC != "written-cc" || got.SetCC {
		t.Fatalf("Choose = %+v, %v; want the go env file's CC, left in place", got, err)
	}
	if env := Env(environ, macArm, true, got); strings.Contains(strings.Join(env, " "), "CGO_ENABLED") {
		t.Errorf("Env overrode the file's CGO_ENABLED: %v", env)
	}
	if _, ok := UserCgo([]string{"GOENV=off"}); ok {
		t.Error("UserCgo read a go env file with GOENV=off")
	}
}

func TestCommandIdentityFollowsAProgramAWrapperRuns(t *testing.T) {
	first, second := t.TempDir(), t.TempDir()
	for i, dir := range []string{first, second} {
		if err := os.WriteFile(filepath.Join(dir, "variant-cc"), []byte(strings.Repeat("#", i+1)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", first)
	before := CommandIdentity("env variant-cc -O2")
	t.Setenv("PATH", second)
	if after := CommandIdentity("env variant-cc -O2"); after == before {
		t.Fatalf("CommandIdentity did not follow variant-cc to another directory: %s", after)
	}
}

func TestGoSettingReadsTheGoEnvFileLikeGo(t *testing.T) {
	file := filepath.Join(t.TempDir(), "env")
	if err := os.WriteFile(file, []byte("  CGO_ENABLED=1\n# CC=commented\nCXX= spaced\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	env := []string{"GOENV=" + file}
	if got := GoSetting(env, "CGO_ENABLED"); got != "" {
		t.Errorf("an indented line counted: CGO_ENABLED = %q", got)
	}
	if got := GoSetting(env, "CC"); got != "" {
		t.Errorf("a comment counted: CC = %q", got)
	}
	if got := GoSetting(env, "CXX"); got != " spaced" {
		t.Errorf("CXX = %q, want the value untrimmed", got)
	}
}

func TestChooseRejectsAnXcodePathGoCannotQuote(t *testing.T) {
	fakeMachine(t, nil, nil)
	xcodeTools = func(sdk string) (XcodeTools, bool) {
		return XcodeTools{Clang: "/X/clang", ClangXX: "/X/clang++", SDK: `/Apps/Bob's "Xcode"/MacOSX.sdk`}, true
	}
	if got, err := Choose(Request{Target: macArm, Host: macArm}); err == nil {
		t.Fatalf("Choose = %+v; want an error for a path with both quotes", got)
	}
}
