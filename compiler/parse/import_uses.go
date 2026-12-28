package parse

import "strings"

// ImportUses finds the members a program uses of each name it could import:
// for each name written before `::`, as in `name::member`, the members
// written after it. A member is "" where the name is used without one the
// walk can read. The walk is syntactic; it does not know which names are
// imports.
func ImportUses(program *Program) map[string]map[string]bool {
	used := importUses{}
	if program == nil {
		return used
	}
	for _, stmt := range program.Statements {
		collectImportUsesInStatement(stmt, used)
	}
	return used
}

type importUses map[string]map[string]bool

func (u importUses) add(name, member string) {
	if u[name] == nil {
		u[name] = map[string]bool{}
	}
	u[name][member] = true
}

// addQualified records a name written as `name::member`.
func (u importUses) addQualified(qualified string) {
	name, rest, ok := strings.Cut(qualified, "::")
	if !ok {
		return
	}
	member, _, _ := strings.Cut(rest, "::")
	u.add(name, member)
}

// addStatic records `target::property` when target is a plain name.
func (u importUses) addStatic(target Expression, property Expression) {
	id, ok := target.(*Identifier)
	if !ok {
		return
	}
	member := ""
	switch p := property.(type) {
	case *Identifier:
		member = p.Name
	case Identifier:
		member = p.Name
	case *StructInstance:
		member = p.Name.Name
	case *FunctionCall:
		member = p.Name
	}
	u.add(id.Name, member)
}

func collectImportUsesInType(t DeclaredType, used importUses) {
	switch v := t.(type) {
	case *MutableType:
		collectImportUsesInType(v.Inner, used)
	case MutableType:
		collectImportUsesInType(v.Inner, used)
	case *CustomType:
		if v.Type.Target != nil {
			used.addStatic(v.Type.Target, v.Type.Property)
		}
		for _, arg := range v.TypeArgs {
			collectImportUsesInType(arg, used)
		}
	case CustomType:
		if v.Type.Target != nil {
			used.addStatic(v.Type.Target, v.Type.Property)
		}
		for _, arg := range v.TypeArgs {
			collectImportUsesInType(arg, used)
		}
	case *List:
		collectImportUsesInType(v.Element, used)
	case List:
		collectImportUsesInType(v.Element, used)
	case *FixedArray:
		collectImportUsesInType(v.Element, used)
	case FixedArray:
		collectImportUsesInType(v.Element, used)
	case *TupleType:
		for _, element := range v.Elements {
			collectImportUsesInType(element, used)
		}
	case *Map:
		collectImportUsesInType(v.Key, used)
		collectImportUsesInType(v.Value, used)
	case Map:
		collectImportUsesInType(v.Key, used)
		collectImportUsesInType(v.Value, used)
	case *ResultType:
		collectImportUsesInType(v.Val, used)
		collectImportUsesInType(v.Err, used)
	case ResultType:
		collectImportUsesInType(v.Val, used)
		collectImportUsesInType(v.Err, used)
	case *FunctionType:
		for _, p := range v.Params {
			collectImportUsesInType(p, used)
		}
		collectImportUsesInType(v.Return, used)
	case FunctionType:
		for _, p := range v.Params {
			collectImportUsesInType(p, used)
		}
		collectImportUsesInType(v.Return, used)
	}
}

