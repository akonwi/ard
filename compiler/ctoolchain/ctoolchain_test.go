package ctoolchain

import (
	"errors"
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

// fakeMachine replaces the SDK check and PATH lookup for one test.
func fakeMachine(t *testing.T, sdks []string, onPath []string) {
	t.Helper()
	oldSDK, oldLook := sdkAvailable, lookPath
	t.Cleanup(func() { sdkAvailable, lookPath = oldSDK, oldLook })
	sdkAvailable = func(sdk string) bool {
		for _, have := range sdks {
			if have == sdk {
				return true
			}
		}
		return false
	}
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
		{macArm, nil, "xcrun --sdk macosx clang -target arm64-apple-macos -mmacosx-version-min=13.0", "xcrun --sdk macosx clang++ -target arm64-apple-macos -mmacosx-version-min=13.0"},
		{macIntel, map[string]string{"darwin": "14.0"}, "xcrun --sdk macosx clang -target x86_64-apple-macos -mmacosx-version-min=14.0", "xcrun --sdk macosx clang++ -target x86_64-apple-macos -mmacosx-version-min=14.0"},
		{iosArm, nil, "xcrun --sdk iphoneos clang -target arm64-apple-ios -mios-version-min=15.0", "xcrun --sdk iphoneos clang++ -target arm64-apple-ios -mios-version-min=15.0"},
		{simArm, map[string]string{"ios": "16.4"}, "xcrun --sdk iphonesimulator clang -target arm64-apple-ios-simulator -mios-simulator-version-min=16.4", "xcrun --sdk iphonesimulator clang++ -target arm64-apple-ios-simulator -mios-simulator-version-min=16.4"},
		{simIntel, nil, "xcrun --sdk iphonesimulator clang -target x86_64-apple-ios-simulator -mios-simulator-version-min=15.0", "xcrun --sdk iphonesimulator clang++ -target x86_64-apple-ios-simulator -mios-simulator-version-min=15.0"},
		// Go's ios/amd64 is only ever the Simulator, so a platform from a
		// #platform representative without the Simulator flag builds as one.
		{platform.Platform{OS: "ios", Arch: "amd64"}, nil, "xcrun --sdk iphonesimulator clang -target x86_64-apple-ios-simulator -mios-simulator-version-min=15.0", "xcrun --sdk iphonesimulator clang++ -target x86_64-apple-ios-simulator -mios-simulator-version-min=15.0"},
	}
	for _, tt := range tests {
		t.Run(tt.target.String(), func(t *testing.T) {
			got, err := Choose(Request{Target: tt.target, Host: macArm, MinVersions: tt.min})
			if err != nil {
				t.Fatalf("Choose: %v", err)
			}
			if got.CC != tt.cc || got.CXX != tt.cxx || !got.Explicit {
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
	if flagged.CC != "zig cc -target x86_64-linux-gnu" || flagged.CXX != "zig c++ -target x86_64-linux-gnu" || !flagged.Explicit {
		t.Fatalf("--cc was not used unchanged: %+v", flagged)
	}

	// --cc wins over Ard's own choice for Apple platforms too, unchanged.
	apple, err := Choose(Request{Target: simArm, Host: macArm, CC: "my-cc"})
	if err != nil || apple.CC != "my-cc" || !apple.Explicit {
		t.Fatalf("Choose(--cc for ios-sim) = %+v, %v", apple, err)
	}

	fromEnv, err := Choose(Request{Target: simArm, Host: macArm, Environ: []string{"CC=env-cc"}})
	if err != nil {
		t.Fatalf("Choose with CC: %v", err)
	}
	if fromEnv.CC != "env-cc" || fromEnv.Explicit {
		t.Fatalf("CC from the environment should be left in place: %+v", fromEnv)
	}
}

func TestChooseUsesTheHostDefaultOtherwise(t *testing.T) {
	fakeMachine(t, nil, []string{"gcc"})
	got, err := Choose(Request{Target: linuxAMD, Host: linuxAMD})
	if err != nil {
		t.Fatalf("Choose: %v", err)
	}
	if got.Explicit || got.CC != "gcc" {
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
	env := strings.Join(Env(base, simArm, true, Compiler{CC: "new", CXX: "new++", Explicit: true}), " ")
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
