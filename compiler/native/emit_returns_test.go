package native

import (
	"regexp"
	"strings"
	"testing"

	"github.com/akonwi/ard/compiler/ownership"
)

// A function that returns nothing and ends in a return of its own, as the
// functions the lowering derives do (ard_drop_nothing among them), is
// emitted without a second `return;` after it.
func TestEmitsOneReturnAtTheEndOfAFunction(t *testing.T) {
	program, err := singleOwnerFrontendForTest("main.ard", `use ard/io

fn main() {
  let e = Error::new("boom {1}")
  io::print("{e}")
}
`)
	if err != nil {
		t.Fatalf("frontend: %v", err)
	}
	found, plan := ownership.CheckWithPlan(program, ownership.Options{Include: FollowsOwnership})
	if found = ownership.Errors(found); len(found) != 0 {
		t.Fatalf("ownership: %s at line %d", found[0].Message, found[0].Pos.Line)
	}
	lowered, err := LowerWithDrops(program, dropPlanOf(plan))
	if err != nil {
		t.Fatalf("lower: %v", err)
	}
	source, err := EmitC(lowered)
	if err != nil {
		t.Fatalf("EmitC: %v", err)
	}
	if !strings.Contains(string(source), "ard_drop_nothing") {
		t.Fatalf("the program does not use ard_drop_nothing")
	}
	twice := regexp.MustCompile(`(?m)^(\s*)return;\n\s*return;\n`)
	if at := twice.FindIndex(source); at != nil {
		start := strings.LastIndex(string(source[:at[0]]), "\n// ")
		t.Fatalf("two returns in a row:\n%s", source[max(start, 0):at[1]])
	}
}
