package checker

import (
	"errors"
	"fmt"
	"go/types"

	"github.com/akonwi/ard/compiler/parse"
)

// goTypeParamBindings maps a generic Go function's type parameters to the Ard
// types the call instantiates them with.
type goTypeParamBindings map[*types.TypeParam]Type

func emptySpreadListLiteral(argument parse.Argument) bool {
	if !argument.Spread {
		return false
	}
	switch value := argument.Value.(type) {
	case *parse.ListLiteral:
		return len(value.Items) == 0
	case *parse.MutRef:
		list, ok := value.Operand.(*parse.ListLiteral)
		return ok && len(list.Items) == 0
	default:
		return false
	}
}

// instantiateGoFunctionCall resolves a call to a generic Go function. Type
// arguments come from the call site when written explicitly, or are inferred
// by unifying supplied arguments against the generic parameter types. The
// instantiated signature then maps through the ordinary boundary rules.
func (c *Checker) instantiateGoFunctionCall(modName, name string, goFn *types.Func, s *parse.StaticFunction) (*FunctionDef, []Type, bool) {
	sig := goFn.Type().(*types.Signature)
	tparams := sig.TypeParams()
	args := make([]Type, tparams.Len())

	var inferenceSpans []SourceSpan
	if len(s.Function.TypeArgs) > 0 {
		if len(s.Function.TypeArgs) != tparams.Len() {
			legacy := fmt.Sprintf("Go function %s::%s expects %d type argument(s), got %d", modName, name, tparams.Len(), len(s.Function.TypeArgs))
			span := c.sourceSpan(s.GetLocation())
			if len(s.Function.TypeArgs) > tparams.Len() {
				span = c.sourceSpan(declaredTypeLocation(s.Function.TypeArgs[tparams.Len()], s.GetLocation()))
			}
			c.addDiagnostic(invalidGoFunctionTypeArgumentsDiagnostic{
				Name: modName + "::" + name, Expected: tparams.Len(), Actual: len(s.Function.TypeArgs), Span: span, LegacyMessage: legacy,
			}.build())
			return nil, nil, false
		}
		for i, typeArg := range s.Function.TypeArgs {
			arg := c.resolveType(typeArg)
			if arg == nil {
				return nil, nil, false
			}
			args[i] = arg
		}
	} else {
		inferred := make([]Type, tparams.Len())
		inferenceSpans = make([]SourceSpan, tparams.Len())
		// failedArguments are arguments that could not be checked during
		// inference. When inference then fails, their own diagnostics
		// explain the failure (ADR 0074).
		var failedArguments []parse.Expression
		for i := 0; i < sig.Params().Len() && i < len(s.Function.Args); i++ {
			goParam := sig.Params().At(i).Type()
			variadic := sig.Variadic() && i == sig.Params().Len()-1
			if variadic {
				if slice, ok := goParam.(*types.Slice); ok {
					goParam = slice.Elem()
				}
			}
			if !goTypeMentionsTypeParam(goParam, tparams) || (variadic && emptySpreadListLiteral(s.Function.Args[i])) {
				continue
			}
			if literal := cArrayLiteralType(goParam, s.Function.Args[i].Value); literal != nil {
				inferGoFuncTypeArgs(goParam, literal, tparams, inferred, inferenceSpans, c.sourceSpan(s.Function.Args[i].GetLocation()))
				continue
			}
			value := c.checkExprForInference(s.Function.Args[i].Value)
			if value == nil || IsInvalid(value.Type()) {
				failedArguments = append(failedArguments, s.Function.Args[i].Value)
				continue
			}
			valueType := value.Type()
			if variadic && s.Function.Args[i].Spread {
				if element, _, ok := variadicSpreadContainerElement(valueType); ok {
					valueType = element
				} else {
					c.addDiagnostic(variadicSpreadDiagnostic{Kind: spreadRequiresSlice, Span: c.sourceSpan(s.Function.Args[i].GetLocation()), Actual: valueType}.build())
					return nil, nil, false
				}
			}
			currentSpan := c.sourceSpan(s.Function.Args[i].GetLocation())
			ok, conflictParam, previous, current, previousSpan := inferGoFuncTypeArgs(goParam, valueType, tparams, inferred, inferenceSpans, currentSpan)
			if !ok {
				legacy := fmt.Sprintf("Conflicting inferred type arguments for %s: %s and %s", conflictParam.Obj().Name(), previous, valueType)
				c.addDiagnostic(conflictingGoTypeInferenceDiagnostic{
					Parameter: conflictParam.Obj().Name(), PreviousType: previous, CurrentType: current, CurrentSpan: currentSpan, PreviousSpan: sourceSpanIfPresent(previousSpan), LegacyMessage: legacy,
				}.build())
				return nil, nil, false
			}
		}
		// Constraint-shape completion: a bound descriptor parameter's core
		// type (for example `~[]E`) determines its element/key/value
		// parameters, matching Go's own constraint type inference.
		for round := 0; round < 2; round++ {
			for i := 0; i < tparams.Len(); i++ {
				if inferred[i] == nil {
					continue
				}
				core := constraintCoreType(tparams.At(i))
				if core == nil {
					continue
				}
				inferGoFuncTypeArgs(core, inferred[i], tparams, inferred, inferenceSpans, inferenceSpans[i])
			}
		}
		for i := 0; i < tparams.Len(); i++ {
			if inferred[i] == nil {
				if len(failedArguments) > 0 {
					for _, argument := range failedArguments {
						c.checkExpr(argument)
					}
					return nil, nil, false
				}
				legacy := fmt.Sprintf("Could not infer type argument %s for Go function %s::%s", tparams.At(i).Obj().Name(), modName, name)
				c.addDiagnostic(goTypeInferenceFailureDiagnostic{
					Parameter: tparams.At(i).Obj().Name(), EntityKind: "function", EntityName: modName + "::" + name, Span: c.sourceSpan(s.GetLocation()), LegacyMessage: legacy,
				}.build())
				return nil, nil, false
			}
			args[i] = inferred[i]
		}
	}

	bindings := goTypeParamBindings{}
	constraintSpan := func(i int) SourceSpan {
		span := c.sourceSpan(s.GetLocation())
		if len(s.Function.TypeArgs) > i {
			span = c.sourceSpan(declaredTypeLocation(s.Function.TypeArgs[i], s.GetLocation()))
		} else if len(inferenceSpans) > i && inferenceSpans[i].FilePath != "" {
			span = inferenceSpans[i]
		}
		return span
	}
	for i := 0; i < tparams.Len(); i++ {
		constraint := tparams.At(i).Constraint()
		if readOnlyCArrayArgument(constraint, args[i]) {
			legacy := fmt.Sprintf("C may write through %s, which is read-only", args[i])
			c.addDiagnostic(goConstraintDiagnostic{Argument: args[i], Span: constraintSpan(i), LegacyMessage: legacy, Expected: cConstraintExpectation(constraint)}.build())
			return nil, nil, false
		}
		if problem, warning := cTypedPointerArgument(constraint, args[i]); warning {
			c.addDiagnostic(cPointerMismatchDiagnostic{Problem: problem, Span: constraintSpan(i)}.build())
		} else if problem != "" {
			c.addDiagnostic(goConstraintDiagnostic{Argument: args[i], Span: constraintSpan(i), LegacyMessage: problem, Expected: cConstraintExpectation(constraint)}.build())
			return nil, nil, false
		}
	}
	goArgs := make([]types.Type, tparams.Len())
	goTypeContext := newCheckerGoTypeContext()
	allRepresentable := true
	for i := 0; i < tparams.Len(); i++ {
		tparam := tparams.At(i)
		goArg, representable := checkerTypeToGoTypeWithContext(args[i], goTypeContext)
		if representable {
			goArgs[i] = goArg
		} else {
			allRepresentable = false
			if constraint, ok := tparam.Constraint().Underlying().(*types.Interface); ok && !constraint.Empty() {
				legacy := fmt.Sprintf("Type argument %s cannot be validated against Go constraint %s", args[i], tparam.Constraint())
				c.addDiagnostic(goConstraintDiagnostic{Argument: args[i], Constraint: tparam.Constraint().String(), Span: constraintSpan(i), LegacyMessage: legacy, Unvalidated: true}.build())
				return nil, nil, false
			}
		}
		bindings[tparam] = args[i]
	}
	if allRepresentable {
		// Instantiate substitutes every binding into the constraints before
		// verifying them, so interdependent shapes (`S ~[]E`) validate against
		// the solved element types.
		if _, err := types.Instantiate(types.NewContext(), sig, goArgs, true); err != nil {
			index := 0
			var argErr *types.ArgumentError
			if errors.As(err, &argErr) {
				index = argErr.Index
			}
			tparam := tparams.At(index)
			legacy := fmt.Sprintf("Type argument %s does not satisfy Go constraint %s", args[index], tparam.Constraint())
			c.addDiagnostic(goConstraintDiagnostic{Argument: args[index], Constraint: tparam.Constraint().String(), Span: constraintSpan(index), LegacyMessage: legacy, Expected: cConstraintExpectation(tparam.Constraint())}.build())
			return nil, nil, false
		}
	} else {
		// An unrepresentable sibling binding must not disable validation for
		// the representable arguments: check each one against its own
		// constraint. Interdependent constraint shapes fall back to this
		// weaker per-parameter check.
		for i := 0; i < tparams.Len(); i++ {
			if goArgs[i] == nil {
				continue
			}
			tparam := tparams.At(i)
			constraint, ok := tparam.Constraint().Underlying().(*types.Interface)
			if !ok || constraint.Empty() {
				continue
			}
			if !types.Satisfies(goArgs[i], constraint) {
				legacy := fmt.Sprintf("Type argument %s does not satisfy Go constraint %s", args[i], tparam.Constraint())
				c.addDiagnostic(goConstraintDiagnostic{Argument: args[i], Constraint: tparam.Constraint().String(), Span: constraintSpan(i), LegacyMessage: legacy, Expected: cConstraintExpectation(tparam.Constraint())}.build())
				return nil, nil, false
			}
		}
	}
	// c::list reads C memory as its element type, so that type must be one
	// C holds; Go's constraints cannot say so (ADR 0094).
	if isCListFunction(goFn) && len(args) == 1 && !cArrayElement(args[0]) {
		legacy := fmt.Sprintf("c::list cannot read %s from C", args[0])
		c.addDiagnostic(goConstraintDiagnostic{Argument: args[0], Span: constraintSpan(0), LegacyMessage: legacy, Expected: cArrayElementExpectation}.build())
		return nil, nil, false
	}

	fnDef, reason := functionDefFromGoSignatureBound(name, sig, bindings)
	if reason != "" {
		qualified := modName + "::" + name
		legacy := fmt.Sprintf("Unsupported Go function %s: %s", qualified, reason)
		c.addDiagnostic(unsupportedGoEntityDiagnostic{Kind: "function", Name: qualified, Reason: reason, Span: c.sourceSpan(s.GetLocation()), LegacyMessage: legacy}.build())
		return nil, nil, false
	}
	return fnDef, args, goSignatureHasPointerResult(sig, fnDef.ReturnType)
}

