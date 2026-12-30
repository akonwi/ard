package native

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/akonwi/ard/compiler/air"
	"github.com/akonwi/ard/compiler/frontend"
	"github.com/akonwi/ard/compiler/ownership"
)

// buildProjectForTest writes files as a project named capp and builds its
// main.ard, as `ard build` would: without the collector when the manifest
// turns it off, freeing values as the ownership check's plan says.
func buildProjectForTest(t *testing.T, manifest string, files map[string]string) string {
	t.Helper()
	if _, err := exec.LookPath("cc"); err != nil {
		t.Skip("no C compiler available")
	}
	dir := t.TempDir()
	files["ard.toml"] = "name = \"capp\"\nard = \">= 0.1.0\"\ntarget = \"native\"\n" + manifest
	for name, content := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var diagnostics bytes.Buffer
	loaded, err := frontend.LoadModuleWithOptions(filepath.Join(dir, "main.ard"), frontend.LoadOptions{
		GoResolver:       NewHostResolver(),
		TargetModules:    Modules(),
		DiagnosticWriter: &diagnostics,
	})
	if err != nil {
		t.Fatalf("frontend: %v\n%s", err, diagnostics.String())
	}
	program, err := air.Lower(loaded.Module)
	if err != nil {
		t.Fatal(err)
	}
	options := BuildOptions{Output: filepath.Join(dir, "program")}
	if loaded.ProjectInfo != nil && loaded.ProjectInfo.NoCollector {
		found, plan := ownership.CheckWithPlan(program, ownership.Options{Root: dir, Include: FollowsOwnership})
		if len(found) != 0 {
			t.Fatalf("ownership: %s at line %d", found[0].Message, found[0].Pos.Line)
		}
		drops := &DropPlan{Functions: map[*air.Function]*FunctionDrops{}}
		for fn, facts := range plan.Functions {
			drops.Functions[fn] = &FunctionDrops{Owners: facts.Owners, Moves: facts.Moves, Copies: facts.Copies, CaptureCopies: facts.CaptureCopies, Temporaries: facts.Temporaries, Matched: facts.Matched, Owning: facts.Owning, Unwrapped: facts.Unwrapped, Lent: facts.Lent, Emptied: facts.Emptied, Held: facts.Held, Copied: facts.Copied, Boxes: facts.Boxes, Scoped: facts.Scoped}
		}
		options.NoCollector = true
		options.Drops = drops
	}
	if err := Build(program, options); err != nil {
		t.Fatalf("build: %v", err)
	}
	return options.Output
}

