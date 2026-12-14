package checker

import (
	"fmt"
	"go/token"

	"github.com/akonwi/ard/compiler/parse"
)

// unexportedGoTypeName finds a Go name that would have to be written in a
// type expression. Named types need only their own name and type arguments;
// their fields, underlying types and methods are not part of that spelling.
func unexportedGoTypeName(t Type) *ForeignType {
	seen := acquireTypeTraversalSeen()
	defer releaseTypeTraversalSeen(seen)
	var visit func(Type) *ForeignType
	visit = func(t Type) *ForeignType {
		t = deref(t)
		switch t.(type) {
		case *ForeignType, *StructDef, *FunctionDef, *Tuple, *List, *Slice, *FixedArray, *MutableRef, *Chan, *Sender, *Receiver, *Maybe, *Map, *Result:
		default:
			return nil
		}
		if _, ok := seen[t]; ok {
			return nil
		}
		seen[t] = struct{}{}
		var parts []Type
		switch ty := t.(type) {
		case *ForeignType:
			if ty.Target == "go" && ty.Namespace != "" && !token.IsExported(ty.Name) {
				return ty
			}
			parts = ty.TypeArgs
		case *StructDef:
			parts = ty.TypeArgs
		case *FunctionDef:
			if hidden := visit(ty.ReturnType); hidden != nil {
				return hidden
			}
			for _, param := range ty.Parameters {
				if hidden := visit(param.Type); hidden != nil {
					return hidden
				}
			}
		case *Tuple:
			parts = ty.elements
		case *List:
			return visit(ty.of)
		case *Slice:
			return visit(ty.of)
		case *FixedArray:
			return visit(ty.of)
		case *MutableRef:
			return visit(ty.of)
		case *Chan:
			return visit(ty.of)
		case *Sender:
			return visit(ty.of)
		case *Receiver:
			return visit(ty.of)
		case *Maybe:
			return visit(ty.of)
		case *Map:
			if hidden := visit(ty.key); hidden != nil {
				return hidden
			}
			return visit(ty.value)
		case *Result:
			if hidden := visit(ty.val); hidden != nil {
				return hidden
			}
			return visit(ty.err)
		}
		for _, part := range parts {
			if hidden := visit(part); hidden != nil {
				return hidden
			}
		}
		return nil
	}
	return visit(t)
}

func (c *Checker) requireNameableGoType(t Type, context string, location parse.Location) bool {
	hidden := unexportedGoTypeName(t)
	if hidden == nil {
		return true
	}
	name := hidden.Name
	if hidden.Qualifier != "" {
		name = hidden.Qualifier + "::" + name
	}

	message := fmt.Sprintf("Go cannot name the unexported type `%s` %s", name, context)
	c.addDiagnostic(newLabeledDiagnostic(Error, message, message,
		"Use an exported type instead, or move the operation into a Go helper in your project's ffi/ package that works with an exported type.",
		DiagnosticLabel{Span: c.sourceSpan(location)}))
	return false
}