// goSignatureHasPointerResult reports whether the instantiated Go call
// actually returns a raw Go pointer that Ard represents as `mut T`. It is
// derived from the Go signature, not the Ard result type, so value-returning
// instantiations (e.g. Identity[T] echoing a dereferenced mut argument) are
// not misclassified as references.
func goSignatureHasPointerResult(sig *types.Signature, ret Type) bool {
	if _, ok := ret.(*MutableRef); !ok {
		return false
	}
	if sig.Results().Len() != 1 {
		return false
	}
	_, isPointer := sig.Results().At(0).Type().(*types.Pointer)
	return isPointer
}

// functionDefFromGoSignatureBound maps a generic Go signature to an Ard
// FunctionDef with every type parameter replaced by its bound Ard type. It
// mirrors functionDefFromGoSignature, including the repeated variadic element
// rule and the (T, error) / (T, bool) result adaptations.
func functionDefFromGoSignatureBound(name string, sig *types.Signature, bindings goTypeParamBindings) (*FunctionDef, string) {
	params := make([]Parameter, 0, sig.Params().Len())
	for i := 0; i < sig.Params().Len(); i++ {
		param := sig.Params().At(i)
		goType := param.Type()
		mutable := false
		foreignABI := ForeignParameterExact
		variadic := false
		if sig.Variadic() && i == sig.Params().Len()-1 {
			slice, ok := goType.(*types.Slice)
			if !ok {
				return nil, fmt.Sprintf("variadic parameter %d is not a slice", i+1)
			}
			goType = slice.Elem()
			variadic = true
		}
		if _, ok := goType.Underlying().(*types.Slice); ok {
			mutable = true
			foreignABI = ForeignParameterDescriptorValue
		} else if _, ok := goType.Underlying().(*types.Map); ok {
			mutable = true
			foreignABI = ForeignParameterDescriptorValue
		}
		ardType, reason := boundTypeFromGo(goType, sig.TypeParams(), bindings)
		if reason != "" {
			return nil, fmt.Sprintf("parameter %d has unsupported type %s: %s", i+1, goType.String(), reason)
		}
		if _, callback := ardType.(*FunctionDef); callback {
			ardType = normalizeGoSliceResultType(ardType)
		}
		if !isReferenceType(ardType) && isDescriptorBoundaryArdType(ardType) {
			// A descriptor-shaped instantiation is an explicit-reference-
			// required boundary, matching non-generic Go slice/map parameters
			// (ADR 0057).
			mutable = true
			foreignABI = ForeignParameterDescriptorValue
			ardType = MakeMutableRef(ardType)
		}
		paramName := param.Name()
		if paramName == "" {
			paramName = fmt.Sprintf("arg%d", i+1)
		}
		params = append(params, Parameter{Name: paramName, Type: ardType, Mutable: mutable, ForeignABI: foreignABI, Variadic: variadic})
	}

	ret, reason := boundReturnTypeFromGo(sig.Results(), sig.TypeParams(), bindings)
	if reason != "" {
		return nil, reason
	}
	return &FunctionDef{Name: name, Parameters: params, ReturnType: ret, ForeignResultShape: foreignResultShape(sig.Results())}, ""
}

