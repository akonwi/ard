package cli

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/akonwi/ard/compiler/checker"
	"github.com/akonwi/ard/compiler/diagnostics"
	"github.com/akonwi/ard/compiler/platform"
	"github.com/akonwi/ard/compiler/toolchain"
)

func TestParseTargetFlag(t *testing.T) {
	t.Run("run", func(t *testing.T) {
		tests := []struct {
			name    string
			args    []string
			want    runArgs
			wantErr string
		}{
			{name: "defaults to go", args: []string{"main.ard"}, want: runArgs{Input: "main.ard", ProgramArgs: []string{}}},
			{name: "native", args: []string{"--target", "native", "main.ard", "--flag"}, want: runArgs{Input: "main.ard", Target: targetNative, ProgramArgs: []string{"--flag"}}},
			{name: "unknown target", args: []string{"--target", "wasm", "main.ard"}, wantErr: `unknown target "wasm": expected go or native`},
			{name: "missing value", args: []string{"--target"}, wantErr: "--target requires go or native"},
		}
		for _, test := range tests {
			t.Run(test.name, func(t *testing.T) {
				got, err := parseRunArgs(test.args)
				if test.wantErr != "" {
					if err == nil || err.Error() != test.wantErr {
						t.Fatalf("error = %v, want %q", err, test.wantErr)
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				if got.ProgramArgs == nil {
					got.ProgramArgs = []string{}
				}
				if !reflect.DeepEqual(got, test.want) {
					t.Fatalf("got %+v, want %+v", got, test.want)
				}
			})
		}
	})
	t.Run("build", func(t *testing.T) {
		got, err := parseBuildArgs([]string{"main.ard", "--target", "native", "--out", "app"})
		if err != nil {
			t.Fatal(err)
		}
		if got.Target != targetNative || got.Output != "app" || got.Input != "main.ard" {
			t.Fatalf("got %+v", got)
		}
		if _, err := parseBuildArgs([]string{"main.ard", "--target", "wasm"}); err == nil {
			t.Fatal("want an error for an unknown target")
		}
	})
}

const keepProgram = `use go:fmt

fn keep(own xs: [Int]) Int {
  xs.size()
}

fn main() {
  let xs = [1, 2]
  fmt::Println(keep(move xs))
}
`

// The same program, using xs after giving it up.
const useAfterMoveProgram = `use go:fmt

fn keep(own xs: [Int]) Int {
  xs.size()
}

fn main() {
  let xs = [1, 2]
  fmt::Println(keep(move xs))
  fmt::Println(xs.size())
}
`

// TestTLS13ExampleTests runs the tests of examples/tls13, which hold the
// ciphers, hashes and arithmetic it carries, written in Ard, to the
// examples of the standards that define them.
func TestTLS13ExampleTests(t *testing.T) {
	if _, err := exec.LookPath("cc"); err != nil {
		t.Skip("no C compiler available")
	}
	stdout, stderr, err := runCLIForTest(t, "test", filepath.Join("..", "..", "examples", "tls13"))
	if err != nil {
		t.Fatalf("ard test: %v\nstdout:\n%s\nstderr:\n%s", err, stdout, stderr)
	}
	if !strings.Contains(stdout, " passed; 0 failed; 0 panicked") || strings.Contains(stdout, "\n0 passed") {
		t.Fatalf("stdout:\n%s", stdout)
	}
}

// fiberGlobalProgram assigns a `mut` module binding in a fiber it starts.
const fiberGlobalProgram = `use ard/async
use ard/io

mut G: [Str] = ["g {1}"]

fn main() {
  let done = Chan::new<Bool>()
  async::start(fn() {
    G = ["r {2}"]
    done.send(true)
  })
  done.recv()
  io::print(G[0])
}
`

func TestNativeProjectWithoutCollector(t *testing.T) {
	const manifest = "name = \"demo\"\nard = \">= 0.1.0\"\n"
	const withoutCollector = manifest + "\n[native]\ncollector = false\n"
	tests := []struct {
		name        string
		manifest    string
		source      string
		noCollector bool
		wantErr     string
		wantWarning string
	}{
		{name: "a collected project is not held to the rules", manifest: manifest, source: useAfterMoveProgram},
		{name: "a project without a collector that follows the rules", manifest: withoutCollector, source: keepProgram, noCollector: true},
		{name: "a project without a collector that breaks them", manifest: withoutCollector, source: useAfterMoveProgram, wantErr: "`xs` is used after it was moved"},
		{name: "a project without a collector that is warned", manifest: withoutCollector, source: fiberGlobalProgram, noCollector: true, wantWarning: "warning: `G` is a `mut` module binding, and code a fiber runs assigns it"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			writeTestFile(t, filepath.Join(root, "ard.toml"), []byte(tt.manifest))
			input := filepath.Join(root, "main.ard")
			writeTestFile(t, input, []byte(tt.source))
			var reported bytes.Buffer
			loaded, err := loadNativeProgram(&reported, input, checker.BuildOptions{})
			if tt.wantErr != "" {
				if err == nil || !diagnostics.IsAlreadyReported(err) {
					t.Fatalf("error = %v, want reported ownership errors", err)
				}
				if !strings.Contains(reported.String(), tt.wantErr) {
					t.Fatalf("reported:\n%s\nwant it to contain %q", reported.String(), tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("load: %v\n%s", err, reported.String())
			}
			if tt.wantWarning != "" {
				// Shown, and the program is still built.
				if !strings.Contains(reported.String(), tt.wantWarning) || loaded.drops == nil {
					t.Fatalf("reported:\n%s\nwant it to contain %q, and a plan", reported.String(), tt.wantWarning)
				}
				return
			}
			if loaded.noCollector != tt.noCollector || reported.Len() != 0 {
				t.Fatalf("noCollector = %v, reported %q", loaded.noCollector, reported.String())
			}
		})
	}
}

// The native target's `ard/unsafe` reads what C hands over, and also takes
// a value back out of an `Any`, as the module does everywhere else. Whether
// a value is nil is a question about Go's values, which it does not answer.
func TestNativeUnsafeModule(t *testing.T) {
	const manifest = "name = \"demo\"\nard = \">= 0.1.0\"\ntarget = \"native\"\n"
	tests := []struct {
		name    string
		source  string
		wantErr bool
	}{
		{
			name:   "a value taken back out of an Any",
			source: "use ard/io\nuse ard/unsafe\n\nfn main() {\n  let held: Any = 4\n  io::print(\"{unsafe::cast<Int>(held).or(0)}\")\n}\n",
		},
		{
			name:    "a cast that names no type",
			source:  "use ard/unsafe\n\nfn main() {\n  let held: Any = 4\n  unsafe::cast(held)\n}\n",
			wantErr: true,
		},
		{
			name:    "whether a value is nil",
			source:  "use ard/unsafe\n\nfn main() {\n  let held: Any = 4\n  unsafe::is_nil(held)\n}\n",
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			writeTestFile(t, filepath.Join(root, "ard.toml"), []byte(manifest))
			input := filepath.Join(root, "main.ard")
			writeTestFile(t, input, []byte(tt.source))
			var reported bytes.Buffer
			_, err := loadNativeProgram(&reported, input, checker.BuildOptions{})
			if (err != nil) != tt.wantErr {
				t.Fatalf("load: %v, want an error: %v\n%s", err, tt.wantErr, reported.String())
			}
		})
	}
}

const usesNativeModule = `use ard/io

fn main() {
  io::print("hello")
}
`

// A project says which target it is built for in ard.toml, and the commands
// that are not told otherwise go by that.
func TestProjectTarget(t *testing.T) {
	const manifest = "name = \"demo\"\nard = \">= 0.1.0\"\n"
	tests := []struct {
		name     string
		manifest string
		flag     string
		want     string
	}{
		{name: "a project that names no target is built for go", manifest: manifest, want: targetGo},
		{name: "a project that names go", manifest: manifest + "target = \"go\"\n", want: targetGo},
		{name: "a project that names native", manifest: manifest + "target = \"native\"\n", want: targetNative},
		{name: "the flag is used over the project's target", manifest: manifest + "target = \"native\"\n", flag: targetGo, want: targetGo},
		{name: "the flag names native for a go project", manifest: manifest, flag: targetNative, want: targetNative},
		{name: "a file in no project is built for go", want: targetGo},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			if tt.manifest != "" {
				writeTestFile(t, filepath.Join(root, "ard.toml"), []byte(tt.manifest))
			}
			input := filepath.Join(root, "main.ard")
			writeTestFile(t, input, []byte(usesNativeModule))
			if got := targetFor(tt.flag, input); got != tt.want {
				t.Fatalf("target = %q, want %q", got, tt.want)
			}
		})
	}
}

