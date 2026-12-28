package checker

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestExportsOutsideProgramReadsEachCompilersErrors(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		"events.ard":        "#export\nfn on_key() {}\n\n#export(\"on_edit\")\nfn edit() {}\n",
		"ard-out/stale.ard": "#export\nfn on_stale() {}\n",
		"nested/ard.toml":   "name = \"nested\"\n",
		"nested/other.ard":  "#export\nfn on_nested() {}\n",
	}
	for name, content := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	tests := []struct {
		name       string
		cause      string
		messages   []string
		unexported []string
	}{
		{
			name:     "clang",
			cause:    "host.c:3:1: error: call to undeclared function 'on_key'; ISO C99 and later do not support implicit function declarations",
			messages: []string{"C code in ffi/host calls on_key, which events.ard exports, but events.ard is not part of this program"},
		},
		{
			name:     "gcc",
			cause:    "host.c:3:1: error: implicit declaration of function ‘on_edit’ [-Wimplicit-function-declaration]",
			messages: []string{"C code in ffi/host calls on_edit, which events.ard exports, but events.ard is not part of this program"},
		},
		{
			name:       "not exported here",
			cause:      "error: call to undeclared function 'on_stale'\nerror: call to undeclared function 'on_nested'\nerror: call to undeclared function 'on_key'",
			messages:   []string{"C code in ffi/host calls on_key, which events.ard exports, but events.ard is not part of this program"},
			unexported: []string{"on_nested", "on_stale"},
		},
		{
			name:  "other errors",
			cause: "host.c:3:1: error: expected ';' after expression",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			diagnostics, unexported := exportsOutsideProgram(tt.cause, root, "ffi/host", SourceSpan{})
			var messages []string
			for _, diagnostic := range diagnostics {
				messages = append(messages, diagnostic.Message)
			}
			if !reflect.DeepEqual(messages, tt.messages) {
				t.Errorf("messages = %q, want %q", messages, tt.messages)
			}
			if !reflect.DeepEqual(unexported, tt.unexported) {
				t.Errorf("unexported = %q, want %q", unexported, tt.unexported)
			}
		})
	}
}

func TestListNamesNamesAtMostThree(t *testing.T) {
	tests := map[string][]string{
		"a":                  {"a"},
		"a and b":            {"a", "b"},
		"a, b and c":         {"a", "b", "c"},
		"a, b, c and d":      {"a", "b", "c", "d"},
		"a, b, c and 2 more": {"a", "b", "c", "d", "e"},
	}
	for want, names := range tests {
		if got := listNames(names); got != want {
			t.Errorf("listNames(%q) = %q, want %q", names, got, want)
		}
	}
}
