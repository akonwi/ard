package checker

import (
	"fmt"
	"sort"

	"github.com/akonwi/ard/compiler/parse"
)

// copyMethodName is the method the compiler provides on every copyable type.
const copyMethodName = "copy"

// Copy is `value.copy()`: a deep copy of Subject that shares no storage with
// it (ADR 0095). The compiler provides it for every type whose parts can all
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
//
// A type parameter stands for a type that is only known where the generic
// code is used, so it is not a blocker here: its name is added to generics,
// and the caller decides what the copy requires of it.
func copyBlocker(t Type, generics map[string]bool) Type {
	return copyBlockerIn(t, map[structApplication]bool{}, generics)
}

// structApplication identifies a struct type together with its type
// arguments, whichever StructDef value carries them.
type structApplication struct {
	definition *StructDef
	arguments  string
}

func copyBlockerIn(t Type, visiting map[structApplication]bool, generics map[string]bool) Type {
	switch t := t.(type) {
	case *TypeVar:
		if t.actual != nil {
			return copyBlockerIn(t.actual, visiting, generics)
		}
		// A variable that inference has yet to solve is not a type parameter
		// of the enclosing declaration, so nothing can vouch for it later.
		if t.owner != 0 {
			return t
		}
		generics[t.name] = true
		return nil
	case *List:
		return copyBlockerIn(t.of, visiting, generics)
	case *FixedArray:
		return copyBlockerIn(t.of, visiting, generics)
	case *Maybe:
		return copyBlockerIn(t.of, visiting, generics)
	case *Map:
		if blocker := copyBlockerIn(t.key, visiting, generics); blocker != nil {
			return blocker
		}
		return copyBlockerIn(t.value, visiting, generics)
	case *Result:
		if blocker := copyBlockerIn(t.val, visiting, generics); blocker != nil {
			return blocker
		}
		return copyBlockerIn(t.err, visiting, generics)
	case *Tuple:
		for _, element := range t.elements {
			if blocker := copyBlockerIn(element, visiting, generics); blocker != nil {
				return blocker
			}
		}
		return nil
	case *Union:
		for _, member := range t.Types {
			if blocker := copyBlockerIn(member, visiting, generics); blocker != nil {
				return blocker
			}
		}
		return nil
	case *StructDef:
		// A struct that reaches itself is copyable when the rest of it is.
		application := structApplication{definition: canonicalStructDefinition(t), arguments: fmt.Sprint(t.TypeArgs)}
		if visiting[application] {
			return nil
		}
		visiting[application] = true
		defer delete(visiting, application)
		fields := structFields(t)
		names := make([]string, 0, len(fields))
		for name := range fields {
			names = append(names, name)
		}
		// Sorted so the part a diagnostic names does not vary between runs.
		sort.Strings(names)
		for _, name := range names {
			if blocker := copyBlockerIn(fields[name], visiting, generics); blocker != nil {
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

// canCopy reports whether a value of t has a copy. A type that mentions a
// type parameter does: what the parameter stands for is checked where the
// generic code is used.
func canCopy(t Type) bool {
	return copyBlocker(t, map[string]bool{}) == nil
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
	span := c.sourceSpan(method.GetLocation())
	generics := map[string]bool{}
	if blocker := copyBlocker(value.Type(), generics); blocker != nil {
		c.addDiagnostic(copyDiagnostic{Type: value.Type(), Blocker: blocker, Span: span}.build())
		return nil, true
	}
	c.requireCopyable(generics, span)
	return &Copy{Subject: value}, true
}

// requireCopyable records that the function being checked copies a value of
// each of the named type parameters.
func (c *Checker) requireCopyable(generics map[string]bool, span SourceSpan) {
	fn := c.currentConstraintFunction()
	if fn == nil {
		return
	}
	for name := range generics {
		fn.requireCopyable(name, span)
	}
}

// requireCopyable records that f copies a value of the type parameter at
// span, and reports whether that was not known yet.
func (f *FunctionDef) requireCopyable(name string, span SourceSpan) bool {
	if _, known := f.requiredCopyable[name]; known {
		return false
	}
	if f.requiredCopyable == nil {
		f.requiredCopyable = map[string]SourceSpan{}
	}
	f.requiredCopyable[name] = span
	return true
}

// finalizeCopyConstraints checks every use of a function that copies a value
// of one of its type parameters. A use that binds the parameter to a type
// with no copy is an error at that use. A use inside generic code that binds
// it to the user's own type parameter passes the requirement on to the
// function containing the use, which is why this runs once every body has
// been checked.
func (c *Checker) finalizeCopyConstraints() {
	for changed := true; changed; {
		changed = false
		for _, use := range c.genericConstraintCalls {
			if use.caller == nil {
				continue
			}
			for generic, copied := range use.callee.requiredCopyable {
				passed := map[string]bool{}
				if binding := use.bindings[generic]; binding == nil {
					// A closure shares the type parameters of the function
					// that declares it.
					passed[generic] = true
				} else if copyBlocker(binding, passed) != nil {
					continue
				}
				for name := range passed {
					if use.caller.requireCopyable(name, copied) {
						changed = true
					}
				}
			}
		}
	}
	for _, use := range c.genericConstraintCalls {
		generics := make([]string, 0, len(use.callee.requiredCopyable))
		for generic := range use.callee.requiredCopyable {
			generics = append(generics, generic)
		}
		sort.Strings(generics)
		for _, generic := range generics {
			binding := use.bindings[generic]
			if binding == nil {
				continue
			}
			if blocker := copyBlocker(binding, map[string]bool{}); blocker != nil {
				c.addDiagnostic(copyDiagnostic{
					Type: binding, Blocker: blocker, Span: use.span,
					Function: use.callee.Name, Generic: generic, Copied: use.callee.requiredCopyable[generic],
				}.build())
			}
		}
	}
}

// copyDiagnostic reports an invalid `.copy()`. With no Type the call passed
// arguments; otherwise Type cannot be copied because of Blocker, which is
// Type itself when the value as a whole has no copy. When the copy is made
// by generic code, Function is the function used, Generic the type parameter
// that Type stands for there, and Copied where a value of it is copied.
type copyDiagnostic struct {
	Type     Type
	Blocker  Type
	Span     SourceSpan
	Function string
	Generic  string
	Copied   SourceSpan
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
	var secondary []DiagnosticLabel
	if d.Generic != "" {
		if d.Type == d.Blocker {
			label = fmt.Sprintf("`%s` has no copy", formatTypeForDisplay(d.Type))
		}
		legacy = fmt.Sprintf("%s, and `%s` copies a value of $%s", legacy, d.Function, d.Generic)
		if d.Copied.FilePath != "" {
			secondary = append(secondary, DiagnosticLabel{Span: d.Copied, Message: fmt.Sprintf("a value of `$%s` is copied here", d.Generic)})
		}
	}
	diagnostic := newLabeledDiagnostic(Error, legacy, title, "", DiagnosticLabel{Span: d.Span, Message: label}, secondary...)
	diagnostic.Code = DiagnosticCodeInvalidCopy
	return diagnostic
}
