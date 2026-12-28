package native

import (
	"fmt"

	"github.com/akonwi/ard/compiler/air"
)

// `value.copy()` is a deep copy. It starts from a plain copy of the value,
// which still shares every list buffer and map with the original, and then
// replaces each piece of storage the copy refers to with a duplicate. The
// replacement is generated per type as `void copy(ptr value)`, working in
// place on the value at the address it is given.

// ownsStorage reports whether a value of the type refers to storage that a
// deep copy has to duplicate and that its owner frees.
func (l *lowerer) ownsStorage(id air.TypeID) (bool, error) {
	return l.ownsStorageIn(id, map[air.TypeID]bool{})
}

func (l *lowerer) ownsStorageIn(id air.TypeID, visiting map[air.TypeID]bool) (bool, error) {
	info, err := l.tt.info(id)
	if err != nil {
		return false, err
	}
	any := func(ids ...air.TypeID) (bool, error) {
		// A type that reaches itself does so through a list or a map, which
		// has already answered the question.
		if visiting[id] {
			return false, nil
		}
		visiting[id] = true
		defer delete(visiting, id)
		for _, part := range ids {
			owns, err := l.ownsStorageIn(part, visiting)
			if err != nil || owns {
				return owns, err
			}
		}
		return false, nil
	}
	switch info.Kind {
	case air.TypeList, air.TypeMap:
		return true, nil
	case air.TypeStr:
		// A collected program shares a string's bytes between copies. A
		// program that frees its values gives each copy bytes of its own.
		return l.drops != nil, nil
	case air.TypeFunction, air.TypeTraitObject, air.TypeAny:
		// A closure has an environment, and a trait value or a dynamically
		// typed value has the value it was made from. A program that frees
		// its values frees those. None is ever copied: the checker has no
		// `.copy()` for them.
		return l.drops != nil, nil
	case air.TypeChannel, air.TypeReceiver, air.TypeSender:
		// A channel is shared between the values that refer to it. Such a
		// program counts them, and frees the channel with the last one.
		return l.drops != nil, nil
	case air.TypeMaybe:
		// A Maybe that keeps its value elsewhere owns that storage in a
		// program that frees its values. A collected program shares it
		// between copies, since it is never written again.
		if l.drops != nil && l.boxedMaybe(info.Elem) {
			return true, nil
		}
		return any(info.Elem)
	case air.TypeFixedArray:
		return any(info.Elem)
	case air.TypeResult:
		return any(info.Value, info.Error)
	case air.TypeTuple:
		return any(info.Elems...)
	case air.TypeStruct:
		fields := make([]air.TypeID, len(info.Fields))
		for i, field := range info.Fields {
			fields[i] = field.Type
		}
		return any(fields...)
	case air.TypeUnion:
		members := make([]air.TypeID, len(info.Members))
		for i, member := range info.Members {
			members[i] = member.Type
		}
		return any(members...)
	}
	return false, nil
}

// deepCopy returns a copy of v, a value of the AIR type id, that shares no
// storage with it.
func (c *fnCtx) deepCopy(id air.TypeID, v Temp) (Temp, error) {
	out := c.copyOf(v)
	if err := c.copyAt(id, c.addrOf(out)); err != nil {
		return NoTemp, err
	}
	return out, nil
}

// copyAt duplicates the storage that the value at addr refers to.
func (c *fnCtx) copyAt(id air.TypeID, addr Temp) error {
	owns, err := c.l.ownsStorage(id)
	if err != nil || !owns {
		return err
	}
	fn, err := c.l.copyFn(id)
	if err != nil {
		return err
	}
	c.call(fn, nil, addr)
	return nil
}

