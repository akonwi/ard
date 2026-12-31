package native

import (
	"fmt"

	"github.com/akonwi/ard/compiler/air"
)

// channelElem returns the element type of a channel-typed expression,
// looking through a reference.
func (c *fnCtx) channelElem(e *air.Expr) (*Type, error) {
	id, err := c.channelElemID(e)
	if err != nil {
		return nil, err
	}
	return c.l.nt(id)
}

// channelElemID is channelElem for the element's AIR type.
func (c *fnCtx) channelElemID(e *air.Expr) (air.TypeID, error) {
	elem, _, err := c.referent(e.Type)
	if err != nil {
		return air.NoType, err
	}
	info, err := c.l.tt.info(elem)
	if err != nil {
		return air.NoType, err
	}
	switch info.Kind {
	case air.TypeChannel, air.TypeReceiver, air.TypeSender:
		return info.Elem, nil
	}
	return air.NoType, fmt.Errorf("native: %s is not a channel", info.Name)
}

func (c *fnCtx) concurrency(e *air.Expr) (Temp, error) {
	switch e.Kind {
	case air.ExprAsyncStart:
		task, _, err := c.through(&e.Args[0])
		if err != nil {
			return NoTemp, err
		}
		c.rt("ard_async_start", c.getField(task, closureFn), c.getField(task, closureEnv))
		return c.zeroOf(e.Type)
	case air.ExprMakeChannel:
		info, err := c.info(e.Type)
		if err != nil {
			return NoTemp, err
		}
		elemT, err := c.l.nt(info.Elem)
		if err != nil {
			return NoTemp, err
		}
		capacity, err := c.optionalBound(&e.Args[0], c.constInt(c.l.i64, 0))
		if err != nil {
			return NoTemp, err
		}
		return c.rt("ard_chan_new", capacity, c.sizeOf(elemT), c.leafOf(elemT)), nil
	case air.ExprChannelNarrow:
		channel, _, err := c.through(&e.Args[0])
		return channel, err
	case air.ExprChannelClose:
		channel, _, err := c.through(&e.Args[0])
		if err != nil {
			return NoTemp, err
		}
		c.rt("ard_chan_close", channel)
		return c.zeroOf(e.Type)
	case air.ExprChannelSend:
		elemT, err := c.channelElem(&e.Args[0])
		if err != nil {
			return NoTemp, err
		}
		channel, _, err := c.through(&e.Args[0])
		if err != nil {
			return NoTemp, err
		}
		value, err := c.expr(&e.Args[1])
		if err != nil {
			return NoTemp, err
		}
		if c.typeOf(value) != elemT {
			return NoTemp, fmt.Errorf("native: channel element is %s, want %s", c.typeOf(value), elemT)
		}
		c.rt("ard_chan_send", channel, c.addrOf(c.copyOf(value)))
		return c.zeroOf(e.Type)
	case air.ExprChannelRecv:
		elemT, err := c.channelElem(&e.Args[0])
		if err != nil {
			return NoTemp, err
		}
		channel, _, err := c.through(&e.Args[0])
		if err != nil {
			return NoTemp, err
		}
		t, err := c.ty(e.Type)
		if err != nil {
			return NoTemp, err
		}
		out := c.zero(elemT)
		received := c.rt("ard_chan_recv", channel, c.addrOf(out))
		result := c.zero(t)
		c.setField(result, maybeSome, received)
		// A value that is kept in a box gets one only when there is a
		// value: a closed channel gives nothing to keep.
		err = c.ifThen(received, func() error {
			c.setField(result, maybeValue, out)
			return nil
		})
		return result, err
	}
	return NoTemp, fmt.Errorf("native: unsupported concurrency expression %d", e.Kind)
}