func boundReturnTypeFromGo(results *types.Tuple, tparams *types.TypeParamList, bindings goTypeParamBindings) (Type, string) {
	switch results.Len() {
	case 0:
		return Void, ""
	case 1:
		if isGoError(results.At(0).Type()) {
			return MakeResult(Void, BuiltinError), ""
		}
		value, reason := boundTypeFromGo(results.At(0).Type(), tparams, bindings)
		if reason != "" {
			return nil, reason
		}
		return normalizeGoSliceResultType(value), ""
	case 2:
		if isGoError(results.At(1).Type()) {
			val, reason := boundTypeFromGo(results.At(0).Type(), tparams, bindings)
			if reason != "" {
				return nil, fmt.Sprintf("result 1 has unsupported type %s: %s", results.At(0).Type().String(), reason)
			}
			if _, ok := val.(*MutableRef); ok {
				return nil, "mut results inside Result are not supported yet"
			}
			return MakeResult(normalizeGoSliceResultType(val), BuiltinError), ""
		}
		if isGoBool(results.At(1).Type()) {
			val, reason := boundTypeFromGo(results.At(0).Type(), tparams, bindings)
			if reason != "" {
				return nil, fmt.Sprintf("result 1 has unsupported type %s: %s", results.At(0).Type().String(), reason)
			}
			if _, ok := val.(*MutableRef); ok {
				return nil, "mut results inside Maybe are not supported yet"
			}
			return MakeMaybe(normalizeGoSliceResultType(val)), ""
		}
	}
	if tuple, reason, ok := tupleReturnTypeFromGo(results, results, func(i int) (Type, string) {
		element, reason := boundTypeFromGo(results.At(i).Type(), tparams, bindings)
		if reason != "" {
			return nil, reason
		}
		if _, ok := element.(*MutableRef); ok {
			return nil, "mut results inside a tuple are not supported yet"
		}
		return normalizeGoSliceResultType(element), ""
	}); ok {
		return tuple, reason
	}
	return nil, fmt.Sprintf("unsupported result shape %s", results.String())
}

