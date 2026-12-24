package air_test

import (
	"testing"

	"github.com/akonwi/ard/compiler/air"
	"github.com/akonwi/ard/compiler/checker"
	"github.com/akonwi/ard/compiler/parse"
)

func TestLowerPreservesSourcePositionsAndSerializes(t *testing.T) {
	source := `let answer = 42

fn work(x: Int) Int {
  let y = x + 1
  if y > 0 {
    let z = y + 2
    z
  } else {
    0
  }
}
`
	parsed := parse.Parse([]byte(source), "work.ard")
	if len(parsed.Errors) > 0 {
		t.Fatalf("parse errors: %v", parsed.Errors)
	}
	c := checker.New("work.ard", parsed.Program, nil)
	c.Check()
	if c.HasErrors() {
		t.Fatalf("checker errors: %v", c.Diagnostics())
	}

	program, err := air.Lower(c.Module())
	if err != nil {
		t.Fatalf("air.Lower error: %v", err)
	}

	assertPositions := func(p *air.Program) {
		t.Helper()
		if len(p.Modules) == 0 || p.Modules[0].SourceFile != "work.ard" {
			t.Fatalf("module[0].SourceFile = %q, want %q", p.Modules[0].SourceFile, "work.ard")
		}
		if len(p.Globals) != 1 || p.Globals[0].Pos.Line != 1 {
			t.Fatalf("global[0].Pos = %+v, want Line 1", p.Globals[0].Pos)
		}
		var work *air.Function
		for i := range p.Functions {
			if p.Functions[i].Name == "work" {
				work = &p.Functions[i]
				break
			}
		}
		if work == nil {
			t.Fatalf("work function not found")
		}
		if work.Pos.Line != 3 {
			t.Fatalf("work.Pos = %+v, want Line 3", work.Pos)
		}
		if len(work.Body.Stmts) != 1 || work.Body.Stmts[0].Pos.Line != 4 {
			t.Fatalf("work.Body.Stmts[0].Pos = %+v, want Line 4", work.Body.Stmts[0].Pos)
		}
		if work.Body.Result == nil || work.Body.ResultPos.Line != 5 {
			t.Fatalf("work.Body.ResultPos = %+v, want Line 5", work.Body.ResultPos)
		}
		ifPayload := work.Body.Result.IfPayload()
		if ifPayload == nil {
			t.Fatalf("expected if payload on work.Body.Result")
		}
		if len(ifPayload.Then.Stmts) != 1 || ifPayload.Then.Stmts[0].Pos.Line != 6 {
			t.Fatalf("then stmt pos = %+v, want Line 6", ifPayload.Then.Stmts[0].Pos)
		}
		if ifPayload.Then.ResultPos.Line != 7 {
			t.Fatalf("then result pos = %+v, want Line 7", ifPayload.Then.ResultPos)
		}
		if ifPayload.Else.ResultPos.Line != 9 {
			t.Fatalf("else result pos = %+v, want Line 9", ifPayload.Else.ResultPos)
		}
	}

	assertPositions(program)

	encoded, err := air.SerializeProgram(program)
	if err != nil {
		t.Fatalf("SerializeProgram error: %v", err)
	}
	decoded, err := air.DeserializeProgram(encoded)
	if err != nil {
		t.Fatalf("DeserializeProgram error: %v", err)
	}
	assertPositions(decoded)
}

// Statements in a `for` loop's body keep their own lines, not the loop's.
func TestLowerPositionsForLoopBodyStatements(t *testing.T) {
	tests := []struct {
		name   string
		header string
	}{
		{name: "list", header: "for x in [1, 2] {"},
		{name: "range", header: "for x in 0..2 {"},
		{name: "str", header: `for x in "ab" {`},
		{name: "map", header: `for x, y in ["a": 1] {`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			source := "fn work() {\n  mut total = 0\n  " + tt.header + "\n    total = total + 1\n    total = total + 2\n  }\n}\n"
			parsed := parse.Parse([]byte(source), "work.ard")
			if len(parsed.Errors) > 0 {
				t.Fatalf("parse errors: %v", parsed.Errors)
			}
			c := checker.New("work.ard", parsed.Program, nil)
			c.Check()
			if c.HasErrors() {
				t.Fatalf("checker errors: %v", c.Diagnostics())
			}
			program, err := air.Lower(c.Module())
			if err != nil {
				t.Fatalf("air.Lower error: %v", err)
			}
			var loop *air.Stmt
			stmts := program.Functions[0].Body.Stmts
			for i := range stmts {
				if stmts[i].Kind == air.StmtWhile || stmts[i].Kind == air.StmtForMap {
					loop = &stmts[i]
				}
			}
			if loop == nil {
				t.Fatalf("no loop statement in %+v", stmts)
			}
			if loop.Pos.Line != 3 {
				t.Fatalf("loop pos = %+v, want Line 3", loop.Pos)
			}
			var lines []int32
			for _, st := range loop.Body.Stmts {
				// The loop's own bookkeeping statements sit on the loop's line.
				if st.Kind == air.StmtAssign && st.Pos.Line != 3 {
					lines = append(lines, st.Pos.Line)
				}
			}
			if len(lines) != 2 || lines[0] != 4 || lines[1] != 5 {
				t.Fatalf("body statement lines = %v, want [4 5]", lines)
			}
		})
	}
}