// copyFn returns the function `void copy(ptr value)` for a concrete type
// that owns storage.
func (l *lowerer) copyFn(id air.TypeID) (string, error) {
	if name, ok := l.copyByType[id]; ok {
		return name, nil
	}
	info, err := l.tt.info(id)
	if err != nil {
		return "", err
	}
	t, err := l.nt(id)
	if err != nil {
		return "", err
	}
	name := l.symbol("ard_copy", info.Name)
	// Registered before the body is built, so a type that contains itself
	// calls the function being generated.
	l.copyByType[id] = name
	c, f := l.derived(name, "copy for "+info.Name, 1, nil)
	value := f.Params[0]

	switch info.Kind {
	case air.TypeStr:
		c.store(value, c.rt("ard_str_dup", c.load(value, t)))
	case air.TypeChannel, air.TypeReceiver, air.TypeSender:
		// The copy refers to the same channel.
		c.rt("ard_chan_retain", c.load(value, t))
	case air.TypeList:
		elemT, err := l.nt(info.Elem)
		if err != nil {
			return "", err
		}
		list := c.rt("ard_list_copy", c.load(value, t), c.sizeOf(elemT), c.leafOf(elemT))
		c.store(value, list)
		err = c.countOwned(c.getField(list, listLen), func(i Temp) error {
			return c.copyAt(info.Elem, c.elemAddr(c.getField(list, listPtr), elemT, i))
		}, info.Elem)
		if err != nil {
			return "", err
		}
	case air.TypeMap:
		m := c.rt("ard_map_copy", c.load(value, t))
		c.store(value, m)
		owned, err := c.anyOwns(info.Key, info.Value)
		if err != nil {
			return "", err
		}
		if !owned {
			break
		}
		// A key's copy is equal to the key, so it keeps its place in the map.
		err = c.eachEntry(m, func(key, entry Temp) error {
			if err := c.copyAt(info.Key, key); err != nil {
				return err
			}
			return c.copyAt(info.Value, entry)
		})
		if err != nil {
			return "", err
		}
	case air.TypeFixedArray:
		err := c.countOwned(c.constInt(l.i64, int64(info.Length)), func(i Temp) error {
			return c.copyAt(info.Elem, c.elemAddr(value, t.Elem, i))
		}, info.Elem)
		if err != nil {
			return "", err
		}
	case air.TypeStruct:
		for i, field := range info.Fields {
			if err := c.copyAt(field.Type, c.fieldAddr(value, t, i)); err != nil {
				return "", err
			}
		}
	case air.TypeTuple:
		for i, elem := range info.Elems {
			if err := c.copyAt(elem, c.fieldAddr(value, t, i)); err != nil {
				return "", err
			}
		}
	case air.TypeMaybe:
		if t.Box != nil {
			// The copy keeps its value in storage of its own.
			slot := c.rawFieldAddr(value, t, maybeValue)
			err := c.ifElse(c.load(c.fieldAddr(value, t, maybeSome), l.u8), func() error {
				kept := c.box(c.load(c.load(slot, l.ptr), t.Box))
				c.store(slot, kept)
				return c.copyAt(info.Elem, kept)
			}, func() error {
				c.store(slot, c.null())
				return nil
			})
			if err != nil {
				return "", err
			}
			break
		}
		err := c.ifThen(c.load(c.fieldAddr(value, t, maybeSome), l.u8), func() error {
			return c.copyAt(info.Elem, c.fieldAddr(value, t, maybeValue))
		})
		if err != nil {
			return "", err
		}
	case air.TypeResult:
		err := c.ifElse(c.load(c.fieldAddr(value, t, resultOk), l.u8),
			func() error { return c.copyAt(info.Value, c.fieldAddr(value, t, resultValue)) },
			func() error { return c.copyAt(info.Error, c.fieldAddr(value, t, resultError)) })
		if err != nil {
			return "", err
		}
	case air.TypeUnion:
		tag := c.load(c.fieldAddr(value, t, unionTag), l.u32)
		payloadT := t.Fields[unionPayload].Type
		payload := c.fieldAddr(value, t, unionPayload)
		for i, member := range info.Members {
			err := c.ifThen(c.cmp(CmpEq, tag, c.constInt(l.u32, int64(member.Tag))), func() error {
				return c.copyAt(member.Type, c.fieldAddr(payload, payloadT, i))
			})
			if err != nil {
				return "", err
			}
		}
	default:
		return "", fmt.Errorf("native: values of type %s cannot be copied", info.Name)
	}
	c.emit(Instr{Op: OpReturn, A: NoTemp})
	return name, nil
}

// ownElements gives a new list its own copies of elements that were copied
// into it byte for byte from another collection, in a program that frees its
// values. Without that, the list and the collection would both free them.
func (c *fnCtx) ownElements(listType air.TypeID, list Temp) error {
	if c.l.drops == nil {
		return nil
	}
	info, err := c.info(listType)
	if err != nil {
		return err
	}
	elemT, err := c.l.nt(info.Elem)
	if err != nil {
		return err
	}
	return c.countOwned(c.getField(list, listLen), func(i Temp) error {
		return c.copyAt(info.Elem, c.elemAddr(c.getField(list, listPtr), elemT, i))
	}, info.Elem)
}
