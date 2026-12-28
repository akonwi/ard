package native

import (
	"fmt"
	"sort"

	"github.com/akonwi/ard/compiler/air"
)

// The fields of `embed::FS`, which is the runtime's ard_embed_fs: a table
// of the files of a set, and the directory of the set it looks from.
const (
	embedEntries = 0
	embedCount   = 1
	embedDir     = 2
)

// blob names the read-only bytes of an embedded file, and makes them part
// of the program the first time they are asked for.
func (l *lowerer) blob(id air.EmbeddedBlobID) (string, int, error) {
	if id < 0 || int(id) >= len(l.air.EmbeddedBlobs) {
		return "", 0, fmt.Errorf("native: invalid embedded file %d", id)
	}
	data := l.air.EmbeddedBlobs[id].Data
	if name, ok := l.blobs[id]; ok {
		return name, len(data), nil
	}
	name := fmt.Sprintf("ard_blob_%d", id)
	l.blobs[id] = name
	l.out.Blobs = append(l.out.Blobs, Blob{Name: name, Data: data})
	return name, len(data), nil
}

// embedSet names the table of an embedded set's files, in order of path,
// which is the order the runtime looks them up in.
func (l *lowerer) embedSet(id air.EmbeddedSetID) (string, int, error) {
	if id < 0 || int(id) >= len(l.air.EmbeddedSets) {
		return "", 0, fmt.Errorf("native: invalid embedded set %d", id)
	}
	files := l.air.EmbeddedSets[id].Entries
	if name, ok := l.embedSets[id]; ok {
		return name, len(files), nil
	}
	entries := make([]EmbedEntry, len(files))
	for i, file := range files {
		blob, size, err := l.blob(file.Blob)
		if err != nil {
			return "", 0, err
		}
		entries[i] = EmbedEntry{Path: file.Path, Blob: blob, Size: size}
	}
	// Byte by byte, as the runtime compares them.
	sort.Slice(entries, func(i, j int) bool { return entries[i].Path < entries[j].Path })
	name := fmt.Sprintf("ard_embed_set_%d", id)
	l.embedSets[id] = name
	l.out.EmbedSets = append(l.out.EmbedSets, EmbedSet{Name: name, Entries: entries})
	return name, len(entries), nil
}

// dataAddr is the address of read-only data the program defines.
func (c *fnCtx) dataAddr(name string) Temp {
	dst := c.temp(c.l.ptr)
	c.emit(Instr{Op: OpGlobalAddr, Dst: dst, Sym: name})
	return dst
}

// embedded lowers the constructors of `ard/embed` and the methods of
// `embed::FS`. Nothing is read when the program runs: the files are part of
// it, and a text or a name handed out is the program's own bytes.
func (c *fnCtx) embedded(e *air.Expr) (Temp, error) {
	switch e.Kind {
	case air.ExprEmbeddedText, air.ExprEmbeddedBytes:
		p, _ := e.Payload.(*air.EmbeddedBlobExprPayload)
		if p == nil {
			return NoTemp, fmt.Errorf("native: embedded file is missing its content")
		}
		name, size, err := c.l.blob(p.Blob)
		if err != nil {
			return NoTemp, err
		}
		text := c.zero(c.l.strT)
		c.setField(text, strPtr, c.dataAddr(name))
		c.setField(text, strLen, c.constInt(c.l.i64, int64(size)))
		if e.Kind == air.ExprEmbeddedText {
			return text, nil
		}
		// A list can be written, so each one made is its own.
		return c.rt("ard_str_bytes", text), nil
	case air.ExprMakeEmbeddedFS:
		p, _ := e.Payload.(*air.EmbeddedSetExprPayload)
		if p == nil {
			return NoTemp, fmt.Errorf("native: embedded filesystem is missing its files")
		}
		name, count, err := c.l.embedSet(p.Set)
		if err != nil {
			return NoTemp, err
		}
		fs := c.zero(c.l.embedFST)
		c.setField(fs, embedEntries, c.dataAddr(name))
		c.setField(fs, embedCount, c.constInt(c.l.i64, int64(count)))
		c.setField(fs, embedDir, c.constStr(""))
		return fs, nil
	}
	if e.Target == nil || len(e.Args) != 1 {
		return NoTemp, fmt.Errorf("native: embedded filesystem operation has invalid operands")
	}
	root, _, err := c.through(e.Target)
	if err != nil {
		return NoTemp, err
	}
	path, err := c.expr(&e.Args[0])
	if err != nil {
		return NoTemp, err
	}
	id, err := c.cty(e.Type)
	if err != nil {
		return NoTemp, err
	}
	info, err := c.l.tt.info(id)
	if err != nil {
		return NoTemp, err
	}
	if info.Kind != air.TypeResult {
		return NoTemp, fmt.Errorf("native: embedded filesystem operation produces %s, not a Result", info.Name)
	}
	t, err := c.l.nt(id)
	if err != nil {
		return NoTemp, err
	}
	fs := c.addrOf(c.copyOf(root))
	problem := c.zero(c.l.strT)
	result := c.zero(t)
	// finish fills the result from what the runtime reported.
	finish := func(found Temp, value func() (Temp, error)) (Temp, error) {
		err := c.ifElse(found, func() error {
			v, err := value()
			if err != nil {
				return err
			}
			if t.Fields[resultValue].Type != c.typeOf(v) {
				return fmt.Errorf("native: embedded filesystem operation made %s, want %s", c.typeOf(v), t.Fields[resultValue].Type)
			}
			c.setField(result, resultOk, c.constInt(c.l.u8, 1))
			c.setField(result, resultValue, v)
			return nil
		}, func() error {
			c.setField(result, resultError, c.errorValue(problem))
			return nil
		})
		return result, err
	}
	switch e.Kind {
	case air.ExprEmbeddedFSReadFile, air.ExprEmbeddedFSReadText:
		isText := e.Kind == air.ExprEmbeddedFSReadText
		content := c.zero(c.l.strT)
		text := c.constInt(c.l.u8, 0)
		if isText {
			text = c.constInt(c.l.u8, 1)
		}
		found := c.rt("ard_embed_read", fs, path, text, c.addrOf(content), c.addrOf(problem))
		return finish(found, func() (Temp, error) {
			if isText {
				return content, nil
			}
			return c.rt("ard_str_bytes", content), nil
		})
	case air.ExprEmbeddedFSSub:
		inner := c.zero(c.l.embedFST)
		found := c.rt("ard_embed_sub", fs, path, c.addrOf(inner), c.addrOf(problem))
		return finish(found, func() (Temp, error) { return inner, nil })
	case air.ExprEmbeddedFSReadDir:
		list, err := c.l.tt.info(info.Value)
		if err != nil {
			return NoTemp, err
		}
		names := c.zero(c.l.listT)
		found := c.rt("ard_embed_read_dir", fs, path, c.addrOf(names), c.addrOf(problem))
		return finish(found, func() (Temp, error) { return c.embeddedDirEntries(list.Elem, names) })
	case air.ExprEmbeddedFSStat:
		name := c.zero(c.l.strT)
		isDir := c.constInt(c.l.u8, 0)
		size := c.constInt(c.l.i64, 0)
		found := c.rt("ard_embed_stat", fs, path, c.addrOf(name), c.addrOf(isDir), c.addrOf(size), c.addrOf(problem))
		return finish(found, func() (Temp, error) { return c.embeddedFileInfo(info.Value, name, isDir, size) })
	}
	return NoTemp, fmt.Errorf("native: unsupported embedded filesystem operation %d", e.Kind)
}

