package checker

import "github.com/akonwi/ard/compiler/parse"

// indexedElement returns the type of the elements `xs[i]` reads from a list,
// a slice or an array, and whether the collection is an array, which holds
// its elements in place. It returns nil for a type that has no index.
func indexedElement(t Type) (elem Type, array bool) {
	switch typ := deref(derefMutableRef(t)).(type) {
	case *List:
		return typ.Of(), false
	case *Slice:
		return typ.Of(), false
	case *FixedArray:
		return typ.Of(), true
	case *ForeignType:
		if typ.Pointer || typ.MapKey != nil {
			return nil, false
		}
		if typ.Elem != nil {
			return typ.Elem, false
		}
		if array, ok := typ.Underlying.(*FixedArray); ok {
			return array.Of(), true
		}
	}
	return nil, false
}

// checkIndexTarget checks what is indexed and the index, reporting a type
// that has no index.
func (c *Checker) checkIndexTarget(access *parse.IndexAccess) (subject Expression, index Expression, elem Type, array bool) {
	subject = c.checkExpr(access.Target)
	if subject == nil {
		c.checkExprAs(access.Index, Int)
		return nil, nil, nil, false
	}
	elem, array = indexedElement(subject.Type())
	if elem == nil {
		c.addDiagnostic(notIndexableDiagnostic{Type: derefMutableRef(subject.Type()), Span: c.sourceSpan(access.Target.GetLocation())}.build())
		c.checkExpr(access.Index)
		return nil, nil, nil, false
	}
	index = c.checkExprAs(access.Index, Int)
	if index == nil {
		return nil, nil, nil, false
	}
	if !c.areCompatible(Int, index.Type()) {
		c.addTypeMismatch(Int, index.Type(), access.Index.GetLocation())
		return nil, nil, nil, false
	}
	return subject, index, elem, array
}

// checkIndexRead checks `xs[i]`: the element at i, which the program stops
// on when there is none.
func (c *Checker) checkIndexRead(access *parse.IndexAccess) Expression {
	subject, index, elem, _ := c.checkIndexTarget(access)
	if subject == nil {
		return nil
	}
	return &ListMethod{Subject: subject, Kind: ListIndex, Args: []Expression{index}, ReturnType: elem}
}

// checkIndexWrite checks `xs[i] = v`. A list or a slice is changed where
// `set` may change it; an array, which holds its elements in place, where a
// field may be written.
func (c *Checker) checkIndexWrite(assignment *parse.VariableAssignment, access *parse.IndexAccess) *Statement {
	subject, index, elem, array := c.checkIndexTarget(access)
	if subject == nil {
		c.withValueExprContext(func() { c.checkExpr(assignment.Value) })
		return nil
	}
	var value Expression
	c.withValueExprContext(func() {
		if maybe, ok := elem.(*Maybe); ok {
			switch assignment.Value.(type) {
			case *parse.StrLiteral, *parse.NumLiteral, *parse.BoolLiteral,
				*parse.RuneLiteral, *parse.InterpolatedStr,
				*parse.ListLiteral, *parse.MapLiteral, *parse.AnonymousFunction:
				value = c.checkExprAs(assignment.Value, maybe.Of())
				return
			}
		}
		value = c.checkExprAs(assignment.Value, elem)
	})
	if value == nil {
		return nil
	}
	if converted, ok := c.destinationConversion(elem, value); ok {
		value = converted
	}
	if maybe, ok := elem.(*Maybe); ok && !validationEqualTypes(value.Type(), elem) {
		if converted, ok := c.destinationConversion(maybe.Of(), value); ok {
			value = converted
		}
		if c.areCompatible(maybe.Of(), value.Type()) {
			value = c.synthesizeMaybeSome(value, elem)
		}
	}
	if !c.areCompatible(elem, value.Type()) {
		c.addTypeMismatch(elem, value.Type(), assignment.Value.GetLocation())
		return nil
	}

	writable := c.permitsInteriorMutation(subject)
	if array {
		writable = c.containerPermitsWrite(subject)
	}
	if !writable {
		c.addInteriorMutationDiagnostic(subject, elementWriteDiagnostic{
			Place:           access.String(),
			Collection:      access.Target.String(),
			Array:           array,
			SingleOwner:     c.singleOwnerValues(),
			Span:            c.sourceSpan(access.Target.GetLocation()),
			DeclarationSpan: expressionBindingSpan(subject),
		}.build())
		return nil
	}
	return &Statement{Expr: &ListMethod{Subject: subject, Kind: ListStore, Args: []Expression{index, value}, ReturnType: Void}}
}
