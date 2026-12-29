package skill

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEmbeddedSkillMatchesRepositoryCopy(t *testing.T) {
	want, err := os.ReadFile(filepath.Join("..", "..", "skills", "ard", "SKILL.md"))
	if err != nil {
		t.Fatalf("read repository skill: %v", err)
	}
	if string(want) != embedded {
		t.Fatal("compiler/skill/SKILL.md is stale; run `go generate ./compiler/skill`")
	}
}

func TestRun(t *testing.T) {
	// location reports the physical path, and a temporary directory may be
	// reached through a symlink, as /var is on macOS.
	checkout, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	skillPath := filepath.Join(checkout, "skills", "ard", "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(skillPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(skillPath, []byte("skill"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(checkout, "compiler"), 0o755); err != nil {
		t.Fatal(err)
	}
	empty := t.TempDir()

	tests := []struct {
		name   string
		args   []string
		dir    string
		want   string
		err    string
		status int
	}{
		{name: "show", args: []string{"show"}, want: embedded, status: 0},
		{name: "path from a checkout", args: []string{"show", "--path"}, dir: filepath.Join(checkout, "compiler"), want: skillPath + "\n", status: 0},
		{name: "path outside a checkout", args: []string{"show", "--path"}, dir: empty, want: PublicURL + "\n", status: 0},
		{name: "help flag", args: []string{"--help"}, want: Usage, status: 0},
		{name: "show help flag", args: []string{"show", "--help"}, want: Usage, status: 0},
		{name: "missing subcommand", want: Usage, status: 0},
		{name: "unknown subcommand", args: []string{"install"}, err: "unknown skill command: install\n", status: 1},
		{name: "extra show argument", args: []string{"show", "extra"}, err: "skill show accepts only --path\n", status: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.dir != "" {
				t.Chdir(tt.dir)
			}
			var out, errOut bytes.Buffer
			status := run(tt.args, &out, &errOut)
			if status != tt.status {
				t.Fatalf("status = %d, want %d", status, tt.status)
			}
			if got := out.String(); got != tt.want {
				t.Errorf("stdout = %q, want %q", got, tt.want)
			}
			if got := errOut.String(); got != tt.err {
				t.Errorf("stderr = %q, want %q", got, tt.err)
			}
		})
	}
}

func TestPathDoesNotEscapeWithSymlinks(t *testing.T) {
	root := t.TempDir()
	real := filepath.Join(root, "real")
	if err := os.MkdirAll(filepath.Join(real, "skills", "ard"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(real, "skills", "ard", "SKILL.md"), []byte("skill"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	t.Chdir(link)
	var out, errOut bytes.Buffer
	if status := run([]string{"show", "--path"}, &out, &errOut); status != 0 {
		t.Fatalf("status = %d, stderr = %q", status, errOut.String())
	}
	if !strings.HasSuffix(out.String(), filepath.Join("skills", "ard", "SKILL.md")+"\n") {
		t.Fatalf("stdout = %q", out.String())
	}
}