// `ard check` finds the native target's modules in a project built for it,
// and not in any other.
func TestCheckGoesByTheProjectsTarget(t *testing.T) {
	const manifest = "name = \"demo\"\nard = \">= 0.1.0\"\n"
	tests := []struct {
		name     string
		manifest string
		wantErr  bool
	}{
		{name: "a native project", manifest: manifest + "target = \"native\"\n"},
		{name: "a go project", manifest: manifest + "target = \"go\"\n", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			writeTestFile(t, filepath.Join(root, "ard.toml"), []byte(tt.manifest))
			input := filepath.Join(root, "main.ard")
			writeTestFile(t, input, []byte(usesNativeModule))
			err := check(input, checker.BuildOptions{})
			if (err != nil) != tt.wantErr {
				t.Fatalf("check: %v, want an error: %v", err, tt.wantErr)
			}
		})
	}
}

// `ard test` runs a native project's tests on the native target, with that
// target's modules, and holds a project without the collector to its rules.
func TestNativeProjectRunsItsTests(t *testing.T) {
	if _, err := exec.LookPath("cc"); err != nil {
		t.Skip("no C compiler available")
	}
	const manifest = "name = \"demo\"\nard = \">= 0.1.0\"\ntarget = \"native\"\n"
	const passing = `use ard/fs
use ard/testing

fn doubled(items: [Int]) [Int] {
  let out: &mut [Int] = &mut []
  for item in items {
    out.push(item * 2)
  }
  out.*
}

test fn doubles() Void!Str {
  testing::assert(doubled([1, 2]).at(1).or(0) == 4, "doubled")
}

test fn uses_a_native_module() Void!Str {
  testing::assert(fs::exists("surely-not-here") == false, "exists")
}
`
	const failing = `use ard/testing

test fn is_wrong() Void!Str {
  testing::assert(1 == 2, "one is not two")
}

test fn panics() Void!Str {
  let none: [Int] = []
  testing::assert(none.at(0).expect("nothing there") == 1, "not reached")
}

test fn is_right() Void!Str {
  testing::pass()
}
`
	const movesTwice = `use ard/testing

fn keep(own xs: [Int]) Int {
  xs.size()
}

test fn uses_what_it_gave_away() Void!Str {
  let xs = [1, 2]
  let kept = keep(move xs)
  testing::assert(kept == xs.size(), "sizes")
}
`
	// A module imported only for its #init function, which a test sees
	// has run (ADR 0093).
	initFiles := map[string]string{
		"state.ard": `mut ready = false

fn mark() {
  ready = true
}

fn is_ready() Bool {
  ready
}
`,
		"starter.ard": `use demo/state

#init
fn start() {
  state::mark()
}
`,
		"state_test.ard": `use ard/testing
use demo/starter as _
use demo/state

test fn init_ran() Void!Str {
  testing::assert(state::is_ready(), "#init should run before tests")
}
`,
	}
	tests := []struct {
		name     string
		manifest string
		files    map[string]string
		args     testArgs
		passed   bool
		want     []string
		wantErr  string
	}{
		{
			name:     "tests that pass",
			manifest: manifest,
			files:    map[string]string{"lists_test.ard": passing},
			passed:   true,
			want:     []string{"lists_test::doubles", "lists_test::uses_a_native_module", "2 passed; 0 failed; 0 panicked"},
		},
		{
			name:     "a failure and a panic do not stop the tests after them",
			manifest: manifest,
			files:    map[string]string{"wrong_test.ard": failing},
			want:     []string{"one is not two", "nothing there", "1 passed; 1 failed; 1 panicked"},
		},
		{
			name:     "only the tests the filter names are run",
			manifest: manifest,
			files:    map[string]string{"wrong_test.ard": failing, "lists_test.ard": passing},
			args:     testArgs{Filter: "doubles"},
			passed:   true,
			want:     []string{"1 passed; 0 failed; 0 panicked"},
		},
		{
			name:     "without the collector the tests free what they make",
			manifest: manifest + "\n[native]\ncollector = false\n",
			files:    map[string]string{"lists_test.ard": passing},
			passed:   true,
			want:     []string{"2 passed; 0 failed; 0 panicked"},
		},
		{
			name:     "without the collector a test is held to the ownership rules",
			manifest: manifest + "\n[native]\ncollector = false\n",
			files:    map[string]string{"moves_test.ard": movesTwice},
			wantErr:  "`xs` is used after it was moved",
		},
		{
			name:     "the #init functions of the modules the tests import run first",
			manifest: manifest,
			files:    initFiles,
			passed:   true,
			want:     []string{"state_test::init_ran", "1 passed; 0 failed; 0 panicked"},
		},
		{
			name:     "without the collector the #init functions run first",
			manifest: manifest + "\n[native]\ncollector = false\n",
			files:    initFiles,
			passed:   true,
			want:     []string{"1 passed; 0 failed; 0 panicked"},
		},
		{
			name:     "the race detector is the go target's",
			manifest: manifest,
			files:    map[string]string{"lists_test.ard": passing},
			args:     testArgs{Race: true},
			wantErr:  "--race requires the go target",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			writeTestFile(t, filepath.Join(root, "ard.toml"), []byte(tt.manifest))
			for name, source := range tt.files {
				writeTestFile(t, filepath.Join(root, name), []byte(source))
			}
			args := tt.args
			args.Input = root
			var out, reported bytes.Buffer
			passed, err := runNativeTests(&out, &reported, args)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error()+reported.String(), tt.wantErr) {
					t.Fatalf("error = %v, reported %q, want %q", err, reported.String(), tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("run: %v\n%s", err, reported.String())
			}
			if passed != tt.passed {
				t.Errorf("passed = %v, want %v", passed, tt.passed)
			}
			for _, want := range tt.want {
				if !strings.Contains(out.String(), want) {
					t.Errorf("output does not mention %q:\n%s", want, out.String())
				}
			}
		})
	}
}

