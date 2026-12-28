// Package ctoolchain chooses the C compiler a build uses for cgo, and the
// environment that tells the go command about it (ADR 0091).
//
// Go turns cgo on when it finds a C compiler for the host and off for every
// other platform. Ard instead turns cgo on when a build needs it and has a C
// compiler for its platform, and picks the compiler: one named with --cc, CC
// from the environment, Xcode's clang for Apple platforms on a Mac, or the
// go command's default for the host.
package ctoolchain

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"github.com/akonwi/ard/compiler/platform"
	"github.com/akonwi/ard/compiler/toolchain"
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
	// Environ is the process environment, read with the go env file for CC
	// and CXX.
	Environ []string
}

// Compiler is the C and C++ compilers chosen for a build.
type Compiler struct {
	CC, CXX string
	// SetCC and SetCXX report that Ard must put CC or CXX in the go
	// command's environment. They are false when the environment already
	// names the compiler or the go command's own default applies.
	SetCC, SetCXX bool
	// FromFlag reports that CC came from --cc.
	FromFlag bool
}

// HasCXX reports whether the go command will get a C++ compiler chosen for
// the platform: one from --cxx, CXX from the environment, or Ard's own.
func (c Compiler) HasCXX(environ []string) bool {
	if c.SetCXX {
		return true
	}
	return GoSetting(environ, "CXX") != ""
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

// xcodeTools finds Xcode's clang, clang++ and an SDK; goDefaultCC asks the go
// command for its C compiler; lookPath finds a command on PATH. Tests replace
// them and userConfigDir.
var (
	xcodeTools  = findXcodeTools
	goDefaultCC = askGoForCC
	lookPath    = exec.LookPath
	// userConfigDir holds the go env file, as for the go command.
	userConfigDir = os.UserConfigDir
)

// XcodeTools are the absolute paths of Xcode's compilers and an SDK.
type XcodeTools struct {
	Clang, ClangXX, SDK string
}

// Choose returns the compilers for req.Target, or a *MissingError when there
// is no C compiler for it. The C++ compiler is chosen separately: --cxx, then
// CXX from the environment, then Xcode's clang++ for Apple platforms, then
// the go command's default.
func Choose(req Request) (Compiler, error) {
	var compiler Compiler
	if req.CXX != "" {
		compiler.CXX, compiler.SetCXX = req.CXX, true
	} else if cxx := GoSetting(req.Environ, "CXX"); cxx != "" {
		compiler.CXX = cxx
	}
	if req.CC != "" {
		compiler.CC, compiler.SetCC, compiler.FromFlag = req.CC, true, true
		return compiler, nil
	}
	if cc := GoSetting(req.Environ, "CC"); cc != "" {
		compiler.CC = cc
		return compiler, nil
	}
	if isApple(req.Target) {
		return chooseXcode(req, compiler)
	}
	if req.Target.OS == req.Host.OS && req.Target.Arch == req.Host.Arch {
		cc := goDefaultCC()
		if fields := strings.Fields(cc); len(fields) == 0 || !onPath(fields[0]) {
			return Compiler{}, &MissingError{Target: req.Target, hint: fmt.Sprintf("install gcc or clang, or pass --cc with a C compiler for %s", req.Target)}
		}
		compiler.CC = cc
		return compiler, nil
	}
	hint := fmt.Sprintf("pass --cc with a C compiler for %s", req.Target)
	if triple := zigTriple(req.Target); triple != "" {
		hint += fmt.Sprintf(", such as --cc \"zig cc -target %s\"", triple)
	}
	return Compiler{}, &MissingError{Target: req.Target, hint: hint}
}

// chooseXcode returns Xcode's clang set up for an Apple platform. The
// compiler and SDK are named by absolute path, so the command changes when
// the selected Xcode does, and caches keyed on it follow.
func chooseXcode(req Request, compiler Compiler) (Compiler, error) {
	if req.Host.OS != "darwin" {
		return Compiler{}, &MissingError{Target: req.Target, hint: "building for " + req.Target.String() + " needs Xcode on a Mac"}
	}
	arch := map[string]string{"arm64": "arm64", "amd64": "x86_64"}[req.Target.Arch]
	if arch == "" {
		return Compiler{}, &MissingError{Target: req.Target, hint: "Xcode does not build for " + req.Target.Arch}
	}
	var sdk, triple, versionFlag string
	switch {
	case req.Target.OS == "darwin":
		sdk, triple = "macosx", arch+"-apple-macos"
		versionFlag = "-mmacosx-version-min=" + minVersion(req.MinVersions, "darwin", DefaultMacOSMinVersion)
	case Simulator(req.Target):
		sdk, triple = "iphonesimulator", arch+"-apple-ios-simulator"
		versionFlag = "-mios-simulator-version-min=" + minVersion(req.MinVersions, "ios", DefaultIOSMinVersion)
	default:
		sdk, triple = "iphoneos", arch+"-apple-ios"
		versionFlag = "-mios-version-min=" + minVersion(req.MinVersions, "ios", DefaultIOSMinVersion)
	}
	tools, ok := xcodeTools(sdk)
	if !ok {
		hint := "install Xcode, which has the " + sdk + " SDK"
		if sdk == "macosx" {
			hint = "install Xcode or its Command Line Tools: xcode-select --install"
		}
		return Compiler{}, &MissingError{Target: req.Target, hint: hint}
	}
	for _, path := range []string{tools.Clang, tools.ClangXX, tools.SDK} {
		if strings.ContainsRune(path, '\'') && strings.ContainsRune(path, '"') {
			return Compiler{}, fmt.Errorf("the selected Xcode's path %q has both kinds of quote, which the go command cannot pass to the C compiler; select an Xcode at another path with xcode-select or DEVELOPER_DIR", path)
		}
	}
	command := func(clang string) string {
		return strings.Join([]string{quote(clang), "-isysroot", quote(tools.SDK), "-target", triple, versionFlag}, " ")
	}
	compiler.CC, compiler.SetCC = command(tools.Clang), true
	if !compiler.SetCXX && compiler.CXX == "" {
		compiler.CXX, compiler.SetCXX = command(tools.ClangXX), true
	}
	return compiler, nil
}

// Env returns base with GOOS and GOARCH set to target, CGO_ENABLED set to
// cgo unless base sets it to 0 or 1, and CC and CXX replaced where compiler
// says so. A CGO_ENABLED the go command would not accept is replaced.
func Env(base []string, target platform.Platform, cgo bool, compiler Compiler) []string {
	_, userCgo := UserCgo(base)
	env := make([]string, 0, len(base)+5)
	for _, kv := range base {
		key, _, _ := strings.Cut(kv, "=")
		switch {
		case key == "GOOS", key == "GOARCH":
			continue
		case key == "CGO_ENABLED" && !userCgo:
			continue
		case key == "CC" && compiler.SetCC, key == "CXX" && compiler.SetCXX:
			continue
		}
		env = append(env, kv)
	}
	env = append(env, "GOOS="+target.OS, "GOARCH="+target.Arch)
	if !userCgo {
		env = append(env, "CGO_ENABLED="+map[bool]string{true: "1", false: "0"}[cgo])
	}
	if compiler.SetCC {
		env = append(env, "CC="+compiler.CC)
	}
	if compiler.SetCXX {
		env = append(env, "CXX="+compiler.CXX)
	}
	return env
}

// UserCgo reports the user's CGO_ENABLED setting, from env or the go env
// file, if it is one the go command honors: 0 or 1. It overrides Ard's
// decision.
func UserCgo(env []string) (on bool, ok bool) {
	switch GoSetting(env, "CGO_ENABLED") {
	case "0":
		return false, true
	case "1":
		return true, true
	}
	return false, false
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

// Simulator reports whether p is the iOS Simulator. Go's ios/amd64 is only
// ever the Simulator.
func Simulator(p platform.Platform) bool {
	return p.OS == "ios" && (p.Simulator || p.Arch == "amd64")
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

// CommandIdentity identifies what a compiler command runs: each word of it
// that names a program on PATH, such as the compiler behind `env cc`, and
// each absolute path among its arguments, such as an SDK, with the file's
// size and modification time, followed through symbolic links. On macOS it
// includes the selected Xcode, which /usr/bin's compiler shims and xcrun
// run. Caches include it so a different compiler or SDK behind the same
// command is noticed. A wrapper that changes what it runs without changing
// any of these is not.
func CommandIdentity(command string) string {
	fields := SplitCommand(command)
	if len(fields) == 0 {
		return ""
	}
	var parts []string
	for i, field := range fields {
		switch {
		case filepath.IsAbs(field):
			parts = append(parts, fileIdentity(field))
		case field == "" || strings.HasPrefix(field, "-") || strings.ContainsAny(field, "=/\\"):
		default:
			if path, err := lookPath(field); err == nil {
				parts = append(parts, fileIdentity(path))
			} else if i == 0 {
				parts = append(parts, field+" not found")
			}
		}
	}
	if runtime.GOOS == "darwin" {
		parts = append(parts, "xcode "+os.Getenv("DEVELOPER_DIR")+" "+fileIdentity("/var/db/xcode_select_link"))
	}
	return strings.Join(parts, "\n")
}

func fileIdentity(path string) string {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return path + " missing"
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return path + " missing"
	}
	return fmt.Sprintf("%s %s %d %d", path, resolved, info.Size(), info.ModTime().UnixNano())
}

// EnvSignature describes the Go and C compiler settings of environ and the
// go env file that change how Go packages resolve and build, and what the C
// compilers run, for caches that must notice when they change.
func EnvSignature(environ []string) string {
	var b strings.Builder
	for _, name := range []string{"CC", "CXX", "CGO_ENABLED", "CGO_CFLAGS", "CGO_CPPFLAGS", "CGO_CXXFLAGS", "CGO_LDFLAGS", "GOFLAGS"} {
		fmt.Fprintf(&b, "%s=%s\n", name, GoSetting(environ, name))
	}
	cc := GoSetting(environ, "CC")
	if cc == "" {
		cc = "cc"
	}
	b.WriteString(CommandIdentity(cc))
	return b.String()
}

// SplitCommand splits a command the way the go command splits CC: at
// spaces, except inside single or double quotes, which have no escapes.
func SplitCommand(command string) []string {
	var fields []string
	for {
		command = strings.TrimLeft(command, " \t\n\r")
		if command == "" {
			return fields
		}
		if q := command[0]; q == '\'' || q == '"' {
			end := strings.IndexByte(command[1:], q)
			if end < 0 {
				return append(fields, command[1:])
			}
			fields = append(fields, command[1:1+end])
			command = command[end+2:]
			continue
		}
		end := strings.IndexAny(command, " \t\n\r")
		if end < 0 {
			end = len(command)
		}
		fields = append(fields, command[:end])
		command = command[end:]
	}
}

func isApple(p platform.Platform) bool {
	return p.OS == "darwin" || p.OS == "ios"
}

func minVersion(versions map[string]string, osName, fallback string) string {
	if version := versions[osName]; version != "" {
		return version
	}
	return fallback
}

func onPath(name string) bool {
	_, err := lookPath(name)
	return err == nil
}

// quote quotes a path, if it needs it, for a command the go command
// splits. Its quotes have no escapes, so a path with a single quote is put
// in double quotes; one with both cannot be quoted, and chooseXcode rejects
// it.
func quote(path string) string {
	switch {
	case !strings.ContainsAny(path, " \t\n\r'\""):
		return path
	case strings.ContainsRune(path, '\''):
		return `"` + path + `"`
	}
	return "'" + path + "'"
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

// GoSetting is the go command's setting of name: its value in env, or, if
// that is empty or missing, in the go env file `go env -w` writes.
func GoSetting(env []string, name string) string {
	if value, _ := lookup(env, name); value != "" {
		return value
	}
	file, _ := lookup(env, "GOENV")
	if file == "off" {
		return ""
	}
	if file == "" {
		dir, err := userConfigDir()
		if err != nil {
			return ""
		}
		file = filepath.Join(dir, "go", "env")
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return ""
	}
	// As the go command reads it: a line is KEY=VALUE, untrimmed, and one
	// not starting with an uppercase letter is a comment or ignored.
	value := ""
	for _, line := range strings.Split(string(data), "\n") {
		if line == "" || line[0] < 'A' || line[0] > 'Z' {
			continue
		}
		if key, v, ok := strings.Cut(line, "="); ok && key == name {
			value = v
		}
	}
	return value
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

type xcodeKey struct{ sdk, developerDir, selected string }

var (
	xcodeMu    sync.Mutex
	xcodeFound = map[xcodeKey]xcodeResult{}
)

type xcodeResult struct {
	tools XcodeTools
	ok    bool
}

// findXcodeTools asks xcrun where the selected Xcode keeps clang, clang++
// and the SDK. Answers are kept per process, per DEVELOPER_DIR and per
// Xcode chosen with xcode-select: xcrun takes about half a second to report a
// missing SDK.
func findXcodeTools(sdk string) (XcodeTools, bool) {
	key := xcodeKey{sdk: sdk, developerDir: os.Getenv("DEVELOPER_DIR"), selected: fileIdentity("/var/db/xcode_select_link")}
	xcodeMu.Lock()
	cached, ok := xcodeFound[key]
	xcodeMu.Unlock()
	if ok {
		return cached.tools, cached.ok
	}
	run := func(args ...string) string {
		out, err := exec.Command("xcrun", append([]string{"--sdk", sdk}, args...)...).Output()
		if err != nil {
			return ""
		}
		return strings.TrimSpace(string(out))
	}
	// Each xcrun call takes several milliseconds, and every check and
	// build for an Apple platform asks: ask for the SDK and clang at once,
	// and take clang++ from beside clang.
	var result xcodeResult
	var wait sync.WaitGroup
	wait.Add(1)
	go func() {
		defer wait.Done()
		result.tools.SDK = run("--show-sdk-path")
	}()
	result.tools.Clang = run("--find", "clang")
	wait.Wait()
	if result.tools.Clang != "" {
		result.tools.ClangXX = filepath.Join(filepath.Dir(result.tools.Clang), "clang++")
		if _, err := os.Stat(result.tools.ClangXX); err != nil {
			result.tools.ClangXX = run("--find", "clang++")
		}
	}
	result.ok = result.tools.SDK != "" && result.tools.Clang != "" && result.tools.ClangXX != ""
	xcodeMu.Lock()
	xcodeFound[key] = result
	xcodeMu.Unlock()
	return result.tools, result.ok
}

var (
	goCCOnce sync.Once
	goCC     string
)

// askGoForCC is the go command's C compiler for the host when CC is not in
// the environment: one set with `go env -w`, or its default.
func askGoForCC() string {
	goCCOnce.Do(func() {
		goCC = "gcc"
		if cmd, err := toolchain.GoCommand("", nil, "env", "CC"); err == nil {
			if out, err := cmd.Output(); err == nil && strings.TrimSpace(string(out)) != "" {
				goCC = strings.TrimSpace(string(out))
			}
		}
	})
	return goCC
}
