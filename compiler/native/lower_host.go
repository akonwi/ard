package native

import (
	"fmt"
	"github.com/akonwi/ard/compiler/cimport"

	"github.com/akonwi/ard/compiler/air"
)

// hostCall lowers a call to one of the host functions HostResolver declares.
// Each is implemented here against the native runtime.
func (c *fnCtx) hostCall(e *air.Expr) (Temp, error) {
	p := e.Payload.(*air.ForeignExprPayload)
	if p.Target != "go" {
		return NoTemp, fmt.Errorf("native: unsupported foreign target %q", p.Target)
	}
	if p.Spread != nil {
		return NoTemp, fmt.Errorf("native: spread arguments are not supported yet")
	}
	if p.Namespace == cimport.RuntimeModulePath {
		return c.ardC(e, p)
	}
	if cimport.IsGoPath(p.Namespace) {
		return c.cCall(e, p)
	}
	if p.Namespace == runtimePackagePath {
		return c.runtimeModuleCall(e, p.Symbol)
	}
	name := p.Namespace + "." + p.Symbol
	switch name {
	case "fmt.Println", "fmt.Print", "fmt.Sprint", "fmt.Sprintln":
		newline := p.Symbol == "Println" || p.Symbol == "Sprintln"
		text, err := c.formatOperands(e.Args, newline)
		if err != nil {
			return NoTemp, err
		}
		if p.Symbol == "Sprint" || p.Symbol == "Sprintln" {
			return text, nil
		}
		c.rt("ard_write", c.constInt(c.l.i32, 1), text)
		written := c.getField(text, strLen)
		if c.l.drops != nil {
			c.rt("ard_str_free", text)
		}
		return c.okResult(e.Type, written)
	case "strconv.Itoa":
		v, err := c.expr(&e.Args[0])
		if err != nil {
			return NoTemp, err
		}
		return c.rt("ard_str_from_int", v), nil
	case "strconv.Atoi":
		s, err := c.expr(&e.Args[0])
		if err != nil {
			return NoTemp, err
		}
		t, err := c.ty(e.Type)
		if err != nil {
			return NoTemp, err
		}
		out := c.constInt(c.l.i64, 0)
		parsed := c.rt("ard_str_to_int", s, c.addrOf(out))
		result := c.zero(t)
		err = c.ifElse(parsed, func() error {
			c.setField(result, resultOk, c.constInt(c.l.u8, 1))
			c.setField(result, resultValue, out)
			return nil
		}, func() error {
			message := c.join(c.constStr(`strconv.Atoi: parsing "`), c.concat(s, c.constStr(`": invalid syntax`)))
			c.setField(result, resultError, c.errorValue(message))
			return nil
		})
		return result, err
	case "strings.TrimSpace":
		s, err := c.expr(&e.Args[0])
		if err != nil {
			return NoTemp, err
		}
		return c.rt("ard_str_trim", s), nil
	case "strings.Contains", "strings.HasPrefix", "strings.HasSuffix":
		args, err := c.exprs(e.Args, nil)
		if err != nil {
			return NoTemp, err
		}
		fn := map[string]string{
			"Contains":  "ard_str_contains",
			"HasPrefix": "ard_str_starts_with",
			"HasSuffix": "ard_str_ends_with",
		}[p.Symbol]
		return c.rt(fn, args[0], args[1]), nil
	}
	return NoTemp, fmt.Errorf("native: Go function %s is not available on the native target", name)
}

// runtimeModuleCall lowers a call to a function of `ard/rt`, which is a
// call to the runtime function of the same signature.
func (c *fnCtx) runtimeModuleCall(e *air.Expr, name string) (Temp, error) {
	symbol, ok := runtimeModuleFuncs[name]
	if !ok {
		return NoTemp, fmt.Errorf("native: the runtime has no function %s", name)
	}
	if part := mbedtlsPartOf(symbol); part > c.l.out.MbedTLS {
		c.l.out.MbedTLS = part
	}
	args, err := c.exprs(e.Args, nil)
	if err != nil {
		return NoTemp, err
	}
	if runtimeFuncs[symbol].ret == 'v' {
		c.rt(symbol, args...)
		return c.zeroOf(e.Type)
	}
	return c.rt(symbol, args...), nil
}

// okResult builds a successful Result of the given AIR type.
func (c *fnCtx) okResult(id air.TypeID, value Temp) (Temp, error) {
	t, err := c.ty(id)
	if err != nil {
		return NoTemp, err
	}
	if t.Kind != KindStruct || len(t.Fields) != 3 || t.Fields[resultValue].Type != c.typeOf(value) {
		return NoTemp, fmt.Errorf("native: cannot build %s from %s", t, c.typeOf(value))
	}
	result := c.zero(t)
	c.setField(result, resultOk, c.constInt(c.l.u8, 1))
	c.setField(result, resultValue, value)
	return result, nil
}

// formatOperands renders print operands as Go's Print and Println do:
// Println separates every operand with a space and ends the line; Print adds
// a space only between operands when neither is a string.
func (c *fnCtx) formatOperands(args []air.Expr, line bool) (Temp, error) {
	out := c.constStr("")
	previousIsStr := false
	for i := range args {
		arg := &args[i]
		var text Temp
		isStr := false
		if (arg.Kind == air.ExprInterfaceConversion || arg.Kind == air.ExprToAny) && arg.Target != nil {
			// The operand's static type is known, so it is formatted without
			// boxing it first.
			inner := arg.Target
			id, err := c.cty(inner.Type)
			if err != nil {
				return NoTemp, err
			}
			info, err := c.l.tt.info(id)
			if err != nil {
				return NoTemp, err
			}
			value, err := c.expr(inner)
			if err != nil {
				return NoTemp, err
			}
			isStr = info.Kind == air.TypeStr
			if info.Kind == air.TypeAny {
				text = c.showAny(value)
			} else {
				at := c.addrOf(c.copyOf(value))
				if text, err = c.showAt(id, at); err != nil {
					return NoTemp, err
				}
				if c.drops != nil && c.drops.Owning[arg] {
					// The operand is a new value that only this call sees.
					if err := c.dropAt(id, at); err != nil {
						return NoTemp, err
					}
				}
			}
		} else {
			value, err := c.expr(arg)
			if err != nil {
				return NoTemp, err
			}
			if c.typeOf(value) != c.l.anyT {
				return NoTemp, fmt.Errorf("native: print operand of type %s", c.typeOf(value))
			}
			text = c.showAny(value)
		}
		if i > 0 && (line || (!isStr && !previousIsStr)) {
			out = c.join(out, c.constStr(" "))
		}
		out = c.join(out, text)
		previousIsStr = isStr
	}
	if line {
		out = c.join(out, c.constStr("\n"))
	}
	return out, nil
}