func collectImportUsesInStatement(stmt Statement, used importUses) {
	switch s := stmt.(type) {
	case *VariableDeclaration:
		if s.Type != nil {
			collectImportUsesInType(s.Type, used)
		}
		collectImportUsesInExpression(s.Value, used)
	case *TupleDestructure:
		collectImportUsesInExpression(s.Value, used)
	case *VariableAssignment:
		collectImportUsesInExpression(s.Target, used)
		collectImportUsesInExpression(s.Value, used)
	case *Defer:
		collectImportUsesInExpression(s.Expr, used)
		for _, body := range s.Body {
			collectImportUsesInStatement(body, used)
		}
	case *FunctionDeclaration:
		for _, p := range s.Parameters {
			if p.Type != nil {
				collectImportUsesInType(p.Type, used)
			}
		}
		if s.ReturnType != nil {
			collectImportUsesInType(s.ReturnType, used)
		}
		for _, body := range s.Body {
			collectImportUsesInStatement(body, used)
		}
	case *StaticFunctionDeclaration:
		collectImportUsesInExpression(&s.Path, used)
		collectImportUsesInStatement(&s.FunctionDeclaration, used)
	case *TypeDeclaration:
		for _, t := range s.Type {
			collectImportUsesInType(t, used)
		}
	case *StructDefinition:
		for _, field := range s.Fields {
			collectImportUsesInType(field.Type, used)
		}
	case *ImplBlock:
		collectImportUsesInExpression(s.Target, used)
		for i := range s.Methods {
			collectImportUsesInStatement(&s.Methods[i], used)
		}
	case *TraitDefinition:
		for i := range s.Methods {
			collectImportUsesInStatement(&s.Methods[i], used)
		}
	case *TraitImplementation:
		collectImportUsesInExpression(s.Trait, used)
		collectImportUsesInExpression(s.ForType, used)
		for i := range s.Methods {
			collectImportUsesInStatement(&s.Methods[i], used)
		}
	case *StructInstance:
		collectImportUsesInExpression(s, used)
	case *EnumDefinition:
		for _, variant := range s.Variants {
			collectImportUsesInExpression(variant.Value, used)
		}
	case *WhileLoop:
		collectImportUsesInExpression(s.Condition, used)
		for _, body := range s.Body {
			collectImportUsesInStatement(body, used)
		}
	case *RangeLoop:
		collectImportUsesInExpression(s.Start, used)
		collectImportUsesInExpression(s.End, used)
		for _, body := range s.Body {
			collectImportUsesInStatement(body, used)
		}
	case *ForInLoop:
		collectImportUsesInExpression(s.Iterable, used)
		for _, body := range s.Body {
			collectImportUsesInStatement(body, used)
		}
	case *ForLoop:
		collectImportUsesInStatement(s.Init, used)
		collectImportUsesInExpression(s.Condition, used)
		collectImportUsesInStatement(s.Incrementer, used)
		for _, body := range s.Body {
			collectImportUsesInStatement(body, used)
		}
	case *IfStatement:
		collectImportUsesInExpression(s.Condition, used)
		for _, body := range s.Body {
			collectImportUsesInStatement(body, used)
		}
		collectImportUsesInStatement(s.Else, used)
	case *MatchExpression, *SelectExpression, *ConditionalMatchExpression, *Try, *BlockExpression, *UnsafeBlock:
		collectImportUsesInExpression(s, used)
	default:
		if expr, ok := stmt.(Expression); ok {
			collectImportUsesInExpression(expr, used)
		}
	}
}

