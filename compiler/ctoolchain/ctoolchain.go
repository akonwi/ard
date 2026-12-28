// Package ctoolchain chooses the C compiler a build uses for cgo, and the
// environment that tells the go command about it (ADR 0091).
//
// Go turns cgo on when it finds a C compiler for the host and off for every
// other platform. Ard instead turns cgo on when a build needs it, on any
// platform, and picks the compiler: one named with --cc, CC from the
// environment, Xcode's clang for Apple platforms on a Mac, or the host's own
// compiler.
package ctoolchain

import (
	"fmt"
	"os/exec"
	"strings"
	"sync"

	"github.com/akonwi/ard/compiler/platform"
)

// Default minimum OS versions, used when ard.toml sets none. macOS follows
// the minimum Go's linker writes for pure Go programs (13.0 for Go 1.27), so
// a program's minimum does not depend on whether it uses cgo. iOS follows the
// oldest deployment target Xcode 27.3's SDKs accept; Go does not define one.
// Change them with the pinned Go version or when Xcode raises its floor.
const (
	DefaultMacOSMinVersion = "13.0"
	DefaultIOSMinVersion   = "15.0"
)

// Request describes the build a C compiler is chosen for.
type Request struct {
	// Target is the platform being built for.
	Target platform.Platform
	// Host is the platform Ard runs on.
	Host platform.Platform
	// CC and CXX are the commands from --cc and --cxx, if given.
	CC, CXX string
	// MinVersions maps "darwin" and "ios" to the minimum OS versions from
	// ard.toml.
	MinVersions map[string]string
	// Environ is the process environment, read for CC and CXX.
	Environ []string
}

// Compiler is the C compiler chosen for a build.
type Compiler struct {
	CC, CXX string
	// Explicit reports that Ard must put CC and CXX in the go command's
	// environment. It is false when the environment already names the
	// compiler or the go command's own default applies.
	Explicit bool
}

// MissingError reports that Ard has no C compiler for a platform.
type MissingError struct {
	Target platform.Platform
	hint   string
}

func (e *MissingError) Error() string {
	return "Ard has no C compiler for " + e.Target.String()
}

// Hint says how to provide one.
func (e *MissingError) Hint() string { return e.hint }

// sdkAvailable reports whether Xcode has the named SDK. lookPath finds a
// command on PATH. Tests replace both.
var (
	sdkAvailable = xcodeSDKAvailable
	lookPath     = exec.LookPath
)

// Choose returns the C compiler for req.Target, or a *MissingError.
func Choose(req Request) (Compiler, error) {
	if req.CC != "" {
		return Compiler{CC: req.CC, CXX: req.CXX, Explicit: true}, nil
	}
	if cc, ok := lookup(req.Environ, "CC"); ok && cc != "" {
		cxx, _ := lookup(req.Environ, "CXX")
		return Compiler{CC: cc, CXX: cxx}, nil
	}
	if isApple(req.Target) {
		return chooseXcode(req)
	}
	if req.Target.OS == req.Host.OS && req.Target.Arch == req.Host.Arch {
		cc := hostDefaultCC(req.Host.OS)
		if _, err := lookPath(cc); err != nil {
			return Compiler{}, &MissingError{Target: req.Target, hint: fmt.Sprintf("install gcc or clang, or pass --cc with a C compiler for %s", req.Target)}
		}
		return Compiler{CC: cc}, nil
	}
	hint := fmt.Sprintf("pass --cc with a C compiler for %s", req.Target)
	if triple := zigTriple(req.Target); triple != "" {
		hint += fmt.Sprintf(", such as --cc \"zig cc -target %s\"", triple)
	}
	return Compiler{}, &MissingError{Target: req.Target, hint: hint}
}

// chooseXcode returns Xcode's clang set up for an Apple platform.
func chooseXcode(req Request) (Compiler, error) {
	if req.Host.OS != "darwin" {
		return Compiler{}, &MissingError{Target: req.Target, hint: "building for " + req.Target.String() + " needs Xcode on a Mac"}
	}
	arch := map[string]string{"arm64": "arm64", "amd64": "x86_64"}[req.Target.Arch]
	var sdk, triple, versionFlag string
	switch {
	case req.Target.OS == "darwin":
		sdk, triple = "macosx", arch+"-apple-macos"
		versionFlag = "-mmacosx-version-min=" + minVersion(req.MinVersions, "darwin", DefaultMacOSMinVersion)
	case simulator(req.Target):
		sdk, triple = "iphonesimulator", arch+"-apple-ios-simulator"
		versionFlag = "-mios-simulator-version-min=" + minVersion(req.MinVersions, "ios", DefaultIOSMinVersion)
	default:
		sdk, triple = "iphoneos", arch+"-apple-ios"
		versionFlag = "-mios-version-min=" + minVersion(req.MinVersions, "ios", DefaultIOSMinVersion)
	}
	if arch == "" {
		return Compiler{}, &MissingError{Target: req.Target, hint: "Xcode does not build for " + req.Target.Arch}
	}
	if !sdkAvailable(sdk) {
		hint := "install Xcode, which has the " + sdk + " SDK"
		if sdk == "macosx" {
			hint = "install Xcode or its Command Line Tools: xcode-select --install"
		}
		return Compiler{}, &MissingError{Target: req.Target, hint: hint}
	}
	command := func(clang string) string {
		return strings.Join([]string{"xcrun", "--sdk", sdk, clang, "-target", triple, versionFlag}, " ")
	}
	return Compiler{CC: command("clang"), CXX: command("clang++"), Explicit: true}, nil
}

