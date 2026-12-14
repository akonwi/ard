package interp

import "github.com/akonwi/ard/compiler/air"

func (c *funcCompiler) compileConcurrency(e *air.Expr) error {
	c.pc.bp.usesConcurrency = true
	if e.Kind == air.ExprSelect {
		return c.compileSelect(e.SelectPayload())
	}
	for i := range e.Args {
		if err := c.compileExpr(&e.Args[i]); err != nil {
			return err
		}
		if i == 0 {
			switch e.Kind {
			case air.ExprChannelSend, air.ExprChannelRecv, air.ExprChannelClose, air.ExprChannelNarrow:
				c.emit(OpChannelRead, 0, 0, 0)
			}
		}
	}
	switch e.Kind {
	case air.ExprAsyncStart:
		c.emit(OpAsyncStart, 0, 0, 0)
	case air.ExprMakeChannel:
		c.emit(OpMakeChannel, 0, 0, 0)
	case air.ExprChannelSend:
		c.emit(OpChannelSend, 0, 0, 0)
	case air.ExprChannelRecv:
		c.emit(OpChannelRecv, 0, 0, 0)
	case air.ExprChannelClose:
		c.emit(OpChannelClose, 0, 0, 0)
	}
	return nil
}

func (c *funcCompiler) compileSelect(p *air.SelectExprPayload) error {
	spec := selectSpec{arms: make([]selectArm, len(p.Cases))}
	for _, arm := range p.Cases {
		if arm.Channel != nil {
			if err := c.compileExpr(arm.Channel); err != nil {
				return err
			}
			c.emit(OpChannelRead, 0, 0, 0)
			spec.operands++
		}
		if arm.Value != nil {
			if err := c.compileExpr(arm.Value); err != nil {
				return err
			}
			c.emit(OpChannelCopy, 0, 0, 0)
			spec.operands++
		}
	}
	dispatch := c.emit(OpSelect, 0, 0, 0)
	ends := make([]int, 0, len(p.Cases))
	for i := range p.Cases {
		arm := &p.Cases[i]
		spec.arms[i] = selectArm{kind: arm.Kind, pc: len(c.code), hasBind: arm.HasBind}
		if arm.HasBind {
			if c.isBoxed(arm.BindLocal) {
				c.emit(OpAllocBox, int32(arm.BindLocal), 0, 0)
			}
			c.emitStoreLocal(arm.BindLocal)
		}
		if err := c.compileBlock(&arm.Body, true); err != nil {
			return err
		}
		if arm.Body.Result == nil {
			c.emit(OpConstVoid, 0, 0, 0)
		}
		ends = append(ends, c.emit(OpJump, 0, 0, 0))
	}
	for _, jump := range ends {
		c.code[jump].A = int32(len(c.code))
	}
	c.code[dispatch].A = int32(len(c.pc.bp.selectSpecs))
	c.pc.bp.selectSpecs = append(c.pc.bp.selectSpecs, spec)
	return nil
}
