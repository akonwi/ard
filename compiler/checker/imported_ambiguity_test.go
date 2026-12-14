package checker

import "testing"

type countedAmbiguityModule struct {
	UserModule
	lookups int
}

func (m *countedAmbiguityModule) Program() *Program {
	m.lookups++
	return m.UserModule.Program()
}

func TestImportedTraitAmbiguityReusesNegativeLookupButChecksLocalProgram(t *testing.T) {
	typ := &StructDef{Name: "Item", ModulePath: "shared"}
	owner := StructMethodOwner(typ)
	leaf := &countedAmbiguityModule{UserModule: UserModule{filePath: "leaf", program: &Program{}}}
	parent := &UserModule{filePath: "parent", program: &Program{Imports: map[string]Module{"leaf": leaf}}}
	c := &Checker{program: &Program{Imports: map[string]Module{"parent": parent}}, importedTraitAmbiguity: map[traitAmbiguityQuery]bool{}}
	for range 2 {
		if c.hasAmbiguousTraitMethod(typ, "method") {
			t.Fatal("unexpected ambiguity")
		}
	}
	if leaf.lookups != 1 {
		t.Fatalf("visited imported module %d times, want once", leaf.lookups)
	}
	c.program.MarkAmbiguousTraitMethod(owner, "method")
	if !c.hasAmbiguousTraitMethod(typ, "method") {
		t.Fatal("cached import miss masked a newly recorded local ambiguity")
	}
}
