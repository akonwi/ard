package checker

import (
	"errors"
	"fmt"
	"strings"

	"github.com/akonwi/ard/compiler/parse"
)

type DiagnosticKind string

const (
	Error DiagnosticKind = "error"
	Warn  DiagnosticKind = "warn"
)

type DiagnosticCode string

const (
	DiagnosticCodeParseError                    DiagnosticCode = "parse_error"
	DiagnosticCodeTypeMismatch                  DiagnosticCode = "type_mismatch"
	DiagnosticCodeDuplicateDeclaration          DiagnosticCode = "duplicate_declaration"
	DiagnosticCodeDuplicateFieldDeclaration     DiagnosticCode = "duplicate_field_declaration"
	DiagnosticCodeUnknownAttribute              DiagnosticCode = "unknown_attribute"
	DiagnosticCodeDuplicateAttribute            DiagnosticCode = "duplicate_attribute"
	DiagnosticCodeInvalidAttributeArgument      DiagnosticCode = "invalid_attribute_argument"
	DiagnosticCodeDuplicateJSONFieldName        DiagnosticCode = "duplicate_json_field_name"
	DiagnosticCodeDuplicateImport               DiagnosticCode = "duplicate_import"
	DiagnosticCodeUnknownPlatform               DiagnosticCode = "unknown_platform"
	DiagnosticCodePlatformOverlap               DiagnosticCode = "platform_overlap"
	DiagnosticCodePlatformSignatureMismatch     DiagnosticCode = "platform_signature_mismatch"
	DiagnosticCodePlatformSibling               DiagnosticCode = "platform_sibling"
	DiagnosticCodeUndefinedMember               DiagnosticCode = "undefined_member"
	DiagnosticCodeUndefinedName                 DiagnosticCode = "undefined_name"
	DiagnosticCodeUndefinedType                 DiagnosticCode = "undefined_type"
	DiagnosticCodeExpectedType                  DiagnosticCode = "expected_type"
	DiagnosticCodeExpectedValue                 DiagnosticCode = "expected_value"
	DiagnosticCodeUndefinedTrait                DiagnosticCode = "undefined_trait"
	DiagnosticCodeUndefinedModule               DiagnosticCode = "undefined_module"
	DiagnosticCodeUndefinedNamespace            DiagnosticCode = "undefined_namespace"
	DiagnosticCodeUnknownField                  DiagnosticCode = "unknown_field"
	DiagnosticCodeUndefinedQualifiedMember      DiagnosticCode = "undefined_qualified_member"
	DiagnosticCodeUndefinedGoFunction           DiagnosticCode = "undefined_go_function"
	DiagnosticCodeUndefinedEnumVariant          DiagnosticCode = "undefined_enum_variant"
	DiagnosticCodeInvalidStaticMember           DiagnosticCode = "invalid_static_member"
	DiagnosticCodeNotAStruct                    DiagnosticCode = "not_a_struct"
	DiagnosticCodeImmutableAssignment           DiagnosticCode = "immutable_assignment"
	DiagnosticCodeIncorrectArgumentType         DiagnosticCode = "incorrect_argument_type"
	DiagnosticCodeGoImportResolution            DiagnosticCode = "go_import_resolution"
	DiagnosticCodeCImportResolution             DiagnosticCode = "c_import_resolution"
	DiagnosticCodeCExportOutsideProgram         DiagnosticCode = "c_export_outside_program"
	DiagnosticCodeEmbedStaticArgument           DiagnosticCode = "embed_static_argument"
	DiagnosticCodeEmbedResource                 DiagnosticCode = "embed_resource"
	DiagnosticCodeEmbedTextUTF8                 DiagnosticCode = "embed_text_utf8"
	DiagnosticCodeImportResolution              DiagnosticCode = "import_resolution"
	DiagnosticCodeCircularImport                DiagnosticCode = "circular_import"
	DiagnosticCodeModuleLoadFailure             DiagnosticCode = "module_load_failure"
	DiagnosticCodeBuiltInTypeRedeclaration      DiagnosticCode = "built_in_type_redeclaration"
	DiagnosticCodeRecursiveTypeAlias            DiagnosticCode = "recursive_type_alias"
	DiagnosticCodeRecursiveStructLayout         DiagnosticCode = "recursive_struct_layout"
	DiagnosticCodeUnresolvedGeneric             DiagnosticCode = "unresolved_generic"
	DiagnosticCodeUnboundGenericTypeArg         DiagnosticCode = "unbound_generic_type_argument"
	DiagnosticCodeUnsupportedLocalGeneric       DiagnosticCode = "unsupported_local_generic_function"
	DiagnosticCodeNonGenericSpecialization      DiagnosticCode = "non_generic_type_specialization"
	DiagnosticCodeIncorrectTypeArgCount         DiagnosticCode = "incorrect_type_argument_count"
	DiagnosticCodeMissingTypeArguments          DiagnosticCode = "missing_type_arguments"
	DiagnosticCodeRecursiveGenericReference     DiagnosticCode = "recursive_generic_self_reference"
	DiagnosticCodeGenericInstantiationCycle     DiagnosticCode = "generic_instantiation_cycle"
	DiagnosticCodeMethodIntroducedGeneric       DiagnosticCode = "method_introduced_generic_parameter"
	DiagnosticCodeInvalidMapKeyType             DiagnosticCode = "invalid_map_key_type"
	DiagnosticCodePrivateTypeExposure           DiagnosticCode = "private_type_exposure"
	DiagnosticCodeMalformedTypeNode             DiagnosticCode = "internal_malformed_type_node"
	DiagnosticCodeBranchTypeMismatch            DiagnosticCode = "branch_type_mismatch"
	DiagnosticCodeNonExhaustiveValueIf          DiagnosticCode = "non_exhaustive_value_if"
	DiagnosticCodeInvalidDerefOperand           DiagnosticCode = "invalid_deref_operand"
	DiagnosticCodeInvalidVariadicSpread         DiagnosticCode = "invalid_variadic_spread"
	DiagnosticCodeNonAddressableBorrow          DiagnosticCode = "non_addressable_borrow"
	DiagnosticCodePointerToTrait                DiagnosticCode = "pointer_to_trait"
	DiagnosticCodePointerToPointer              DiagnosticCode = "pointer_to_pointer"
	DiagnosticCodeNonWritableAddress            DiagnosticCode = "non_writable_address"
	DiagnosticCodeReadOnlyPointerWrite          DiagnosticCode = "read_only_pointer_write"
	DiagnosticCodeRemovedPointerSyntax          DiagnosticCode = "removed_pointer_syntax"
	DiagnosticCodeValueInteriorMutation         DiagnosticCode = "value_interior_mutation"
	DiagnosticCodeWholeReferentAssignment       DiagnosticCode = "whole_referent_assignment"
	DiagnosticCodeReferenceDestination          DiagnosticCode = "reference_destination_requires_reference"
	DiagnosticCodeReferenceValueMaterialization DiagnosticCode = "reference_value_requires_deref"
	DiagnosticCodeUnsupportedMutableReference   DiagnosticCode = "unsupported_mutable_reference"
	DiagnosticCodeInvalidForeignPointerBinding  DiagnosticCode = "invalid_foreign_pointer_binding"
	DiagnosticCodeUnreachableReferentAssignment DiagnosticCode = "unreachable_referent_assignment"
	DiagnosticCodeForeignDescriptorRebinding    DiagnosticCode = "foreign_descriptor_rebinding"
	DiagnosticCodeReferenceRebinding            DiagnosticCode = "reference_rebinding"
	DiagnosticCodeGoConstantAssignment          DiagnosticCode = "go_constant_assignment"
	DiagnosticCodeNonAssignableStaticProperty   DiagnosticCode = "non_assignable_static_property"
	DiagnosticCodeNotCallable                   DiagnosticCode = "not_callable"
	DiagnosticCodeIncorrectArgumentCount        DiagnosticCode = "incorrect_argument_count"
	DiagnosticCodeMissingArgument               DiagnosticCode = "missing_argument"
	DiagnosticCodeUnknownNamedArgument          DiagnosticCode = "unknown_named_argument"
	DiagnosticCodeDuplicateArgument             DiagnosticCode = "duplicate_argument"
	DiagnosticCodeNamedArgumentsUnsupported     DiagnosticCode = "named_arguments_unsupported"
	DiagnosticCodeOwnershipMarker               DiagnosticCode = "ownership_marker"
	DiagnosticCodeInvalidCopy                   DiagnosticCode = "invalid_copy"
	DiagnosticCodeInvalidFunctionTypeArgs       DiagnosticCode = "invalid_function_type_arguments"
	DiagnosticCodeStaticFunctionNotTopLevel     DiagnosticCode = "static_function_not_top_level"
	DiagnosticCodeTestNotTopLevel               DiagnosticCode = "test_not_top_level"
	DiagnosticCodeTestParametersNotAllowed      DiagnosticCode = "test_parameters_not_allowed"
	DiagnosticCodeGenericTestNotAllowed         DiagnosticCode = "generic_test_not_allowed"
	DiagnosticCodeInvalidTestReturnType         DiagnosticCode = "invalid_test_return_type"
	DiagnosticCodeInvalidImplementationTarget   DiagnosticCode = "invalid_implementation_target"
	DiagnosticCodeUnexpectedImplMethod          DiagnosticCode = "unexpected_implementation_method"
	DiagnosticCodeImplParameterCount            DiagnosticCode = "implementation_parameter_count"
	DiagnosticCodeImplParameterMutability       DiagnosticCode = "implementation_parameter_mutability"
	DiagnosticCodeImplReceiverMutability        DiagnosticCode = "implementation_receiver_mutability"
	DiagnosticCodeImplReceiverConstraint        DiagnosticCode = "implementation_receiver_constraint"
	DiagnosticCodeImplReturnType                DiagnosticCode = "implementation_return_type"
	DiagnosticCodeMissingImplMethod             DiagnosticCode = "missing_implementation_method"
	DiagnosticCodeDuplicateMethod               DiagnosticCode = "duplicate_method"
	DiagnosticCodeAmbiguousTraitMethod          DiagnosticCode = "ambiguous_trait_method"
	DiagnosticCodeGoMethodFieldCollision        DiagnosticCode = "go_method_field_collision"
	DiagnosticCodeMutatingEnumMethod            DiagnosticCode = "mutating_enum_method"
	DiagnosticCodeEmptyEnum                     DiagnosticCode = "empty_enum"
	DiagnosticCodeDuplicateEnumVariant          DiagnosticCode = "duplicate_enum_variant"
	DiagnosticCodeInvalidEnumDiscriminant       DiagnosticCode = "invalid_enum_discriminant"
	DiagnosticCodeDuplicateEnumDiscriminant     DiagnosticCode = "duplicate_enum_discriminant"
	DiagnosticCodeUntypedEmptyList              DiagnosticCode = "untyped_empty_list"
	DiagnosticCodeUntypedEmptyMap               DiagnosticCode = "untyped_empty_map"
	DiagnosticCodeDuplicateStructLiteralField   DiagnosticCode = "duplicate_struct_literal_field"
	DiagnosticCodeMissingStructFields           DiagnosticCode = "missing_struct_fields"
	DiagnosticCodeInvalidStructTypeArgs         DiagnosticCode = "invalid_struct_type_arguments"
	DiagnosticCodeInvalidGoStructLiteral        DiagnosticCode = "invalid_go_struct_literal"
	DiagnosticCodeInvalidGoStructTypeArgs       DiagnosticCode = "invalid_go_struct_type_arguments"
	DiagnosticCodeInvalidGoFunctionTypeArgs     DiagnosticCode = "invalid_go_function_type_arguments"
	DiagnosticCodeConflictingGoTypeInference    DiagnosticCode = "conflicting_go_type_argument_inference"
	DiagnosticCodeGoTypeInferenceFailure        DiagnosticCode = "go_type_argument_inference_failure"
	DiagnosticCodeGoConstraintViolation         DiagnosticCode = "go_constraint_violation"
	DiagnosticCodeUnsupportedGoEntity           DiagnosticCode = "unsupported_go_entity"
	DiagnosticCodeGoTypeInstantiationFailure    DiagnosticCode = "go_type_instantiation_failure"
	DiagnosticCodeInvalidGoFunctionValue        DiagnosticCode = "invalid_go_function_value"
	DiagnosticCodeInvalidDefer                  DiagnosticCode = "invalid_defer"
	DiagnosticCodeTopLevelStatement             DiagnosticCode = "top_level_statement"
	DiagnosticCodeInvalidBreak                  DiagnosticCode = "invalid_break"
	DiagnosticCodeNonBooleanLoopCondition       DiagnosticCode = "non_boolean_loop_condition"
	DiagnosticCodeInvalidForInitializer         DiagnosticCode = "invalid_for_initializer"
	DiagnosticCodeInvalidForUpdate              DiagnosticCode = "invalid_for_update"
	DiagnosticCodeInvalidRange                  DiagnosticCode = "invalid_range"
	DiagnosticCodeUnsupportedIteration          DiagnosticCode = "unsupported_iteration"
	DiagnosticCodeInvalidUnaryOperator          DiagnosticCode = "invalid_unary_operator"
	DiagnosticCodeNotIndexable                  DiagnosticCode = "not_indexable"
	DiagnosticCodeInvalidArithmeticOperation    DiagnosticCode = "invalid_arithmetic_operation"
	DiagnosticCodeInvalidBitwiseOperation       DiagnosticCode = "invalid_bitwise_operation"
	DiagnosticCodeInvalidRelationalOperation    DiagnosticCode = "invalid_relational_operation"
	DiagnosticCodeInvalidEqualityOperation      DiagnosticCode = "invalid_equality_operation"
	DiagnosticCodeInvalidBooleanOperation       DiagnosticCode = "invalid_boolean_operation"
	DiagnosticCodeInvalidChainedComparison      DiagnosticCode = "invalid_chained_comparison"
	DiagnosticCodeNonBooleanIfCondition         DiagnosticCode = "non_boolean_if_condition"
	DiagnosticCodeInvalidMatchPattern           DiagnosticCode = "invalid_match_pattern"
	DiagnosticCodeDuplicateMatchArm             DiagnosticCode = "duplicate_match_arm"
	DiagnosticCodeNonExhaustiveMatch            DiagnosticCode = "non_exhaustive_match"
	DiagnosticCodeEmptyMatch                    DiagnosticCode = "empty_match"
	DiagnosticCodeEmptySelect                   DiagnosticCode = "empty_select"
	DiagnosticCodeUnreachableMatchArm           DiagnosticCode = "unreachable_match_arm"
	DiagnosticCodeInvalidMatchSubject           DiagnosticCode = "invalid_match_subject"
	DiagnosticCodeInvalidForeignTypePattern     DiagnosticCode = "invalid_foreign_type_pattern"
	DiagnosticCodeInvalidSelectArm              DiagnosticCode = "invalid_select_arm"
	DiagnosticCodeNonBooleanMatchCondition      DiagnosticCode = "non_boolean_match_condition"
	DiagnosticCodeInvalidTry                    DiagnosticCode = "invalid_try"
	DiagnosticCodeInvalidLiteral                DiagnosticCode = "invalid_literal"
	DiagnosticCodeNumericLiteralOverflow        DiagnosticCode = "numeric_literal_overflow"
	DiagnosticCodeDivisionByZero                DiagnosticCode = "division_by_zero"
	DiagnosticCodeInvalidConversion             DiagnosticCode = "invalid_conversion"
	DiagnosticCodeRedundantNullableVoid         DiagnosticCode = "redundant_nullable_void"
	DiagnosticCodeDiscardedBranchValue          DiagnosticCode = "discarded_branch_value"
	DiagnosticCodeInvalidTupleDestructuring     DiagnosticCode = "invalid_tuple_destructuring"
	DiagnosticCodeRedundantDestructuringSyntax  DiagnosticCode = "redundant_destructuring_syntax"
)

type SourceSpan struct {
	FilePath string
	Location parse.Location
}

type DiagnosticLabel struct {
	Span    SourceSpan
	Message string
}

type Diagnostic struct {
	// Kind and Message remain the compatibility surface for diagnostic emitters
	// that have not migrated to structured diagnostics yet.
	Kind    DiagnosticKind
	Code    DiagnosticCode
	Message string

	Title     string
	Text      string
	Primary   DiagnosticLabel
	Secondary []DiagnosticLabel

	// Dependency names the dependency package whose module produced this
	// diagnostic. It is empty for the root project. Presentation layers use
	// it to quiet warnings the user cannot fix locally.
	Dependency string
}

func NewDiagnostic(kind DiagnosticKind, message string, filePath string, location parse.Location) Diagnostic {
	return Diagnostic{
		Kind:    kind,
		Message: message,
		Title:   message,
		Primary: DiagnosticLabel{Span: SourceSpan{FilePath: filePath, Location: location}},
	}
}

func newLabeledDiagnostic(kind DiagnosticKind, legacyMessage string, title string, text string, primary DiagnosticLabel, secondary ...DiagnosticLabel) Diagnostic {
	return Diagnostic{
		Kind:      kind,
		Message:   legacyMessage,
		Title:     title,
		Text:      text,
		Primary:   primary,
		Secondary: secondary,
	}
}

func (d Diagnostic) String() string {
	return fmt.Sprintf("%s %s %s", d.Primary.Span.FilePath, d.Primary.Span.Location.Start, d.Message)
}

func (d Diagnostic) FilePath() string {
	return d.Primary.Span.FilePath
}

func (d Diagnostic) Location() parse.Location {
	return d.Primary.Span.Location
}

type redundantNullableVoidDiagnostic struct {
	Span SourceSpan
}

func (d redundantNullableVoidDiagnostic) build() Diagnostic {
	diagnostic := newLabeledDiagnostic(
		Warn,
		"Redundant nullable type: Void?",
		"Redundant nullable Void",
		"`Void?` distinguishes only absence from presence. Prefer `Bool` for a presence flag, or `Void` when absence is not meaningful.",
		DiagnosticLabel{
			Span:    d.Span,
			Message: "this optional type carries no value other than presence",
		},
	)
	diagnostic.Code = DiagnosticCodeRedundantNullableVoid
	return diagnostic
}