// A native project is checked, built and tested for the platform it is built
// for, never for the one the go tool is set to: finding that out runs the Go
// toolchain, which a native build does without, and fetches it when it is
// not in the cache. Here the go tool is set to a 32-bit platform, where a
// number past 32 bits is not an Int.
func TestNativeTargetDoesNotAskTheGoToolForItsPlatform(t *testing.T) {
	if _, err := exec.LookPath("cc"); err != nil {
		t.Skip("no C compiler available")
	}
	t.Setenv("GOOS", "linux")
	t.Setenv("GOARCH", "386")
	root := t.TempDir()
	writeTestFile(t, filepath.Join(root, "ard.toml"), []byte("name = \"demo\"\nard = \">= 0.1.0\"\ntarget = \"native\"\n"))
	input := filepath.Join(root, "main.ard")
	writeTestFile(t, input, []byte("use ard/io\n\nfn main() {\n  io::print(5000000000.to_str())\n}\n"))
	writeTestFile(t, filepath.Join(root, "main_test.ard"), []byte("use ard/testing\n\ntest fn is_wide() Void!Str {\n  testing::assert(5000000000 > 4294967296, \"wide\")\n}\n"))
	// The go tool's answer is kept for the process. Asking here, where the
	// tool can be run, is what makes that answer the 32-bit one.
	if got := platform.Detect(root); got.Arch != "386" {
		t.Fatalf("the go tool is set to %v, want linux/386", got)
	}

	if err := check(input, checker.BuildOptions{}); err != nil {
		t.Errorf("check: %v", err)
	}
	if err := buildNativeBinary(input, filepath.Join(root, "demo"), checker.BuildOptions{}); err != nil {
		t.Errorf("build: %v", err)
	}
	var out, diagnosticsOut bytes.Buffer
	passed, err := runNativeTests(&out, &diagnosticsOut, testArgs{Input: root})
	if err != nil || !passed {
		t.Errorf("test: passed %v, err %v\n%s%s", passed, err, out.String(), diagnosticsOut.String())
	}
}