// normalizeGoSliceResultType preserves the ordinary Go-import rule that slice
// results become Ard lists. A type parameter may have been inferred from an
// input Slice<T>, but a foreign result is a complete returned descriptor, not
// an Ard-created fixed-length view.
func containsArdSlice(t Type) bool {
	switch value := t.(type) {
	case *Slice:
		return true
	case *List:
		return containsArdSlice(value.Of())
	case *FixedArray:
		return containsArdSlice(value.Of())
	case *Map:
		return containsArdSlice(value.Key()) || containsArdSlice(value.Value())
	case *Maybe:
		return containsArdSlice(value.Of())
	case *Result:
		return containsArdSlice(value.Val()) || containsArdSlice(value.Err())
	case *Tuple:
		return value.anyElement(containsArdSlice)
	case *Chan:
		return containsArdSlice(value.Of())
	case *Receiver:
		return containsArdSlice(value.Of())
	case *Sender:
		return containsArdSlice(value.Of())
	case *FunctionDef:
		for _, param := range value.Parameters {
			if containsArdSlice(param.Type) {
				return true
			}
		}
		return containsArdSlice(value.ReturnType)
	case *ForeignType:
		for _, arg := range value.TypeArgs {
			if containsArdSlice(arg) {
				return true
			}
		}
	}
	return false
}

func normalizeGoSliceResultType(t Type) Type {
	switch value := t.(type) {
	case *Slice:
		return MakeList(normalizeGoSliceResultType(value.Of()))
	case *List:
		return MakeList(normalizeGoSliceResultType(value.Of()))
	case *FixedArray:
		return MakeFixedArray(normalizeGoSliceResultType(value.Of()), value.Len())
	case *Map:
		return MakeMap(normalizeGoSliceResultType(value.Key()), normalizeGoSliceResultType(value.Value()))
	case *Maybe:
		return MakeMaybe(normalizeGoSliceResultType(value.Of()))
	case *Result:
		return MakeResult(normalizeGoSliceResultType(value.Val()), normalizeGoSliceResultType(value.Err()))
	case *Tuple:
		return value.mapElements(normalizeGoSliceResultType)
	case *Chan:
		return MakeChan(normalizeGoSliceResultType(value.Of()))
	case *Receiver:
		return MakeReceiver(normalizeGoSliceResultType(value.Of()))
	case *Sender:
		return MakeSender(normalizeGoSliceResultType(value.Of()))
	case *Union:
		members := make([]Type, len(value.Types))
		for i, member := range value.Types {
			members[i] = normalizeGoSliceResultType(member)
		}
		return &Union{Name: value.Name, ModulePath: value.ModulePath, Types: members, MemberNames: copyUnionMemberNames(value), Private: value.Private}
	case *ForeignType:
		args := make([]Type, len(value.TypeArgs))
		for i, arg := range value.TypeArgs {
			args[i] = normalizeGoSliceResultType(arg)
		}
		return foreignTypeWithArgs(value, args)
	case *FunctionDef:
		copy := *value
		copy.Parameters = append([]Parameter(nil), value.Parameters...)
		copy.ReturnType = normalizeGoSliceResultType(value.ReturnType)
		return &copy
	default:
		return t
	}
}

