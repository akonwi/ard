package checker_test

import (
	"testing"

	"github.com/akonwi/ard/compiler/checker"
	"github.com/akonwi/ard/compiler/parse"
)

func checkStatementBranchSource(t *testing.T, source string) *checker.Checker {
	t.Helper()
	parsed := parse.Parse([]byte(source), "main.ard")
	if len(parsed.Errors) > 0 {
		t.Fatalf("parse errors: %v", parsed.Errors)
	}
	c := checker.New("main.ard", parsed.Program, nil)
	c.Check()
	return c
}

func TestStatementIfAllowsDifferentCallReturnTypesWithoutWarning(t *testing.T) {
	c := checkStatementBranchSource(t, `
fn write_err() Void!Str { Result::ok(()) }
fn push_item() Int { 1 }

fn run(flag: Bool) {
  if flag {
    write_err()
  } else {
    push_item()
  }
}
`)
	if len(c.Diagnostics()) != 0 {
		t.Fatalf("expected no diagnostics, got %#v", c.Diagnostics())
	}
}

func TestStatementMatchAllowsDifferentCallReturnTypesWithoutWarning(t *testing.T) {
	c := checkStatementBranchSource(t, `
fn write_err() Void!Str { Result::ok(()) }
fn push_item() Int { 1 }

fn run(flag: Bool) {
  match flag {
    true => write_err(),
    false => push_item(),
  }
}
`)
	if len(c.Diagnostics()) != 0 {
		t.Fatalf("expected no diagnostics, got %#v", c.Diagnostics())
	}
}

func TestStatementMatchWarnsOnDiscardedPureValueBesideVoid(t *testing.T) {
	c := checkStatementBranchSource(t, `
fn emit() {}

fn run(flag: Bool) {
  match flag {
    true => Maybe::new("path"),
    false => emit(),
  }
}
`)
	if c.HasErrors() {
		t.Fatalf("expected warning only, got errors: %#v", c.Diagnostics())
	}
	if len(c.Diagnostics()) != 1 {
		t.Fatalf("expected 1 warning, got %#v", c.Diagnostics())
	}
	d := c.Diagnostics()[0]
	if d.Kind != checker.Warn || d.Code != checker.DiagnosticCodeDiscardedBranchValue {
		t.Fatalf("unexpected diagnostic: %#v", d)
	}
}

func TestStatementIfWarnsOnDiscardedPureValueBesideVoid(t *testing.T) {
	c := checkStatementBranchSource(t, `
fn emit() {}

fn run(flag: Bool) {
  if flag {
    Maybe::new(42)
  } else {
    emit()
  }
}
`)
	if c.HasErrors() {
		t.Fatalf("expected warning only, got errors: %#v", c.Diagnostics())
	}
	if len(c.Diagnostics()) != 1 {
		t.Fatalf("expected 1 warning, got %#v", c.Diagnostics())
	}
	d := c.Diagnostics()[0]
	if d.Kind != checker.Warn || d.Code != checker.DiagnosticCodeDiscardedBranchValue {
		t.Fatalf("unexpected diagnostic: %#v", d)
	}
}

func TestValueIfRejectsMixedVoidAndValue(t *testing.T) {
	c := checkStatementBranchSource(t, `
fn emit() {}

fn run(flag: Bool) Int {
  if flag {
    1
  } else {
    emit()
  }
}
`)
	if !c.HasErrors() {
		t.Fatalf("expected error for mixed Void/Int in value-position if, got %#v", c.Diagnostics())
	}
	found := false
	for _, d := range c.Diagnostics() {
		if d.Kind == checker.Error && d.Primary.Span.Location.Start.Row == 8 {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected error pointing at emit() on line 8, got %#v", c.Diagnostics())
	}
}

func TestStatementIfWithPureMismatchedValuesStillErrors(t *testing.T) {
	c := checkStatementBranchSource(t, `
fn run(flag: Bool) {
  if flag {
    "yes"
  } else {
    42
  }
}
`)
	if !c.HasErrors() {
		t.Fatalf("expected error for mismatched pure values, got %#v", c.Diagnostics())
	}
}

func TestValueMatchArmWithIfAndTrailingNewline(t *testing.T) {
	c := checkStatementBranchSource(t, `
fn run(foreground: Int?) {
  let sgr = match foreground {
    index => {
      if index < 8 {
        "a"
      } else if index < 16 {
        "b"
      } else {
        "c"
      }
    },
    _ => "d",
  }
  let _ = sgr
}
`)
	if c.HasErrors() {
		t.Fatalf("expected no errors, got %#v", c.Diagnostics())
	}
}
