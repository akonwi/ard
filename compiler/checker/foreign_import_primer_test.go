package checker_test

import (
	"fmt"
	"testing"

	"github.com/akonwi/ard/compiler/checker"
	"github.com/akonwi/ard/compiler/parse"
)

// primingResolver answers nothing, and records what it was primed with.
type primingResolver struct {
	primed []checker.ForeignImports
}

func (r *primingResolver) ResolveGoPackage(path string) (*checker.GoPackage, error) {
	return nil, fmt.Errorf("no Go package %s", path)
}

func (r *primingResolver) PrimeForeignImports(mr *checker.ModuleResolver, imports checker.ForeignImports) error {
	r.primed = append(r.primed, imports)
	return nil
}

// A resolver of its own that asks for the program's foreign imports gets
// them before its imports are resolved, with the C names the program uses.
func TestAResolverOfItsOwnIsPrimedWithForeignImports(t *testing.T) {
	source := "use c:ffi/host\nuse go:fmt\n\nfn main() {\n  host::nt_run(host::NT_TEXT)\n}\n"
	result := parse.Parse([]byte(source), "main.ard")
	if len(result.Errors) > 0 {
		t.Fatal(result.Errors)
	}
	resolver := &primingResolver{}
	checker.New("main.ard", result.Program, nil, checker.CheckOptions{GoResolver: resolver}).Check()
	if len(resolver.primed) != 1 {
		t.Fatalf("primed %d times, want once", len(resolver.primed))
	}
	imports := resolver.primed[0]
	if fmt.Sprint(imports.Go) != "[fmt]" || len(imports.C) != 1 || imports.C[0].Name != "ffi/host" || fmt.Sprint(imports.C[0].Names) != "[NT_TEXT nt_run]" {
		t.Fatalf("primed with %+v", imports)
	}
}
