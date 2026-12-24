package native

import (
	"fmt"

	"github.com/akonwi/ard/compiler/air"
)

// match lowers a compiled pattern match (ADR 0083): the subjects are
// evaluated once, the decision tree becomes nested conditionals, and each
// reachable Run node runs its arm.
func (c *fnCtx) match(e *air.Expr) (Temp, error) {
	p := e.Payload.(*air.MatchExprPayload)
	result, err := c.zeroOf(e.Type)
	if err != nil {
		return NoTemp, err
	}
	subjects := make([]Temp, len(e.Args))
	for i := range e.Args {
		v, _, err := c.through(&e.Args[i])
		if err != nil {
			return NoTemp, err
		}
		subjects[i] = v
	}
	m := &matchCtx{c: c, p: p, subjects: subjects, result: result}
	return result, m.decision(&p.Tree)
}

type matchCtx struct {
	c        *fnCtx
	p        *air.MatchExprPayload
	subjects []Temp
	result   Temp
}

// value reads a match variable. Reads are pure projections of the subjects,
// so a variable is simply recomputed wherever it is used.
func (m *matchCtx) value(id air.MatchVarID) (Temp, error) {
	c := m.c
	if id < 0 || int(id) >= len(m.p.Vars) {
		return NoTemp, fmt.Errorf("native: invalid match variable %d", id)
	}
	v := m.p.Vars[id]
	if v.Source == air.MatchVarSubject {
		if v.Index < 0 || v.Index >= len(m.subjects) {
			return NoTemp, fmt.Errorf("native: invalid match subject %d", v.Index)
		}
		return m.subjects[v.Index], nil
	}
	parent, err := m.value(v.Parent)
	if err != nil {
		return NoTemp, err
	}
	switch v.Source {
	case air.MatchVarTupleElem:
		return c.getField(parent, v.Index), nil
	case air.MatchVarMaybeSome:
		return c.getField(parent, maybeValue), nil
	case air.MatchVarResultOk:
		return c.getField(parent, resultValue), nil
	case air.MatchVarResultErr:
		return c.getField(parent, resultError), nil
	case air.MatchVarUnionMember:
		info, err := c.info(m.p.Vars[v.Parent].Type)
		if err != nil {
			return NoTemp, err
		}
		if info.Kind == air.TypeReference {
			if info, err = c.l.tt.info(info.Elem); err != nil {
				return NoTemp, err
			}
		}
		for i, member := range info.Members {
			if member.Tag == v.Tag {
				return c.getField(c.getField(parent, unionPayload), i), nil
			}
		}
		return NoTemp, fmt.Errorf("native: union %s has no member with tag %d", info.Name, v.Tag)
	}
	return NoTemp, fmt.Errorf("native: unsupported match variable source %d", v.Source)
}

func (m *matchCtx) test(subject Temp, test *air.MatchTest) (Temp, error) {
	c := m.c
	t := c.typeOf(subject)
	switch test.Kind {
	case air.MatchTestBool:
		if test.Bool {
			return subject, nil
		}
		return c.not(subject), nil
	case air.MatchTestIntRange:
		if !t.IsInt() {
			return NoTemp, fmt.Errorf("native: integer pattern on %s", t)
		}
		if test.Start == test.End {
			return c.cmp(CmpEq, subject, c.constInt(t, int64(test.Start))), nil
		}
		low := c.cmp(CmpGe, subject, c.constInt(t, int64(test.Start)))
		return c.bin(BinAnd, low, c.cmp(CmpLe, subject, c.constInt(t, int64(test.End)))), nil
	case air.MatchTestStr:
		return c.rt("ard_str_eq", subject, c.constStr(test.Str)), nil
	case air.MatchTestEnum:
		return c.cmp(CmpEq, subject, c.constInt(t, int64(test.Discriminant))), nil
	case air.MatchTestMaybeSome, air.MatchTestResultOk:
		return c.getField(subject, 0), nil
	case air.MatchTestMaybeNone, air.MatchTestResultErr:
		return c.not(c.getField(subject, 0)), nil
	case air.MatchTestUnionTag:
		return c.cmp(CmpEq, c.getField(subject, unionTag), c.constInt(c.l.u32, int64(test.Tag))), nil
	}
	return NoTemp, fmt.Errorf("native: unsupported match test kind %d", test.Kind)
}

func (m *matchCtx) decision(d *air.Decision) error {
	c := m.c
	switch d.Kind {
	case air.DecisionFail:
		c.panicStr("unreachable match failure")
		return nil
	case air.DecisionRun:
		if d.Arm < 0 || d.Arm >= len(m.p.Arms) {
			return fmt.Errorf("native: invalid match arm %d", d.Arm)
		}
		arm := &m.p.Arms[d.Arm]
		for _, binding := range arm.Bindings {
			v, err := m.value(binding.Var)
			if err != nil {
				return err
			}
			if err := c.bindLocal(binding.Local, v); err != nil {
				return err
			}
		}
		return c.blockInto(&arm.Body, m.result)
	case air.DecisionSwitch:
		subject, err := m.value(d.Var)
		if err != nil {
			return err
		}
		return m.cases(d, subject, 0)
	}
	return fmt.Errorf("native: unknown decision kind %d", d.Kind)
}

func (m *matchCtx) cases(d *air.Decision, subject Temp, i int) error {
	if i >= len(d.Cases) {
		if d.Fallback != nil {
			return m.decision(d.Fallback)
		}
		return nil
	}
	if d.Fallback == nil && i == len(d.Cases)-1 {
		// The cases are exhaustive, so the last one needs no test.
		return m.decision(&d.Cases[i].Then)
	}
	cond, err := m.test(subject, &d.Cases[i].Test)
	if err != nil {
		return err
	}
	return m.c.ifElse(cond,
		func() error { return m.decision(&d.Cases[i].Then) },
		func() error { return m.cases(d, subject, i+1) })
}

func (c *fnCtx) matchMaybe(e *air.Expr) (Temp, error) {
	p := e.Payload.(*air.MaybeMatchExprPayload)
	result, err := c.zeroOf(e.Type)
	if err != nil {
		return NoTemp, err
	}
	subject, _, err := c.through(e.Target)
	if err != nil {
		return NoTemp, err
	}
	err = c.ifElse(c.getField(subject, maybeSome), func() error {
		if p.SomeLocal >= 0 {
			if err := c.bindLocal(p.SomeLocal, c.getField(subject, maybeValue)); err != nil {
				return err
			}
		}
		return c.blockInto(&p.Some, result)
	}, func() error {
		return c.blockInto(&p.None, result)
	})
	return result, err
}
