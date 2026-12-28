// Package platform describes the operating system and architecture a program
// is compiled for, and the platform names `#platform(...)` attributes use to
// select declarations (ADR 0082).
package platform

import (
	"fmt"
	"go/types"
	"os"
	"runtime"
	"sort"
	"strings"
	"sync"

	"github.com/akonwi/ard/compiler/toolchain"
)

// Platform is a target operating system and architecture, named as Go's
// GOOS and GOARCH, and whether an iOS target is the Simulator. Go builds the
// Simulator as GOOS=ios; only the C compiler tells it apart (ADR 0091).
type Platform struct {
	OS   string
	Arch string
	// Simulator marks the iOS Simulator (`ios-sim/<arch>`) rather than a
	// device. It is set only with OS "ios".
	Simulator bool
}

// simulatorOS is the operating system part of the iOS Simulator's platform
// names, as in `ios-sim/arm64`. It follows Rust's `aarch64-apple-ios-sim`.
const simulatorOS = "ios-sim"

// Of is the platform Go calls GOOS/GOARCH. Go's ios/amd64 is the iOS
// Simulator on Intel Macs, so it is marked as the Simulator.
func Of(goos, goarch string) Platform {
	return Platform{OS: goos, Arch: goarch, Simulator: goos == "ios" && goarch == "amd64"}
}

// String is p's name, which Parse reads back.
func (p Platform) String() string {
	if p.IsZero() {
		return ""
	}
	if p.Simulator || (p.OS == "ios" && p.Arch == "amd64") {
		return simulatorOS + "/" + p.Arch
	}
	return p.OS + "/" + p.Arch
}

// IsZero reports whether p is unset.
func (p Platform) IsZero() bool {
	return p.OS == "" && p.Arch == "" && !p.Simulator
}

// IntBits is the width of Go's int on p's architecture, which Ard's Int,
// Uint, and Uintptr follow. It is 0 for an unknown architecture.
func (p Platform) IntBits() int {
	sizes := types.SizesFor("gc", p.Arch)
	if sizes == nil {
		return 0
	}
	return int(sizes.Sizeof(types.Typ[types.Int]) * 8)
}

// Env returns base with GOOS and GOARCH replaced by p, for running the go
// tool so that it resolves and builds for p.
func (p Platform) Env(base []string) []string {
	env := make([]string, 0, len(base)+2)
	for _, entry := range base {
		if strings.HasPrefix(entry, "GOOS=") || strings.HasPrefix(entry, "GOARCH=") {
			continue
		}
		env = append(env, entry)
	}
	return append(env, "GOOS="+p.OS, "GOARCH="+p.Arch)
}

// known is `go tool dist list` for the supported Go release. Update it when
// Go adds or removes a port.
var known = []Platform{
	{OS: "aix", Arch: "ppc64"},
	{OS: "android", Arch: "386"},
	{OS: "android", Arch: "amd64"},
	{OS: "android", Arch: "arm"},
	{OS: "android", Arch: "arm64"},
	{OS: "darwin", Arch: "amd64"},
	{OS: "darwin", Arch: "arm64"},
	{OS: "dragonfly", Arch: "amd64"},
	{OS: "freebsd", Arch: "386"},
	{OS: "freebsd", Arch: "amd64"},
	{OS: "freebsd", Arch: "arm"},
	{OS: "freebsd", Arch: "arm64"},
	{OS: "illumos", Arch: "amd64"},
	{OS: "ios", Arch: "amd64"},
	{OS: "ios", Arch: "arm64"},
	{OS: "js", Arch: "wasm"},
	{OS: "linux", Arch: "386"},
	{OS: "linux", Arch: "amd64"},
	{OS: "linux", Arch: "arm"},
	{OS: "linux", Arch: "arm64"},
	{OS: "linux", Arch: "loong64"},
	{OS: "linux", Arch: "mips"},
	{OS: "linux", Arch: "mips64"},
	{OS: "linux", Arch: "mips64le"},
	{OS: "linux", Arch: "mipsle"},
	{OS: "linux", Arch: "ppc64"},
	{OS: "linux", Arch: "ppc64le"},
	{OS: "linux", Arch: "riscv64"},
	{OS: "linux", Arch: "s390x"},
	{OS: "netbsd", Arch: "386"},
	{OS: "netbsd", Arch: "amd64"},
	{OS: "netbsd", Arch: "arm"},
	{OS: "netbsd", Arch: "arm64"},
	{OS: "openbsd", Arch: "386"},
	{OS: "openbsd", Arch: "amd64"},
	{OS: "openbsd", Arch: "arm"},
	{OS: "openbsd", Arch: "arm64"},
	{OS: "openbsd", Arch: "ppc64"},
	{OS: "openbsd", Arch: "riscv64"},
	{OS: "plan9", Arch: "386"},
	{OS: "plan9", Arch: "amd64"},
	{OS: "plan9", Arch: "arm"},
	{OS: "solaris", Arch: "amd64"},
	{OS: "wasip1", Arch: "wasm"},
	{OS: "windows", Arch: "386"},
	{OS: "windows", Arch: "amd64"},
	{OS: "windows", Arch: "arm64"},
}