// fetchWatch notes a download of the Go toolchain.
type fetchWatch struct{ began []string }

func (w *fetchWatch) Begin(title string) { w.began = append(w.began, title) }
func (w *fetchWatch) End(error)          {}

// A native project is checked, built and tested without the Go toolchain.
// The commands run in a second process that has not found a toolchain, and
// is left an empty cache and no proxy to fetch one from; this process found
// its own before any test ran.
func TestNativeTargetDoesNotFetchTheGoToolchain(t *testing.T) {
	if _, err := exec.LookPath("cc"); err != nil {
		t.Skip("no C compiler available")
	}
	withoutTheGoToolchain(t, "TestNativeTargetDoesNotFetchTheGoToolchain", map[string]string{
		"main.ard":      "use ard/io\n\nfn main() {\n  io::print((1 + 1).to_str())\n}\n",
		"main_test.ard": "use ard/testing\n\ntest fn adds() Void!Str {\n  testing::assert(1 + 1 == 2, \"sum\")\n}\n",
	})
}

// A native project that calls C through `use c:` is too (ADR 0136): its
// headers are read with clang, and its Go binding checked in process.
func TestNativeCImportsDoNotFetchTheGoToolchain(t *testing.T) {
	requireNativeC(t)
	withoutTheGoToolchain(t, "TestNativeCImportsDoNotFetchTheGoToolchain", map[string]string{
		"ffi/sum/sum.h": "int add(int a, int b);\nconst char *name(void);\n",
		"ffi/sum/sum.c": "#include \"sum.h\"\nint add(int a, int b) { return a + b; }\nconst char *name(void) { return \"sum\"; }\n",
		"main.ard":      "use ard/c\nuse ard/io\nuse c:ffi/sum\n\nfn main() {\n  io::print(\"{sum::add(1, 1)} {c::string(sum::name()).or(\"\")}\")\n}\n",
		"main_test.ard": "use ard/testing\nuse c:ffi/sum\n\ntest fn adds() Void!Str {\n  testing::assert(sum::add(1, 1) == 2, \"sum\")\n}\n",
	})
}