func (c *Checker) addRedundantNullableVoid(location parse.Location) {
	span := c.sourceSpan(location)
	for _, diagnostic := range c.diagnostics {
		if diagnostic.Code == DiagnosticCodeRedundantNullableVoid && diagnostic.Primary.Span == span {
			return
		}
	}
	c.addDiagnostic(redundantNullableVoidDiagnostic{Span: span}.build())
}

type discardedBranchValueDiagnostic struct {
	Actual Type
	Span   SourceSpan
}

func (d discardedBranchValueDiagnostic) build() Diagnostic {
	msg := fmt.Sprintf("This branch constructs a %s value that is discarded", formatTypeForDisplay(d.Actual))
	diagnostic := newLabeledDiagnostic(
		Warn,
		msg,
		"Discarded branch value",
		"Assign it to a variable, return it, or use `let _ = ...` if discarding it is intentional.",
		DiagnosticLabel{
			Span:    d.Span,
			Message: fmt.Sprintf("this %s value is never used", formatTypeForDisplay(d.Actual)),
		},
	)
	diagnostic.Code = DiagnosticCodeDiscardedBranchValue
	return diagnostic
}

func (c *Checker) addDiscardedBranchValue(actual Type, location parse.Location) {
	span := c.sourceSpan(location)
	for _, diagnostic := range c.diagnostics {
		if diagnostic.Code == DiagnosticCodeDiscardedBranchValue && diagnostic.Primary.Span == span {
			return
		}
	}
	c.addDiagnostic(discardedBranchValueDiagnostic{Actual: actual, Span: span}.build())
}

type symbolKindDiagnostic struct {
	Name         string
	Span         SourceSpan
	ExpectedType bool
}

func (d symbolKindDiagnostic) build() Diagnostic {
	expected, actual := "value", "type"
	if d.ExpectedType {
		expected, actual = "type", "value"
	}
	message := fmt.Sprintf("Expected a %s, but %s is a %s", expected, d.Name, actual)
	diagnostic := newLabeledDiagnostic(
		Error,
		message,
		"Expected a "+expected,
		fmt.Sprintf("Only %s declarations can be used in this position.", expected),
		DiagnosticLabel{Span: d.Span, Message: fmt.Sprintf("`%s` is a %s, not a %s", d.Name, actual, expected)},
	)
	if d.ExpectedType {
		diagnostic.Code = DiagnosticCodeExpectedType
	} else {
		diagnostic.Code = DiagnosticCodeExpectedValue
	}
	return diagnostic
}

type unresolvedReferenceKind uint8

const (
	unrecognizedType unresolvedReferenceKind = iota
	unrecognizedReturnType
	undefinedType
	undefinedTrait
	unknownModule
	undefinedModule
	unknownGoNamespace
	unknownStructField
	undefinedAssignmentTarget
	undefinedQualifiedMember
	undefinedGoFunction
	undefinedGoType
	undefinedStaticRoot
	undefinedEnumVariant
	invalidStaticMember
	undefinedStructType
	notAStruct
)

type unresolvedReferenceDiagnostic struct {
	Kind unresolvedReferenceKind
	Name string
	Span SourceSpan
}

func (d unresolvedReferenceDiagnostic) build() Diagnostic {
	var code DiagnosticCode
	var message, title, label string
	switch d.Kind {
	case unrecognizedType:
		code, message, title = DiagnosticCodeUndefinedType, "Unrecognized type: "+d.Name, "Unrecognized type"
		label = fmt.Sprintf("type `%s` could not be resolved", d.Name)
	case unrecognizedReturnType:
		code, message, title = DiagnosticCodeUndefinedType, "Unrecognized return type: "+d.Name, "Unrecognized return type"
		label = fmt.Sprintf("return type `%s` could not be resolved", d.Name)
	case undefinedType:
		code, message, title = DiagnosticCodeUndefinedType, "Undefined type: "+d.Name, "Undefined type"
		label = fmt.Sprintf("type `%s` is not defined", d.Name)
	case undefinedTrait:
		code, message, title = DiagnosticCodeUndefinedTrait, "Undefined trait: "+d.Name, "Undefined trait"
		label = fmt.Sprintf("trait `%s` is not defined", d.Name)
	case unknownModule:
		code, message, title = DiagnosticCodeUndefinedModule, "Unknown module: "+d.Name, "Unknown module"
		label = fmt.Sprintf("module `%s` could not be resolved", d.Name)
	case undefinedModule:
		code, message, title = DiagnosticCodeUndefinedModule, "Undefined module: "+d.Name, "Undefined module"
		label = fmt.Sprintf("module `%s` is not defined", d.Name)
	case unknownGoNamespace:
		code, message, title = DiagnosticCodeUndefinedNamespace, "Unknown Go namespace: "+d.Name, "Unknown Go namespace"
		label = fmt.Sprintf("Go namespace `%s` could not be resolved", d.Name)
	case unknownStructField:
		code, message, title = DiagnosticCodeUnknownField, "Unknown field: "+d.Name, "Unknown field"
		label = fmt.Sprintf("`%s` is not a field of this struct", d.Name)
	case undefinedAssignmentTarget:
		code, message, title = DiagnosticCodeUndefinedName, "Undefined: "+d.Name, "Undefined assignment target"
		label = fmt.Sprintf("`%s` is not defined in this scope", d.Name)
	case undefinedQualifiedMember:
		code, message, title = DiagnosticCodeUndefinedQualifiedMember, "Undefined: "+d.Name, "Undefined qualified member"
		label = fmt.Sprintf("`%s` could not be resolved", d.Name)
	case undefinedGoFunction:
		code, message, title = DiagnosticCodeUndefinedGoFunction, "Undefined Go function: "+d.Name, "Undefined Go function"
		label = fmt.Sprintf("Go function `%s` could not be resolved", d.Name)
	case undefinedGoType:
		code, message, title = DiagnosticCodeUndefinedType, "Undefined Go type: "+d.Name, "Undefined Go type"
		label = fmt.Sprintf("Go type `%s` could not be used here", d.Name)
	case undefinedStaticRoot:
		code, message, title = DiagnosticCodeUndefinedName, "Undefined: "+d.Name, "Undefined name"
		label = fmt.Sprintf("`%s` is not defined in this scope", d.Name)
	case undefinedEnumVariant:
		code, message, title = DiagnosticCodeUndefinedEnumVariant, "Undefined: "+d.Name, "Undefined enum variant"
		label = fmt.Sprintf("enum variant `%s` is not defined", d.Name)
	case invalidStaticMember:
		code, message, title = DiagnosticCodeInvalidStaticMember, "Undefined: "+d.Name, "Invalid static member"
		label = fmt.Sprintf("`%s` is not available as a static member", d.Name)
	case undefinedStructType:
		code, message, title = DiagnosticCodeUndefinedType, "Undefined: "+d.Name, "Undefined struct type"
		label = fmt.Sprintf("struct type `%s` is not defined", d.Name)
	case notAStruct:
		code, message, title = DiagnosticCodeNotAStruct, "Undefined: "+d.Name, "Not a struct"
		label = fmt.Sprintf("`%s` does not name a struct", d.Name)
	default:
		panic(fmt.Sprintf("unknown unresolved-reference kind: %d", d.Kind))
	}
	diagnostic := newLabeledDiagnostic(Error, message, title, "", DiagnosticLabel{Span: d.Span, Message: label})
	diagnostic.Code = code
	return diagnostic
}

func (c *Checker) addUnresolvedReference(kind unresolvedReferenceKind, name string, location parse.Location) {
	if c.throughFailedImport(kind, name) {
		c.failSilently()
		return
	}
	c.addDiagnostic(unresolvedReferenceDiagnostic{
		Kind: kind,
		Name: name,
		Span: c.sourceSpan(location),
	}.build())
}

// throughFailedImport reports whether an unresolved reference names a module
// that failed to import, or a member of one: the import's failure is the
// error, already reported where it is imported. A name that still resolves
// to something, such as a prelude module or a local declaration spelled like
// the failed import, keeps its error.
func (c *Checker) throughFailedImport(kind unresolvedReferenceKind, name string) bool {
	root := name
	switch kind {
	case undefinedModule, undefinedStaticRoot, unknownGoNamespace:
	case unrecognizedType, unrecognizedReturnType, undefinedType, undefinedTrait, undefinedQualifiedMember, undefinedGoFunction, undefinedGoType:
		var qualified bool
		root, _, qualified = strings.Cut(name, "::")
		if !qualified {
			return false
		}
	default:
		return false
	}
	return c.failedImport(root) && !c.namespaceResolves(root)
}

// namespaceResolves reports whether name, before `::`, answers to anything
// other than the failed import: a module, a Go package, or a type declared in
// scope, whose static members and variants it names. A variable cannot, so
// one spelled like the import does not count.
func (c *Checker) namespaceResolves(name string) bool {
	if c.resolveModule(name) != nil || c.program.GoImports[name] != nil {
		return true
	}
	if c.scope == nil {
		return false
	}
	sym, ok := c.scope.get(name)
	return ok && sym.typeDeclaration
}

type undefinedNameKind uint8

const (
	undefinedVariable undefinedNameKind = iota
	undefinedFunction
)

type undefinedNameDiagnostic struct {
	Kind undefinedNameKind
	Name string
	Span SourceSpan
}

func (d undefinedNameDiagnostic) build() Diagnostic {
	var nameKind string
	switch d.Kind {
	case undefinedVariable:
		nameKind = "variable"
	case undefinedFunction:
		nameKind = "function"
	default:
		panic(fmt.Sprintf("unknown undefined-name kind: %d", d.Kind))
	}
	diagnostic := newLabeledDiagnostic(
		Error,
		fmt.Sprintf("Undefined %s: %s", nameKind, d.Name),
		fmt.Sprintf("Undefined %s", nameKind),
		"",
		DiagnosticLabel{
			Span:    d.Span,
			Message: fmt.Sprintf("`%s` is not defined in this scope", d.Name),
		},
	)
	diagnostic.Code = DiagnosticCodeUndefinedName
	return diagnostic
}

type undefinedMemberKind uint8

const (
	undefinedField undefinedMemberKind = iota
	undefinedMethod
)

type undefinedMemberDiagnostic struct {
	Kind undefinedMemberKind
	// Receiver is the type whose members were searched; see memberOwnerName.
	Receiver Type
	Member   string
	Span     SourceSpan
}

// memberOwnerName names the type whose members a diagnostic searched.
// Diagnostics name receivers by type rather than by checked expression,
// which has no readable form in general. Ard references are transparent to
// member access, so they name the referent; Go pointer types keep the
// pointer because their method set differs from the value's.
func memberOwnerName(t Type) string {
	if t == nil {
		return invalidType.String()
	}
	return derefMutableRef(t).String()
}

func (d undefinedMemberDiagnostic) build() Diagnostic {
	var memberKind string
	switch d.Kind {
	case undefinedField:
		memberKind = "field"
	case undefinedMethod:
		memberKind = "method"
	default:
		panic(fmt.Sprintf("unknown undefined-member kind: %d", d.Kind))
	}
	receiver := memberOwnerName(d.Receiver)
	label := fmt.Sprintf("`%s` is not defined for `%s`", d.Member, receiver)
	if replacement := removedConversionMethod(receiver, d.Member); replacement != "" {
		label = fmt.Sprintf("`%s` has been removed; use `%s` (ADR 0072)", d.Member, replacement)
	}
	diagnostic := newLabeledDiagnostic(
		Error,
		fmt.Sprintf("Undefined: %s.%s", receiver, d.Member),
		fmt.Sprintf("Undefined %s", memberKind),
		"",
		DiagnosticLabel{
			Span:    d.Span,
			Message: label,
		},
	)
	diagnostic.Code = DiagnosticCodeUndefinedMember
	return diagnostic
}

type immutableAssignmentDiagnostic struct {
	Name            string
	AssignmentSpan  SourceSpan
	DeclarationSpan SourceSpan
}

func (d immutableAssignmentDiagnostic) build() Diagnostic {
	secondary := []DiagnosticLabel{}
	if d.DeclarationSpan.FilePath != "" {
		secondary = append(secondary, DiagnosticLabel{
			Span:    d.DeclarationSpan,
			Message: fmt.Sprintf("`%s` was declared immutable here", d.Name),
		})
	}
	diagnostic := newLabeledDiagnostic(
		Error,
		"Immutable variable: "+d.Name,
		"Cannot assign to immutable variable",
		"",
		DiagnosticLabel{
			Span:    d.AssignmentSpan,
			Message: fmt.Sprintf("cannot assign to `%s`", d.Name),
		},
		secondary...,
	)
	diagnostic.Code = DiagnosticCodeImmutableAssignment
	return diagnostic
}

func mutationDiagnostic(code DiagnosticCode, legacyMessage string, title string, text string, primary DiagnosticLabel, declaration *SourceSpan, declarationMessage string) Diagnostic {
	secondary := []DiagnosticLabel{}
	if declaration != nil {
		secondary = append(secondary, DiagnosticLabel{Span: *declaration, Message: declarationMessage})
	}
	diagnostic := newLabeledDiagnostic(Error, legacyMessage, title, text, primary, secondary...)
	diagnostic.Code = code
	return diagnostic
}

type unsupportedMutableReferenceDiagnostic struct {
	Type Type
	Span SourceSpan
}

func (d unsupportedMutableReferenceDiagnostic) build() Diagnostic {
	return mutationDiagnostic(
		DiagnosticCodeUnsupportedMutableReference,
		fmt.Sprintf("Cannot take a pointer to %s", d.Type),
		"Unsupported pointer",
		"This foreign value has no supported pointer form.",
		DiagnosticLabel{Span: d.Span, Message: fmt.Sprintf("`%s` cannot be pointed to", d.Type)},
		nil,
		"",
	)
}

type invalidDerefOperandDiagnostic struct {
	Type Type
	Span SourceSpan
}

func (d invalidDerefOperandDiagnostic) build() Diagnostic {
	return mutationDiagnostic(
		DiagnosticCodeInvalidDerefOperand,
		fmt.Sprintf("Cannot dereference a value of type %s", formatTypeForDisplay(d.Type)),
		"Invalid dereference operand",
		"`.*` removes one pointer layer, so its operand must be a pointer.",
		DiagnosticLabel{Span: d.Span, Message: fmt.Sprintf("`%s` is not a pointer", formatTypeForDisplay(d.Type))},
		nil,
		"",
	)
}

type nonAddressableBorrowDiagnostic struct {
	Span SourceSpan
}

func (d nonAddressableBorrowDiagnostic) build() Diagnostic {
	return mutationDiagnostic(
		DiagnosticCodeNonAddressableBorrow,
		"Cannot take a pointer to a non-addressable place",
		"Cannot take a pointer",
		"A selector on a temporary base has no stable storage to reference. Bind the base first.",
		DiagnosticLabel{Span: d.Span, Message: "this place has no addressable storage"},
		nil,
		"",
	)
}

// pointerToTraitDiagnostic reports pointer syntax applied to a trait type
// (ADR 0073). Trait values are not spelled with pointer syntax; mutation
// permission on a trait value is spelled `mut Trait`.
type pointerToTraitDiagnostic struct {
	Trait Type
	Span  SourceSpan
}

func (d pointerToTraitDiagnostic) build() Diagnostic {
	return mutationDiagnostic(
		DiagnosticCodePointerToTrait,
		fmt.Sprintf("Cannot take a pointer to trait %s", formatTypeForDisplay(d.Trait)),
		"Pointer to a trait",
		fmt.Sprintf("Trait values are not pointers. Use `mut %s` for a trait value that may call mutating methods, or point to the concrete type instead.", formatTypeForDisplay(d.Trait)),
		DiagnosticLabel{Span: d.Span, Message: fmt.Sprintf("`%s` is a trait", formatTypeForDisplay(d.Trait))},
		nil,
		"",
	)
}

// pointerToPointerDiagnostic reports a pointer to a pointer (ADR 0073).
type pointerToPointerDiagnostic struct {
	Pointer Type
	Span    SourceSpan
}

func (d pointerToPointerDiagnostic) build() Diagnostic {
	return mutationDiagnostic(
		DiagnosticCodePointerToPointer,
		fmt.Sprintf("Cannot take a pointer to pointer %s", formatTypeForDisplay(d.Pointer)),
		"Pointer to a pointer",
		"Pointers to pointers are not supported. Copy a pointer by ordinary assignment.",
		DiagnosticLabel{Span: d.Span, Message: fmt.Sprintf("`%s` is already a pointer", formatTypeForDisplay(d.Pointer))},
		nil,
		"",
	)
}

// nonWritableAddressDiagnostic reports `&mut` applied to a place that is not
// writable (ADR 0073). Element says the place is, or is in, an element of a
// list or a slice that cannot be changed where it is held, which a `mut`
// binding does not alter.
type nonWritableAddressDiagnostic struct {
	Span            SourceSpan
	DeclarationSpan *SourceSpan
	Element         bool
	SingleOwner     bool
}

func (d nonWritableAddressDiagnostic) build() Diagnostic {
	text := "`&mut` requires a writable place: a `mut` binding, a field of a writable place, or a place reached through a `&mut` pointer. Use `&` for a read-only pointer."
	declared := "declared with `let`"
	if d.Element {
		text = "A writable pointer to an element of a list or a slice is taken through a `&mut` pointer to it. Use `&` for a read-only pointer."
		if d.SingleOwner {
			text = "A writable pointer to an element is taken through a `mut` binding or a `&mut` pointer. Use `&` for a read-only pointer."
		}
		declared = "declared here"
	}
	return mutationDiagnostic(
		DiagnosticCodeNonWritableAddress,
		"Cannot take a writable pointer to a place that is not writable",
		"Cannot take a writable pointer",
		text,
		DiagnosticLabel{Span: d.Span, Message: "this place is not writable"},
		d.DeclarationSpan,
		declared,
	)
}

// readOnlyPointerWriteDiagnostic reports a write through a read-only `&T`
// pointer (ADR 0073).
type readOnlyPointerWriteDiagnostic struct {
	Pointer Type
	Span    SourceSpan
}

func (d readOnlyPointerWriteDiagnostic) build() Diagnostic {
	return mutationDiagnostic(
		DiagnosticCodeReadOnlyPointerWrite,
		fmt.Sprintf("Cannot write through read-only pointer %s", formatTypeForDisplay(d.Pointer)),
		"Write through a read-only pointer",
		"A `&T` pointer forbids writes through itself. Use a `&mut T` pointer to write.",
		DiagnosticLabel{Span: d.Span, Message: fmt.Sprintf("`%s` is read-only", formatTypeForDisplay(d.Pointer))},
		nil,
		"",
	)
}