// boundTypeFromGo maps a Go type that may mention type parameters to an Ard
// type, substituting bound Ard types for the parameters. Types that do not
// mention any type parameter map through the ordinary rules.
func boundTypeFromGo(t types.Type, tparams *types.TypeParamList, bindings goTypeParamBindings) (Type, string) {
	if !goTypeMentionsTypeParam(t, tparams) {
		if _, ok := t.(*types.TypeParam); !ok {
			return typeFromGo(t)
		}
	}
	switch typ := t.(type) {
	case *types.TypeParam:
		if bound, ok := bindings[typ]; ok {
			return bound, ""
		}
		return nil, fmt.Sprintf("type parameter %s requires instantiation", typ.Obj().Name())
	case *types.Named:
		if typ.TypeArgs() == nil || typ.TypeArgs().Len() == 0 {
			return typeFromGo(typ)
		}
		args := make([]Type, typ.TypeArgs().Len())
		for i := 0; i < typ.TypeArgs().Len(); i++ {
			arg, reason := boundTypeFromGo(typ.TypeArgs().At(i), tparams, bindings)
			if reason != "" {
				return nil, fmt.Sprintf("generic argument %d %s", i+1, reason)
			}
			args[i] = arg
		}
		if signature, ok := typ.Underlying().(*types.Signature); ok {
			origin := typ.Origin()
			originParams := origin.TypeParams()
			goArgs := make([]types.Type, len(args))
			context := newCheckerGoTypeContext()
			for i, arg := range args {
				converted, ok := checkerTypeToGoTypeWithContext(arg, context)
				if hasGenericsInType(arg) {
					ok = false
				}
				if !ok {
					if !hasGenericsInType(arg) && originParams != nil && i < originParams.Len() {
						if constraint, ok := originParams.At(i).Constraint().Underlying().(*types.Interface); ok && !constraint.Empty() {
							return nil, fmt.Sprintf("generic argument %d %s cannot be validated against Go constraint %s", i+1, arg, originParams.At(i).Constraint())
						}
					}
					converted = types.NewNamed(
						types.NewTypeName(0, nil, fmt.Sprintf("ArdTypeArgument%d", i), nil),
						types.NewStruct(nil, nil),
						nil,
					)
				}
				goArgs[i] = converted
			}
			instantiated, err := types.Instantiate(types.NewContext(), origin, goArgs, true)
			if err != nil {
				return nil, fmt.Sprintf("generic named function %s cannot be instantiated: %s", typ.String(), err)
			}
			instNamed, ok := instantiated.(*types.Named)
			if !ok {
				return nil, fmt.Sprintf("generic named function %s did not produce a named Go type", typ.String())
			}
			instSignature, ok := instNamed.Underlying().(*types.Signature)
			if !ok {
				return nil, fmt.Sprintf("generic named function %s lost its signature", typ.String())
			}
			fn, reason := boundFunctionDefFromGoCallbackSignature(typ.Obj().Name(), signature, instSignature, tparams, bindings)
			if reason != "" {
				return nil, reason
			}
			foreign, ok := foreignNamedTypeFromGo(instNamed, false, true).(*ForeignType)
			if !ok {
				return nil, fmt.Sprintf("generic named function %s is not supported yet", typ.String())
			}
			foreign.Underlying = fn
			foreign.TypeArgs = append([]Type(nil), args...)
			foreign.Methods = substituteInstantiatedGoMethodArgs(foreign.Methods, goArgs, args)
			foreign.PointerMethods = substituteInstantiatedGoMethodArgs(foreign.PointerMethods, goArgs, args)
			return foreign, ""
		}
		foreign, ok := foreignNamedTypeFromGo(typ.Origin(), false, true).(*ForeignType)
		if !ok {
			return nil, fmt.Sprintf("generic named type %s is not supported yet", typ.String())
		}
		return foreignTypeWithArgs(foreign, args), ""
	case *types.Pointer:
		bound, reason := boundTypeFromGo(typ.Elem(), tparams, bindings)
		if reason != "" {
			return nil, "pointer element " + reason
		}
		mutable, reason := mutableBoundType(bound)
		if reason != "" {
			return nil, reason
		}
		return mutable, ""
	case *types.Slice:
		elem, reason := boundTypeFromGo(typ.Elem(), tparams, bindings)
		if reason != "" {
			return nil, "slice element " + reason
		}
		return MakeList(elem), ""
	case *types.Map:
		key, reason := boundTypeFromGo(typ.Key(), tparams, bindings)
		if reason != "" {
			return nil, "map key " + reason
		}
		value, reason := boundTypeFromGo(typ.Elem(), tparams, bindings)
		if reason != "" {
			return nil, "map value " + reason
		}
		return MakeMap(key, value), ""
	case *types.Chan:
		elem, reason := boundTypeFromGo(typ.Elem(), tparams, bindings)
		if reason != "" {
			return nil, "channel element " + reason
		}
		switch typ.Dir() {
		case types.SendRecv:
			return MakeChan(elem), ""
		case types.RecvOnly:
			return MakeReceiver(elem), ""
		case types.SendOnly:
			return MakeSender(elem), ""
		default:
			return nil, "unsupported channel direction"
		}
	case *types.Signature:
		return boundFunctionDefFromGoCallbackSignature("<function>", typ, typ, tparams, bindings)
	}
	return nil, fmt.Sprintf("generic type %s is not supported yet", t.String())
}

// boundFunctionDefFromGoCallbackSignature maps a generic Go callback
// signature after substituting its Ard type arguments. It preserves the same
// conversion-free result ABI rules as functionDefFromGoCallbackSignature.
func boundFunctionDefFromGoCallbackSignature(name string, sig, instantiated *types.Signature, tparams *types.TypeParamList, bindings goTypeParamBindings) (*FunctionDef, string) {
	params := make([]Parameter, 0, sig.Params().Len())
	for i := 0; i < sig.Params().Len(); i++ {
		goParamType := sig.Params().At(i).Type()
		variadic := sig.Variadic() && i == sig.Params().Len()-1
		if variadic {
			slice, ok := goParamType.(*types.Slice)
			if !ok {
				return nil, fmt.Sprintf("variadic callback parameter %d is not a slice", i+1)
			}
			goParamType = slice.Elem()
		}
		param, reason := boundTypeFromGo(goParamType, tparams, bindings)
		if reason != "" {
			return nil, fmt.Sprintf("callback parameter %d %s", i+1, reason)
		}
		if containsArdSlice(param) {
			return nil, fmt.Sprintf("callback parameter %d resolves to Slice; generic Go callback slice parameters are not supported", i+1)
		}
		if variadic && isDescriptorBoundaryArdType(param) {
			return nil, fmt.Sprintf("variadic callback parameter %d resolves to a descriptor element requiring an unsupported call adapter", i+1)
		}
		paramName := sig.Params().At(i).Name()
		if paramName == "" {
			paramName = fmt.Sprintf("arg%d", i+1)
		}
		params = append(params, Parameter{Name: paramName, Type: param, Variadic: variadic})
	}

	ret, reason := boundCallbackReturnTypeFromGo(sig.Results(), instantiated.Results(), tparams, bindings)
	if reason != "" {
		return nil, reason
	}
	return &FunctionDef{Name: name, Parameters: params, ReturnType: ret}, ""
}