// unixOS is Go's `unix` build constraint set.
var unixOS = map[string]bool{
	"aix":       true,
	"android":   true,
	"darwin":    true,
	"dragonfly": true,
	"freebsd":   true,
	"hurd":      true,
	"illumos":   true,
	"ios":       true,
	"linux":     true,
	"netbsd":    true,
	"openbsd":   true,
	"solaris":   true,
}

// Unix is the platform name for Go's unix family of operating systems.
const Unix = "unix"

var (
	knownSet    map[Platform]bool
	knownOS     map[string]bool
	knownArch   map[string]bool
	initIndexes sync.Once
)

func indexes() {
	initIndexes.Do(func() {
		knownSet = map[Platform]bool{}
		knownOS = map[string]bool{}
		knownArch = map[string]bool{}
		for _, p := range known {
			knownSet[p] = true
			knownOS[p.OS] = true
			knownArch[p.Arch] = true
		}
	})
}

// Known returns every platform the compiler knows, sorted by OS then
// architecture.
func Known() []Platform {
	out := make([]Platform, len(known))
	for i, p := range known {
		out[i] = Of(p.OS, p.Arch)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].String() < out[j].String() })
	return out
}

// IsKnown reports whether p is a platform the compiler knows. The iOS
// Simulator is known for each architecture Go has an iOS port for.
func IsKnown(p Platform) bool {
	indexes()
	if p.Simulator {
		return p.OS == "ios" && knownSet[Platform{OS: "ios", Arch: p.Arch}]
	}
	return knownSet[p]
}

// Parse reads an `<os>/<arch>` platform, such as `windows/amd64`, or the iOS
// Simulator's `ios-sim/<arch>`. The platform must be known. `ios/amd64` is
// rejected: there is no amd64 iPhone, and Go uses ios/amd64 only for the
// Simulator on Intel Macs, which is `ios-sim/amd64`.
func Parse(text string) (Platform, error) {
	osName, arch, ok := strings.Cut(text, "/")
	if !ok || osName == "" || arch == "" || strings.Contains(arch, "/") {
		return Platform{}, fmt.Errorf("invalid platform %q: expected <os>/<arch>, such as linux/amd64", text)
	}
	if osName == simulatorOS {
		p := Platform{OS: "ios", Arch: arch, Simulator: true}
		if !IsKnown(p) {
			return Platform{}, fmt.Errorf("unknown platform %q: the iOS Simulator runs on arm64 and amd64", text)
		}
		return p, nil
	}
	p := Platform{OS: osName, Arch: arch}
	if p == (Platform{OS: "ios", Arch: "amd64"}) {
		return Platform{}, fmt.Errorf("unknown platform %q: there is no amd64 iOS device; use ios-sim/amd64 for the Simulator", text)
	}
	if !IsKnown(p) {
		return Platform{}, fmt.Errorf("unknown platform %q; run `go tool dist list` for supported platforms", text)
	}
	return p, nil
}