type valueInteriorMutationDiagnostic struct {
	Place           string
	Span            SourceSpan
	DeclarationSpan *SourceSpan
}

func (d valueInteriorMutationDiagnostic) build() Diagnostic {
	return mutationDiagnostic(
		DiagnosticCodeValueInteriorMutation,
		fmt.Sprintf("Cannot write to '%s': it is not a writable place", d.Place),
		"Write requires a writable place",
		"A field can be written through a `mut` binding or a `&mut` pointer.",
		DiagnosticLabel{Span: d.Span, Message: fmt.Sprintf("`%s` is not writable", d.Place)},
		d.DeclarationSpan,
		"declared without `mut` here",
	)
}

// elementWriteDiagnostic reports `xs[i] = v` where the list, slice or array
// cannot be changed there.
type elementWriteDiagnostic struct {
	Place           string
	Collection      string
	Array           bool
	SingleOwner     bool
	Span            SourceSpan
	DeclarationSpan *SourceSpan
}

func (d elementWriteDiagnostic) build() Diagnostic {
	text := "An element of a list or a slice is written through a `&mut` pointer to it."
	if d.Array || d.SingleOwner {
		text = "An element is written through a `mut` binding or a `&mut` pointer."
	}
	return mutationDiagnostic(
		DiagnosticCodeValueInteriorMutation,
		fmt.Sprintf("Cannot write to '%s': '%s' is not writable", d.Place, d.Collection),
		"Write requires a writable place",
		text,
		DiagnosticLabel{Span: d.Span, Message: fmt.Sprintf("`%s` is not writable", d.Collection)},
		d.DeclarationSpan,
		"declared here",
	)
}

type wholeReferentAssignmentDiagnostic struct {
	Place           string
	Span            SourceSpan
	DeclarationSpan *SourceSpan
}

func (d wholeReferentAssignmentDiagnostic) build() Diagnostic {
	return mutationDiagnostic(
		DiagnosticCodeWholeReferentAssignment,
		fmt.Sprintf("Cannot assign a value to pointer '%s'", d.Place),
		"Pointer slot requires a pointer",
		fmt.Sprintf("`%s` holds a pointer. Assign another pointer, or replace the pointee with `%s.* = value`.", d.Place, d.Place),
		DiagnosticLabel{Span: d.Span, Message: fmt.Sprintf("`%s` holds a pointer", d.Place)},
		d.DeclarationSpan,
		"this pointer slot was declared here",
	)
}

type referenceDestinationDiagnostic struct {
	Expected Type
	Actual   Type
	Span     SourceSpan
}

func (d referenceDestinationDiagnostic) build() Diagnostic {
	return mutationDiagnostic(
		DiagnosticCodeReferenceDestination,
		fmt.Sprintf("Type mismatch: Expected %s, got %s", formatTypeForDisplay(d.Expected), formatTypeForDisplay(d.Actual)),
		"Pointer destination requires a pointer",
		"A pointer destination accepts only a pointer. Take one with `&` or `&mut`.",
		DiagnosticLabel{Span: d.Span, Message: fmt.Sprintf("expected `%s`, found `%s`", formatTypeForDisplay(d.Expected), formatTypeForDisplay(d.Actual))},
		nil,
		"",
	)
}

type referenceValueMaterializationDiagnostic struct {
	Expected Type
	Actual   Type
	Span     SourceSpan
}

func (d referenceValueMaterializationDiagnostic) build() Diagnostic {
	return mutationDiagnostic(
		DiagnosticCodeReferenceValueMaterialization,
		fmt.Sprintf("Type mismatch: Expected %s, got %s", formatTypeForDisplay(d.Expected), formatTypeForDisplay(d.Actual)),
		"Value destination requires dereference",
		"Pointers preserve identity in value flow. Use `pointer.*` to make an explicit shallow copy.",
		DiagnosticLabel{Span: d.Span, Message: fmt.Sprintf("`%s` is a pointer; this destination expects `%s`", formatTypeForDisplay(d.Actual), formatTypeForDisplay(d.Expected))},
		nil,
		"",
	)
}

type invalidForeignPointerBindingDiagnostic struct{ Span SourceSpan }

func (d invalidForeignPointerBindingDiagnostic) build() Diagnostic {
	return mutationDiagnostic(
		DiagnosticCodeInvalidForeignPointerBinding,
		"A mut reference from a Go call must be bound with let; rebinding it is not supported",
		"Go pointer result must use let",
		"A Go pointer result already refers to mutable storage and cannot be rebound.",
		DiagnosticLabel{Span: d.Span, Message: "bind this pointer result with `let`"},
		nil,
		"",
	)
}

type unreachableReferentAssignmentDiagnostic struct {
	Name            string
	Span            SourceSpan
	DeclarationSpan *SourceSpan
}

func (d unreachableReferentAssignmentDiagnostic) build() Diagnostic {
	legacy := fmt.Sprintf("Cannot assign a new value through '%s': element writes share storage, but the referent binding is not reachable. Assign to the original binding instead", d.Name)
	return mutationDiagnostic(
		DiagnosticCodeUnreachableReferentAssignment,
		legacy,
		"Referent binding is not reachable",
		"Element writes share storage, but replacing the whole value requires assigning to the original binding.",
		DiagnosticLabel{Span: d.Span, Message: fmt.Sprintf("cannot replace the whole value through `%s`", d.Name)},
		d.DeclarationSpan,
		"this reference was declared here",
	)
}

type foreignDescriptorRebindingDiagnostic struct {
	Name            string
	Operation       string
	Span            SourceSpan
	DeclarationSpan *SourceSpan
}

func (d foreignDescriptorRebindingDiagnostic) build() Diagnostic {
	legacy := fmt.Sprintf("Cannot call '%s' on foreign descriptor reference '%s': the Go ABI cannot propagate list growth", d.Operation, d.Name)
	return mutationDiagnostic(
		DiagnosticCodeForeignDescriptorRebinding,
		legacy,
		"Foreign descriptor cannot be replaced",
		"This Go ABI parameter shares list elements, but list growth cannot update the caller's slice descriptor.",
		DiagnosticLabel{Span: d.Span, Message: fmt.Sprintf("`.%s()` would only update a local descriptor", d.Operation)},
		d.DeclarationSpan,
		"foreign descriptor reference declared here",
	)
}

type referenceRebindingDiagnostic struct {
	Span            SourceSpan
	DeclarationSpan *SourceSpan
}

func (d referenceRebindingDiagnostic) build() Diagnostic {
	return mutationDiagnostic(
		DiagnosticCodeReferenceRebinding,
		"References cannot be rebound; assign the value directly",
		"References cannot be rebound",
		"Assignment through a reference updates its referent; it cannot change which value is referenced.",
		DiagnosticLabel{Span: d.Span, Message: "this value would rebind the reference"},
		d.DeclarationSpan,
		"this reference was declared here",
	)
}

type referenceReceiverKind uint8

const (
	referenceArdReceiver referenceReceiverKind = iota
	referenceMaybeReceiver
	referencePointerMethodAccess
	referencePointerMethodCall
)

type referenceReceiverDiagnostic struct {
	Kind referenceReceiverKind
	// Receiver is the type that owns Method; see memberOwnerName. Maybe
	// receivers leave it nil because their wording names Maybe directly.
	Receiver        Type
	Method          string
	Span            SourceSpan
	DeclarationSpan *SourceSpan
	// SingleOwner is set in a project whose values have one owner
	// (ADR 0095), where a `mut` binding is enough to change its value.
	SingleOwner bool
}

func (d referenceReceiverDiagnostic) build() Diagnostic {
	receiver := memberOwnerName(d.Receiver)
	legacy := fmt.Sprintf("Cannot call mutating method '%s.%s': receiver is not a writable pointer", receiver, d.Method)
	title := "Mutating method requires a writable pointer"
	primary := fmt.Sprintf("`.%s()` requires a `&mut` receiver", d.Method)
	if d.Kind == referenceMaybeReceiver {
		legacy = fmt.Sprintf("Cannot call Maybe.%s: receiver is not a writable pointer", d.Method)
		primary = fmt.Sprintf("`Maybe.%s` requires a `&mut` receiver", d.Method)
	} else if d.Kind == referencePointerMethodAccess {
		legacy = fmt.Sprintf("Cannot access pointer receiver method %s.%s on a value", receiver, d.Method)
		title = "Pointer receiver method requires a writable pointer"
		primary = "this method value requires a `&mut` receiver"
	} else if d.Kind == referencePointerMethodCall {
		legacy = fmt.Sprintf("Cannot call pointer receiver method %s.%s on a value", receiver, d.Method)
		title = "Pointer receiver method requires a writable pointer"
		primary = "this method call requires a `&mut` receiver"
	}
	if d.SingleOwner {
		what := fmt.Sprintf("`.%s()`", d.Method)
		if d.Kind == referenceMaybeReceiver {
			what = fmt.Sprintf("`Maybe.%s`", d.Method)
		}
		return mutationDiagnostic(
			DiagnosticCodeValueInteriorMutation,
			legacy,
			"Mutating method requires a writable binding",
			"A method that changes its receiver needs a `mut` binding or a `&mut` pointer.",
			DiagnosticLabel{Span: d.Span, Message: what + " changes its receiver"},
			d.DeclarationSpan,
			"this binding is not `mut`",
		)
	}
	return mutationDiagnostic(
		DiagnosticCodeValueInteriorMutation,
		legacy,
		title,
		"Mutating methods need a `&mut` receiver. Take one with `&mut`, or hold the value as a pointer.",
		DiagnosticLabel{Span: d.Span, Message: primary},
		d.DeclarationSpan,
		"this binding stores a value",
	)
}

type nonAssignableStaticPropertyKind uint8

const (
	staticPropertyAssignment nonAssignableStaticPropertyKind = iota
	goConstantAssignment
)

type nonAssignableStaticPropertyDiagnostic struct {
	Kind   nonAssignableStaticPropertyKind
	Target string
	Span   SourceSpan
}

func (d nonAssignableStaticPropertyDiagnostic) build() Diagnostic {
	code := DiagnosticCodeNonAssignableStaticProperty
	legacy := fmt.Sprintf("Cannot assign to static property: %s", d.Target)
	title := "Cannot assign to static property"
	primary := "this static property is not assignable"
	if d.Kind == goConstantAssignment {
		code = DiagnosticCodeGoConstantAssignment
		legacy = fmt.Sprintf("Cannot assign to Go constant: %s", d.Target)
		title = "Cannot assign to Go constant"
		primary = "Go constants are not assignable"
	}
	return mutationDiagnostic(code, legacy, title, "", DiagnosticLabel{Span: d.Span, Message: primary}, nil, "")
}

type nonCallableLegacyStyle uint8

const (
	nonCallableSuffix nonCallableLegacyStyle = iota
	nonCallablePrefix
)

type nonCallableDiagnostic struct {
	Name            string
	Span            SourceSpan
	DeclarationSpan *SourceSpan
	LegacyStyle     nonCallableLegacyStyle
}

func (d nonCallableDiagnostic) build() Diagnostic {
	legacy := fmt.Sprintf("%s is not a function", d.Name)
	if d.LegacyStyle == nonCallablePrefix {
		legacy = fmt.Sprintf("Not a function: %s", d.Name)
	}
	secondary := []DiagnosticLabel{}
	if d.DeclarationSpan != nil {
		secondary = append(secondary, DiagnosticLabel{Span: *d.DeclarationSpan, Message: fmt.Sprintf("`%s` is declared here", d.Name)})
	}
	diagnostic := newLabeledDiagnostic(
		Error,
		legacy,
		"Value is not callable",
		"Only functions and function-typed values can be called.",
		DiagnosticLabel{Span: d.Span, Message: fmt.Sprintf("`%s` is not a function", d.Name)},
		secondary...,
	)
	diagnostic.Code = DiagnosticCodeNotCallable
	return diagnostic
}

type argumentCountDiagnostic struct {
	Expected      string
	Actual        int
	Span          SourceSpan
	LegacyMessage string
}

func (d argumentCountDiagnostic) build() Diagnostic {
	legacy := d.LegacyMessage
	if legacy == "" {
		legacy = fmt.Sprintf("Incorrect number of arguments: Expected %s, got %d", d.Expected, d.Actual)
	}
	diagnostic := newLabeledDiagnostic(
		Error,
		legacy,
		"Incorrect number of arguments",
		"",
		DiagnosticLabel{Span: d.Span, Message: fmt.Sprintf("expected %s argument(s), but found %d", d.Expected, d.Actual)},
	)
	diagnostic.Code = DiagnosticCodeIncorrectArgumentCount
	return diagnostic
}

type missingArgumentDiagnostic struct {
	Parameter Parameter
	Span      SourceSpan
}

func (d missingArgumentDiagnostic) build() Diagnostic {
	secondary := []DiagnosticLabel{}
	if d.Parameter.declaredAt.FilePath != "" {
		secondary = append(secondary, DiagnosticLabel{
			Span:    d.Parameter.declaredAt,
			Message: fmt.Sprintf("parameter `%s` is required", d.Parameter.Name),
		})
	}
	diagnostic := newLabeledDiagnostic(
		Error,
		fmt.Sprintf("missing argument for parameter: %s", d.Parameter.Name),
		"Missing required argument",
		"",
		DiagnosticLabel{Span: d.Span, Message: fmt.Sprintf("this call is missing `%s`", d.Parameter.Name)},
		secondary...,
	)
	diagnostic.Code = DiagnosticCodeMissingArgument
	return diagnostic
}

type argumentBindingDiagnosticKind uint8

const (
	tooManyPositionalArguments argumentBindingDiagnosticKind = iota
	unknownNamedArgument
	duplicateArgument
)

type argumentBindingDiagnostic struct {
	Kind          argumentBindingDiagnosticKind
	Name          string
	Span          SourceSpan
	PreviousSpan  *SourceSpan
	LegacyMessage string
}

func (d argumentBindingDiagnostic) build() Diagnostic {
	code := DiagnosticCodeIncorrectArgumentCount
	legacy := "too many positional arguments"
	title := "Too many positional arguments"
	primary := "this positional argument has no matching parameter"
	if d.Kind == unknownNamedArgument {
		code = DiagnosticCodeUnknownNamedArgument
		legacy = fmt.Sprintf("unknown parameter name: %s", d.Name)
		title = "Unknown named argument"
		primary = fmt.Sprintf("no parameter named `%s`", d.Name)
	} else if d.Kind == duplicateArgument {
		code = DiagnosticCodeDuplicateArgument
		legacy = fmt.Sprintf("parameter %s specified multiple times", d.Name)
		title = "Argument specified multiple times"
		primary = fmt.Sprintf("`%s` is supplied again here", d.Name)
	}
	if d.LegacyMessage != "" {
		legacy = d.LegacyMessage
	}
	secondary := []DiagnosticLabel{}
	if d.PreviousSpan != nil {
		secondary = append(secondary, DiagnosticLabel{Span: *d.PreviousSpan, Message: "first supplied here"})
	}
	diagnostic := newLabeledDiagnostic(Error, legacy, title, "", DiagnosticLabel{Span: d.Span, Message: primary}, secondary...)
	diagnostic.Code = code
	return diagnostic
}

// ownershipMarkerDiagnostic reports a call whose `move` markers disagree with
// the `own` parameters of the function it calls (ADR 0095).
type ownershipMarkerDiagnostic struct {
	// Missing is set when a binding is passed to an `own` parameter without
	// `move`; otherwise `move` marks an argument for a parameter that does
	// not take ownership.
	Missing bool
	Name    string
	Span    SourceSpan
	// Kept says, for a missing `move`, who keeps a binding the function
	// cannot give up, and Walks what a `for` loop that keeps it walks.
	Kept  keptBy
	Walks string
	// Of names the binding a pattern's name is part of, which is who Kept
	// says keeps.
	Of string
	// Other says declaring the parameter `own`, or walking with `for own`,
	// builds, and is advised with the copy.
	Other bool
	// Keeper names, for an unexpected `move`, the built-in method that
	// takes the argument without it (Parameter.Keeps), and Copy says
	// removing `move` would not build: the binding is not the function's
	// to give up there, so a copy is the advice.
	Keeper string
	Copy   bool
}

// keptBy is who keeps a binding a function cannot give up.
type keptBy uint8

const (
	keptByNone keptBy = iota
	// keptByCaller: a parameter declared without `own`.
	keptByCaller
	// keptByLoop: a name a `for` loop binds to a part of what it walks.
	keptByLoop
	// keptByEnclosingFunction: a binding a closure captures.
	keptByEnclosingFunction
	// keptByModule: a module binding.
	keptByModule
)

func (d ownershipMarkerDiagnostic) build() Diagnostic {
	legacy := "`move` is given to a parameter that does not take ownership"
	title := "Unexpected `move`"
	label := "remove `move`: the caller keeps this value"
	if d.Keeper != "" {
		legacy = fmt.Sprintf("`move` is given to `%s`, which takes its argument without it", d.Keeper)
		label = fmt.Sprintf("remove `move`: `%s` takes the value without it", d.Keeper)
		if d.Name != "" {
			label = fmt.Sprintf("remove `move`: `%s` takes `%s` without it", d.Keeper, d.Name)
		}
		if d.Copy && d.Name != "" {
			label = fmt.Sprintf("pass `%s.copy()`: `%s` takes its argument without `move`", d.Name, d.Keeper)
		}
	}
	if d.Missing {
		legacy = fmt.Sprintf("`%s` is passed to an `own` parameter without `move`", d.Name)
		title = "Missing `move`"
		label = fmt.Sprintf("write `move %s`: the function takes ownership of it", d.Name)
	}
	if d.Missing && d.Kept != keptByNone {
		// `move` would be refused: the binding is not the function's to
		// give up.
		title = "Value cannot be given up"
		label = fmt.Sprintf("pass `%s.copy()`", d.Name)
		var whose string
		switch d.Kept {
		case keptByCaller:
			whose = "belongs to the caller"
			if d.Other {
				label = fmt.Sprintf("pass `%s.copy()`, or declare the parameter `own` and write `move %s`", d.Name, d.Name)
			}
		case keptByLoop:
			switch d.Walks {
			case "map":
				whose = "is an entry of the map a `for` loop walks"
			case "slice":
				whose = "is an element of the slice a `for` loop walks"
			default:
				whose = "is an element of the list a `for` loop walks"
			}
			if d.Other && d.Walks != "slice" {
				label = fmt.Sprintf("pass `%s.copy()`, or walk the %s with `for own` and write `move %s`", d.Name, d.Walks, d.Name)
			}
		case keptByEnclosingFunction:
			whose = "belongs to the enclosing function"
		case keptByModule:
			whose = "is a module binding"
		}
		legacy = fmt.Sprintf("`%s` %s and cannot be given to an `own` parameter", d.Name, whose)
		if d.Of != "" {
			// A pattern's name for part of such a binding.
			legacy = fmt.Sprintf("`%s` is part of `%s`, which %s, and cannot be given to an `own` parameter", d.Name, d.Of, whose)
			label = fmt.Sprintf("pass `%s.copy()`", d.Name)
		}
	}
	diagnostic := newLabeledDiagnostic(Error, legacy, title, "", DiagnosticLabel{Span: d.Span, Message: label})
	diagnostic.Code = DiagnosticCodeOwnershipMarker
	return diagnostic
}

