package frontend

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/akonwi/ard/compiler/diagnostics"
)

func TestLoadModuleDiagnosticOutput(t *testing.T) {
	for _, stage := range []struct {
		name         string
		source       string
		wantError    string
		wantOutput   string
		writeErrorOp string
	}{
		{"parse", "fn main(\n", "parse errors", "error: Parse error", "render parse diagnostics"},
		{"checker", `let value: Int = "wrong"` + "\n", "type errors", "error:", "render diagnostics"},
	} {
		t.Run(stage.name, func(t *testing.T) {
			path := writeProject(t, map[string]string{"main.ard": stage.source})
			for _, mode := range []struct {
				name     string
				legacy   bool
				redirect bool
				color    diagnostics.ColorMode
			}{
				{name: "default stderr", legacy: true},
				{name: "stderr ANSI", color: diagnostics.ColorAlways},
				{name: "redirect auto", redirect: true},
				{name: "redirect plain", redirect: true, color: diagnostics.ColorNever},
				{name: "redirect ANSI", redirect: true, color: diagnostics.ColorAlways},
			} {
				t.Run(mode.name, func(t *testing.T) {
					var buf bytes.Buffer
					stderr := captureLoadStderr(t, func() {
						var loaded *LoadResult
						var err error
						if mode.legacy {
							loaded, err = LoadModule(path)
						} else {
							options := LoadOptions{DiagnosticRenderOptions: diagnostics.RenderOptions{Color: mode.color}}
							if mode.redirect {
								options.DiagnosticWriter = &buf
							}
							loaded, err = LoadModuleWithOptions(path, options)
						}
						if loaded != nil || !diagnostics.IsAlreadyReported(err) || err.Error() != stage.wantError {
							t.Fatalf("load = (%v, %v), want nil module and already-reported %q", loaded, err, stage.wantError)
						}
					})
					output := stderr
					if mode.redirect {
						if stderr != "" {
							t.Fatalf("redirected diagnostics leaked to stderr: %q", stderr)
						}
						output = buf.String()
					}
					if !strings.Contains(output, stage.wantOutput) || !strings.Contains(output, "main.ard:") {
						t.Fatalf("diagnostic output = %q, want %q with a source location", output, stage.wantOutput)
					}
					if got, want := strings.Contains(output, "\x1b["), mode.color == diagnostics.ColorAlways; got != want {
						t.Fatalf("diagnostic output = %q, want ANSI escapes: %v", output, want)
					}
				})
			}
			t.Run("write failure", func(t *testing.T) {
				writeErr := errors.New("diagnostic write failed")
				loaded, err := LoadModuleWithOptions(path, LoadOptions{DiagnosticWriter: failingDiagnosticWriter{writeErr}})
				if loaded != nil || !errors.Is(err, writeErr) || diagnostics.IsAlreadyReported(err) || !strings.HasPrefix(err.Error(), stage.writeErrorOp+": ") {
					t.Fatalf("load = (%v, %v), want wrapped, unreported failure from %q", loaded, err, stage.writeErrorOp)
				}
			})
		})
	}
}

func TestLoadModuleDependencyWarningOptions(t *testing.T) {
	dep := writeProject(t, map[string]string{
		"dep.ard": "let value: Void? = Maybe::new()\n",
	})
	depDir := filepath.Dir(dep)
	if err := os.WriteFile(filepath.Join(depDir, "ard.toml"), []byte("name = \"dep\"\nard = \">= 0.1.0\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	path := writeProject(t, map[string]string{"main.ard": "use dep\n"})
	config := "name = \"app\"\nard = \">= 0.1.0\"\n[dependencies]\ndep = { path = " + strconv.Quote(filepath.ToSlash(depDir)) + " }\n"
	if err := os.WriteFile(filepath.Join(filepath.Dir(path), "ard.toml"), []byte(config), 0o644); err != nil {
		t.Fatal(err)
	}

	for _, show := range []bool{false, true} {
		var buf bytes.Buffer
		loaded, err := LoadModuleWithOptions(path, LoadOptions{
			DiagnosticWriter:        &buf,
			DiagnosticRenderOptions: diagnostics.RenderOptions{ShowDependencyWarnings: show},
		})
		if err != nil || loaded == nil || loaded.Module == nil {
			t.Fatalf("load = (%v, %v), want module with nonfatal warning", loaded, err)
		}
		out := buf.String()
		if strings.Contains(out, "warning: Redundant nullable Void") != show || strings.Contains(out, "warning from dependencies not shown: dep (1)") == show {
			t.Fatalf("ShowDependencyWarnings = %v: unexpected output %q", show, out)
		}
	}
}

type failingDiagnosticWriter struct{ err error }

func (w failingDiagnosticWriter) Write([]byte) (int, error) { return 0, w.err }

func captureLoadStderr(t *testing.T, run func()) string {
	t.Helper()
	file, err := os.Create(filepath.Join(t.TempDir(), "stderr"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	original := os.Stderr
	os.Stderr = file
	defer func() { os.Stderr = original }()
	run()
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	output, err := io.ReadAll(file)
	if err != nil {
		t.Fatal(err)
	}
	return string(output)
}
