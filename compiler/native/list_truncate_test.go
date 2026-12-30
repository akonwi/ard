package native

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// A list that is truncated keeps its storage, with or without a size:
// filling it again to what it held allocates nothing, so a program that does
// it many times never collects. One that makes a new list each time does.
func TestTruncateKeepsTheListsStorage(t *testing.T) {
	if _, err := exec.LookPath("cc"); err != nil {
		t.Skip("no C compiler available")
	}
	const program = `use go:fmt

fn main() {
  let items = &mut List::new<Int>(cap: 100000)
  mut round = 0
  while round < 200 {
    mut i = 0
    while i < 100000 {
      items.push(i)
      i =+ 1
    }
    %s
    round =+ 1
  }
  fmt::Println(items.size())
}
`
	for _, call := range []string{"items.truncate()", "items.truncate(to: 0)", "items.truncate(to: -3)"} {
		t.Run(call, func(t *testing.T) {
			parsed, err := frontendForTest("main.ard", fmt.Sprintf(program, call))
			if err != nil {
				t.Fatalf("frontend: %v", err)
			}
			binary := filepath.Join(t.TempDir(), "program")
			if err := Build(parsed, BuildOptions{Output: binary}); err != nil {
				t.Fatalf("build: %v", err)
			}
			cmd := exec.Command(binary)
			cmd.Env = append(os.Environ(), "ARD_GC_TRACE=1")
			var stdout, stderr bytes.Buffer
			cmd.Stdout = &stdout
			cmd.Stderr = &stderr
			if err := cmd.Run(); err != nil {
				t.Fatalf("run: %v\nstderr:\n%s", err, stderr.String())
			}
			if stdout.String() != "0\n" {
				t.Fatalf("stdout = %q, want %q", stdout.String(), "0\n")
			}
			var collections, live int
			if _, err := fmt.Sscanf(stderr.String(), "ard: %d collections, %d objects live", &collections, &live); err != nil {
				t.Fatalf("stderr = %q: %v", stderr.String(), err)
			}
			if collections != 0 {
				t.Fatalf("%d collections, want 0: the list did not keep its storage", collections)
			}
		})
	}
}
