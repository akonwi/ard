package checker

import (
	"fmt"

	"github.com/akonwi/ard/compiler/parse"
)

// Numbers as text (ADR 0110): `T::parse(text)` reads a number of type T,
// and `T::format(value, ...)` writes one in a base or with a set count of
// digits after the point.

// NumParse is `T::parse(text)`, or for an integer type `T::parse(text,
// base: n)`. It is nothing when the text is not a number of type Of.
type NumParse struct {
	Text Expression
	// Base is nil for a float, which is read in base 10.
	Base Expression
	Of   Type
}

func (n *NumParse) Type() Type { return MakeMaybe(n.Of) }

// NumFormat is `T::format(value, base: n)` for an integer type and
// `T::format(value, digits: n)` for a float type.
type NumFormat struct {
	Value Expression
	// Param is the base, or the count of digits.
	Param Expression
	Of    Type
}

func (n *NumFormat) Type() Type { return Str }

// checkNumberText checks `T::parse` and `T::format` for a number type T. It
// returns false when the call is neither.
func (c *Checker) checkNumberText(s *parse.StaticFunction, of Type) (Expression, bool) {
	name := s.Function.Name
	if (name != "parse" && name != "format") || !isNumericScalar(of) || of == Rune {
		return nil, false
	}
	full := of.String() + "::" + name
	if c.rejectSpreadForFixedCall(s.Function.Args) {
		return nil, true
	}
	if len(s.Function.TypeArgs) > 0 {
		c.addInvalidFunctionTypeArguments(full, 0, len(s.Function.TypeArgs), false, s.GetLocation(), full+" does not take type arguments")
		return nil, true
	}
	args := s.Function.Args
	float := isFloatScalar(of)
	// What the second argument is, and what it is called.
	second := "base"
	if name == "format" && float {
		second = "digits"
	}
	wanted, least := 2, 2
	switch {
	case name == "parse" && float:
		wanted, least = 1, 1
	case name == "parse":
		least = 1
	}
	if len(args) < least || len(args) > wanted {
		expected := fmt.Sprint(wanted)
		if least != wanted {
			expected = fmt.Sprintf("%d or %d", least, wanted)
		}
		c.addArgumentCount(expected, len(args), s.GetLocation(), "")
		return nil, true
	}
	if args[0].Name != "" {
		c.addUnknownNamedArgument(args[0].Name, args[0].GetLocation(), full+" takes its first argument without a name")
		return nil, true
	}
	if len(args) == 2 && args[1].Name != "" && args[1].Name != second {
		c.addUnknownNamedArgument(args[1].Name, args[1].GetLocation(), fmt.Sprintf("%s takes `%s`", full, second))
		return nil, true
	}
	firstType := Type(Str)
	if name == "format" {
		firstType = of
	}
	first := c.checkExprAs(args[0].Value, firstType)
	if first == nil {
		return nil, true
	}
	if !c.areCompatible(firstType, first.Type()) {
		c.addTypeMismatch(firstType, first.Type(), args[0].Value.GetLocation())
		return nil, true
	}
	var param Expression
	if len(args) == 2 {
		param = c.checkExprAs(args[1].Value, Int)
		if param == nil {
			return nil, true
		}
		if !c.areCompatible(Int, param.Type()) {
			c.addTypeMismatch(Int, param.Type(), args[1].Value.GetLocation())
			return nil, true
		}
	}
	if name == "parse" {
		return &NumParse{Text: first, Base: param, Of: of}, true
	}
	return &NumFormat{Value: first, Param: param, Of: of}, true
}