func boundCallbackReturnTypeFromGo(results, instantiated *types.Tuple, tparams *types.TypeParamList, bindings goTypeParamBindings) (Type, string) {
	if results.Len() != instantiated.Len() {
		return nil, "instantiated callback result shape does not match its generic declaration"
	}
	switch results.Len() {
	case 0:
		return Void, ""
	case 1:
		resultType := results.At(0).Type()
		instantiatedResult := instantiated.At(0).Type()
		// Result adaptation follows the declared Go signature. A generic
		// value result instantiated with error remains an ordinary Error.
		if isGoError(resultType) {
			return MakeResult(Void, BuiltinError), ""
		}
		if isGoEmptyStruct(types.Unalias(instantiatedResult)) {
			return nil, "callback result struct{} requires an ABI adapter"
		}
		result, reason := boundTypeFromGo(resultType, tparams, bindings)
		if reason != "" {
			return nil, "callback result " + reason
		}
		return result, ""
	case 2:
		declaredSecond := results.At(1).Type()
		instantiatedSecond := instantiated.At(1).Type()
		// Error convention adaptation is declaration-sensitive. Preserve the
		// existing instantiated-bool comma-ok behavior for generic callbacks.
		if !isGoError(declaredSecond) && !isGoBool(instantiatedSecond) {
			break
		}
		first := results.At(0).Type()
		if isGoEmptyStruct(types.Unalias(instantiated.At(0).Type())) {
			return nil, "callback result 1 struct{} requires an ABI adapter"
		}
		value, reason := boundTypeFromGo(first, tparams, bindings)
		if reason != "" {
			return nil, fmt.Sprintf("callback result 1 %s", reason)
		}
		if isGoError(declaredSecond) {
			return MakeResult(value, BuiltinError), ""
		}
		return MakeMaybe(value), ""
	}
	// Remaining multi-result shapes are tuples (ADR 0077).
	if tuple, reason, ok := tupleReturnTypeFromGo(results, instantiated, func(i int) (Type, string) {
		return boundTypeFromGo(results.At(i).Type(), tparams, bindings)
	}); ok {
		if reason != "" {
			return nil, "callback " + reason
		}
		return tuple, ""
	}
	return nil, fmt.Sprintf("callback multi-result shape %s is not supported yet", results.String())
}

// isDescriptorBoundaryArdType reports whether an instantiated parameter type
// is a slice/map descriptor at the Go boundary.
func isDescriptorBoundaryArdType(t Type) bool {
	switch typ := t.(type) {
	case *List, *Slice, *Map:
		return true
	case *ForeignType:
		return !typ.Pointer && (typ.Elem != nil || (typ.MapKey != nil && typ.MapValue != nil))
	}
	return false
}

// mutableBoundType maps a Go `*T` result/parameter whose type parameter is
// bound to an Ard type. Foreign named types use their first-class pointer
// form. An Ard struct becomes a mutable reference: the Go pointer is live
// shared storage, so the binding lowers to a pointer-backed local.
func mutableBoundType(bound Type) (Type, string) {
	if foreign, ok := bound.(*ForeignType); ok {
		if foreign.Pointer {
			return foreign, ""
		}
		if pointer := foreign.PointerForm(); pointer != nil {
			return pointer, ""
		}
		return nil, fmt.Sprintf("Go type %s has no pointer form", foreign)
	}
	if strct, ok := bound.(*StructDef); ok {
		return MakeMutableRef(strct), ""
	}
	return nil, fmt.Sprintf("pointer to %s is not supported yet", bound)
}

// descriptorShapedTypeParam reports whether a Go type parameter's constraint
// admits exclusively slice/map shapes (`S ~[]E`, the map equivalent, or their
// named forms). Such parameters preclassify as explicit-reference-required
// descriptor boundaries before argument inference (ADR 0057). Mixed type sets
// have no core type and are not preclassified.
func descriptorShapedTypeParam(tp *types.TypeParam) bool {
	core := constraintCoreType(tp)
	if core == nil {
		return false
	}
	switch core.(type) {
	case *types.Slice, *types.Map:
		return true
	}
	return false
}

// constraintCoreType computes a type parameter's core type: the single
// underlying type shared by every term of its constraint's type set, or nil
// when the set is empty or mixed. This mirrors the Go spec's core-type rule
// used by constraint type inference.
func constraintCoreType(tp *types.TypeParam) types.Type {
	iface, ok := tp.Constraint().Underlying().(*types.Interface)
	if !ok {
		return nil
	}
	var core types.Type
	var collect func(iface *types.Interface) bool
	collect = func(iface *types.Interface) bool {
		for i := 0; i < iface.NumEmbeddeds(); i++ {
			switch embedded := iface.EmbeddedType(i).(type) {
			case *types.Union:
				for j := 0; j < embedded.Len(); j++ {
					underlying := embedded.Term(j).Type().Underlying()
					if core == nil {
						core = underlying
					} else if !types.Identical(core, underlying) {
						return false
					}
				}
			case *types.Interface:
				if !collect(embedded) {
					return false
				}
			default:
				if nested, ok := embedded.Underlying().(*types.Interface); ok {
					if !collect(nested) {
						return false
					}
					continue
				}
				underlying := embedded.Underlying()
				if core == nil {
					core = underlying
				} else if !types.Identical(core, underlying) {
					return false
				}
			}
		}
		return true
	}
	if !collect(iface) {
		return nil
	}
	return core
}

