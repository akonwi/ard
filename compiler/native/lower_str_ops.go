package native

import (
	"fmt"

	"github.com/akonwi/ard/compiler/air"
)

// strOpFuncs names the runtime function behind each of the newer
// operations on strings.
var strOpFuncs = map[string]string{
	"to_lower": "ard_str_to_lower", "to_upper": "ard_str_to_upper", "split": "ard_str_split", "repeat": "ard_str_repeat",
	"trim_prefix": "ard_str_trim_prefix", "trim_suffix": "ard_str_trim_suffix",
	"trim_start": "ard_str_trim_start", "trim_end": "ard_str_trim_end",
	"index_of": "ard_str_index_of", "last_index_of": "ard_str_last_index_of", "join": "ard_str_join",
}

// strOp lowers one of the newer operations on strings: a method of the
// target string, or `Str::join` of a list and a separator. Each is a call
// to the runtime; a search answers with a place or -1, which becomes a
// place that may be absent.
func (c *fnCtx) strOp(e *air.Expr) (Temp, error) {
	payload, _ := e.Payload.(*air.StrOpExprPayload)
	if payload == nil {
		return NoTemp, fmt.Errorf("native: a string operation with no name")
	}
	name, ok := strOpFuncs[payload.Op]
	if !ok {
		return NoTemp, fmt.Errorf("native: unknown string operation %s", payload.Op)
	}
	var operands []Temp
	if e.Target != nil {
		target, err := c.expr(e.Target)
		if err != nil {
			return NoTemp, err
		}
		operands = append(operands, target)
	}
	args, err := c.exprs(e.Args, nil)
	if err != nil {
		return NoTemp, err
	}
	result := c.rt(name, append(operands, args...)...)
	if payload.Op != "index_of" && payload.Op != "last_index_of" {
		return result, nil
	}
	maybeT, err := c.ty(e.Type)
	if err != nil {
		return NoTemp, err
	}
	found := c.zero(maybeT)
	err = c.ifThen(c.cmp(CmpGe, result, c.constInt(c.l.i64, 0)), func() error {
		c.setField(found, maybeSome, c.constInt(c.l.u8, 1))
		c.setField(found, maybeValue, result)
		return nil
	})
	return found, err
}
