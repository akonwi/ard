package analysis

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func requireCCompiler(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("cc"); err != nil {
		t.Skip("no C compiler")
	}
	t.Setenv("ARD_CACHE_DIR", filepath.Join(t.TempDir(), "cache"))
}

// touch writes content to path with a later modification time, so a change
// within the file system's time resolution is still seen.
func touch(t *testing.T, path string, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	later := time.Now().Add(time.Minute)
	if err := os.Chtimes(path, later, later); err != nil {
		t.Fatal(err)
	}
}

func TestCHeaderChangeInvalidatesAnalysis(t *testing.T) {
	requireCCompiler(t)
	root := writeProject(t, map[string]string{
		"ard.toml":    "name = \"proj\"\nard = \">= 0.1.0\"\n",
		"ffi/ev/ev.h": "int answer(void);\n",
		"main.ard":    "use c:ffi/ev\n\nfn main() {\n  ev::answer()\n}\n",
	})
	engine := NewEngine(root)
	ws := NewWorkspace(engine)
	path := filepath.Join(root, "main.ard")
	fa, err := ws.Snapshot().Analyze(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(fa.Diagnostics) != 0 {
		t.Fatalf("unexpected diagnostics: %v", fa.Diagnostics)
	}
	touch(t, filepath.Join(root, "ffi/ev/ev.h"), "int reply(void);\n")
	fa, err = ws.Snapshot().Analyze(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(fa.Diagnostics) == 0 {
		t.Fatal("a C function the header no longer declares still resolves")
	}
}

func TestRemovedExportInvalidatesAnalysis(t *testing.T) {
	requireCCompiler(t)
	root := writeProject(t, map[string]string{
		"ard.toml":    "name = \"proj\"\nard = \">= 0.1.0\"\n",
		"ffi/ev/ev.h": "#include <stdint.h>\nvoid fire(int32_t code);\n",
		"ffi/ev/ev.c": "#include \"ev.h\"\n#include \"ard_export.h\"\nvoid fire(int32_t code) { on_code(code); }\n",
		"main.ard":    "use c:ffi/ev\n\n#export\nfn on_code(code: Int32) {}\n\nfn main() {\n  ev::fire(1)\n}\n",
	})
	engine := NewEngine(root)
	ws := NewWorkspace(engine)
	path := filepath.Join(root, "main.ard")
	fa, err := ws.Snapshot().Analyze(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(fa.Diagnostics) != 0 {
		t.Fatalf("unexpected diagnostics: %v", fa.Diagnostics)
	}
	ws.SetOverlay(path, "use c:ffi/ev\n\nfn main() {\n  ev::fire(1)\n}\n")
	fa, err = ws.Snapshot().Analyze(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(fa.Diagnostics) == 0 {
		t.Fatal("C that calls a removed export still compiles")
	}
}