// selectExpr lowers `select` (ADR 0032): operands are evaluated in source
// order, the runtime picks an arm, and that arm's body runs.
func (c *fnCtx) selectExpr(e *air.Expr) (Temp, error) {
	p := e.Payload.(*air.SelectExprPayload)
	result, err := c.zeroOf(e.Type)
	if err != nil {
		return NoTemp, err
	}
	armT := c.l.selectArmT
	var channelArms []int
	hasDefault := false
	for i := range p.Cases {
		if p.Cases[i].Kind == air.SelectArmDefault {
			hasDefault = true
			continue
		}
		channelArms = append(channelArms, i)
	}
	slots := map[int]Temp{}
	// The table is filled once every operand is evaluated: a `try` among
	// them may leave the function first.
	type entry struct {
		channel, value Temp
		kind           int64
	}
	entries := make([]entry, len(channelArms))
	// unused frees, once an arm is chosen, the values no arm body will see.
	var unused []func(chosen Temp) error
	for n, i := range channelArms {
		arm := &p.Cases[i]
		elemT, err := c.channelElem(arm.Channel)
		if err != nil {
			return NoTemp, err
		}
		channel, _, err := c.through(arm.Channel)
		if err != nil {
			return NoTemp, err
		}
		var value Temp
		kind := int64(0)
		if arm.Kind == air.SelectArmSend {
			kind = 1
			if value, err = c.expr(arm.Value); err != nil {
				return NoTemp, err
			}
			value = c.copyOf(value)
		} else {
			value = c.zero(elemT)
			slots[i] = value
		}
		if c.drops != nil {
			elem, err := c.channelElemID(arm.Channel)
			if err != nil {
				return NoTemp, err
			}
			// A value that was to be sent is left over when another arm is
			// chosen; a received value is, when its arm does not bind it.
			leftover := CmpNe
			if arm.Kind != air.SelectArmSend {
				leftover = CmpEq
			}
			if arm.Kind == air.SelectArmSend || !arm.HasBind {
				index, held := int64(n), value
				unused = append(unused, func(chosen Temp) error {
					return c.ifThen(c.cmp(leftover, chosen, c.constInt(c.l.i64, index)), func() error {
						return c.dropAt(elem, c.addrOf(held))
					})
				})
			}
		}
		entries[n] = entry{channel: channel, value: value, kind: kind}
	}
	count := c.constInt(c.l.u64, int64(len(channelArms)+1))
	arms := c.rt("ard_alloc", c.bin(BinMul, c.sizeOf(armT), count))
	for n, filled := range entries {
		at := c.elemAddr(arms, armT, c.constInt(c.l.i64, int64(n)))
		c.store(c.fieldAddr(at, armT, 0), filled.channel)
		c.store(c.fieldAddr(at, armT, 1), c.addrOf(filled.value))
		c.store(c.fieldAddr(at, armT, 2), c.constInt(c.l.u8, filled.kind))
	}
	var defaultFlag int64
	if hasDefault {
		defaultFlag = 1
	}
	chosen := c.rt("ard_select", arms, c.constInt(c.l.i64, int64(len(channelArms))), c.constInt(c.l.u8, defaultFlag))
	// Whether each receiving arm got a value is read out of the table here,
	// so the table can be freed before an arm body runs and perhaps returns.
	received := map[int]Temp{}
	for n, i := range channelArms {
		if p.Cases[i].HasBind {
			entry := c.elemAddr(arms, armT, c.constInt(c.l.i64, int64(n)))
			received[i] = c.load(c.fieldAddr(entry, armT, 3), c.l.u8)
		}
	}
	if c.drops != nil {
		c.rt("ard_free", arms)
		for _, free := range unused {
			if err := free(chosen); err != nil {
				return NoTemp, err
			}
		}
		// The values to send are the channels' or freed now, before an
		// arm's body may leave the function.
		c.letGo(e)
	}
	for n, i := range channelArms {
		arm := &p.Cases[i]
		index := c.constInt(c.l.i64, int64(n))
		if err := c.ifThen(c.cmp(CmpEq, chosen, index), func() error {
			if arm.HasBind {
				v, err := c.local(arm.BindLocal)
				if err != nil {
					return err
				}
				bound := c.zero(v.typ)
				c.setField(bound, maybeSome, received[i])
				c.setField(bound, maybeValue, slots[i])
				if err := c.bindLocal(arm.BindLocal, bound); err != nil {
					return err
				}
			}
			return c.blockInto(&arm.Body, result)
		}); err != nil {
			return NoTemp, err
		}
	}
	for i := range p.Cases {
		if p.Cases[i].Kind != air.SelectArmDefault {
			continue
		}
		if err := c.ifThen(c.cmp(CmpLt, chosen, c.constInt(c.l.i64, 0)), func() error {
			return c.blockInto(&p.Cases[i].Body, result)
		}); err != nil {
			return NoTemp, err
		}
	}
	return result, nil
}