// withoutTheGoToolchain checks, builds and tests a native project made of
// files in a process of the test named test that has no Go toolchain to
// find, and fails if it asks for one.
func withoutTheGoToolchain(t *testing.T, test string, files map[string]string) {
	const projectVar = "ARD_TEST_NATIVE_PROJECT"
	if root := os.Getenv(projectVar); root != "" {
		t.Setenv("ARD_GOROOT", "")
		t.Setenv("GOPROXY", "off")
		watch := &fetchWatch{}
		toolchain.SetProgress(watch)
		input := filepath.Join(root, "main.ard")
		if err := check(input, checker.BuildOptions{}); err != nil {
			t.Errorf("check: %v", err)
		}
		if err := buildNativeBinary(input, filepath.Join(root, "demo"), checker.BuildOptions{}); err != nil {
			t.Errorf("build: %v", err)
		}
		var out, diagnosticsOut bytes.Buffer
		passed, err := runNativeTests(&out, &diagnosticsOut, testArgs{Input: root})
		if err != nil || !passed {
			t.Errorf("test: passed %v, err %v\n%s%s", passed, err, out.String(), diagnosticsOut.String())
		}
		if len(watch.began) > 0 {
			t.Errorf("the Go toolchain was asked for: %v", watch.began)
		}
		return
	}

	root := t.TempDir()
	writeTestFile(t, filepath.Join(root, "ard.toml"), []byte("name = \"demo\"\nard = \">= 0.1.0\"\ntarget = \"native\"\n"))
	for name, content := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, path, []byte(content))
	}
	cmd := exec.Command(os.Args[0], "-test.run=^"+test+"$")
	cmd.Env = append(os.Environ(), "ARD_CACHE_DIR="+t.TempDir(), projectVar+"="+root)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}

