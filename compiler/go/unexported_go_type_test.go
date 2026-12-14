package gotarget

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/akonwi/ard/compiler/air"
	"github.com/akonwi/ard/compiler/frontend"
)

func TestGoPackageVariableWithUnexportedType(t *testing.T) {
	got := runGoTargetSourceStdout(t, `
use go:encoding/binary
use go:fmt

fn main() {
  mut data: [Byte] = [0, 0, 0, 0]
  binary::BigEndian.PutUint32(data, Uint32::from(258))
  let _ = fmt::Println(data)
}
`)
	if want := "[0 0 1 2]\n"; got != want {
		t.Fatalf("stdout = %q, want %q", got, want)
	}
}

func TestSequencedOperandsWithUnexportedGoTypes(t *testing.T) {
	// Each try argument emits setup statements. The preceding operand must
	// be evaluated first, even if Go cannot name its type in a declaration.
	const goSource = `package ffi

type hidden struct{ N int }

var Value = hidden{3}
var Pointer = &Value

type Bucket[T any] struct{ First T }

var Numbers = Bucket[hidden]{hidden{3}}

type Box struct {
	Inner hidden
	Other int
}

func (h hidden) Copy() hidden                   { return h }
func (h hidden) Sum(n int) int                  { return h.N + n }
func (h *hidden) Bump(n int)                    { h.N += n }
func Make() hidden                              { return Value }
func Sum(h hidden, n int) int                   { return h.Sum(n) }
func Call(f func() hidden, n int) int           { return f().Sum(n) }
func SumFirst(values Bucket[hidden], n int) int { return values.First.Sum(n) }

func ChangeValue() (int, error) {
	Value.N = 100
	Pointer = &hidden{200}
	Numbers = Bucket[hidden]{hidden{200}}
	return 4, nil
}
`
	tests := []struct {
		name string
		body string
	}{
		{"receiver chain", `
  if ffi::Value.Copy().Sum(try ffi::ChangeValue() -> e { panic(e) }) != 7 {
    panic("chain ran after its argument")
  }
`},
		{"method value", `
  if ffi::Call(ffi::Value.Copy, try ffi::ChangeValue() -> e { panic(e) }) != 7 {
    panic("method value captured the wrong receiver")
  }
`},
		{"argument", `
  if ffi::Sum(ffi::Value, try ffi::ChangeValue() -> e { panic(e) }) != 7 {
    panic("Go argument read the overwritten variable")
  }
`},
		{"generic argument", `
  if ffi::SumFirst(ffi::Numbers, try ffi::ChangeValue() -> e { panic(e) }) != 7 {
    panic("Go argument read the replacement bucket")
  }
`},
		{"return value", `
  if ffi::Make().Sum(try ffi::ChangeValue() -> e { panic(e) }) != 7 {
    panic("Go function ran after its argument")
  }
`},
		{"struct field", `
  let box = ffi::Box{Inner: ffi::Value, Other: try ffi::ChangeValue() -> e { panic(e) }}
  if box.Inner.Sum(box.Other) != 7 { panic("field read the overwritten variable") }
`},
		{"pointer receiver", `
  ffi::Pointer.Bump(try ffi::ChangeValue() -> e { panic(e) })
  if ffi::Value.Sum(0) != 104 { panic("method did not update the original value") }
`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			projectDir := t.TempDir()
			if err := os.Mkdir(filepath.Join(projectDir, "ffi"), 0o755); err != nil {
				t.Fatal(err)
			}
			for name, content := range map[string]string{
				"ard.toml":   "name = \"opaque\"\nard = \">= 0.1.0\"\n",
				"go.mod":     "module opaque\n\ngo 1.27\n",
				"ffi/ffi.go": goSource,
				"main.ard":   "use go:opaque/ffi\n\nfn main() {\n" + tt.body + "}\n",
			} {
				if err := os.WriteFile(filepath.Join(projectDir, name), []byte(content), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			loaded, err := frontend.LoadModule(filepath.Join(projectDir, "main.ard"))
			if err != nil {
				t.Fatal(err)
			}
			program, err := air.Lower(loaded.Module)
			if err != nil {
				t.Fatal(err)
			}
			bin, err := BuildProgram(program, filepath.Join(projectDir, "app"), loaded.ProjectInfo)
			if err != nil {
				t.Fatal(err)
			}
			if out, err := exec.Command(bin).CombinedOutput(); err != nil {
				t.Fatalf("run generated program: %v\n%s", err, out)
			}
		})
	}
}