type variadicSpreadDiagnosticKind uint8

const (
	spreadRequiresVariadic variadicSpreadDiagnosticKind = iota
	spreadRequiresSlice
	spreadMustBeFinal
	spreadTypeMismatch
	spreadMixedTail
	spreadMissingFixed
	spreadNamedArgument
	spreadGenericElement
	spreadUnsafeElementABI
)

type variadicSpreadDiagnostic struct {
	Kind     variadicSpreadDiagnosticKind
	Span     SourceSpan
	Expected Type
	Actual   Type
}

func (d variadicSpreadDiagnostic) build() Diagnostic {
	legacy := "Invalid variadic spread"
	label := "this spread is invalid"
	switch d.Kind {
	case spreadRequiresVariadic:
		legacy = "Spread arguments require a variadic callable"
		label = "this callable is fixed-arity"
	case spreadRequiresSlice:
		legacy = "Variadic spread requires a list, Slice, or named Go slice"
		label = "spread a slice-shaped value"
	case spreadMustBeFinal:
		legacy = "Spread argument must be final"
		label = "move this spread to the final argument position"
	case spreadTypeMismatch:
		legacy = fmt.Sprintf("Variadic spread type mismatch: expected [%s], got [%s]", formatTypeForDisplay(d.Expected), formatTypeForDisplay(d.Actual))
		label = "the complete slice must be assignable without element conversion"
	case spreadMixedTail:
		legacy = "Variadic spread cannot be mixed with individual variadic arguments"
		label = "put every variadic value in the spread list"
	case spreadMissingFixed:
		legacy = "Variadic spread requires every fixed argument before it"
		label = "supply all fixed arguments positionally before the spread"
	case spreadNamedArgument:
		legacy = "Variadic spread calls do not support named arguments"
		label = "use positional fixed arguments before the spread"
	case spreadGenericElement:
		legacy = fmt.Sprintf("Variadic spread requires a concrete element type, got %s", formatTypeForDisplay(d.Expected))
		label = "the element ABI must be known before spread lowering"
	case spreadUnsafeElementABI:
		legacy = fmt.Sprintf("Variadic spread does not support descriptor-reference element type %s", formatTypeForDisplay(d.Expected))
		label = "this callable's exact Go element ABI is not preserved through function values"
	}
	diagnostic := newLabeledDiagnostic(Error, legacy, "Invalid variadic spread", "", DiagnosticLabel{Span: d.Span, Message: label})
	diagnostic.Code = DiagnosticCodeInvalidVariadicSpread
	return diagnostic
}

type namedArgumentsUnsupportedDiagnostic struct {
	TargetKind string
	Span       SourceSpan
}

func (d namedArgumentsUnsupportedDiagnostic) build() Diagnostic {
	legacy := fmt.Sprintf("%s calls do not support named arguments", d.TargetKind)
	diagnostic := newLabeledDiagnostic(
		Error,
		legacy,
		"Named arguments are not supported",
		"",
		DiagnosticLabel{Span: d.Span, Message: fmt.Sprintf("use a positional argument for this %s call", strings.ToLower(d.TargetKind))},
	)
	diagnostic.Code = DiagnosticCodeNamedArgumentsUnsupported
	return diagnostic
}

type invalidFunctionTypeArgumentsDiagnostic struct {
	Name          string
	Expected      int
	Actual        int
	TakesTypeArgs bool
	Span          SourceSpan
	LegacyMessage string
}

func (d invalidFunctionTypeArgumentsDiagnostic) build() Diagnostic {
	legacy := d.LegacyMessage
	primary := "type arguments are not accepted here"
	if d.TakesTypeArgs {
		primary = fmt.Sprintf("expected %d type argument(s), but found %d", d.Expected, d.Actual)
		if legacy == "could not resolve type argument" {
			primary = "this type argument could not be resolved"
		}
	}
	if legacy == "" {
		if !d.TakesTypeArgs {
			legacy = fmt.Sprintf("function %s does not take type arguments", d.Name)
		} else {
			legacy = fmt.Sprintf("Expected %d type arguments, got %d", d.Expected, d.Actual)
		}
	}
	diagnostic := newLabeledDiagnostic(
		Error,
		legacy,
		"Invalid function type arguments",
		"",
		DiagnosticLabel{Span: d.Span, Message: primary},
	)
	diagnostic.Code = DiagnosticCodeInvalidFunctionTypeArgs
	return diagnostic
}

type staticFunctionNotTopLevelDiagnostic struct {
	Name string
	Span SourceSpan
}

func (d staticFunctionNotTopLevelDiagnostic) build() Diagnostic {
	diagnostic := newLabeledDiagnostic(
		Error,
		fmt.Sprintf("static function %s must be a top-level declaration", d.Name),
		"Static function must be top-level",
		"Type-qualified static functions do not create lexical closure bindings. Move this declaration to module scope.",
		DiagnosticLabel{Span: d.Span, Message: "move this static function to the module level"},
	)
	diagnostic.Code = DiagnosticCodeStaticFunctionNotTopLevel
	return diagnostic
}

type invalidTestFunctionKind uint8

const (
	testNotTopLevel invalidTestFunctionKind = iota
	testParametersNotAllowed
	genericTestNotAllowed
	invalidTestReturnType
)

type invalidTestFunctionDiagnostic struct {
	Kind invalidTestFunctionKind
	Span SourceSpan
}

func (d invalidTestFunctionDiagnostic) build() Diagnostic {
	code := DiagnosticCodeTestNotTopLevel
	legacy := "test functions must be top-level declarations"
	title := "Test function must be top-level"
	primary := "move this test to the module level"
	switch d.Kind {
	case testParametersNotAllowed:
		code = DiagnosticCodeTestParametersNotAllowed
		legacy = "test functions must not take parameters"
		title = "Test functions cannot take parameters"
		primary = "remove test function parameters"
	case genericTestNotAllowed:
		code = DiagnosticCodeGenericTestNotAllowed
		legacy = "test functions must not be generic"
		title = "Test functions cannot be generic"
		primary = "remove generic type parameters"
	case invalidTestReturnType:
		code = DiagnosticCodeInvalidTestReturnType
		legacy = "test functions must return Void!Str"
		title = "Invalid test return type"
		primary = "test functions must return `Void!Str`"
	}
	diagnostic := newLabeledDiagnostic(Error, legacy, title, "", DiagnosticLabel{Span: d.Span, Message: primary})
	diagnostic.Code = code
	return diagnostic
}

type invalidImplementationTargetDiagnostic struct {
	Target          string
	ContractKind    string
	Span            SourceSpan
	LegacyMessage   string
	InvalidContract bool
}

func (d invalidImplementationTargetDiagnostic) build() Diagnostic {
	title := "Invalid implementation target"
	primary := fmt.Sprintf("`%s` cannot implement this %s", d.Target, d.ContractKind)
	if d.InvalidContract {
		title = "Invalid implementation contract"
		primary = fmt.Sprintf("`%s` does not name a %s", d.Target, d.ContractKind)
	}
	diagnostic := newLabeledDiagnostic(
		Error,
		d.LegacyMessage,
		title,
		"",
		DiagnosticLabel{Span: d.Span, Message: primary},
	)
	diagnostic.Code = DiagnosticCodeInvalidImplementationTarget
	return diagnostic
}

type unexpectedImplementationMethodDiagnostic struct {
	Method       string
	Contract     string
	ContractKind string
	Span         SourceSpan
}

func (d unexpectedImplementationMethodDiagnostic) build() Diagnostic {
	legacy := fmt.Sprintf("Method %s is not part of trait %s", d.Method, d.Contract)
	if d.ContractKind == "Go interface" {
		legacy = fmt.Sprintf("Method %s is not part of Go interface %s", d.Method, d.Contract)
	}
	diagnostic := newLabeledDiagnostic(
		Warn,
		legacy,
		"Method is not part of "+d.ContractKind,
		"",
		DiagnosticLabel{Span: d.Span, Message: fmt.Sprintf("`%s` is not declared by %s `%s`", d.Method, d.ContractKind, d.Contract)},
	)
	diagnostic.Code = DiagnosticCodeUnexpectedImplMethod
	return diagnostic
}

type implementationParameterCountDiagnostic struct {
	Method   string
	Expected int
	Actual   int
	Span     SourceSpan
}

func (d implementationParameterCountDiagnostic) build() Diagnostic {
	diagnostic := newLabeledDiagnostic(
		Error,
		fmt.Sprintf("Method %s has wrong number of parameters", d.Method),
		"Incorrect implementation method parameters",
		"",
		DiagnosticLabel{Span: d.Span, Message: fmt.Sprintf("expected %d parameter(s), but found %d", d.Expected, d.Actual)},
	)
	diagnostic.Code = DiagnosticCodeImplParameterCount
	return diagnostic
}

type implementationParameterMutabilityDiagnostic struct {
	Method          string
	Parameter       string
	ExpectedMutable bool
	Span            SourceSpan
	ExpectedSpan    *SourceSpan
	LegacyMessage   string
}

func (d implementationParameterMutabilityDiagnostic) build() Diagnostic {
	actual := "mutable"
	expected := "immutable"
	if d.ExpectedMutable {
		actual, expected = "immutable", "mutable"
	}
	secondary := []DiagnosticLabel{}
	if d.ExpectedSpan != nil {
		secondary = append(secondary, DiagnosticLabel{
			Span:    *d.ExpectedSpan,
			Message: fmt.Sprintf("the contract requires a %s parameter", expected),
		})
	}
	diagnostic := newLabeledDiagnostic(
		Error,
		d.LegacyMessage,
		"Implementation parameter mutability mismatch",
		"",
		DiagnosticLabel{Span: d.Span, Message: fmt.Sprintf("this parameter is %s", actual)},
		secondary...,
	)
	diagnostic.Code = DiagnosticCodeImplParameterMutability
	return diagnostic
}

type ambiguousTraitMethodDiagnostic struct {
	Receiver string
	Method   string
	Span     SourceSpan
}

func (d ambiguousTraitMethodDiagnostic) build() Diagnostic {
	diagnostic := newLabeledDiagnostic(
		Error,
		fmt.Sprintf("Method '%s' is ambiguous on %s", d.Method, d.Receiver),
		"Ambiguous trait method",
		"Call the method through a value typed as the intended trait.",
		DiagnosticLabel{Span: d.Span, Message: fmt.Sprintf("multiple trait implementations define `%s`", d.Method)},
	)
	diagnostic.Code = DiagnosticCodeAmbiguousTraitMethod
	return diagnostic
}

type implementationReceiverMutabilityDiagnostic struct {
	Method   string
	Contract string
	Span     SourceSpan
}

func (d implementationReceiverMutabilityDiagnostic) build() Diagnostic {
	diagnostic := newLabeledDiagnostic(
		Error,
		fmt.Sprintf("Trait method '%s' does not allow a mutating receiver", d.Method),
		"Implementation receiver mutability mismatch",
		fmt.Sprintf("Remove `mut` or declare `%s.%s` with a mutating receiver.", d.Contract, d.Method),
		DiagnosticLabel{Span: d.Span, Message: fmt.Sprintf("`%s` mutates its receiver", d.Method)},
	)
	diagnostic.Code = DiagnosticCodeImplReceiverMutability
	return diagnostic
}

type genericTraitReceiverConstraintDiagnostic struct {
	Contract     string
	ContractKind string
	Target       string
	Generic      string
	Actual       Type
	Span         SourceSpan
}

func (d genericTraitReceiverConstraintDiagnostic) build() Diagnostic {
	kind := d.ContractKind
	if kind == "" {
		kind = "Trait"
	}
	legacy := fmt.Sprintf("%s implementation %s for %s requires $%s to be comparable, but %s does not provide that constraint", kind, d.Contract, d.Target, d.Generic, d.Target)
	label := fmt.Sprintf("this operation requires `$%s` to be comparable, but `%s<$%s>` permits non-comparable types", d.Generic, d.Target, d.Generic)
	help := fmt.Sprintf("This implementation must work for every `%s<$%s>`. Conditional implementations are not supported yet; remove this operation or make `$%s` comparable in `%s`'s declaration (for example, use `$%s` as a map key).", d.Target, d.Generic, d.Generic, d.Target, d.Generic)
	if d.Actual != nil {
		legacy = fmt.Sprintf("%s implementation %s for %s uses non-comparable type %s where comparable is required", kind, d.Contract, d.Target, d.Actual)
		label = fmt.Sprintf("`%s` can never satisfy the required comparable constraint", d.Actual)
		help = "Pass a comparable value to the constrained helper or remove that call from the unconditional implementation."
	}
	diagnostic := newLabeledDiagnostic(
		Error,
		legacy,
		"Generic implementation receiver lacks required constraint",
		help,
		DiagnosticLabel{Span: d.Span, Message: label},
	)
	diagnostic.Code = DiagnosticCodeImplReceiverConstraint
	return diagnostic
}

type implementationReturnTypeDiagnostic struct {
	Method        string
	Expected      Type
	Actual        Type
	Span          SourceSpan
	LegacyMessage string
}

func (d implementationReturnTypeDiagnostic) build() Diagnostic {
	diagnostic := newLabeledDiagnostic(
		Error,
		d.LegacyMessage,
		"Implementation method return type mismatch",
		"",
		DiagnosticLabel{Span: d.Span, Message: fmt.Sprintf("method `%s` must return `%s`, but returns `%s`", d.Method, d.Expected, d.Actual)},
	)
	diagnostic.Code = DiagnosticCodeImplReturnType
	return diagnostic
}

type missingImplementationMethodDiagnostic struct {
	Method        string
	Contract      string
	ContractKind  string
	Span          SourceSpan
	LegacyMessage string
}

func (d missingImplementationMethodDiagnostic) build() Diagnostic {
	diagnostic := newLabeledDiagnostic(
		Error,
		d.LegacyMessage,
		"Missing required method",
		"",
		DiagnosticLabel{Span: d.Span, Message: fmt.Sprintf("missing method `%s` required by %s `%s`", d.Method, d.ContractKind, d.Contract)},
	)
	diagnostic.Code = DiagnosticCodeMissingImplMethod
	return diagnostic
}

type goMethodFieldCollisionDiagnostic struct {
	Type       string
	Field      string
	Method     string
	MethodSpan SourceSpan
	FieldSpan  *SourceSpan
}

func (d goMethodFieldCollisionDiagnostic) build() Diagnostic {
	legacy := fmt.Sprintf("Ard property '%s.%s' lowers to Go field '%s', which conflicts with Go interface method '%s'", d.Type, d.Field, d.Method, d.Method)
	secondary := []DiagnosticLabel{}
	if d.FieldSpan != nil {
		secondary = append(secondary, DiagnosticLabel{
			Span:    *d.FieldSpan,
			Message: fmt.Sprintf("Ard property `%s` lowers to Go field `%s`", d.Field, d.Method),
		})
	}
	diagnostic := newLabeledDiagnostic(
		Error,
		legacy,
		"Ard property conflicts with Go interface method",
		"Rename the Ard property or remove this Go interface implementation.",
		DiagnosticLabel{
			Span:    d.MethodSpan,
			Message: fmt.Sprintf("this implementation requires Go method `%s`, but that name is already used by the generated Go field", d.Method),
		},
		secondary...,
	)
	diagnostic.Code = DiagnosticCodeGoMethodFieldCollision
	return diagnostic
}

type duplicateMethodDiagnostic struct {
	Method       string
	Span         SourceSpan
	OriginalSpan *SourceSpan
}

func (d duplicateMethodDiagnostic) build() Diagnostic {
	secondary := []DiagnosticLabel{}
	if d.OriginalSpan != nil {
		secondary = append(secondary, DiagnosticLabel{Span: *d.OriginalSpan, Message: "first declared here"})
	}
	diagnostic := newLabeledDiagnostic(
		Error,
		"Duplicate method: "+d.Method,
		"Duplicate method",
		"",
		DiagnosticLabel{Span: d.Span, Message: fmt.Sprintf("`%s` is declared again here", d.Method)},
		secondary...,
	)
	diagnostic.Code = DiagnosticCodeDuplicateMethod
	return diagnostic
}

type mutatingEnumMethodDiagnostic struct {
	Span SourceSpan
}

func (d mutatingEnumMethodDiagnostic) build() Diagnostic {
	diagnostic := newLabeledDiagnostic(
		Error,
		"Enum methods cannot be mutating",
		"Enum methods cannot mutate their receiver",
		"Enums are immutable values.",
		DiagnosticLabel{Span: d.Span, Message: "remove `mut` from this enum method"},
	)
	diagnostic.Code = DiagnosticCodeMutatingEnumMethod
	return diagnostic
}

type emptyEnumDiagnostic struct {
	Name string
	Span SourceSpan
}

func (d emptyEnumDiagnostic) build() Diagnostic {
	diagnostic := newLabeledDiagnostic(
		Error,
		"Enums must have at least one variant",
		"Enum must define a variant",
		"",
		DiagnosticLabel{Span: d.Span, Message: fmt.Sprintf("add at least one variant to `%s`", d.Name)},
	)
	diagnostic.Code = DiagnosticCodeEmptyEnum
	return diagnostic
}