// fiberGlobalTests is a test that assigns a `mut` module binding in a fiber
// it starts.
const fiberGlobalTests = `use ard/async
use ard/testing

mut G: [Str] = ["g {1}"]

test fn assigns_in_a_fiber() Void!Str {
  let done = Chan::new<Bool>()
  async::start(fn() {
    G = ["r {2}"]
    done.send(true)
  })
  done.recv()
  testing::assert(G.size() == 1, "one")
}
`

// Two fibers that use a `mut` module binding race whether the collector is
// on or not, so a native project built with it is warned too, by every
// command that builds it, and the program is still built. Nothing said
// about freeing memory early applies with the collector, and no other
// ownership rule does.
func TestNativeFiberWarningWithTheCollector(t *testing.T) {
	if _, err := exec.LookPath("cc"); err != nil {
		t.Skip("no C compiler available")
	}
	const warning = "warning: `G` is a `mut` module binding, and code a fiber runs assigns it"
	root := t.TempDir()
	writeTestFile(t, filepath.Join(root, "ard.toml"), []byte("name = \"demo\"\nard = \">= 0.1.0\"\ntarget = \"native\"\n"))
	input := filepath.Join(root, "main.ard")
	writeTestFile(t, input, []byte(fiberGlobalProgram))
	writeTestFile(t, filepath.Join(root, "fiber_test.ard"), []byte(fiberGlobalTests))
	commands := []struct {
		name string
		args []string
	}{
		{name: "build", args: []string{"build", input, "--out", filepath.Join(root, "demo")}},
		{name: "run", args: []string{"run", input}},
		{name: "test", args: []string{"test", root}},
		{name: "check", args: []string{"check", input}},
	}
	for _, command := range commands {
		t.Run(command.name, func(t *testing.T) {
			stdout, stderr, err := runCLIForTest(t, command.args...)
			if err != nil {
				t.Fatalf("ard %s: %v\nstdout:\n%s\nstderr:\n%s", command.name, err, stdout, stderr)
			}
			if !strings.Contains(stderr, warning) || !strings.Contains(stderr, "sync::Mutex") {
				t.Fatalf("stderr:\n%s\nwant the warning, with its help", stderr)
			}
			if strings.Contains(stderr, "error") || strings.Contains(stderr, "free") {
				t.Fatalf("stderr:\n%s\nwant only the warning", stderr)
			}
		})
	}
	// The program is built as it was before the warning was given.
	var reported bytes.Buffer
	loaded, err := loadNativeProgram(&reported, input, checker.BuildOptions{})
	if err != nil {
		t.Fatalf("load: %v\n%s", err, reported.String())
	}
	if loaded.noCollector || loaded.drops != nil {
		t.Fatalf("noCollector = %v, drops = %v: want a collected program", loaded.noCollector, loaded.drops)
	}
}