// inferGoFuncTypeArgs unifies a generic Go parameter type against the Ard type
// of a supplied argument, recording inferred bindings. It returns false when a
// conflict is found (the caller reports the diagnostic).
func inferGoFuncTypeArgs(pattern types.Type, actual Type, tparams *types.TypeParamList, inferred []Type, inferredSpans []SourceSpan, currentSpan SourceSpan) (bool, *types.TypeParam, Type, Type, SourceSpan) {
	// A reference argument's contribution depends on the destination's shape
	// (ADR 0057): descriptor-shaped syntax and constraints infer from the
	// referent and project the descriptor; a bare type parameter binds the
	// reference's static boundary representation; pointer syntax unifies the
	// pointee against the referent.
	if ref, ok := actual.(*MutableRef); ok {
		switch p := pattern.(type) {
		case *types.TypeParam:
			if descriptorShapedTypeParam(p) {
				actual = ref.Of()
			}
		case *types.Slice, *types.Map:
			actual = ref.Of()
		case *types.Pointer:
			return inferGoFuncTypeArgs(p.Elem(), ref.Of(), tparams, inferred, inferredSpans, currentSpan)
		default:
			actual = ref.Of()
		}
	}
	switch pattern := pattern.(type) {
	case *types.TypeParam:
		if actual == nil || IsInvalid(actual) || containsInferenceWildcardTypeVar(actual) {
			return true, nil, nil, nil, SourceSpan{}
		}
		for i := 0; i < tparams.Len(); i++ {
			if tparams.At(i) != pattern {
				continue
			}
			if inferred[i] != nil && !validationEqualTypes(inferred[i], actual) {
				return false, pattern, inferred[i], actual, inferredSpans[i]
			}
			if inferred[i] == nil {
				inferredSpans[i] = currentSpan
			}
			inferred[i] = actual
			return true, nil, nil, nil, SourceSpan{}
		}
	case *types.Slice:
		switch sequence := actual.(type) {
		case *List:
			return inferGoFuncTypeArgs(pattern.Elem(), sequence.Of(), tparams, inferred, inferredSpans, currentSpan)
		case *Slice:
			return inferGoFuncTypeArgs(pattern.Elem(), sequence.Of(), tparams, inferred, inferredSpans, currentSpan)
		}
	case *types.Map:
		if m, ok := actual.(*Map); ok {
			if ok, tp, prev, current, span := inferGoFuncTypeArgs(pattern.Key(), m.Key(), tparams, inferred, inferredSpans, currentSpan); !ok {
				return false, tp, prev, current, span
			}
			return inferGoFuncTypeArgs(pattern.Elem(), m.Value(), tparams, inferred, inferredSpans, currentSpan)
		}
	case *types.Pointer:
		if foreign, ok := actual.(*ForeignType); ok && foreign.Pointer {
			if value := foreign.ValueForm(); value != nil {
				return inferGoFuncTypeArgs(pattern.Elem(), value, tparams, inferred, inferredSpans, currentSpan)
			}
		}
	case *types.Named:
		if sig, ok := pattern.Underlying().(*types.Signature); ok {
			return inferGoFuncTypeArgsFromSignature(sig, actual, tparams, inferred, inferredSpans, currentSpan)
		}
	case *types.Signature:
		return inferGoFuncTypeArgsFromSignature(pattern, actual, tparams, inferred, inferredSpans, currentSpan)
	}
	return true, nil, nil, nil, SourceSpan{}
}

func inferGoFuncTypeArgsFromSignature(sig *types.Signature, actual Type, tparams *types.TypeParamList, inferred []Type, inferredSpans []SourceSpan, currentSpan SourceSpan) (bool, *types.TypeParam, Type, Type, SourceSpan) {
	var actualFn *FunctionDef
	switch fn := derefType(actual).(type) {
	case *FunctionDef:
		actualFn = fn
	case *ForeignType:
		if underlying, ok := fn.Underlying.(*FunctionDef); ok {
			actualFn = underlying
		}
	}
	if actualFn == nil {
		return true, nil, nil, nil, SourceSpan{}
	}
	if sig.Params().Len() == len(actualFn.Parameters) {
		for i := 0; i < sig.Params().Len(); i++ {
			paramPattern := sig.Params().At(i).Type()
			if sig.Variadic() && i == sig.Params().Len()-1 {
				if slice, ok := paramPattern.(*types.Slice); ok && actualFn.Parameters[i].Variadic {
					paramPattern = slice.Elem()
				}
			}
			if ok, tp, prev, current, span := inferGoFuncTypeArgs(paramPattern, actualFn.Parameters[i].Type, tparams, inferred, inferredSpans, currentSpan); !ok {
				return false, tp, prev, current, span
			}
		}
	}
	return inferGoFuncTypeArgsFromResults(sig.Results(), actualFn.ReturnType, tparams, inferred, inferredSpans, currentSpan)
}