type duplicateEnumVariantDiagnostic struct {
	Name string
	Span SourceSpan
}

func (d duplicateEnumVariantDiagnostic) build() Diagnostic {
	diagnostic := newLabeledDiagnostic(
		Error,
		"Duplicate variant: "+d.Name,
		"Duplicate enum variant",
		"",
		DiagnosticLabel{Span: d.Span, Message: fmt.Sprintf("variant `%s` is declared more than once", d.Name)},
	)
	diagnostic.Code = DiagnosticCodeDuplicateEnumVariant
	return diagnostic
}

type invalidEnumDiscriminantDiagnostic struct {
	Span SourceSpan
}

func (d invalidEnumDiscriminantDiagnostic) build() Diagnostic {
	diagnostic := newLabeledDiagnostic(
		Error,
		"Enum variant value must be an integer literal",
		"Invalid enum discriminant",
		"",
		DiagnosticLabel{Span: d.Span, Message: "enum discriminants must be integer literals"},
	)
	diagnostic.Code = DiagnosticCodeInvalidEnumDiscriminant
	return diagnostic
}

type duplicateEnumDiscriminantDiagnostic struct {
	Value        int
	PreviousName string
	Span         SourceSpan
	PreviousSpan *SourceSpan
}

func (d duplicateEnumDiscriminantDiagnostic) build() Diagnostic {
	secondary := []DiagnosticLabel{}
	if d.PreviousSpan != nil {
		secondary = append(secondary, DiagnosticLabel{Span: *d.PreviousSpan, Message: "first assigned here"})
	}
	diagnostic := newLabeledDiagnostic(
		Error,
		fmt.Sprintf("Duplicate enum value %d (also used by variant %s)", d.Value, d.PreviousName),
		"Duplicate enum discriminant",
		"",
		DiagnosticLabel{Span: d.Span, Message: fmt.Sprintf("value `%d` is already used by variant `%s`", d.Value, d.PreviousName)},
		secondary...,
	)
	diagnostic.Code = DiagnosticCodeDuplicateEnumDiscriminant
	return diagnostic
}

type emptyCollectionKind uint8

const (
	emptyListCollection emptyCollectionKind = iota
	emptyMapCollection
)

type emptyCollectionNeedsTypeDiagnostic struct {
	Kind        emptyCollectionKind
	LiteralSpan SourceSpan
	BindingName string
	BindingSpan *SourceSpan
}

func (d emptyCollectionNeedsTypeDiagnostic) build() Diagnostic {
	code := DiagnosticCodeUntypedEmptyList
	legacy := "Empty lists need an explicit type"
	title := "Empty list requires a type"
	literalMessage := "an empty list cannot infer its element type"
	bindingMessage := "declare the list type here"
	if d.Kind == emptyMapCollection {
		code = DiagnosticCodeUntypedEmptyMap
		legacy = "Empty maps need an explicit type"
		title = "Empty map requires a type"
		literalMessage = "an empty map cannot infer its key and value types"
		bindingMessage = "declare the map type here"
	}
	primary := DiagnosticLabel{Span: d.LiteralSpan, Message: bindingMessage}
	secondary := []DiagnosticLabel{}
	if d.BindingSpan != nil {
		primary = DiagnosticLabel{Span: *d.BindingSpan, Message: bindingMessage}
		secondary = append(secondary, DiagnosticLabel{Span: d.LiteralSpan, Message: literalMessage})
	} else {
		primary.Message = literalMessage
	}
	diagnostic := newLabeledDiagnostic(Error, legacy, title, "", primary, secondary...)
	diagnostic.Code = code
	return diagnostic
}

type duplicateStructLiteralFieldDiagnostic struct {
	Name         string
	Span         SourceSpan
	PreviousSpan SourceSpan
}

func (d duplicateStructLiteralFieldDiagnostic) build() Diagnostic {
	diagnostic := newLabeledDiagnostic(
		Error,
		"Duplicate field: "+d.Name,
		"Duplicate struct field",
		"",
		DiagnosticLabel{Span: d.Span, Message: fmt.Sprintf("field `%s` is provided again here", d.Name)},
		DiagnosticLabel{Span: d.PreviousSpan, Message: "first provided here"},
	)
	diagnostic.Code = DiagnosticCodeDuplicateStructLiteralField
	return diagnostic
}

type missingStructFieldsDiagnostic struct {
	Fields []string
	Span   SourceSpan
}

func (d missingStructFieldsDiagnostic) build() Diagnostic {
	names := strings.Join(d.Fields, ", ")
	label := "missing field `" + names + "`"
	if len(d.Fields) > 1 {
		label = "missing required fields: " + names
	}
	diagnostic := newLabeledDiagnostic(Error, "Missing field: "+names, "Missing required struct field", "", DiagnosticLabel{Span: d.Span, Message: label})
	diagnostic.Code = DiagnosticCodeMissingStructFields
	return diagnostic
}

type invalidStructTypeArgumentsDiagnostic struct {
	Struct        string
	Expected      int
	Actual        int
	Reason        string
	Span          SourceSpan
	LegacyMessage string
}

func (d invalidStructTypeArgumentsDiagnostic) build() Diagnostic {
	primary := "invalid explicit type arguments for `" + d.Struct + "`"
	if d.Reason == "non_generic" {
		primary = fmt.Sprintf("`%s` is not generic", d.Struct)
	} else if d.Reason == "count" {
		primary = fmt.Sprintf("expected %d type argument(s), but found %d", d.Expected, d.Actual)
	} else if d.Reason == "undeclared_order" {
		primary = "declare the struct's generic parameters explicitly"
	}
	diagnostic := newLabeledDiagnostic(Error, d.LegacyMessage, "Invalid struct type arguments", "", DiagnosticLabel{Span: d.Span, Message: primary})
	diagnostic.Code = DiagnosticCodeInvalidStructTypeArgs
	return diagnostic
}

type invalidGoStructLiteralDiagnostic struct {
	Span    SourceSpan
	Message string
}

func (d invalidGoStructLiteralDiagnostic) build() Diagnostic {
	diagnostic := newLabeledDiagnostic(Error, d.Message, "Invalid Go struct literal", "", DiagnosticLabel{Span: d.Span, Message: "this is not a valid Go struct literal form"})
	diagnostic.Code = DiagnosticCodeInvalidGoStructLiteral
	return diagnostic
}

type invalidGoStructTypeArgumentsDiagnostic struct {
	Span          SourceSpan
	LegacyMessage string
	Primary       string
}

func (d invalidGoStructTypeArgumentsDiagnostic) build() Diagnostic {
	diagnostic := newLabeledDiagnostic(Error, d.LegacyMessage, "Invalid Go struct type arguments", "", DiagnosticLabel{Span: d.Span, Message: d.Primary})
	diagnostic.Code = DiagnosticCodeInvalidGoStructTypeArgs
	return diagnostic
}

type invalidGoFunctionTypeArgumentsDiagnostic struct {
	Name          string
	Expected      int
	Actual        int
	Span          SourceSpan
	LegacyMessage string
	NonGeneric    bool
}

func (d invalidGoFunctionTypeArgumentsDiagnostic) build() Diagnostic {
	message := fmt.Sprintf("expected %d type argument(s), but found %d", d.Expected, d.Actual)
	if d.NonGeneric {
		message = fmt.Sprintf("`%s` is not generic", d.Name)
	}
	diagnostic := newLabeledDiagnostic(Error, d.LegacyMessage, "Invalid Go function type arguments", "", DiagnosticLabel{Span: d.Span, Message: message})
	diagnostic.Code = DiagnosticCodeInvalidGoFunctionTypeArgs
	return diagnostic
}

type conflictingGoTypeInferenceDiagnostic struct {
	Parameter     string
	PreviousType  Type
	CurrentType   Type
	CurrentSpan   SourceSpan
	PreviousSpan  *SourceSpan
	LegacyMessage string
}

func (d conflictingGoTypeInferenceDiagnostic) build() Diagnostic {
	secondary := []DiagnosticLabel{}
	if d.PreviousSpan != nil {
		secondary = append(secondary, DiagnosticLabel{Span: *d.PreviousSpan, Message: fmt.Sprintf("`%s` was previously inferred as `%s` here", d.Parameter, d.PreviousType)})
	}
	legacy := d.LegacyMessage
	if legacy == "" {
		legacy = fmt.Sprintf("Conflicting inferred type arguments for %s: %s and %s", d.Parameter, d.PreviousType, d.CurrentType)
	}
	diagnostic := newLabeledDiagnostic(
		Error,
		legacy,
		"Conflicting inferred Go type arguments",
		"",
		DiagnosticLabel{Span: d.CurrentSpan, Message: fmt.Sprintf("this infers `%s` as `%s`", d.Parameter, d.CurrentType)},
		secondary...,
	)
	diagnostic.Code = DiagnosticCodeConflictingGoTypeInference
	return diagnostic
}

type goTypeInferenceFailureDiagnostic struct {
	Parameter     string
	EntityKind    string
	EntityName    string
	Span          SourceSpan
	LegacyMessage string
}

func (d goTypeInferenceFailureDiagnostic) build() Diagnostic {
	diagnostic := newLabeledDiagnostic(
		Error, d.LegacyMessage, "Cannot infer Go type argument", "",
		DiagnosticLabel{Span: d.Span, Message: fmt.Sprintf("type argument `%s` cannot be inferred for this Go %s", d.Parameter, d.EntityKind)},
	)
	diagnostic.Code = DiagnosticCodeGoTypeInferenceFailure
	return diagnostic
}

type goConstraintDiagnostic struct {
	Argument      Type
	Constraint    string
	Span          SourceSpan
	LegacyMessage string
	Unvalidated   bool
	// Expected, when set, says in Ard's terms what the constraint accepts,
	// for ard/c's own constraints, which Ard code never names.
	Expected string
}

func (d goConstraintDiagnostic) build() Diagnostic {
	if d.Expected != "" {
		diagnostic := newLabeledDiagnostic(Error, d.LegacyMessage, "Incorrect argument type", "", DiagnosticLabel{
			Span:    d.Span,
			Message: fmt.Sprintf("expected %s, but found `%s`", d.Expected, formatTypeForDisplay(d.Argument)),
		})
		diagnostic.Code = DiagnosticCodeIncorrectArgumentType
		return diagnostic
	}
	message := fmt.Sprintf("`%s` does not satisfy Go constraint `%s`", d.Argument, d.Constraint)
	if d.Unvalidated {
		message = fmt.Sprintf("`%s` cannot be validated against Go constraint `%s`", d.Argument, d.Constraint)
	}
	diagnostic := newLabeledDiagnostic(Error, d.LegacyMessage, "Go constraint is not satisfied", "", DiagnosticLabel{Span: d.Span, Message: message})
	diagnostic.Code = DiagnosticCodeGoConstraintViolation
	return diagnostic
}

type unsupportedGoEntityDiagnostic struct {
	Kind          string
	Name          string
	Reason        string
	Span          SourceSpan
	LegacyMessage string
	// C marks a name of a C import, which one name of C's may be any kind
	// of: a function, a type, a constant or a macro.
	C bool
}

func (d unsupportedGoEntityDiagnostic) build() Diagnostic {
	what := "Go " + d.Kind
	if d.C {
		what = "C name"
	}
	diagnostic := newLabeledDiagnostic(
		Error, d.LegacyMessage, "Unsupported "+what, d.Reason,
		DiagnosticLabel{Span: d.Span, Message: fmt.Sprintf("%s `%s` cannot be represented in Ard", what, d.Name)},
	)
	diagnostic.Code = DiagnosticCodeUnsupportedGoEntity
	return diagnostic
}

func (c *Checker) addUnsupportedGoEntity(kind, name, reason, legacyPrefix string, location parse.Location) {
	legacy := fmt.Sprintf("%s %s: %s", legacyPrefix, name, reason)
	c.addDiagnostic(unsupportedGoEntityDiagnostic{Kind: kind, Name: name, Reason: reason, Span: c.sourceSpan(location), LegacyMessage: legacy}.build())
}

// addUnsupportedImport reports name, of the kind the import's table has it
// as, which the import pkg cannot give Ard. A C import marks each name it
// cannot give Ard as every kind, so one of its is a C name.
func (c *Checker) addUnsupportedImport(pkg *GoPackage, kind, name, reason string, location parse.Location) {
	d := unsupportedGoEntityDiagnostic{Kind: kind, Name: name, Reason: reason, Span: c.sourceSpan(location)}
	d.LegacyMessage = fmt.Sprintf("Unsupported Go %s %s: %s", kind, name, reason)
	if isCImportPath(pkg.Path) {
		d.C = true
		d.LegacyMessage = fmt.Sprintf("Unsupported C name %s: %s", name, reason)
	}
	c.addDiagnostic(d.build())
}

type goTypeInstantiationDiagnostic struct {
	Name          string
	Cause         string
	Span          SourceSpan
	LegacyMessage string
}

func (d goTypeInstantiationDiagnostic) build() Diagnostic {
	diagnostic := newLabeledDiagnostic(Error, d.LegacyMessage, "Cannot instantiate generic Go type", d.Cause, DiagnosticLabel{Span: d.Span, Message: fmt.Sprintf("Go type `%s` cannot be instantiated here", d.Name)})
	diagnostic.Code = DiagnosticCodeGoTypeInstantiationFailure
	return diagnostic
}

type invalidGoFunctionValueDiagnostic struct {
	Name          string
	Detail        string
	Span          SourceSpan
	LegacyMessage string
	Generic       bool
}

func (d invalidGoFunctionValueDiagnostic) build() Diagnostic {
	message := "this Go function cannot be represented as a value"
	if d.Generic {
		message = "its type parameters are not fixed here"
	}
	diagnostic := newLabeledDiagnostic(Error, d.LegacyMessage, "Go function cannot be used as a value", d.Detail, DiagnosticLabel{Span: d.Span, Message: message})
	diagnostic.Code = DiagnosticCodeInvalidGoFunctionValue
	return diagnostic
}

type topLevelStatementDiagnostic struct {
	Span SourceSpan
	// Destructuring marks `let a, b = value`, which reads like the allowed
	// module-level `let` but binds several names from one evaluation.
	Destructuring bool
}

func (d topLevelStatementDiagnostic) build() Diagnostic {
	if d.Destructuring {
		diagnostic := newLabeledDiagnostic(Error,
			"tuple destructuring is not allowed at the top level of a module",
			"Top-level tuple destructuring",
			"Module-level `let` and `mut` bind a single name. Bind the tuple to one name here and destructure it where it is used.",
			DiagnosticLabel{Span: d.Span, Message: "destructure this inside a function"})
		diagnostic.Code = DiagnosticCodeTopLevelStatement
		return diagnostic
	}
	diagnostic := newLabeledDiagnostic(Error,
		"executable statements are not allowed at the top level of a module",
		"Top-level statement",
		"Only declarations may appear at the top level of a module: `let`, `mut`, functions, types, traits, and impls. Program code runs from `fn main()`.",
		DiagnosticLabel{Span: d.Span, Message: "move this into `main` or another function"})
	diagnostic.Code = DiagnosticCodeTopLevelStatement
	return diagnostic
}

type invalidDeferDiagnostic struct {
	Span          SourceSpan
	LegacyMessage string
	Label         string
}

func (d invalidDeferDiagnostic) build() Diagnostic {
	diagnostic := newLabeledDiagnostic(Error, d.LegacyMessage, "Invalid defer", "", DiagnosticLabel{Span: d.Span, Message: d.Label})
	diagnostic.Code = DiagnosticCodeInvalidDefer
	return diagnostic
}

type invalidBreakDiagnostic struct {
	Span          SourceSpan
	LegacyMessage string
	Unsafe        bool
}

func (d invalidBreakDiagnostic) build() Diagnostic {
	label := "`break` can only target an enclosing loop"
	if d.Unsafe {
		label = "`break` cannot cross an unsafe block boundary"
	}
	diagnostic := newLabeledDiagnostic(Error, d.LegacyMessage, "Invalid break", "", DiagnosticLabel{Span: d.Span, Message: label})
	diagnostic.Code = DiagnosticCodeInvalidBreak
	return diagnostic
}

type nonBooleanLoopConditionDiagnostic struct {
	Loop          string
	Actual        Type
	Span          SourceSpan
	LegacyMessage string
}

func (d nonBooleanLoopConditionDiagnostic) build() Diagnostic {
	diagnostic := newLabeledDiagnostic(Error, d.LegacyMessage, "Invalid "+d.Loop+" loop condition", "", DiagnosticLabel{Span: d.Span, Message: fmt.Sprintf("expected `Bool`, but found `%s`", d.Actual)})
	diagnostic.Code = DiagnosticCodeNonBooleanLoopCondition
	return diagnostic
}

type invalidForClauseDiagnostic struct {
	Clause        string
	Span          SourceSpan
	LegacyMessage string
	Label         string
}

func (d invalidForClauseDiagnostic) build() Diagnostic {
	code := DiagnosticCodeInvalidForInitializer
	if d.Clause == "update" {
		code = DiagnosticCodeInvalidForUpdate
	}
	diagnostic := newLabeledDiagnostic(Error, d.LegacyMessage, "Invalid for-loop "+d.Clause, "", DiagnosticLabel{Span: d.Span, Message: d.Label})
	diagnostic.Code = code
	return diagnostic
}

type rangeValueDiagnostic struct {
	Span          SourceSpan
	LegacyMessage string
}

func (d rangeValueDiagnostic) build() Diagnostic {
	diagnostic := newLabeledDiagnostic(
		Error,
		d.LegacyMessage,
		"Invalid range",
		"Range expressions can be used as loop iterators and match patterns, but they are not runtime values.",
		DiagnosticLabel{Span: d.Span, Message: "this range cannot be used as a value"},
	)
	diagnostic.Code = DiagnosticCodeInvalidRange
	return diagnostic
}

type invalidRangeDiagnostic struct {
	StartType     Type
	EndType       Type
	StartSpan     SourceSpan
	EndSpan       SourceSpan
	LegacyMessage string
	Unsupported   bool
}