// osMatches reports whether an operating system name matches goos. Like Go's
// build constraints, `linux` also matches android, `darwin` also matches ios,
// and `solaris` also matches illumos.
func osMatches(name string, goos string) bool {
	if name == goos {
		return true
	}
	switch name {
	case "linux":
		return goos == "android"
	case "darwin":
		return goos == "ios"
	case "solaris":
		return goos == "illumos"
	}
	return false
}

// Matches reports whether the platform name matches p. Names are an
// operating system (`linux`), an operating system and architecture
// (`linux_amd64`), or `unix`.
func Matches(name string, p Platform) bool {
	if name == Unix {
		return unixOS[p.OS]
	}
	if osName, arch, ok := strings.Cut(name, "_"); ok {
		return arch == p.Arch && osMatches(osName, p.OS)
	}
	return osMatches(name, p.OS)
}

// ValidateName reports an error when name is not a platform name, or names
// no known platform.
func ValidateName(name string) error {
	indexes()
	if name == Unix {
		return nil
	}
	osName, arch, hasArch := strings.Cut(name, "_")
	if !knownOS[osName] {
		return fmt.Errorf("unknown platform %q", name)
	}
	if !hasArch {
		return nil
	}
	if !knownArch[arch] {
		return fmt.Errorf("unknown platform %q: unknown architecture %q", name, arch)
	}
	for _, p := range known {
		if Matches(name, p) {
			return nil
		}
	}
	return fmt.Errorf("unknown platform %q: %s does not run on %s", name, osName, arch)
}

// Preferred returns every known platform, starting with host and then the
// most common platforms (linux/amd64, darwin/arm64, windows/amd64). Tools use
// it to pick a representative platform for a set of equivalent ones.
func Preferred(host Platform) []Platform {
	candidates := append([]Platform{host, {OS: "linux", Arch: "amd64"}, {OS: "darwin", Arch: "arm64"}, {OS: "windows", Arch: "amd64"}}, Known()...)
	ordered := make([]Platform, 0, len(candidates))
	added := map[Platform]bool{}
	for _, candidate := range candidates {
		if candidate.IsZero() || added[candidate] {
			continue
		}
		added[candidate] = true
		ordered = append(ordered, candidate)
	}
	return ordered
}

// Overlap returns a known platform that both name lists match, if any.
func Overlap(left []string, right []string) (Platform, bool) {
	for _, p := range Known() {
		if MatchesAny(left, p) && MatchesAny(right, p) {
			return p, true
		}
	}
	return Platform{}, false
}

// MatchesAny reports whether any of the names matches p.
func MatchesAny(names []string, p Platform) bool {
	for _, name := range names {
		if Matches(name, p) {
			return true
		}
	}
	return false
}

type detectKey struct {
	goos, goarch, goenv string
}

var (
	detectMu    sync.Mutex
	detectCache = map[detectKey]Platform{}
)

// Detect returns the platform the go tool targets: `go env GOOS GOARCH`,
// which honours the environment and `go env -w`, asked of the pinned toolchain
// (ADR 0090). It falls back to the compiler's own platform when the toolchain
// cannot be fetched or run. Results are cached
// per process for the same GOOS, GOARCH, and GOENV environment.
func Detect(dir string) Platform {
	key := detectKey{goos: os.Getenv("GOOS"), goarch: os.Getenv("GOARCH"), goenv: os.Getenv("GOENV")}
	detectMu.Lock()
	defer detectMu.Unlock()
	if cached, ok := detectCache[key]; ok {
		return cached
	}
	detected := Of(runtime.GOOS, runtime.GOARCH)
	if cmd, err := toolchain.GoCommand(dir, nil, "env", "GOOS", "GOARCH"); err == nil {
		if out, err := cmd.Output(); err == nil {
			if fields := strings.Fields(string(out)); len(fields) == 2 {
				detected = Of(fields[0], fields[1])
			}
		}
	}
	detectCache[key] = detected
	return detected
}