func collectImportUsesInExpression(expr Expression, used importUses) {
	switch e := expr.(type) {
	case nil:
		return
	case *Identifier:
		used.addQualified(e.Name)
	case *StaticProperty:
		collectStaticPropertyImportUses(e.Target, e.Property, used)
	case StaticProperty:
		collectStaticPropertyImportUses(e.Target, e.Property, used)
	case *StaticFunction:
		if id, ok := e.Target.(*Identifier); ok {
			used.add(id.Name, e.Function.Name)
		}
		collectImportUsesInExpression(e.Target, used)
		for _, typeArg := range e.Function.TypeArgs {
			collectImportUsesInType(typeArg, used)
		}
		for _, arg := range e.Function.Args {
			collectImportUsesInExpression(arg.Value, used)
		}
	case *FunctionCall:
		for _, typeArg := range e.TypeArgs {
			collectImportUsesInType(typeArg, used)
		}
		for _, arg := range e.Args {
			collectImportUsesInExpression(arg.Value, used)
		}
	case *FunctionValueCall:
		collectImportUsesInExpression(e.Callee, used)
		for _, typeArg := range e.TypeArgs {
			collectImportUsesInType(typeArg, used)
		}
		for _, arg := range e.Args {
			collectImportUsesInExpression(arg.Value, used)
		}
	case *IndexAccess:
		collectImportUsesInExpression(e.Target, used)
		collectImportUsesInExpression(e.Index, used)
	case *InstanceProperty:
		collectImportUsesInExpression(e.Target, used)
		collectImportUsesInExpression(e.Property, used)
	case *InstanceMethod:
		collectImportUsesInExpression(e.Target, used)
		for _, typeArg := range e.Method.TypeArgs {
			collectImportUsesInType(typeArg, used)
		}
		for _, arg := range e.Method.Args {
			collectImportUsesInExpression(arg.Value, used)
		}
	case *StructInstance:
		used.addQualified(e.Name.Name)
		for _, typeArg := range e.TypeArgs {
			collectImportUsesInType(typeArg, used)
		}
		for _, prop := range e.Properties {
			collectImportUsesInExpression(prop.Value, used)
		}
	case *AnonymousFunction:
		for _, p := range e.Parameters {
			if p.Type != nil {
				collectImportUsesInType(p.Type, used)
			}
		}
		if e.ReturnType != nil {
			collectImportUsesInType(e.ReturnType, used)
		}
		for _, body := range e.Body {
			collectImportUsesInStatement(body, used)
		}
	case *BinaryExpression:
		collectImportUsesInExpression(e.Left, used)
		collectImportUsesInExpression(e.Right, used)
	case *UnaryExpression:
		collectImportUsesInExpression(e.Operand, used)
	case *MutRef:
		collectImportUsesInExpression(e.Operand, used)
	case *Deref:
		collectImportUsesInExpression(e.Operand, used)
	case *ChainedComparison:
		for _, operand := range e.Operands {
			collectImportUsesInExpression(operand, used)
		}
	case *RangeExpression:
		collectImportUsesInExpression(e.Start, used)
		collectImportUsesInExpression(e.End, used)
	case *InterpolatedStr:
		for _, chunk := range e.Chunks {
			collectImportUsesInExpression(chunk, used)
		}
	case *ListLiteral:
		for _, item := range e.Items {
			collectImportUsesInExpression(item, used)
		}
	case *TupleLiteral:
		for _, item := range e.Items {
			collectImportUsesInExpression(item, used)
		}
	case *MapLiteral:
		for _, entry := range e.Entries {
			collectImportUsesInExpression(entry.Key, used)
			collectImportUsesInExpression(entry.Value, used)
		}
	case *MatchExpression:
		collectImportUsesInExpression(e.Subject, used)
		for _, c := range e.Cases {
			collectImportUsesInExpression(c.Pattern, used)
			for _, body := range c.Body {
				collectImportUsesInStatement(body, used)
			}
		}
	case *SelectExpression:
		for _, c := range e.Cases {
			collectImportUsesInExpression(c.Op, used)
			for _, body := range c.Body {
				collectImportUsesInStatement(body, used)
			}
		}
	case *ConditionalMatchExpression:
		for _, c := range e.Cases {
			collectImportUsesInExpression(c.Condition, used)
			for _, body := range c.Body {
				collectImportUsesInStatement(body, used)
			}
		}
	case *Try:
		collectImportUsesInExpression(e.Expression, used)
		for _, body := range e.CatchBlock {
			collectImportUsesInStatement(body, used)
		}
	case *BlockExpression:
		for _, body := range e.Statements {
			collectImportUsesInStatement(body, used)
		}
	case *UnsafeBlock:
		for _, body := range e.Statements {
			collectImportUsesInStatement(body, used)
		}
	case *IfStatement:
		collectImportUsesInStatement(e, used)
	}
}

func collectStaticPropertyImportUses(target Expression, property Expression, used importUses) {
	used.addStatic(target, property)
	collectImportUsesInExpression(target, used)
	collectImportUsesInExpression(property, used)
}
