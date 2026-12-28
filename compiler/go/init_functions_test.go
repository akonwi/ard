package gotarget

import (
	"runtime"
	"testing"
)

func TestInitFunctionsRunBeforeMainInOrder(t *testing.T) {
	mainPath := writeCProject(t, "", map[string]string{
		"setup.ard": `use go:fmt

#init
fn register() {
  fmt::Println("setup")
}

fn ready() Bool { true }
`,
		"unused.ard": `use go:fmt

#init
fn announce() {
  fmt::Println("unused")
}
`,
		"register.ard": `use go:fmt

#init
fn register() {
  fmt::Println("register")
}
`,
		"main.ard": `use go:fmt
use capp/register as _
use capp/setup
use capp/unused as _

let greeting = "main global"

#init
fn first() {
  fmt::Println("first", greeting)
}

#init
fn second() {
  fmt::Println("second")
}

fn main() {
  fmt::Println("main", setup::ready())
}
`,
	})
	got := runCProject(t, mainPath)
	want := "register\nsetup\nunused\nfirst main global\nsecond\nmain true\n"
	if got != want {
		t.Fatalf("output =\n%s\nwant\n%s", got, want)
	}
}

func TestInitFunctionKeepsMainOnTheMainThread(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("pthread_main_np is Apple's")
	}
	requireHostCCompiler(t)
	mainPath := writeCProject(t, "\n[c.pthread]\nheaders = [\"pthread.h\"]\n", map[string]string{
		"main.ard": `use c:pthread
use go:fmt
use go:runtime

#init
fn lock_main_thread() {
  runtime::LockOSThread()
}

fn main() {
  for i in 0..1000 {
    runtime::Gosched()
  }
  fmt::Println(pthread::pthread_main_np())
}
`,
	})
	if got, want := runCProject(t, mainPath), "1\n"; got != want {
		t.Fatalf("output = %q, want %q", got, want)
	}
}

func TestInitFunctionsRunAfterThoseOfTheModulesTheyImport(t *testing.T) {
	mainPath := writeCProject(t, "", map[string]string{
		// first sorts before second, so only the import edges order them.
		"first.ard": `use go:fmt
use capp/middle

#init
fn announce() {
  fmt::Println("first", middle::value())
}
`,
		"middle.ard": `use capp/second as _

fn value() Int { 1 }
`,
		"second.ard": `use go:fmt

#init
fn announce() {
  fmt::Println("second")
}

fn main() {
  fmt::Println("not the entry")
}
`,
		"main.ard": `use go:fmt
use capp/first as _

fn main() {
  fmt::Println("main")
}
`,
	})
	if got, want := runCProject(t, mainPath), "second\nfirst 1\nmain\n"; got != want {
		t.Fatalf("output =\n%s\nwant\n%s", got, want)
	}
}

func TestInitFunctionCallsBackThroughC(t *testing.T) {
	requireHostCCompiler(t)
	mainPath := writeCProject(t, "", map[string]string{
		"ffi/events/events.h": "#include <stdint.h>\nvoid fire(int32_t code);\n",
		"ffi/events/events.c": "#include \"events.h\"\n#include \"ard_export.h\"\nvoid fire(int32_t code) { on_code(code); }\n",
		"main.ard": `use c:ffi/events
use go:fmt

#init
fn start() {
  events::fire(1)
}

#export
fn on_code(code: Int32) {
  fmt::Println("code", code)
}

fn main() {
  events::fire(2)
}
`,
	})
	if got, want := runCProject(t, mainPath), "code 1\ncode 2\n"; got != want {
		t.Fatalf("output = %q, want %q", got, want)
	}
}

func TestPlatformKeepsEachImportForInitFunctions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the program selects unix")
	}
	mainPath := writeCProject(t, "", map[string]string{
		"a.ard": "use go:fmt\n\n#init\nfn announce() {\n  fmt::Println(\"a\")\n}\n",
		"b.ard": "use go:fmt\n\n#init\nfn announce() {\n  fmt::Println(\"b\")\n}\n",
		"main.ard": `#platform(unix)
use capp/a as _
use capp/b as _

fn main() {}
`,
	})
	if got, want := runCProject(t, mainPath), "a\nb\n"; got != want {
		t.Fatalf("output = %q, want %q", got, want)
	}
}
