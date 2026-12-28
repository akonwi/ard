package cli

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/akonwi/ard/compiler/checker"
)

// embeddedProject writes the project under native/testdata/embed and the
// files it embeds, and returns its root. main.out there is what the same
// program prints on the Go target, with `go:fmt` in place of `ard/io`.
func embeddedProject(t *testing.T, manifest string) string {
	t.Helper()
	source, err := os.ReadFile(filepath.Join("..", "native", "testdata", "embed", "main.ard"))
	if err != nil {
		t.Fatal(err)
	}
	every := make([]byte, 0, 768)
	for range 3 {
		for b := range 256 {
			every = append(every, byte(b))
		}
	}
	files := map[string][]byte{
		"ard.toml":                 []byte("name = \"emb\"\nard = \">= 0.1.0\"\ntarget = \"native\"\n" + manifest),
		"main.ard":                 source,
		"LICENSE":                  []byte("MIT\n"),
		"public/index.html":        []byte("<h1>hi</h1>\n"),
		"public/css/site.css":      []byte("body {}\n"),
		"public/css/a.css":         []byte("a {}"),
		"public/.well-known/x.txt": []byte("secret"),
		"public/a.txt":             []byte("h\u00e9llo"),
		"public/empty.txt":         nil,
		"templates/page.html":      []byte("page: {{t}}\n"),
		"templates/part.html":      []byte("part"),
		// Not text, and every byte there is, three times over.
		"assets/logo.bin": []byte("\xff\xfe\x00bin"),
		"assets/all.bin":  every,
		// What a C string has to escape.
		"assets/tricky.txt": []byte(strings.Repeat("quote \" back\\slash ??/ trigraph \t tab 007 \x07 end\n", 4)),
	}
	root := t.TempDir()
	for name, data := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, path, data)
	}
	return root
}

// A native program holds the files it embeds, and reads them as a program
// built for Go does: the same text, bytes, listings and failures.
func TestNativeProgramEmbedsFiles(t *testing.T) {
	if _, err := exec.LookPath("cc"); err != nil {
		t.Skip("no C compiler available")
	}
	want, err := os.ReadFile(filepath.Join("..", "native", "testdata", "embed", "main.out"))
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name     string
		manifest string
		release  bool
	}{
		{name: "debug"},
		{name: "release", release: true},
		{name: "without the collector", manifest: "\n[native]\ncollector = false\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			root := embeddedProject(t, tt.manifest)
			binary := filepath.Join(t.TempDir(), "program")
			if err := buildNativeBinary(filepath.Join(root, "main.ard"), binary, checker.BuildOptions{Release: tt.release}); err != nil {
				t.Fatalf("build: %v", err)
			}
			cmd := exec.Command(binary)
			// The files are in the program: it runs where they are not.
			cmd.Dir = t.TempDir()
			cmd.Env = append(os.Environ(), "ARD_GC_TRACE=1")
			var stdout, stderr bytes.Buffer
			cmd.Stdout = &stdout
			cmd.Stderr = &stderr
			if err := cmd.Run(); err != nil {
				t.Fatalf("run: %v\n%s", err, stderr.String())
			}
			if stdout.String() != string(want) {
				t.Fatalf("printed:\n%s\nwant:\n%s", stdout.String(), want)
			}
			if tt.manifest != "" && !strings.Contains(stderr.String(), " 0 objects live") {
				t.Fatalf("a program that frees its values left some: %s", stderr.String())
			}
		})
	}
}