// runProjectForTest builds a project as buildProjectForTest does and runs
// it, returning what it wrote to stdout and stderr.
func runProjectForTest(t *testing.T, manifest string, files map[string]string, env ...string) (string, string, error) {
	t.Helper()
	cmd := exec.Command(buildProjectForTest(t, manifest, files))
	cmd.Env = virtualTime(env...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	return stdout.String(), stderr.String(), err
}

// The #init functions of a module run before main in the order they are
// declared, after every binding the module holds is set, whichever of
// them is written first (ADR 0093).
func TestInitFunctionsRunBeforeMainInOrder(t *testing.T) {
	t.Parallel()
	expectOutput(t, `use ard/io

let greeting = announced("greeting")

mut count = 0

#init
fn first() {
  io::print("first {greeting} {count}")
  count =+ 1
}

#init
fn second() {
  io::print("second {count}")
  count =+ 1
}

let last = announced("last")

fn announced(name: Str) Str {
  io::print("set {name}")
  name
}

fn main() {
  io::print("main {count} {last}")
}
`, "set greeting\nset last\nfirst greeting 0\nsecond 1\nmain 2 last\n")
}

// A module's #init functions run after those of the modules it imports,
// and before the bindings of the modules that import it are set, as Go
// initializes one package at a time (ADR 0093). A module imported only for
// its #init functions is part of the program; modules that do not import
// one another are taken in the order of their paths, as Go takes its
// packages.
func TestInitFunctionsRunModuleByModule(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		files map[string]string
		want  string
	}{
		{
			name: "the go target's own program",
			files: map[string]string{
				"setup.ard": `use ard/io

#init
fn register() {
  io::print("setup")
}

fn ready() Bool {
  true
}
`,
				"unused.ard": `use ard/io

#init
fn announce() {
  io::print("unused")
}
`,
				"register.ard": `use ard/io

#init
fn register() {
  io::print("register")
}
`,
				"main.ard": `use ard/io
use capp/register as _
use capp/setup
use capp/unused as _

let greeting = "main global"

#init
fn first() {
  io::print("first {greeting}")
}

#init
fn second() {
  io::print("second")
}

fn main() {
  io::print("main {setup::ready()}")
}
`,
			},
			want: "register\nsetup\nunused\nfirst main global\nsecond\nmain true\n",
		},
		{
			name: "only the imports order modules whose paths sort the other way",
			files: map[string]string{
				"first.ard": `use ard/io
use capp/middle

#init
fn announce() {
  io::print("first {middle::value()}")
}
`,
				"middle.ard": `use capp/second as _

fn value() Int {
  1
}
`,
				"second.ard": `use ard/io

#init
fn announce() {
  io::print("second")
}
`,
				"main.ard": `use ard/io
use capp/first as _

fn main() {
  io::print("main")
}
`,
			},
			want: "second\nfirst 1\nmain\n",
		},
		{
			name: "a module's bindings are set after the #init functions of its imports",
			files: map[string]string{
				"state.ard": `use ard/io

mut level = start()

fn start() Int {
  io::print("state binding")
  1
}

#init
fn raise() {
  level =+ 10
  io::print("state init {level}")
}

fn current() Int {
  level
}
`,
				"main.ard": `use ard/io
use capp/state

let seen = state::current()

#init
fn report() {
  io::print("main init {seen}")
}

fn main() {
  io::print("main {seen} {state::current()}")
}
`,
			},
			want: "state binding\nstate init 11\nmain init 11\nmain 11 11\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			stdout, stderr, err := runProjectForTest(t, "", tt.files)
			if err != nil {
				t.Fatalf("run: %v\nstderr:\n%s", err, stderr)
			}
			if stdout != tt.want {
				t.Fatalf("stdout =\n%s\nwant\n%s", stdout, tt.want)
			}
		})
	}
}

// An #init function that panics stops the program before main, as any
// panic does.
func TestInitFunctionThatPanicsStopsBeforeMain(t *testing.T) {
	t.Parallel()
	stdout, stderr, err := runNativeProcess(t, `use ard/io

#init
fn setup() {
  io::print("setup")
  panic("setup failed")
}

#init
fn after() {
  io::print("not reached")
}

fn main() {
  io::print("main")
}
`)
	exit, ok := err.(*exec.ExitError)
	if !ok || exit.ExitCode() != 2 {
		t.Fatalf("want exit status 2, got %v\nstderr:\n%s", err, stderr)
	}
	if stdout != "setup\n" {
		t.Fatalf("stdout = %q, want %q", stdout, "setup\n")
	}
	if want := "panic: setup failed\n"; stderr != want {
		t.Fatalf("stderr = %q, want %q", stderr, want)
	}
}

// Without the collector an #init function frees what it makes, and what
// it leaves in a module's binding lives as long as the program.
func TestInitFunctionsWithoutCollector(t *testing.T) {
	t.Parallel()
	files := map[string]string{
		"names.ard": `use ard/io

mut known: [Str] = []

#init
fn register() {
  for i in 0..1000 {
    let name = "name {i}"
    if i % 500 == 0 {
      known.push(name)
    }
  }
  io::print("registered {known.size()}")
}

fn count() Int {
  known.size()
}
`,
		"main.ard": `use ard/io
use capp/names

#init
fn greet() {
  let parts = ["init", "sees", "{names::count()}"]
  io::print("{parts.at(0).or("")} {parts.at(1).or("")} {parts.at(2).or("")}")
}

fn main() {
  io::print("main {names::count()}")
}
`,
	}
	stdout, stderr, err := runProjectForTest(t, "\n[native]\ncollector = false\n", files, "ARD_GC_TRACE=1")
	if err != nil {
		t.Fatalf("run: %v\nstderr:\n%s", err, stderr)
	}
	if want := "registered 3\ninit sees 3\nmain 3\n"; stdout != want {
		t.Fatalf("stdout = %q, want %q", stdout, want)
	}
	var collections, live int
	if _, err := fmt.Sscanf(stderr, "ard: %d collections, %d objects live", &collections, &live); err != nil {
		t.Fatalf("stderr = %q: %v", stderr, err)
	}
	if collections != 0 || live > 8 {
		t.Fatalf("%d collections and %d objects live at exit, want 0 and at most 8", collections, live)
	}
}
