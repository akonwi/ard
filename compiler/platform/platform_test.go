package platform

import (
	"os/exec"
	"strings"
	"testing"
)

func TestNameMatches(t *testing.T) {
	tests := []struct {
		name     string
		platform Platform
		want     bool
	}{
		{"linux", Platform{OS: "linux", Arch: "amd64"}, true},
		{"linux", Platform{OS: "windows", Arch: "amd64"}, false},
		{"linux", Platform{OS: "android", Arch: "arm64"}, true},
		{"darwin", Platform{OS: "ios", Arch: "arm64"}, true},
		{"solaris", Platform{OS: "illumos", Arch: "amd64"}, true},
		{"android", Platform{OS: "linux", Arch: "arm64"}, false},
		{"unix", Platform{OS: "darwin", Arch: "arm64"}, true},
		{"unix", Platform{OS: "illumos", Arch: "amd64"}, true},
		{"unix", Platform{OS: "windows", Arch: "amd64"}, false},
		{"unix", Platform{OS: "js", Arch: "wasm"}, false},
		{"unix", Platform{OS: "wasip1", Arch: "wasm"}, false},
		{"unix", Platform{OS: "plan9", Arch: "amd64"}, false},
		{"linux_amd64", Platform{OS: "linux", Arch: "amd64"}, true},
		{"linux_amd64", Platform{OS: "linux", Arch: "arm64"}, false},
		{"linux_arm64", Platform{OS: "android", Arch: "arm64"}, true},
		{"windows_arm64", Platform{OS: "windows", Arch: "arm64"}, true},
	}
	for _, tt := range tests {
		if got := Matches(tt.name, tt.platform); got != tt.want {
			t.Errorf("Matches(%q, %s) = %v, want %v", tt.name, tt.platform, got, tt.want)
		}
	}
}

func TestValidName(t *testing.T) {
	for _, name := range []string{"linux", "darwin", "windows", "wasip1", "js", "unix", "linux_amd64", "linux_386", "darwin_arm64", "linux_arm64", "android_arm64"} {
		if err := ValidateName(name); err != nil {
			t.Errorf("ValidateName(%q) = %v, want nil", name, err)
		}
	}
	for _, name := range []string{"linx", "Linux", "amd64", "unix_amd64", "linux_wasm", "windows_riscv64", "linux_", "_amd64", "default", "linux_amd64_v3"} {
		if err := ValidateName(name); err == nil {
			t.Errorf("ValidateName(%q) = nil, want error", name)
		}
	}
}

func TestParse(t *testing.T) {
	got, err := Parse("windows/amd64")
	if err != nil || got != (Platform{OS: "windows", Arch: "amd64"}) {
		t.Fatalf("Parse(windows/amd64) = %v, %v", got, err)
	}
	for _, input := range []string{"", "windows", "windows/", "/amd64", "windows/amd64/x", "linux/wasm", "linx/amd64", "ios-sim/riscv64", "linux-sim/amd64", "darwin-sim/arm64"} {
		if _, err := Parse(input); err == nil {
			t.Errorf("Parse(%q) = nil error", input)
		}
	}
}

func TestParseIOSSimulator(t *testing.T) {
	for _, arch := range []string{"arm64", "amd64"} {
		text := "ios-sim/" + arch
		got, err := Parse(text)
		want := Platform{OS: "ios", Arch: arch, Simulator: true}
		if err != nil || got != want {
			t.Fatalf("Parse(%s) = %#v, %v; want %#v", text, got, err, want)
		}
		if got.String() != text {
			t.Errorf("String() = %q, want %q", got.String(), text)
		}
	}
	device, err := Parse("ios/arm64")
	if err != nil || device != (Platform{OS: "ios", Arch: "arm64"}) {
		t.Fatalf("Parse(ios/arm64) = %#v, %v; want the device", device, err)
	}
}

func TestParseRejectsIOSAMD64(t *testing.T) {
	// There is no amd64 iPhone: Go uses ios/amd64 only for the Simulator on
	// Intel Macs, so --platform asks for the Simulator's name.
	_, err := Parse("ios/amd64")
	if err == nil || !strings.Contains(err.Error(), "ios-sim/amd64") {
		t.Fatalf("Parse(ios/amd64) error = %v, want a hint naming ios-sim/amd64", err)
	}
}

func TestIOSSimulatorBuildsAsIOS(t *testing.T) {
	sim := Platform{OS: "ios", Arch: "arm64", Simulator: true}
	joined := strings.Join(sim.Env([]string{"GOOS=darwin"}), " ")
	if !strings.Contains(joined, "GOOS=ios") || !strings.Contains(joined, "GOARCH=arm64") || strings.Contains(joined, "GOOS=darwin") {
		t.Fatalf("Env = %s", joined)
	}
	for _, name := range []string{"ios", "darwin", "unix", "ios_arm64", "darwin_arm64"} {
		if !Matches(name, sim) {
			t.Errorf("Matches(%q, %s) = false, want true", name, sim)
		}
	}
	if Matches("ios_amd64", sim) || Matches("linux", sim) {
		t.Errorf("the Simulator matched another platform's name")
	}
	if sim.IntBits() != 64 {
		t.Errorf("IntBits() = %d, want 64", sim.IntBits())
	}
}