func (d invalidRangeDiagnostic) build() Diagnostic {
	primary := DiagnosticLabel{Span: d.EndSpan, Message: fmt.Sprintf("range ends with `%s`", d.EndType)}
	secondary := DiagnosticLabel{Span: d.StartSpan, Message: fmt.Sprintf("range starts with `%s`", d.StartType)}
	if d.Unsupported {
		primary = DiagnosticLabel{Span: d.StartSpan, Message: fmt.Sprintf("ranges over `%s` are not supported", d.StartType)}
		secondary = DiagnosticLabel{Span: d.EndSpan, Message: "this endpoint has the same unsupported type"}
	}
	diagnostic := newLabeledDiagnostic(Error, d.LegacyMessage, "Invalid range", "", primary, secondary)
	diagnostic.Code = DiagnosticCodeInvalidRange
	return diagnostic
}

type unsupportedIterationDiagnostic struct {
	Actual        Type
	Span          SourceSpan
	LegacyMessage string
}

func (d unsupportedIterationDiagnostic) build() Diagnostic {
	diagnostic := newLabeledDiagnostic(Error, d.LegacyMessage, "Value is not iterable", "", DiagnosticLabel{Span: d.Span, Message: fmt.Sprintf("values of type `%s` cannot be iterated", d.Actual)})
	diagnostic.Code = DiagnosticCodeUnsupportedIteration
	return diagnostic
}

// nothingToTakeDiagnostic reports `for own` over a value that is not a list
// or a map.
type nothingToTakeDiagnostic struct {
	Actual Type
	Span   SourceSpan
}

func (d nothingToTakeDiagnostic) build() Diagnostic {
	message := fmt.Sprintf("Cannot take the items of a %s: only a list or a map gives up its items", formatTypeForDisplay(d.Actual))
	diagnostic := newLabeledDiagnostic(Error, message, "Nothing to take", "Write the loop without `own` to read each item where it is.", DiagnosticLabel{Span: d.Span, Message: fmt.Sprintf("a `%s` has no items a loop can take", formatTypeForDisplay(d.Actual))})
	diagnostic.Code = DiagnosticCodeUnsupportedIteration
	return diagnostic
}

// takenFromReadOnlyPlaceDiagnostic reports `for own` over a collection that
// is part of a value the function may not change. The loop leaves an empty
// collection where it takes one out.
type takenFromReadOnlyPlaceDiagnostic struct {
	Place string
	Span  SourceSpan
}

func (d takenFromReadOnlyPlaceDiagnostic) build() Diagnostic {
	message := fmt.Sprintf("`for own` cannot take `%s`: it is not a writable place", d.Place)
	return mutationDiagnostic(
		DiagnosticCodeImmutableAssignment,
		message,
		"Take from a place that cannot change",
		"A loop that takes a collection out of a field, or from behind a reference, leaves an empty one there. Bind the value with `mut`, or take it through a `&mut` reference.",
		DiagnosticLabel{Span: d.Span, Message: "this cannot be written"},
		nil,
		"",
	)
}

// notIndexableDiagnostic reports `x[i]` on a type that has no elements to
// index: only lists, slices and arrays do.
type notIndexableDiagnostic struct {
	Type  Type
	Span  SourceSpan
	Write bool
}

func (d notIndexableDiagnostic) build() Diagnostic {
	legacy := fmt.Sprintf("Type %s cannot be indexed", d.Type)
	label := fmt.Sprintf("`%s` cannot be indexed", d.Type)
	text := "Only lists, slices and arrays are indexed."
	switch t := d.Type.(type) {
	case *Map:
		text = "Read a map's value with `get` and write one with `set`."
	case *ForeignType:
		if t.MapKey != nil && t.MapValue != nil {
			text = "Read a map's value with `get` and write one with `set`."
		}
	}
	if d.Type == Str {
		text = "`at` gives the character at a place in a string."
	}
	diagnostic := newLabeledDiagnostic(Error, legacy, "Not indexable", text, DiagnosticLabel{Span: d.Span, Message: label})
	diagnostic.Code = DiagnosticCodeNotIndexable
	return diagnostic
}

type invalidUnaryOperatorDiagnostic struct {
	Operator      string
	Operand       Type
	Span          SourceSpan
	LegacyMessage string
}

func (d invalidUnaryOperatorDiagnostic) build() Diagnostic {
	expected := "a supported operand"
	if d.Operator == "-" {
		expected = "a signed numeric value"
	} else if d.Operator == "not" {
		expected = "`Bool`"
	} else if d.Operator == "~" {
		expected = "an integer"
	}
	diagnostic := newLabeledDiagnostic(Error, d.LegacyMessage, "Invalid unary operand", "", DiagnosticLabel{Span: d.Span, Message: fmt.Sprintf("`%s` requires %s, but found `%s`", d.Operator, expected, d.Operand)})
	diagnostic.Code = DiagnosticCodeInvalidUnaryOperator
	return diagnostic
}

type invalidArithmeticDiagnostic struct {
	Operator      string
	LeftType      Type
	RightType     Type
	LeftSpan      SourceSpan
	RightSpan     SourceSpan
	LegacyMessage string
	Unsupported   bool
}

func (d invalidArithmeticDiagnostic) build() Diagnostic {
	primary := DiagnosticLabel{Span: d.RightSpan, Message: fmt.Sprintf("right operand has type `%s`", d.RightType)}
	secondary := DiagnosticLabel{Span: d.LeftSpan, Message: fmt.Sprintf("left operand has type `%s`", d.LeftType)}
	title := "Incompatible arithmetic operands"
	if d.Unsupported {
		title = "Unsupported arithmetic operand"
		primary.Message = fmt.Sprintf("operator `%s` cannot be applied to `%s`", d.Operator, d.RightType)
		secondary.Message = fmt.Sprintf("left operand also has type `%s`", d.LeftType)
	}
	diagnostic := newLabeledDiagnostic(Error, d.LegacyMessage, title, "", primary, secondary)
	diagnostic.Code = DiagnosticCodeInvalidArithmeticOperation
	return diagnostic
}

type invalidBitwiseDiagnostic struct {
	Operator      string
	LeftType      Type
	RightType     Type
	LeftSpan      SourceSpan
	RightSpan     SourceSpan
	LegacyMessage string
	Unsupported   bool
}

func (d invalidBitwiseDiagnostic) build() Diagnostic {
	primary := DiagnosticLabel{Span: d.RightSpan, Message: fmt.Sprintf("right operand has type `%s`", d.RightType)}
	secondary := DiagnosticLabel{Span: d.LeftSpan, Message: fmt.Sprintf("left operand has type `%s`", d.LeftType)}
	title := "Incompatible bitwise operands"
	if d.Unsupported {
		title = "Unsupported bitwise operand"
		primary.Message = fmt.Sprintf("operator `%s` cannot be applied to `%s`", d.Operator, d.RightType)
		secondary.Message = fmt.Sprintf("left operand also has type `%s`", d.LeftType)
	}
	diagnostic := newLabeledDiagnostic(Error, d.LegacyMessage, title, "", primary, secondary)
	diagnostic.Code = DiagnosticCodeInvalidBitwiseOperation
	return diagnostic
}

type invalidShiftDiagnostic struct {
	LegacyMessage string
	Span          SourceSpan
	Label         string
}

func (d invalidShiftDiagnostic) build() Diagnostic {
	diagnostic := newLabeledDiagnostic(Error, d.LegacyMessage, "Invalid shift", "", DiagnosticLabel{Span: d.Span, Message: d.Label})
	diagnostic.Code = DiagnosticCodeInvalidBitwiseOperation
	return diagnostic
}

type invalidRelationalDiagnostic struct {
	Operator      string
	LeftType      Type
	RightType     Type
	LeftSpan      SourceSpan
	RightSpan     SourceSpan
	LegacyMessage string
	Unsupported   bool
}

func (d invalidRelationalDiagnostic) build() Diagnostic {
	primary := DiagnosticLabel{Span: d.RightSpan, Message: fmt.Sprintf("right operand has type `%s`", d.RightType)}
	secondary := DiagnosticLabel{Span: d.LeftSpan, Message: fmt.Sprintf("left operand has type `%s`", d.LeftType)}
	if d.Unsupported {
		primary.Message = fmt.Sprintf("type `%s` does not support `%s` ordering", d.RightType, d.Operator)
		secondary.Message = fmt.Sprintf("left operand also has type `%s`", d.LeftType)
	}
	diagnostic := newLabeledDiagnostic(Error, d.LegacyMessage, "Invalid comparison", "", primary, secondary)
	diagnostic.Code = DiagnosticCodeInvalidRelationalOperation
	return diagnostic
}

type invalidEqualityDiagnostic struct {
	Operator      string
	LeftType      Type
	RightType     Type
	LeftSpan      SourceSpan
	RightSpan     SourceSpan
	LegacyMessage string
	Unsupported   bool
	// Hint is an optional note, such as the match type pattern suggested for
	// Go interface operands (ADR 0085).
	Hint string
}

func (d invalidEqualityDiagnostic) build() Diagnostic {
	primary := DiagnosticLabel{Span: d.RightSpan, Message: fmt.Sprintf("right operand has type `%s`", d.RightType)}
	secondary := DiagnosticLabel{Span: d.LeftSpan, Message: fmt.Sprintf("left operand has type `%s`", d.LeftType)}
	if d.Unsupported {
		primary.Message = fmt.Sprintf("values of type `%s` do not support equality", d.RightType)
		secondary.Message = fmt.Sprintf("left operand has the same non-comparable type `%s`", d.LeftType)
	}
	diagnostic := newLabeledDiagnostic(Error, d.LegacyMessage, "Values cannot be compared", d.Hint, primary, secondary)
	diagnostic.Code = DiagnosticCodeInvalidEqualityOperation
	return diagnostic
}

type invalidBooleanOperationDiagnostic struct {
	Operator      string
	LeftType      Type
	RightType     Type
	LeftSpan      SourceSpan
	RightSpan     SourceSpan
	LegacyMessage string
}

func (d invalidBooleanOperationDiagnostic) build() Diagnostic {
	primary := DiagnosticLabel{Span: d.RightSpan, Message: fmt.Sprintf("`%s` requires `Bool`, but found `%s`", d.Operator, d.RightType)}
	secondary := []DiagnosticLabel{}
	if d.RightType == Bool && d.LeftType != Bool {
		primary = DiagnosticLabel{Span: d.LeftSpan, Message: fmt.Sprintf("`%s` requires `Bool`, but found `%s`", d.Operator, d.LeftType)}
	} else if d.LeftType != Bool {
		secondary = append(secondary, DiagnosticLabel{Span: d.LeftSpan, Message: fmt.Sprintf("left operand is `%s`, not `Bool`", d.LeftType)})
	}
	diagnostic := newLabeledDiagnostic(Error, d.LegacyMessage, "Invalid boolean operation", "", primary, secondary...)
	diagnostic.Code = DiagnosticCodeInvalidBooleanOperation
	return diagnostic
}

type invalidChainedComparisonDiagnostic struct {
	Span SourceSpan
}

func (d invalidChainedComparisonDiagnostic) build() Diagnostic {
	diagnostic := newLabeledDiagnostic(Error, "equality operators cannot be chained", "Equality operators cannot be chained", "", DiagnosticLabel{Span: d.Span, Message: "split this into separate boolean expressions"})
	diagnostic.Code = DiagnosticCodeInvalidChainedComparison
	return diagnostic
}

type nonBooleanIfConditionDiagnostic struct {
	Actual Type
	Span   SourceSpan
}

func (d nonBooleanIfConditionDiagnostic) build() Diagnostic {
	diagnostic := newLabeledDiagnostic(Error, "If conditions must be boolean expressions", "Invalid if condition", "", DiagnosticLabel{Span: d.Span, Message: fmt.Sprintf("expected `Bool`, but found `%s`", d.Actual)})
	diagnostic.Code = DiagnosticCodeNonBooleanIfCondition
	return diagnostic
}

type invalidMatchPatternDiagnostic struct {
	LegacyMessage string
	Span          SourceSpan
	Label         string
}

func (d invalidMatchPatternDiagnostic) build() Diagnostic {
	diagnostic := newLabeledDiagnostic(Error, d.LegacyMessage, "Invalid match pattern", "", DiagnosticLabel{Span: d.Span, Message: d.Label})
	diagnostic.Code = DiagnosticCodeInvalidMatchPattern
	return diagnostic
}

type duplicateMatchArmDiagnostic struct {
	Kind          DiagnosticKind
	LegacyMessage string
	Span          SourceSpan
	OriginalSpan  *SourceSpan
	Label         string
}

func (d duplicateMatchArmDiagnostic) build() Diagnostic {
	secondary := []DiagnosticLabel{}
	if d.OriginalSpan != nil {
		secondary = append(secondary, DiagnosticLabel{Span: *d.OriginalSpan, Message: "first matched here"})
	}
	label := d.Label
	if label == "" {
		label = "this match arm is repeated"
	}
	diagnostic := newLabeledDiagnostic(d.Kind, d.LegacyMessage, "Duplicate match arm", "", DiagnosticLabel{Span: d.Span, Message: label}, secondary...)
	diagnostic.Code = DiagnosticCodeDuplicateMatchArm
	return diagnostic
}

type nonExhaustiveMatchDiagnostic struct {
	LegacyMessage string
	Span          SourceSpan
	Label         string
	Text          string
}

func (d nonExhaustiveMatchDiagnostic) build() Diagnostic {
	diagnostic := newLabeledDiagnostic(Error, d.LegacyMessage, "Non-exhaustive match", d.Text, DiagnosticLabel{Span: d.Span, Message: d.Label})
	diagnostic.Code = DiagnosticCodeNonExhaustiveMatch
	return diagnostic
}

// emptyMatchDiagnostic reports a match or select with no cases (issue
// #595). Ard has no uninhabited types, so an empty match can never be
// exhaustive, and an empty select would block forever.
type emptyMatchDiagnostic struct {
	Construct string // "match" or "select"
	Span      SourceSpan
}

func (d emptyMatchDiagnostic) build() Diagnostic {
	title := fmt.Sprintf("A %s needs at least one case", d.Construct)
	diagnostic := newLabeledDiagnostic(Error, title, title, "", DiagnosticLabel{Span: d.Span, Message: fmt.Sprintf("this %s has no cases", d.Construct)})
	diagnostic.Code = DiagnosticCodeEmptyMatch
	if d.Construct == "select" {
		diagnostic.Code = DiagnosticCodeEmptySelect
	}
	return diagnostic
}

// unreachableMatchArmDiagnostic reports a match arm that can never run
// because earlier arms match every value it matches (ADR 0083).
type unreachableMatchArmDiagnostic struct {
	Span      SourceSpan
	CoveredBy *SourceSpan
	Pattern   string
}

func (d unreachableMatchArmDiagnostic) build() Diagnostic {
	legacy := fmt.Sprintf("Unreachable match arm: %s", d.Pattern)
	secondary := []DiagnosticLabel{}
	text := ""
	if d.CoveredBy != nil {
		secondary = append(secondary, DiagnosticLabel{Span: *d.CoveredBy, Message: "every value it matches is matched here first"})
	} else {
		text = "Earlier arms match every value this arm matches."
	}
	diagnostic := newLabeledDiagnostic(Warn, legacy, "Unreachable match arm", text, DiagnosticLabel{Span: d.Span, Message: "this arm can never run"}, secondary...)
	diagnostic.Code = DiagnosticCodeUnreachableMatchArm
	return diagnostic
}

type invalidMatchSubjectDiagnostic struct {
	Actual        Type
	Span          SourceSpan
	LegacyMessage string
}

func (d invalidMatchSubjectDiagnostic) build() Diagnostic {
	diagnostic := newLabeledDiagnostic(Error, d.LegacyMessage, "Invalid match subject", "", DiagnosticLabel{Span: d.Span, Message: fmt.Sprintf("values of type `%s` cannot be matched", d.Actual)})
	diagnostic.Code = DiagnosticCodeInvalidMatchSubject
	return diagnostic
}

type invalidForeignTypePatternDiagnostic struct {
	LegacyMessage string
	Span          SourceSpan
	Label         string
}

func (d invalidForeignTypePatternDiagnostic) build() Diagnostic {
	diagnostic := newLabeledDiagnostic(Error, d.LegacyMessage, "Invalid foreign-type pattern", "", DiagnosticLabel{Span: d.Span, Message: d.Label})
	diagnostic.Code = DiagnosticCodeInvalidForeignTypePattern
	return diagnostic
}

type invalidSelectArmDiagnostic struct {
	LegacyMessage string
	Span          SourceSpan
	Label         string
}

func (d invalidSelectArmDiagnostic) build() Diagnostic {
	diagnostic := newLabeledDiagnostic(Error, d.LegacyMessage, "Invalid select arm", "", DiagnosticLabel{Span: d.Span, Message: d.Label})
	diagnostic.Code = DiagnosticCodeInvalidSelectArm
	return diagnostic
}

type nonBooleanMatchConditionDiagnostic struct {
	Actual Type
	Span   SourceSpan
}

func (d nonBooleanMatchConditionDiagnostic) build() Diagnostic {
	legacy := fmt.Sprintf("Condition must be of type Bool, got %s", d.Actual)
	diagnostic := newLabeledDiagnostic(Error, legacy, "Invalid match condition", "", DiagnosticLabel{Span: d.Span, Message: fmt.Sprintf("expected `Bool`, but found `%s`", d.Actual)})
	diagnostic.Code = DiagnosticCodeNonBooleanMatchCondition
	return diagnostic
}

type invalidTryDiagnostic struct {
	LegacyMessage string
	Span          SourceSpan
	Label         string
}

func (d invalidTryDiagnostic) build() Diagnostic {
	diagnostic := newLabeledDiagnostic(Error, d.LegacyMessage, "Invalid try expression", "", DiagnosticLabel{Span: d.Span, Message: d.Label})
	diagnostic.Code = DiagnosticCodeInvalidTry
	return diagnostic
}

type invalidLiteralDiagnostic struct {
	LegacyMessage string
	Span          SourceSpan
	Label         string
}

func (d invalidLiteralDiagnostic) build() Diagnostic {
	diagnostic := newLabeledDiagnostic(Error, d.LegacyMessage, "Invalid literal", "", DiagnosticLabel{Span: d.Span, Message: d.Label})
	diagnostic.Code = DiagnosticCodeInvalidLiteral
	return diagnostic
}

type numericLiteralOverflowDiagnostic struct {
	LegacyMessage string
	Span          SourceSpan
	Target        Type
}