// A native project built with the collector is not held to the other
// ownership rules: a program that would break them without it gets no
// diagnostic at all.
func TestNativeCollectedProjectGetsNoOtherOwnershipDiagnostic(t *testing.T) {
	const program = `use ard/io

struct Bag {
  items: [Int],
}

fn items(bag: Bag) &[Int] {
  &bag.items
}

fn main() {
  io::print("{items(Bag{items: [1]}).size()}")
}
`
	const manifest = "name = \"demo\"\nard = \">= 0.1.0\"\ntarget = \"native\"\n"
	for _, collector := range []bool{true, false} {
		root := t.TempDir()
		toml := manifest
		if !collector {
			toml += "\n[native]\ncollector = false\n"
		}
		writeTestFile(t, filepath.Join(root, "ard.toml"), []byte(toml))
		input := filepath.Join(root, "main.ard")
		writeTestFile(t, input, []byte(program))
		var reported bytes.Buffer
		_, err := loadNativeProgram(&reported, input, checker.BuildOptions{})
		if collector && (err != nil || reported.Len() != 0) {
			t.Fatalf("with the collector: err = %v, reported:\n%s", err, reported.String())
		}
		if !collector && (err == nil || !strings.Contains(reported.String(), "the function returns a borrow of its parameter `bag`")) {
			t.Fatalf("without the collector: err = %v, reported:\n%s", err, reported.String())
		}
	}
}

// `ard check` holds a native program to the ownership rules `ard build`
// does, and reports what it finds the same way: every rule without the
// collector, which fails on an error, and with it only the warning about a
// `mut` module binding code a fiber runs uses. A check never passes what a
// build refuses. A project for the go target is not held to them.
func TestCheckGivesTheOwnershipDiagnosticsBuildDoes(t *testing.T) {
	if _, err := exec.LookPath("cc"); err != nil {
		t.Skip("no C compiler available")
	}
	const native = "name = \"demo\"\nard = \">= 0.1.0\"\ntarget = \"native\"\n"
	const withoutCollector = native + "\n[native]\ncollector = false\n"
	tests := []struct {
		name     string
		manifest string
		source   string
		wantErr  bool
		want     string
	}{
		{name: "an ownership error without the collector", manifest: withoutCollector, source: useAfterMoveProgram, wantErr: true, want: "`xs` is used after it was moved"},
		{name: "only the warning without the collector", manifest: withoutCollector, source: fiberGlobalProgram, want: "warning: `G` is a `mut` module binding, and code a fiber runs assigns it"},
		{name: "the warning with the collector", manifest: native, source: fiberGlobalProgram, want: "warning: `G` is a `mut` module binding, and code a fiber runs assigns it"},
		{name: "no other rule with the collector", manifest: native, source: useAfterMoveProgram},
		{name: "no rule on the go target", manifest: "name = \"demo\"\nard = \">= 0.1.0\"\n", source: useAfterMoveProgram},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			writeTestFile(t, filepath.Join(root, "ard.toml"), []byte(tt.manifest))
			input := filepath.Join(root, "main.ard")
			writeTestFile(t, input, []byte(tt.source))
			stdout, checked, err := runCLIForTest(t, "check", input)
			if (err != nil) != tt.wantErr {
				t.Fatalf("ard check: %v, want an error: %v\nstdout:\n%s\nstderr:\n%s", err, tt.wantErr, stdout, checked)
			}
			if !strings.Contains(checked, tt.want) || (tt.want == "" && checked != "") {
				t.Fatalf("ard check stderr:\n%s\nwant %q", checked, tt.want)
			}
			_, built, buildErr := runCLIForTest(t, "build", input, "--out", filepath.Join(root, "demo"))
			if (buildErr != nil) != tt.wantErr {
				t.Fatalf("ard build: %v, want an error: %v\n%s", buildErr, tt.wantErr, built)
			}
			if checked != built {
				t.Fatalf("ard check reported:\n%s\nard build reported:\n%s", checked, built)
			}
		})
	}
}