// Env returns base with GOOS and GOARCH set to target, CGO_ENABLED set to
// cgo unless base already sets it, and, for an explicit compiler, CC and CXX
// replaced.
func Env(base []string, target platform.Platform, cgo bool, compiler Compiler) []string {
	_, userCgo := UserCgo(base)
	env := make([]string, 0, len(base)+5)
	for _, kv := range base {
		key, _, _ := strings.Cut(kv, "=")
		switch key {
		case "GOOS", "GOARCH":
			continue
		case "CC":
			if compiler.Explicit {
				continue
			}
		case "CXX":
			if compiler.Explicit && compiler.CXX != "" {
				continue
			}
		}
		env = append(env, kv)
	}
	env = append(env, "GOOS="+target.OS, "GOARCH="+target.Arch)
	if !userCgo {
		env = append(env, "CGO_ENABLED="+map[bool]string{true: "1", false: "0"}[cgo])
	}
	if compiler.Explicit {
		env = append(env, "CC="+compiler.CC)
		if compiler.CXX != "" {
			env = append(env, "CXX="+compiler.CXX)
		}
	}
	return env
}

// UserCgo reports the user's CGO_ENABLED setting in env, if any. It
// overrides Ard's decision.
func UserCgo(env []string) (on bool, ok bool) {
	value, ok := lookup(env, "CGO_ENABLED")
	if !ok {
		return false, false
	}
	return value == "1", true
}

// PlatformRequiresCgo reports whether every program for p links through the
// C compiler. Go's iOS port always links externally.
func PlatformRequiresCgo(p platform.Platform) bool {
	return p.OS == "ios"
}

// RaceRequiresCgo reports whether Go's race detector needs cgo on p. It does
// everywhere but macOS.
func RaceRequiresCgo(p platform.Platform) bool {
	return p.OS != "darwin"
}

func isApple(p platform.Platform) bool {
	return p.OS == "darwin" || p.OS == "ios"
}

// simulator reports whether p is the iOS Simulator. Go's ios/amd64 is only
// ever the Simulator.
func simulator(p platform.Platform) bool {
	return p.OS == "ios" && (p.Simulator || p.Arch == "amd64")
}

func minVersion(versions map[string]string, osName, fallback string) string {
	if version := versions[osName]; version != "" {
		return version
	}
	return fallback
}

// hostDefaultCC is the go command's default C compiler for a host.
func hostDefaultCC(goos string) string {
	switch goos {
	case "darwin", "ios", "freebsd", "openbsd":
		return "clang"
	}
	return "gcc"
}

// zigTriple is the `zig cc -target` for p, for hints, or "".
func zigTriple(p platform.Platform) string {
	arch := map[string]string{"amd64": "x86_64", "arm64": "aarch64", "386": "x86", "arm": "arm", "riscv64": "riscv64"}[p.Arch]
	osName := map[string]string{"linux": "linux-gnu", "windows": "windows-gnu", "freebsd": "freebsd", "netbsd": "netbsd", "openbsd": "openbsd"}[p.OS]
	if arch == "" || osName == "" {
		return ""
	}
	return arch + "-" + osName
}

func lookup(env []string, name string) (string, bool) {
	value, found := "", false
	for _, kv := range env {
		if key, v, ok := strings.Cut(kv, "="); ok && key == name {
			value, found = v, true
		}
	}
	return value, found
}

var (
	sdkMu    sync.Mutex
	sdkFound = map[string]bool{}
)

// xcodeSDKAvailable asks xcrun for an SDK once per process: it takes about
// half a second to report one that is missing.
func xcodeSDKAvailable(sdk string) bool {
	sdkMu.Lock()
	defer sdkMu.Unlock()
	if found, ok := sdkFound[sdk]; ok {
		return found
	}
	found := exec.Command("xcrun", "--sdk", sdk, "--show-sdk-path").Run() == nil
	sdkFound[sdk] = found
	return found
}

// DescribeCgoUse says which packages use cgo, naming at most two, for
// messages: "a uses cgo", "a and b use cgo", "a, b and 14 other packages
// use cgo".
func DescribeCgoUse(packages []string) string {
	switch len(packages) {
	case 0:
		return ""
	case 1:
		return packages[0] + " uses cgo"
	case 2:
		return packages[0] + " and " + packages[1] + " use cgo"
	case 3:
		return packages[0] + ", " + packages[1] + " and 1 other package use cgo"
	}
	return fmt.Sprintf("%s, %s and %d other packages use cgo", packages[0], packages[1], len(packages)-2)
}