func (d numericLiteralOverflowDiagnostic) build() Diagnostic {
	diagnostic := newLabeledDiagnostic(Error, d.LegacyMessage, "Numeric literal overflow", "", DiagnosticLabel{Span: d.Span, Message: fmt.Sprintf("this value cannot be represented as `%s`", d.Target)})
	diagnostic.Code = DiagnosticCodeNumericLiteralOverflow
	return diagnostic
}

// constantOverflowDiagnostic reports a constant expression whose value does
// not fit its type. It shares the literal overflow code.
type constantOverflowDiagnostic struct {
	LegacyMessage string
	Span          SourceSpan
	Target        Type
}

func (d constantOverflowDiagnostic) build() Diagnostic {
	diagnostic := newLabeledDiagnostic(Error, d.LegacyMessage, "Constant overflow", "", DiagnosticLabel{Span: d.Span, Message: fmt.Sprintf("this constant expression cannot be represented as `%s`", d.Target)})
	diagnostic.Code = DiagnosticCodeNumericLiteralOverflow
	return diagnostic
}

type divisionByZeroDiagnostic struct {
	Span SourceSpan
}

func (d divisionByZeroDiagnostic) build() Diagnostic {
	diagnostic := newLabeledDiagnostic(Error, "Division by zero", "Division by zero", "", DiagnosticLabel{Span: d.Span, Message: "the divisor is a constant zero"})
	diagnostic.Code = DiagnosticCodeDivisionByZero
	return diagnostic
}

type invalidConversionDiagnostic struct {
	LegacyMessage string
	Span          SourceSpan
	Label         string
}

func (d invalidConversionDiagnostic) build() Diagnostic {
	diagnostic := newLabeledDiagnostic(Error, d.LegacyMessage, "Invalid conversion", "", DiagnosticLabel{Span: d.Span, Message: d.Label})
	diagnostic.Code = DiagnosticCodeInvalidConversion
	return diagnostic
}

type incorrectArgumentTypeDiagnostic struct {
	LegacyMessage   string
	Expected        Type
	Actual          Type
	ArgumentSpan    SourceSpan
	ParameterName   string
	ParameterSpan   *SourceSpan
	RequiresMutable bool
}

func (d incorrectArgumentTypeDiagnostic) build() Diagnostic {
	primaryMessage := fmt.Sprintf("this argument has type `%s`", d.Actual)
	title := "Incorrect argument type"
	text := ""
	code := DiagnosticCodeIncorrectArgumentType
	if d.RequiresMutable {
		code = DiagnosticCodeReferenceDestination
		title = "Pointer parameter requires a pointer"
		text = "A pointer parameter accepts only a pointer. Pass an existing pointer or take one with `&` or `&mut`."
		primaryMessage = fmt.Sprintf("found `%s`; this parameter requires `%s`", formatTypeForDisplay(d.Actual), formatTypeForDisplay(d.Expected))
	}

	secondary := make([]DiagnosticLabel, 0, 1)
	if d.ParameterSpan != nil {
		message := fmt.Sprintf("parameter `%s` requires `%s`", d.ParameterName, formatTypeForDisplay(d.Expected))
		secondary = append(secondary, DiagnosticLabel{Span: *d.ParameterSpan, Message: message})
	} else if !d.RequiresMutable {
		primaryMessage = fmt.Sprintf("expected `%s`, but this argument has type `%s`", d.Expected, d.Actual)
	}

	diagnostic := newLabeledDiagnostic(
		Error,
		d.LegacyMessage,
		title,
		text,
		DiagnosticLabel{Span: d.ArgumentSpan, Message: primaryMessage},
		secondary...,
	)
	diagnostic.Code = code
	return diagnostic
}

type branchTypeMismatchDiagnostic struct {
	Expected     Type
	Actual       Type
	ExpectedSpan *SourceSpan
	ActualSpan   SourceSpan
	// ExpectedType says Expected is the type the branches must produce,
	// not what an earlier branch produces.
	ExpectedType  bool
	LegacyMessage string
	Title         string
}

func (d branchTypeMismatchDiagnostic) build() Diagnostic {
	if d.ExpectedType {
		diagnostic := newLabeledDiagnostic(
			Error,
			d.LegacyMessage,
			d.Title,
			"",
			DiagnosticLabel{Span: d.ActualSpan, Message: fmt.Sprintf("this branch produces `%s`, but `%s` is expected", d.Actual, d.Expected)},
		)
		diagnostic.Code = DiagnosticCodeBranchTypeMismatch
		return diagnostic
	}
	secondary := []DiagnosticLabel{}
	if d.ExpectedSpan != nil {
		secondary = append(secondary, DiagnosticLabel{
			Span:    *d.ExpectedSpan,
			Message: fmt.Sprintf("an earlier branch produces `%s`", d.Expected),
		})
	}
	diagnostic := newLabeledDiagnostic(
		Error,
		d.LegacyMessage,
		d.Title,
		"",
		DiagnosticLabel{Span: d.ActualSpan, Message: fmt.Sprintf("this branch produces `%s`", d.Actual)},
		secondary...,
	)
	diagnostic.Code = DiagnosticCodeBranchTypeMismatch
	return diagnostic
}

type nonExhaustiveValueIfDiagnostic struct {
	IfSpan SourceSpan
}

func (d nonExhaustiveValueIfDiagnostic) build() Diagnostic {
	diagnostic := newLabeledDiagnostic(
		Error,
		"if used as a value must have an else branch",
		"Value-producing if requires an else branch",
		"Every control-flow path must produce a value.",
		DiagnosticLabel{Span: d.IfSpan, Message: "not every path produces a value"},
	)
	diagnostic.Code = DiagnosticCodeNonExhaustiveValueIf
	return diagnostic
}

type invalidMapKeyTypeDiagnostic struct {
	KeyType Type
	Span    SourceSpan
}

func (d invalidMapKeyTypeDiagnostic) build() Diagnostic {
	displayed := formatTypeForDisplay(d.KeyType)
	diagnostic := newLabeledDiagnostic(
		Error,
		fmt.Sprintf("Invalid map key type %s: map keys must be comparable (primitives, enums, or structs)", displayed),
		"Invalid map key type",
		"Map keys must be comparable primitives, enums, or structs.",
		DiagnosticLabel{Span: d.Span, Message: fmt.Sprintf("`%s` cannot be used as a map key", displayed)},
	)
	diagnostic.Code = DiagnosticCodeInvalidMapKeyType
	return diagnostic
}

type malformedTypeNodeDiagnostic struct {
	Span SourceSpan
}

func (d malformedTypeNodeDiagnostic) build() Diagnostic {
	diagnostic := newLabeledDiagnostic(
		Error,
		"internal error: malformed type node reached the checker (parser bug — please report)",
		"Internal compiler error",
		"A malformed type node reached the checker from a clean parse tree. This is a parser bug; please report it.",
		DiagnosticLabel{Span: d.Span},
	)
	diagnostic.Code = DiagnosticCodeMalformedTypeNode
	return diagnostic
}

type unresolvedGenericDiagnostic struct {
	Generic string
	Span    SourceSpan
}

func (d unresolvedGenericDiagnostic) build() Diagnostic {
	diagnostic := newLabeledDiagnostic(
		Error,
		"Unresolved generic: "+d.Generic,
		"Unresolved generic",
		"The generic type could not be inferred from this expression.",
		DiagnosticLabel{Span: d.Span, Message: fmt.Sprintf("generic `%s` remains unresolved", d.Generic)},
	)
	diagnostic.Code = DiagnosticCodeUnresolvedGeneric
	return diagnostic
}

type maybeFieldGenericDiagnostic struct {
	Field string
	Type  Type
	Span  SourceSpan
}

func (d maybeFieldGenericDiagnostic) build() Diagnostic {
	displayed := "generic"
	if d.Type != nil {
		displayed = d.Type.String()
	}
	diagnostic := newLabeledDiagnostic(
		Error,
		fmt.Sprintf("Cannot access field `%s` through Maybe while its type is unresolved: %s", d.Field, displayed),
		"Unresolved nullable field access",
		fmt.Sprintf("Field `%s` has unresolved type `%s`. Ard needs to know whether it is nullable to determine the result type of this access.", d.Field, displayed),
		DiagnosticLabel{Span: d.Span, Message: "field type must be concrete here"},
	)
	diagnostic.Code = DiagnosticCodeUnresolvedGeneric
	return diagnostic
}

type unboundGenericTypeArgumentDiagnostic struct {
	Name string
	Span SourceSpan
}

func (d unboundGenericTypeArgumentDiagnostic) build() Diagnostic {
	diagnostic := newLabeledDiagnostic(
		Error,
		fmt.Sprintf("unbound generic type argument $%s", d.Name),
		"Unbound generic type argument",
		fmt.Sprintf("`$%s` is not bound in this function or closure context.", d.Name),
		DiagnosticLabel{Span: d.Span, Message: fmt.Sprintf("`$%s` cannot be used as a type argument here", d.Name)},
	)
	diagnostic.Code = DiagnosticCodeUnboundGenericTypeArg
	return diagnostic
}

type unsupportedLocalGenericFunctionDiagnostic struct {
	Name string
	Span SourceSpan
}

func (d unsupportedLocalGenericFunctionDiagnostic) build() Diagnostic {
	diagnostic := newLabeledDiagnostic(
		Error,
		fmt.Sprintf("generic local function %s is not supported", d.Name),
		"Generic local function is not supported",
		"Nested named functions are closure values, and their signatures cannot contain generic parameters. Move this function to module scope.",
		DiagnosticLabel{Span: d.Span, Message: "local function signatures cannot contain generic parameters"},
	)
	diagnostic.Code = DiagnosticCodeUnsupportedLocalGeneric
	return diagnostic
}

type nonGenericTypeSpecializationDiagnostic struct {
	Span SourceSpan
}

func (d nonGenericTypeSpecializationDiagnostic) build() Diagnostic {
	diagnostic := newLabeledDiagnostic(
		Error,
		"Type is not generic and cannot be specialized.",
		"Type is not generic",
		"Only generic types can take explicit type arguments.",
		DiagnosticLabel{Span: d.Span, Message: "this type cannot be specialized"},
	)
	diagnostic.Code = DiagnosticCodeNonGenericSpecialization
	return diagnostic
}

type incorrectTypeArgumentCountDiagnostic struct {
	Expected      int
	Actual        int
	LegacyMessage string
	Span          SourceSpan
}

func (d incorrectTypeArgumentCountDiagnostic) build() Diagnostic {
	legacyMessage := d.LegacyMessage
	if legacyMessage == "" {
		legacyMessage = fmt.Sprintf("Incorrect number of type arguments: expected %d, got %d", d.Expected, d.Actual)
	}
	diagnostic := newLabeledDiagnostic(
		Error,
		legacyMessage,
		"Incorrect number of type arguments",
		"",
		DiagnosticLabel{
			Span:    d.Span,
			Message: fmt.Sprintf("expected %d type arguments, but found %d", d.Expected, d.Actual),
		},
	)
	diagnostic.Code = DiagnosticCodeIncorrectTypeArgCount
	return diagnostic
}

type missingTypeArgumentsDiagnostic struct {
	TypeName string
	Span     SourceSpan
}

func (d missingTypeArgumentsDiagnostic) build() Diagnostic {
	diagnostic := newLabeledDiagnostic(
		Error,
		fmt.Sprintf("Generic type %s requires type arguments", d.TypeName),
		"Missing type arguments",
		"",
		DiagnosticLabel{Span: d.Span, Message: fmt.Sprintf("generic type `%s` requires type arguments", d.TypeName)},
	)
	diagnostic.Code = DiagnosticCodeMissingTypeArguments
	return diagnostic
}

type recursiveGenericSelfReferenceDiagnostic struct {
	TypeName string
	Span     SourceSpan
}

func (d recursiveGenericSelfReferenceDiagnostic) build() Diagnostic {
	diagnostic := newLabeledDiagnostic(
		Error,
		fmt.Sprintf("Recursive generic self-reference %s is not supported yet", d.TypeName),
		"Recursive generic self-reference",
		"Recursive generic specialization is not supported while the type is being defined.",
		DiagnosticLabel{Span: d.Span, Message: fmt.Sprintf("`%s` is specialized while its definition is still being resolved", d.TypeName)},
	)
	diagnostic.Code = DiagnosticCodeRecursiveGenericReference
	return diagnostic
}

type genericInstantiationCycleReference struct {
	StructName string
	FieldName  string
	Span       SourceSpan
}

type genericInstantiationCycleDiagnostic struct {
	Cycle []genericInstantiationCycleReference
}

func (d genericInstantiationCycleDiagnostic) build() Diagnostic {
	if len(d.Cycle) == 0 {
		panic("generic instantiation cycle diagnostic requires at least one reference")
	}
	primary := d.Cycle[0]
	path := make([]string, len(d.Cycle))
	secondary := make([]DiagnosticLabel, 0, len(d.Cycle)-1)
	for i, reference := range d.Cycle {
		path[i] = reference.StructName + "." + reference.FieldName
		if i > 0 {
			secondary = append(secondary, DiagnosticLabel{
				Span:    reference.Span,
				Message: fmt.Sprintf("`%s.%s` continues the growing instantiation cycle", reference.StructName, reference.FieldName),
			})
		}
	}
	message := "Generic instantiation cycle grows type arguments: " + strings.Join(path, " -> ")
	diagnostic := newLabeledDiagnostic(
		Error,
		message,
		"Generic instantiation cycle",
		"Recursive generic applications must preserve a finite set of type arguments.",
		DiagnosticLabel{
			Span:    primary.Span,
			Message: fmt.Sprintf("`%s.%s` participates in a cycle that grows type arguments", primary.StructName, primary.FieldName),
		},
		secondary...,
	)
	diagnostic.Code = DiagnosticCodeGenericInstantiationCycle
	return diagnostic
}

type methodIntroducedGenericReason uint8

const (
	methodGenericExplicitDeclaration methodIntroducedGenericReason = iota
	methodGenericInvalidOccurrence
	methodGenericSemanticLeak
)

type methodIntroducedGenericDiagnostic struct {
	Name   string
	Reason methodIntroducedGenericReason
	Span   SourceSpan
}

func (d methodIntroducedGenericDiagnostic) build() Diagnostic {
	label := "methods cannot declare their own generic parameters"
	switch d.Reason {
	case methodGenericExplicitDeclaration:
	case methodGenericInvalidOccurrence:
		label = fmt.Sprintf("`$%s` is not a generic parameter of the receiver type", d.Name)
	case methodGenericSemanticLeak:
		label = "this method contains a generic not provided by its receiver type"
	default:
		panic(fmt.Sprintf("unknown method-introduced generic reason: %d", d.Reason))
	}
	diagnostic := newLabeledDiagnostic(
		Error,
		"methods cannot introduce generic type parameters; use the receiver type's generics",
		"Method cannot introduce generic parameters",
		"Methods may only use generic parameters declared by their receiver type.",
		DiagnosticLabel{Span: d.Span, Message: label},
	)
	diagnostic.Code = DiagnosticCodeMethodIntroducedGeneric
	return diagnostic
}

type builtInTypeRedeclarationDiagnostic struct {
	Name string
	Span SourceSpan
}

func (d builtInTypeRedeclarationDiagnostic) build() Diagnostic {
	diagnostic := newLabeledDiagnostic(
		Error,
		fmt.Sprintf("%s is a built-in type and cannot be redeclared", d.Name),
		"Built-in type cannot be redeclared",
		fmt.Sprintf("`%s` is reserved as a built-in type.", d.Name),
		DiagnosticLabel{Span: d.Span, Message: fmt.Sprintf("`%s` cannot be declared here", d.Name)},
	)
	diagnostic.Code = DiagnosticCodeBuiltInTypeRedeclaration
	return diagnostic
}

type recursiveTypeAliasReference struct {
	From string
	To   string
	Span SourceSpan
}

type recursiveTypeAliasDiagnostic struct {
	Name         string
	FallbackSpan SourceSpan
	References   []recursiveTypeAliasReference
}

func (d recursiveTypeAliasDiagnostic) build() Diagnostic {
	closing := recursiveTypeAliasReference{From: d.Name, To: d.Name, Span: d.FallbackSpan}
	priorReferences := d.References
	if len(d.References) > 0 {
		closing = d.References[len(d.References)-1]
		priorReferences = d.References[:len(d.References)-1]
	}
	secondary := make([]DiagnosticLabel, 0, len(priorReferences))
	for _, reference := range priorReferences {
		secondary = append(secondary, DiagnosticLabel{
			Span:    reference.Span,
			Message: fmt.Sprintf("`%s` refers to `%s` here", reference.From, reference.To),
		})
	}
	diagnostic := newLabeledDiagnostic(
		Error,
		"Recursive type alias: "+d.Name,
		"Recursive type alias",
		fmt.Sprintf("Type alias `%s` eventually refers to itself.", d.Name),
		DiagnosticLabel{
			Span:    closing.Span,
			Message: fmt.Sprintf("`%s` refers back to `%s` here", closing.From, closing.To),
		},
		secondary...,
	)
	diagnostic.Code = DiagnosticCodeRecursiveTypeAlias
	return diagnostic
}

type recursiveStructLayoutReference struct {
	StructName string
	FieldName  string
	Span       SourceSpan
}

type recursiveStructLayoutDiagnostic struct {
	Cycle []recursiveStructLayoutReference
}

func (d recursiveStructLayoutDiagnostic) build() Diagnostic {
	primary := d.Cycle[0]
	secondary := make([]DiagnosticLabel, 0, len(d.Cycle)-1)
	for _, reference := range d.Cycle[1:] {
		secondary = append(secondary, DiagnosticLabel{
			Span:    reference.Span,
			Message: fmt.Sprintf("`%s.%s` continues the inline cycle", reference.StructName, reference.FieldName),
		})
	}
	legacyMessage := fmt.Sprintf(
		"Recursive field %s.%s has infinite size. %s",
		primary.StructName,
		primary.FieldName,
		recursiveLayoutDiagnostic,
	)
	diagnostic := newLabeledDiagnostic(
		Error,
		legacyMessage,
		"Recursive field has infinite size",
		recursiveLayoutDiagnostic,
		DiagnosticLabel{
			Span:    primary.Span,
			Message: fmt.Sprintf("`%s.%s` creates an infinite-size recursive layout", primary.StructName, primary.FieldName),
		},
		secondary...,
	)
	diagnostic.Code = DiagnosticCodeRecursiveStructLayout
	return diagnostic
}

