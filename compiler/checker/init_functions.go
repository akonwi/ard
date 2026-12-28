package checker

import (
	"fmt"

	"github.com/akonwi/ard/compiler/parse"
)

// initAttributeName marks a function that runs before main (ADR 0093).
const initAttributeName = "init"

func initAttribute(attributes []parse.Attribute) (parse.Attribute, bool) {
	for _, attribute := range attributes {
		if attribute.Namespace == nil && attribute.Name.Name == initAttributeName {
			return attribute, true
		}
	}
	return parse.Attribute{}, false
}

// checkInitAttributes rejects #init on anything but a top-level function.
func (c *Checker) checkInitAttributes() {
	for _, statement := range c.input.Statements {
		if _, ok := statement.(*parse.FunctionDeclaration); ok {
			continue
		}
		if attribute, ok := initAttribute(parse.DeclarationAttributes(statement)); ok {
			c.addAttributeDiagnostic(DiagnosticCodeInvalidAttributeArgument, "#init applies only to top-level functions", "Invalid #init", attribute.GetLocation())
		}
	}
}

// isInit reports whether a top-level function is a valid #init function.
// The signature is hoisted, so uses before the declaration see the same
// answer as uses after it.
func isInit(def *parse.FunctionDeclaration, fn *FunctionDef) bool {
	attribute, ok := initAttribute(def.Attributes)
	return ok && initProblem(attribute, def, fn) == ""
}

// initProblem describes what makes an #init function invalid, or is empty.
func initProblem(attribute parse.Attribute, def *parse.FunctionDeclaration, fn *FunctionDef) string {
	_, exported := exportAttribute(def.Attributes)
	switch {
	case len(attribute.Arguments) > 0:
		return "#init takes no arguments"
	case def.IsTest:
		return "A test cannot be an #init function"
	case def.Name == "main":
		return "main runs after the #init functions, so it cannot be one"
	case len(def.TypeParams) > 0 || len(fn.GenericParams) > 0 || len(genericParamsForFunction(fn)) > 0:
		return "An #init function cannot be generic"
	case len(def.Parameters) > 0:
		return fmt.Sprintf("An #init function takes no parameters, but %s takes %d", def.Name, len(def.Parameters))
	case fn.ReturnType != nil && fn.ReturnType != Void:
		return fmt.Sprintf("An #init function returns nothing, but %s returns %s", def.Name, fn.ReturnType)
	case exported:
		return "An #init function cannot be exported to C"
	}
	return ""
}

// checkInit checks a top-level function's #init attribute, if any. An
// invalid #init function is an ordinary function, so its other uses check
// as they would without the attribute.
func (c *Checker) checkInit(def *parse.FunctionDeclaration, fn *FunctionDef) {
	attribute, ok := initAttribute(def.Attributes)
	if !ok {
		return
	}
	if problem := initProblem(attribute, def, fn); problem != "" {
		fn.Init = false
		c.addAttributeDiagnostic(DiagnosticCodeInvalidAttributeArgument, problem, "Invalid #init", attribute.GetLocation())
		return
	}
	fn.Init = true
	c.program.hasInits = true
}

// addInitReference reports a call of, or reference to, an #init function.
func (c *Checker) addInitReference(name string, location parse.Location) {
	message := fmt.Sprintf("%s is an #init function, which runs once before main and cannot be called or referred to", name)
	c.addAttributeDiagnostic(DiagnosticCodeInvalidAttributeArgument, message, "Cannot use an #init function", location)
}

// HasInits reports whether the module has #init functions, which run though
// no Ard code calls them.
func (p *Program) HasInits() bool {
	return p != nil && p.hasInits
}
