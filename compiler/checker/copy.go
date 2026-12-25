package checker

import (
	"fmt"
	"sort"

	"github.com/akonwi/ard/compiler/parse"
)

// copyMethodName is the method the compiler provides on every copyable type.
const copyMethodName = "copy"

// Copy is `value.copy()`: a deep copy of Subject that shares no storage with
// it (ADR 0090). The compiler provides it for every type whose parts can all
// be copied; a method a type declares under the same name takes its place.
type Copy struct {
	Subject Expression
}

func (c *Copy) Type() Type {
	return c.Subject.Type()
}

// copyBlocker returns the first part of t that cannot be copied, or nil when
// a value of t can be copied in full. References, function values, trait
// values, `Any`, slices, and Go types have no copy: copying one would either
// share the storage it points at or need knowledge the compiler lacks. A
// channel is a handle to a shared queue, so a copy of it is the same channel.
func copyBlocker(t Type) Type {
	return copyBlockerIn(t, map[*StructDef]bool{})
}

func copyBlockerIn(t Type, visiting map[*StructDef]bool) Type {
	switch t := t.(type) {
	case *TypeVar:
		if t.actual != nil {
			return copyBlockerIn(t.actual, visiting)
		}
		// An unsolved type parameter may stand for a type that cannot be
		// copied.
		return t
	case *List:
		return copyBlockerIn(t.of, visiting)
	case *FixedArray:
		return copyBlockerIn(t.of, visiting)
	case *Maybe:
		return copyBlockerIn(t.of, visiting)
	case *Map:
		if blocker := copyBlockerIn(t.key, visiting); blocker != nil {
			return blocker
		}
		return copyBlockerIn(t.value, visiting)
	case *Result:
		if blocker := copyBlockerIn(t.val, visiting); blocker != nil {
			return blocker
		}
		return copyBlockerIn(t.err, visiting)
	case *Tuple:
		for _, element := range t.elements {
			if blocker := copyBlockerIn(element, visiting); blocker != nil {
				return blocker
			}
		}
		return nil
	case *Union:
		for _, member := range t.Types {
			if blocker := copyBlockerIn(member, visiting); blocker != nil {
				return blocker
			}
		}
		return nil
	case *StructDef:
		// A struct that reaches itself is copyable when the rest of it is.
		if visiting[t] {
			return nil
		}
		visiting[t] = true
		defer delete(visiting, t)
		names := make([]string, 0, len(t.Fields))
		for name := range t.Fields {
			names = append(names, name)
		}
		// Sorted so the part a diagnostic names does not vary between runs.
		sort.Strings(names)
		for _, name := range names {
			if blocker := copyBlockerIn(t.Fields[name], visiting); blocker != nil {
				return blocker
			}
		}
		return nil
	case *Enum, *Chan, *Receiver, *Sender, *scalarType:
		return nil
	}
	switch t {
	case Str, Int, Float64, Bool, Byte, Rune, Void:
		return nil
	}
	return t
}

// checkCopy checks `subject.copy()` for a subject whose type declares no
// method named copy. It reports whether the call is the compiler-provided
// copy; the returned expression is nil when that copy is invalid.
func (c *Checker) checkCopy(subject Expression, method parse.FunctionCall) (Expression, bool) {
	if method.Name != copyMethodName {
		return nil, false
	}
	if len(method.Args) != 0 {
		c.addDiagnostic(copyDiagnostic{Span: c.sourceSpan(method.GetLocation())}.build())
		return nil, true
	}
	value := observeReference(subject)
	if blocker := copyBlocker(value.Type()); blocker != nil {
		c.addDiagnostic(copyDiagnostic{Type: value.Type(), Blocker: blocker, Span: c.sourceSpan(method.GetLocation())}.build())
		return nil, true
	}
	return &Copy{Subject: value}, true
}

// copyDiagnostic reports an invalid `.copy()`. With no Type the call passed
// arguments; otherwise Type cannot be copied because of Blocker, which is
// Type itself when the value as a whole has no copy.
type copyDiagnostic struct {
	Type    Type
	Blocker Type
	Span    SourceSpan
}

func (d copyDiagnostic) build() Diagnostic {
	legacy := "`copy` takes no arguments"
	title := "Unexpected arguments"
	label := "remove the arguments"
	if d.Type != nil {
		whole := formatTypeForDisplay(d.Type)
		part := formatTypeForDisplay(d.Blocker)
		title = "Value cannot be copied"
		legacy = fmt.Sprintf("%s cannot be copied", whole)
		label = "a value of this type has no copy"
		if whole != part {
			legacy = fmt.Sprintf("%s cannot be copied: it holds %s", whole, part)
			label = fmt.Sprintf("a copy would share what `%s` refers to", part)
		}
	}
	diagnostic := newLabeledDiagnostic(Error, legacy, title, "", DiagnosticLabel{Span: d.Span, Message: label})
	diagnostic.Code = DiagnosticCodeInvalidCopy
	return diagnostic
}