type goImportResolutionDiagnostic struct {
	Path  string
	Cause string
	Span  SourceSpan
}

func (d goImportResolutionDiagnostic) build() Diagnostic {
	diagnostic := newLabeledDiagnostic(
		Error,
		fmt.Sprintf("Failed to resolve Go import '%s': %s", d.Path, d.Cause),
		"Failed to resolve Go import",
		d.Cause,
		DiagnosticLabel{Span: d.Span, Message: fmt.Sprintf("could not resolve Go package `%s`", d.Path)},
	)
	diagnostic.Code = DiagnosticCodeGoImportResolution
	return diagnostic
}

// cImportResolutionDiagnostic is a `use c:` import that failed: Cause is why,
// such as what the C compiler said about the headers or sources.
type cImportResolutionDiagnostic struct {
	Path  string
	Cause string
	Span  SourceSpan
}

func (d cImportResolutionDiagnostic) build() Diagnostic {
	diagnostic := newLabeledDiagnostic(
		Error,
		fmt.Sprintf("Failed to resolve C import '%s': %s", d.Path, d.Cause),
		"Failed to resolve C import",
		d.Cause,
		DiagnosticLabel{Span: d.Span, Message: fmt.Sprintf("could not resolve C import `%s`", d.Path)},
	)
	diagnostic.Code = DiagnosticCodeCImportResolution
	return diagnostic
}

// mathOperandDiagnostic reports `math::min`, `max` or `abs` given something
// that is not a number.
type mathOperandDiagnostic struct {
	Op     string
	Actual Type
	Span   SourceSpan
}

func (d mathOperandDiagnostic) build() Diagnostic {
	message := fmt.Sprintf("math::%s takes numbers, not %s", d.Op, formatTypeForDisplay(d.Actual))
	diagnostic := newLabeledDiagnostic(Error, message, "Not a number", "`min`, `max` and `abs` work on any integer or float type.", DiagnosticLabel{Span: d.Span, Message: fmt.Sprintf("this is a `%s`", formatTypeForDisplay(d.Actual))})
	diagnostic.Code = DiagnosticCodeIncorrectArgumentType
	return diagnostic
}

// jsonUnsupportedDiagnostic reports `json::encode` or `json::decode` asked
// for a type JSON has no form for.
type jsonUnsupportedDiagnostic struct {
	Decode bool
	Of     Type
	Why    string
	Span   SourceSpan
}

func (d jsonUnsupportedDiagnostic) build() Diagnostic {
	message := fmt.Sprintf("%s cannot be written as JSON: %s", formatTypeForDisplay(d.Of), d.Why)
	title := "No JSON form to write"
	if d.Decode {
		message = fmt.Sprintf("%s cannot be read from JSON: %s", formatTypeForDisplay(d.Of), d.Why)
		title = "No JSON form to read"
	}
	diagnostic := newLabeledDiagnostic(Error, message, title, "JSON has a form for text, numbers, truth values, lists, maps from text, values that may be absent, enums, and structs made of those. Leave a field out with `#json(skip: true)`, or build a `json::Value` by hand.", DiagnosticLabel{Span: d.Span, Message: "for this call"})
	diagnostic.Code = DiagnosticCodeIncorrectArgumentType
	return diagnostic
}

type ardImportResolutionDiagnostic struct {
	Path  string
	Cause string
	Span  SourceSpan
}

func (d ardImportResolutionDiagnostic) build() Diagnostic {
	diagnostic := newLabeledDiagnostic(
		Error,
		fmt.Sprintf("Failed to resolve import '%s': %s", d.Path, d.Cause),
		"Failed to resolve import",
		d.Cause,
		DiagnosticLabel{Span: d.Span, Message: fmt.Sprintf("could not resolve module `%s`", d.Path)},
	)
	diagnostic.Code = DiagnosticCodeImportResolution
	return diagnostic
}

type circularImportDiagnostic struct {
	Chain       []string
	ClosingSpan SourceSpan
}

func (d circularImportDiagnostic) build() Diagnostic {
	chain := strings.Join(d.Chain, " -> ")
	diagnostic := newLabeledDiagnostic(
		Error,
		"circular dependency detected: "+chain,
		"Circular dependency",
		chain,
		DiagnosticLabel{Span: d.ClosingSpan, Message: "this import closes the dependency cycle"},
	)
	diagnostic.Code = DiagnosticCodeCircularImport
	return diagnostic
}

func reanchorCircularImportDiagnostic(diagnostic Diagnostic, importerSpan SourceSpan) Diagnostic {
	if diagnostic.Code != DiagnosticCodeCircularImport {
		return diagnostic
	}
	secondary := make([]DiagnosticLabel, 0, len(diagnostic.Secondary)+1)
	secondary = append(secondary, diagnostic.Primary)
	secondary = append(secondary, diagnostic.Secondary...)
	diagnostic.Primary = DiagnosticLabel{
		Span:    importerSpan,
		Message: "this import leads to a dependency cycle",
	}
	diagnostic.Secondary = secondary
	return diagnostic
}

type moduleLoadDiagnostic struct {
	ImportPath string
	TargetFile string
	Cause      string
	ImportSpan SourceSpan
	// Faults are the places in the module's own file that kept it from
	// loading, when the cause has any: where its source does not parse.
	Faults []DiagnosticLabel
}

func (d moduleLoadDiagnostic) build() Diagnostic {
	diagnostic := newLabeledDiagnostic(
		Error,
		fmt.Sprintf("Failed to load module %s: %s", d.TargetFile, d.Cause),
		"Failed to load module",
		fmt.Sprintf("%s: %s", d.TargetFile, d.Cause),
		DiagnosticLabel{Span: d.ImportSpan, Message: fmt.Sprintf("module `%s` could not be loaded", d.ImportPath)},
		d.Faults...,
	)
	diagnostic.Code = DiagnosticCodeModuleLoadFailure
	return diagnostic
}

type duplicateImportDiagnostic struct {
	Name           string
	StatementStart parse.Point
	DuplicateSpan  SourceSpan
	OriginalSpan   SourceSpan
}

func (d duplicateImportDiagnostic) build() Diagnostic {
	diagnostic := newLabeledDiagnostic(
		Warn,
		fmt.Sprintf("%s Duplicate import: %s", d.StatementStart, d.Name),
		"Duplicate import",
		"",
		DiagnosticLabel{
			Span:    d.DuplicateSpan,
			Message: fmt.Sprintf("`%s` is imported again here", d.Name),
		},
		DiagnosticLabel{
			Span:    d.OriginalSpan,
			Message: "first imported here",
		},
	)
	diagnostic.Code = DiagnosticCodeDuplicateImport
	return diagnostic
}

type duplicateFieldDeclarationDiagnostic struct {
	Name          string
	DuplicateSpan SourceSpan
	OriginalSpan  SourceSpan
}

func (d duplicateFieldDeclarationDiagnostic) build() Diagnostic {
	diagnostic := newLabeledDiagnostic(
		Error,
		fmt.Sprintf("Duplicate field: %s", d.Name),
		"Duplicate field declaration",
		"",
		DiagnosticLabel{
			Span:    d.DuplicateSpan,
			Message: fmt.Sprintf("field `%s` is declared again here", d.Name),
		},
		DiagnosticLabel{
			Span:    d.OriginalSpan,
			Message: "first declared here",
		},
	)
	diagnostic.Code = DiagnosticCodeDuplicateFieldDeclaration
	return diagnostic
}

type duplicateDeclarationDiagnostic struct {
	Name          string
	DuplicateSpan SourceSpan
	OriginalSpan  SourceSpan
}

func (d duplicateDeclarationDiagnostic) build() Diagnostic {
	diagnostic := newLabeledDiagnostic(
		Error,
		fmt.Sprintf("Duplicate declaration: %s", d.Name),
		"Duplicate declaration",
		"",
		DiagnosticLabel{
			Span:    d.DuplicateSpan,
			Message: fmt.Sprintf("`%s` is declared again here", d.Name),
		},
		DiagnosticLabel{
			Span:    d.OriginalSpan,
			Message: "first declared here",
		},
	)
	diagnostic.Code = DiagnosticCodeDuplicateDeclaration
	return diagnostic
}

type fixedArrayLengthMismatchDiagnostic struct {
	Expected int
	Actual   int
	Span     SourceSpan
}

func (d fixedArrayLengthMismatchDiagnostic) build() Diagnostic {
	diagnostic := newLabeledDiagnostic(
		Error,
		fmt.Sprintf("Type mismatch: Expected %d elements, got %d", d.Expected, d.Actual),
		"Fixed array length mismatch",
		"",
		DiagnosticLabel{Span: d.Span, Message: fmt.Sprintf("expected %d elements, but found %d", d.Expected, d.Actual)},
	)
	diagnostic.Code = DiagnosticCodeTypeMismatch
	return diagnostic
}

// tupleDestructureNonTupleDiagnostic reports `let a, b = value` where value
// is not a tuple.
type tupleDestructureNonTupleDiagnostic struct {
	Actual Type
	Span   SourceSpan
}

func (d tupleDestructureNonTupleDiagnostic) build() Diagnostic {
	text := ""
	label := fmt.Sprintf("this is %s, not a tuple", d.Actual)
	switch d.Actual.(type) {
	case *Maybe:
		text = "Unwrap the Maybe first, for example with `try`, `match`, or `.or(...)`."
	case *Result:
		text = "Unwrap the Result first, for example with `try` or `match`."
	case *MutableRef:
		text = "Read the tuple through the pointer first with `.*`."
	}
	diagnostic := newLabeledDiagnostic(
		Error,
		fmt.Sprintf("Cannot destructure %s: expected a tuple", d.Actual),
		"Cannot destructure a non-tuple value",
		text,
		DiagnosticLabel{Span: d.Span, Message: label},
	)
	diagnostic.Code = DiagnosticCodeInvalidTupleDestructuring
	return diagnostic
}

// tupleDestructureArityDiagnostic reports a destructuring whose name count
// differs from the tuple's element count.
type tupleDestructureArityDiagnostic struct {
	Tuple     *Tuple
	Names     int
	NamesSpan SourceSpan
	ValueSpan SourceSpan
}

func (d tupleDestructureArityDiagnostic) build() Diagnostic {
	diagnostic := newLabeledDiagnostic(
		Error,
		fmt.Sprintf("Cannot destructure %s into %d names", d.Tuple, d.Names),
		"Tuple destructuring name count mismatch",
		"Bind every element, using `_` for the ones to discard.",
		DiagnosticLabel{Span: d.NamesSpan, Message: fmt.Sprintf("%d names", d.Names)},
		DiagnosticLabel{Span: d.ValueSpan, Message: fmt.Sprintf("this tuple has %d elements", len(d.Tuple.Elements()))},
	)
	diagnostic.Code = DiagnosticCodeInvalidTupleDestructuring
	return diagnostic
}

// redundantDestructuringSyntaxDiagnostic reports syntax that tuple
// destructuring accepts but does not need: parentheses around the names, or a
// comma after the last one. `ard format` removes both.
type redundantDestructuringSyntaxDiagnostic struct {
	Span          SourceSpan
	TrailingComma bool
}

func (d redundantDestructuringSyntaxDiagnostic) build() Diagnostic {
	legacy, title, label := "Redundant parentheses in tuple destructuring", "Redundant parentheses", "write the names without parentheses"
	if d.TrailingComma {
		legacy, title, label = "Redundant trailing comma in tuple destructuring", "Redundant trailing comma", "remove this comma"
	}
	diagnostic := newLabeledDiagnostic(Warn, legacy, title,
		"Tuple destructuring is written `let a, b = value`. `ard format` rewrites it.",
		DiagnosticLabel{Span: d.Span, Message: label})
	diagnostic.Code = DiagnosticCodeRedundantDestructuringSyntax
	return diagnostic
}

// tupleDestructureDuplicateNameDiagnostic reports a name bound twice by one
// destructuring.
type tupleDestructureDuplicateNameDiagnostic struct {
	Name      string
	Span      SourceSpan
	FirstSpan SourceSpan
}

func (d tupleDestructureDuplicateNameDiagnostic) build() Diagnostic {
	diagnostic := newLabeledDiagnostic(
		Error,
		fmt.Sprintf("Duplicate name in tuple destructuring: %s", d.Name),
		"Duplicate name in tuple destructuring",
		"",
		DiagnosticLabel{Span: d.Span, Message: fmt.Sprintf("`%s` is already bound by this destructuring", d.Name)},
		DiagnosticLabel{Span: d.FirstSpan, Message: "first bound here"},
	)
	diagnostic.Code = DiagnosticCodeInvalidTupleDestructuring
	return diagnostic
}

type homogeneousListMismatchDiagnostic struct {
	Expected     Type
	Actual       Type
	ExpectedSpan SourceSpan
	ActualSpan   SourceSpan
}

func (d homogeneousListMismatchDiagnostic) build() Diagnostic {
	diagnostic := newLabeledDiagnostic(
		Error,
		"Type mismatch: A list can only contain values of single type",
		"List element type mismatch",
		"All values in a list must have the same type.",
		DiagnosticLabel{Span: d.ActualSpan, Message: fmt.Sprintf("this element has type `%s`", d.Actual)},
		DiagnosticLabel{Span: d.ExpectedSpan, Message: fmt.Sprintf("the first element established type `%s`", d.Expected)},
	)
	diagnostic.Code = DiagnosticCodeTypeMismatch
	return diagnostic
}

type unexpectedListDiagnostic struct {
	Expected Type
	Span     SourceSpan
}

func (d unexpectedListDiagnostic) build() Diagnostic {
	diagnostic := newLabeledDiagnostic(
		Error,
		fmt.Sprintf("Expected %s but got a list", formatTypeForDisplay(d.Expected)),
		"Unexpected list",
		"",
		DiagnosticLabel{Span: d.Span, Message: fmt.Sprintf("expected `%s`, but found a list", d.Expected)},
	)
	diagnostic.Code = DiagnosticCodeTypeMismatch
	return diagnostic
}

type expectedMapTypeDiagnostic struct {
	Actual Type
	Span   SourceSpan
}

func (d expectedMapTypeDiagnostic) build() Diagnostic {
	diagnostic := newLabeledDiagnostic(
		Error,
		fmt.Sprintf("Expected map type but got %s", d.Actual),
		"Expected a map type",
		"",
		DiagnosticLabel{Span: d.Span, Message: fmt.Sprintf("`%s` is not a map type", d.Actual)},
	)
	diagnostic.Code = DiagnosticCodeTypeMismatch
	return diagnostic
}

type stringInterpolationMismatchDiagnostic struct {
	Actual Type
	Span   SourceSpan
}

func (d stringInterpolationMismatchDiagnostic) build() Diagnostic {
	diagnostic := newLabeledDiagnostic(
		Error,
		fmt.Sprintf("Type mismatch: Expected stringable value, got %s", d.Actual),
		"Value cannot be interpolated",
		"Interpolated values must support string conversion.",
		DiagnosticLabel{Span: d.Span, Message: fmt.Sprintf("`%s` cannot be converted to a string", d.Actual)},
	)
	diagnostic.Code = DiagnosticCodeTypeMismatch
	return diagnostic
}

type typeMismatchDiagnostic struct {
	Expected      Type
	Actual        Type
	ActualSpan    SourceSpan
	Expectation   *typeExpectation
	LegacyMessage string
}

type typeExpectation struct {
	Span SourceSpan
	Kind typeExpectationKind
}

type typeExpectationKind uint8

const (
	expectationUnknown typeExpectationKind = iota
	expectationAnnotation
	expectationReturnAnnotation
)

func (d typeMismatchDiagnostic) build() Diagnostic {
	primaryMessage := fmt.Sprintf("this expression has type `%s`", d.Actual)
	if d.Expectation == nil {
		primaryMessage = fmt.Sprintf("expected `%s`, but this expression has type `%s`", d.Expected, d.Actual)
	}

	secondary := make([]DiagnosticLabel, 0, 1)
	if d.Expectation != nil {
		message := fmt.Sprintf("this requires `%s`", d.Expected)
		switch d.Expectation.Kind {
		case expectationAnnotation:
			message = fmt.Sprintf("this annotation requires `%s`", d.Expected)
		case expectationReturnAnnotation:
			message = fmt.Sprintf("this return annotation requires `%s`", d.Expected)
		}
		secondary = append(secondary, DiagnosticLabel{Span: d.Expectation.Span, Message: message})
	}

	legacyMessage := d.LegacyMessage
	if legacyMessage == "" {
		legacyMessage = typeMismatch(d.Expected, d.Actual)
	}
	diagnostic := newLabeledDiagnostic(
		Error,
		legacyMessage,
		"Type mismatch",
		"",
		DiagnosticLabel{Span: d.ActualSpan, Message: primaryMessage},
		secondary...,
	)
	diagnostic.Code = DiagnosticCodeTypeMismatch
	return diagnostic
}

// removedConversionMethod names the tiered replacement for a numeric
// conversion method removed by ADR 0072, so the error carries a fix instead of
// only reporting that the method is gone.
func removedConversionMethod(receiver string, member string) string {
	switch receiver {
	case "Byte", "Rune":
		if member == "to_int" {
			return "Int::from(value)"
		}
	case "Int":
		if member == "to_f64" {
			// Int may be 64 bits, so widening is lossy and takes `fit`.
			return "Float64::fit(value)"
		}
	case "Float64":
		if member == "to_int" {
			return "Int::try(value) or Int::fit(value)"
		}
	}
	return ""
}

// parseFaults points at each place a module's source did not parse, when
// that is why it could not be loaded.
func parseFaults(err error) []DiagnosticLabel {
	var failed *ModuleParseError
	if !errors.As(err, &failed) {
		return nil
	}
	faults := make([]DiagnosticLabel, len(failed.Errors))
	for i, fault := range failed.Errors {
		location := fault.Location
		// The parser leaves a position it does not know as zero.
		location.Start.Row, location.Start.Col = max(location.Start.Row, 1), max(location.Start.Col, 1)
		location.End.Row, location.End.Col = max(location.End.Row, location.Start.Row), max(location.End.Col, location.Start.Col)
		faults[i] = DiagnosticLabel{Span: SourceSpan{FilePath: failed.FilePath, Location: location}, Message: fault.Message}
	}
	return faults
}