func TestKnownIsSortedAndUnique(t *testing.T) {
	known := Known()
	if len(known) < 40 {
		t.Fatalf("expected the Go port list, got %d platforms", len(known))
	}
	seen := map[Platform]bool{}
	for index, p := range known {
		if seen[p] {
			t.Fatalf("duplicate platform %s", p)
		}
		seen[p] = true
		if index > 0 && known[index-1].String() >= p.String() {
			t.Fatalf("platforms not sorted at %s", p)
		}
	}
	for _, p := range []Platform{{OS: "linux", Arch: "amd64"}, {OS: "darwin", Arch: "arm64"}, {OS: "windows", Arch: "amd64"}} {
		if !IsKnown(p) {
			t.Errorf("%s should be known", p)
		}
	}
}

func TestEnvSetsTarget(t *testing.T) {
	env := Platform{OS: "windows", Arch: "arm64"}.Env([]string{"PATH=/bin", "GOOS=linux", "GOARCH=amd64"})
	joined := strings.Join(env, " ")
	if strings.Contains(joined, "GOOS=linux") || strings.Contains(joined, "GOARCH=amd64") {
		t.Fatalf("Env kept the old target: %v", env)
	}
	if !strings.Contains(joined, "GOOS=windows") || !strings.Contains(joined, "GOARCH=arm64") || !strings.Contains(joined, "PATH=/bin") {
		t.Fatalf("Env = %v", env)
	}
}

func TestDetectReportsAKnownPlatform(t *testing.T) {
	t.Setenv("GOOS", "windows")
	t.Setenv("GOARCH", "arm64")
	if got := Detect(""); got != (Platform{OS: "windows", Arch: "arm64"}) {
		t.Fatalf("Detect with GOOS/GOARCH set = %s", got)
	}
}

func TestPreferredStartsWithHostThenCommonPlatforms(t *testing.T) {
	host := Platform{OS: "freebsd", Arch: "arm64"}
	preferred := Preferred(host)
	want := []Platform{host, {OS: "linux", Arch: "amd64"}, {OS: "darwin", Arch: "arm64"}, {OS: "windows", Arch: "amd64"}}
	for index, p := range want {
		if preferred[index] != p {
			t.Fatalf("Preferred[%d] = %s, want %s", index, preferred[index], p)
		}
	}
	if len(preferred) != len(Known()) {
		t.Fatalf("Preferred lists %d platforms, want each known platform once (%d)", len(preferred), len(Known()))
	}
}

func TestIntBits(t *testing.T) {
	tests := map[Platform]int{
		{OS: "linux", Arch: "amd64"}:   64,
		{OS: "linux", Arch: "386"}:     32,
		{OS: "linux", Arch: "arm"}:     32,
		{OS: "linux", Arch: "mipsle"}:  32,
		{OS: "js", Arch: "wasm"}:       64,
		{OS: "darwin", Arch: "arm64"}:  64,
		{OS: "linux", Arch: "unknown"}: 0,
	}
	for p, want := range tests {
		if got := p.IntBits(); got != want {
			t.Errorf("%s IntBits = %d, want %d", p, got, want)
		}
	}
}

func TestKnownMatchesTheGoToolchain(t *testing.T) {
	out, err := exec.Command("go", "tool", "dist", "list").Output()
	if err != nil {
		t.Skipf("go tool dist list: %v", err)
	}
	var want []string
	for _, line := range strings.Fields(string(out)) {
		want = append(want, line)
	}
	// Compared as GOOS/GOARCH: Ard names Go's ios/amd64 ios-sim/amd64.
	var got []string
	for _, p := range Known() {
		got = append(got, p.OS+"/"+p.Arch)
	}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("Known() = %v\ngo tool dist list = %v", got, want)
	}
}

func TestEveryKnownPlatformNameParsesBack(t *testing.T) {
	for _, p := range Known() {
		parsed, err := Parse(p.String())
		if err != nil || parsed != p {
			t.Errorf("Parse(%q) = %+v, %v; want %+v", p.String(), parsed, err, p)
		}
	}
	if got := (Platform{OS: "ios", Arch: "amd64"}).String(); got != "ios-sim/amd64" {
		t.Errorf("ios/amd64 without the Simulator mark is named %q", got)
	}
	if got := Of("ios", "amd64"); !got.Simulator {
		t.Errorf("Of(ios, amd64) = %+v, want the Simulator", got)
	}
}