// embeddedDirEntries makes a list of `embed::DirEntry` from the names the
// runtime found, each an ard_embed_dirent.
func (c *fnCtx) embeddedDirEntries(id air.TypeID, names Temp) (Temp, error) {
	info, err := c.l.tt.info(id)
	if err != nil {
		return NoTemp, err
	}
	t, err := c.l.nt(id)
	if err != nil {
		return NoTemp, err
	}
	if info.Kind != air.TypeStruct || len(info.Fields) != 2 {
		return NoTemp, fmt.Errorf("native: embed::DirEntry is %s, not a name and whether it is a directory", info.Name)
	}
	count := c.getField(names, listLen)
	entries := c.rt("ard_list_make", count, count, c.sizeOf(t), c.leafOf(t))
	from, to := c.getField(names, listPtr), c.getField(entries, listPtr)
	err = c.countTo(count, func(i Temp) error {
		found := c.load(c.elemAddr(from, c.l.embedDirentT, i), c.l.embedDirentT)
		entry := c.zero(t)
		for at, field := range info.Fields {
			switch field.Name {
			case "name":
				c.setField(entry, at, c.getField(found, 0))
			case "is_dir":
				c.setField(entry, at, c.getField(found, 1))
			default:
				return fmt.Errorf("native: embed::DirEntry has an unknown field %s", field.Name)
			}
		}
		c.store(c.elemAddr(to, t, i), entry)
		return nil
	})
	if c.l.drops != nil {
		// The names are the program's own bytes; only what listed them
		// goes.
		c.rt("ard_free", from)
	}
	return entries, err
}

// embeddedFileInfo builds an `embed::FileInfo`. A directory has no size.
func (c *fnCtx) embeddedFileInfo(id air.TypeID, name, isDir, size Temp) (Temp, error) {
	info, err := c.l.tt.info(id)
	if err != nil {
		return NoTemp, err
	}
	t, err := c.l.nt(id)
	if err != nil {
		return NoTemp, err
	}
	if info.Kind != air.TypeStruct || len(info.Fields) != 3 {
		return NoTemp, fmt.Errorf("native: embed::FileInfo is %s, not a name, whether it is a directory, and a size", info.Name)
	}
	value := c.zero(t)
	for i, field := range info.Fields {
		switch field.Name {
		case "name":
			c.setField(value, i, name)
		case "is_dir":
			c.setField(value, i, isDir)
		case "size":
			sizeT := t.Fields[i].Type
			if sizeT.Kind != KindStruct || len(sizeT.Fields) != 2 || sizeT.Fields[maybeValue].Type != c.l.i64 {
				return NoTemp, fmt.Errorf("native: the size of an embed::FileInfo is %s, not an Int that may be absent", sizeT)
			}
			held := c.zero(sizeT)
			if err := c.ifThen(c.not(isDir), func() error {
				return c.assign(held, c.some(sizeT, size))
			}); err != nil {
				return NoTemp, err
			}
			c.setField(value, i, held)
		default:
			return NoTemp, fmt.Errorf("native: embed::FileInfo has an unknown field %s", field.Name)
		}
	}
	return value, nil
}