func inferGoFuncTypeArgsFromResults(results *types.Tuple, actualRet Type, tparams *types.TypeParamList, inferred []Type, inferredSpans []SourceSpan, currentSpan SourceSpan) (bool, *types.TypeParam, Type, Type, SourceSpan) {
	if actualRet == nil || IsInvalid(actualRet) {
		return true, nil, nil, nil, SourceSpan{}
	}
	isCompatibleGoResultErr := func(errType Type) bool {
		if IsBuiltinError(errType) {
			return true
		}
		if tv, ok := derefType(errType).(*TypeVar); ok && tv.actual == nil {
			return true
		}
		return false
	}
	switch results.Len() {
	case 0:
		return true, nil, nil, nil, SourceSpan{}
	case 1:
		if isGoError(results.At(0).Type()) {
			return true, nil, nil, nil, SourceSpan{}
		}
		return inferGoFuncTypeArgs(results.At(0).Type(), actualRet, tparams, inferred, inferredSpans, currentSpan)
	case 2:
		if isGoError(results.At(1).Type()) {
			if res, ok := derefType(actualRet).(*Result); ok && isCompatibleGoResultErr(res.Err()) {
				return inferGoFuncTypeArgs(results.At(0).Type(), res.Val(), tparams, inferred, inferredSpans, currentSpan)
			}
			return true, nil, nil, nil, SourceSpan{}
		}
		if isGoBool(results.At(1).Type()) {
			if maybe, ok := derefType(actualRet).(*Maybe); ok {
				return inferGoFuncTypeArgs(results.At(0).Type(), maybe.Of(), tparams, inferred, inferredSpans, currentSpan)
			}
			return true, nil, nil, nil, SourceSpan{}
		}
		if tup, ok := derefType(actualRet).(*Tuple); ok && len(tup.Elements()) == 2 {
			for i := 0; i < 2; i++ {
				if ok, tp, prev, current, span := inferGoFuncTypeArgs(results.At(i).Type(), tup.Elements()[i], tparams, inferred, inferredSpans, currentSpan); !ok {
					return false, tp, prev, current, span
				}
			}
		}
		return true, nil, nil, nil, SourceSpan{}
	default:
		if isGoError(results.At(results.Len() - 1).Type()) {
			if res, ok := derefType(actualRet).(*Result); ok && isCompatibleGoResultErr(res.Err()) {
				if tup, ok := derefType(res.Val()).(*Tuple); ok && len(tup.Elements()) == results.Len()-1 {
					for i := 0; i < len(tup.Elements()); i++ {
						if ok, tp, prev, current, span := inferGoFuncTypeArgs(results.At(i).Type(), tup.Elements()[i], tparams, inferred, inferredSpans, currentSpan); !ok {
							return false, tp, prev, current, span
						}
					}
				}
			}
			return true, nil, nil, nil, SourceSpan{}
		}
		if tup, ok := derefType(actualRet).(*Tuple); ok && len(tup.Elements()) == results.Len() {
			for i := 0; i < len(tup.Elements()); i++ {
				if ok, tp, prev, current, span := inferGoFuncTypeArgs(results.At(i).Type(), tup.Elements()[i], tparams, inferred, inferredSpans, currentSpan); !ok {
					return false, tp, prev, current, span
				}
			}
		}
		return true, nil, nil, nil, SourceSpan{}
	}
}

func containsInferenceWildcardTypeVar(t Type) bool {
	return containsInferenceWildcardTypeVarSeen(t, map[Type]struct{}{})
}

func containsInferenceWildcardTypeVarSeen(t Type, seen map[Type]struct{}) bool {
	if t == nil {
		return false
	}
	t = derefType(t)
	if _, ok := seen[t]; ok {
		return false
	}
	seen[t] = struct{}{}
	switch typ := t.(type) {
	case *TypeVar:
		return inferenceWildcardTypeVar(typ)
	case *MutableRef:
		return containsInferenceWildcardTypeVarSeen(typ.Of(), seen)
	case *List:
		return containsInferenceWildcardTypeVarSeen(typ.Of(), seen)
	case *Slice:
		return containsInferenceWildcardTypeVarSeen(typ.Of(), seen)
	case *FixedArray:
		return containsInferenceWildcardTypeVarSeen(typ.Of(), seen)
	case *Map:
		return containsInferenceWildcardTypeVarSeen(typ.Key(), seen) || containsInferenceWildcardTypeVarSeen(typ.Value(), seen)
	case *Maybe:
		return containsInferenceWildcardTypeVarSeen(typ.Of(), seen)
	case *Result:
		return containsInferenceWildcardTypeVarSeen(typ.Val(), seen) || containsInferenceWildcardTypeVarSeen(typ.Err(), seen)
	case *Tuple:
		for _, elem := range typ.Elements() {
			if containsInferenceWildcardTypeVarSeen(elem, seen) {
				return true
			}
		}
	case *Chan:
		return containsInferenceWildcardTypeVarSeen(typ.Of(), seen)
	case *Receiver:
		return containsInferenceWildcardTypeVarSeen(typ.Of(), seen)
	case *Sender:
		return containsInferenceWildcardTypeVarSeen(typ.Of(), seen)
	case *StructDef:
		for _, arg := range typ.TypeArgs {
			if containsInferenceWildcardTypeVarSeen(arg, seen) {
				return true
			}
		}
	case *ForeignType:
		for _, arg := range typ.TypeArgs {
			if containsInferenceWildcardTypeVarSeen(arg, seen) {
				return true
			}
		}
	case *FunctionDef:
		for _, param := range typ.Parameters {
			if containsInferenceWildcardTypeVarSeen(param.Type, seen) {
				return true
			}
		}
		return containsInferenceWildcardTypeVarSeen(typ.ReturnType, seen)
	case *Union:
		for _, member := range typ.Types {
			if containsInferenceWildcardTypeVarSeen(member, seen) {
				return true
			}
		}
	}
	return false
}
