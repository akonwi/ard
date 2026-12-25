package gotarget

import (
	"fmt"
	"go/ast"
	"go/token"
	"strconv"

	"github.com/akonwi/ard/compiler/air"
)

type unionOpaqueField struct {
	key       string
	fieldName string
	typeID    air.TypeID
	size      int
	align     int
}

type unionLayout struct {
	compact      bool
	scalarCount  int
	ptrCount     int
	refCount     int
	opaqueFields []unionOpaqueField
	opaqueByKey  map[string]int
	oldSize      int
	packedSize   int
}

type unionSlotCounts struct {
	scalars int
	ptrs    int
	refs    int
	opaque  map[string]unionOpaqueField
	opaqueN map[string]int
}

func newUnionSlotCounts() unionSlotCounts {
	return unionSlotCounts{
		opaque:  map[string]unionOpaqueField{},
		opaqueN: map[string]int{},
	}
}

func alignUp(offset, align int) int {
	if align <= 1 {
		return offset
	}
	rem := offset % align
	if rem == 0 {
		return offset
	}
	return offset + (align - rem)
}

func (l *lowerer) unionLayoutFor(typ air.TypeInfo) *unionLayout {
	return l.unionLayoutForSeen(typ, nil)
}

func (l *lowerer) unionLayoutForSeen(typ air.TypeInfo, visiting map[air.TypeID]bool) *unionLayout {
	if typ.Kind != air.TypeUnion {
		return &unionLayout{}
	}
	if l.unionLayouts == nil {
		l.unionLayouts = map[air.TypeID]*unionLayout{}
	}
	if cached, ok := l.unionLayouts[typ.ID]; ok {
		return cached
	}
	if visiting == nil {
		visiting = map[air.TypeID]bool{}
	}
	if visiting[typ.ID] {
		return &unionLayout{}
	}
	visiting[typ.ID] = true
	defer delete(visiting, typ.ID)

	// Single-member or empty unions cannot save space by overlapping.
	if len(typ.Members) <= 1 {
		layout := &unionLayout{}
		l.unionLayouts[typ.ID] = layout
		return layout
	}

	// Compute old struct-per-union size using 64-bit Go gc layout rules.
	oldMaxAlign := 4
	oldOffset := 4 // ArdTag uint32
	for _, member := range typ.Members {
		mSize, mAlign := l.estimateTypeSizeAlign(member.Type, visiting)
		if mAlign > oldMaxAlign {
			oldMaxAlign = mAlign
		}
		oldOffset = alignUp(oldOffset, mAlign)
		oldOffset += mSize
	}
	oldSize := alignUp(oldOffset, oldMaxAlign)

	// Compute element-wise max slot counts across all members.
	maxScalars := 0
	maxPtrs := 0
	maxRefs := 0
	maxOpaque := map[string]int{}
	opaqueMeta := map[string]unionOpaqueField{}
	opaqueOrder := []string{}

	for _, member := range typ.Members {
		counts := newUnionSlotCounts()
		if !l.countMemberSlots(member.Type, &counts, visiting) {
			layout := &unionLayout{oldSize: oldSize, packedSize: oldSize}
			l.unionLayouts[typ.ID] = layout
			return layout
		}
		if counts.scalars > maxScalars {
			maxScalars = counts.scalars
		}
		if counts.ptrs > maxPtrs {
			maxPtrs = counts.ptrs
		}
		if counts.refs > maxRefs {
			maxRefs = counts.refs
		}
		for key, n := range counts.opaqueN {
			if prev, exists := maxOpaque[key]; !exists {
				maxOpaque[key] = n
				opaqueMeta[key] = counts.opaque[key]
				opaqueOrder = append(opaqueOrder, key)
			} else if n > prev {
				maxOpaque[key] = n
			}
		}
	}

	// Build deterministic opaque field list.
	opaqueFields := make([]unionOpaqueField, 0)
	opaqueByKey := map[string]int{}
	for _, key := range opaqueOrder {
		meta := opaqueMeta[key]
		count := maxOpaque[key]
		opaqueByKey[key] = len(opaqueFields)
		for i := 0; i < count; i++ {
			f := meta
			f.fieldName = fmt.Sprintf("ArdOpaque_%d", len(opaqueFields))
			opaqueFields = append(opaqueFields, f)
		}
	}

	// Compute packed struct size using 64-bit Go gc layout rules.
	packedMaxAlign := 4
	packedOffset := 4 // ArdTag uint32
	if maxScalars > 0 {
		if 8 > packedMaxAlign {
			packedMaxAlign = 8
		}
		packedOffset = alignUp(packedOffset, 8)
		packedOffset += 8 * maxScalars
	}
	if maxPtrs > 0 {
		if 8 > packedMaxAlign {
			packedMaxAlign = 8
		}
		packedOffset = alignUp(packedOffset, 8)
		packedOffset += 8 * maxPtrs
	}
	if maxRefs > 0 {
		if 8 > packedMaxAlign {
			packedMaxAlign = 8
		}
		packedOffset = alignUp(packedOffset, 8)
		packedOffset += 16 * maxRefs
	}
	for _, f := range opaqueFields {
		if f.align > packedMaxAlign {
			packedMaxAlign = f.align
		}
		packedOffset = alignUp(packedOffset, f.align)
		packedOffset += f.size
	}
	packedSize := alignUp(packedOffset, packedMaxAlign)

	layout := &unionLayout{
		compact:      packedSize < oldSize,
		scalarCount:  maxScalars,
		ptrCount:     maxPtrs,
		refCount:     maxRefs,
		opaqueFields: opaqueFields,
		opaqueByKey:  opaqueByKey,
		oldSize:      oldSize,
		packedSize:   packedSize,
	}
	l.unionLayouts[typ.ID] = layout
	return layout
}

func (l *lowerer) countMemberSlots(typeID air.TypeID, counts *unionSlotCounts, visiting map[air.TypeID]bool) bool {
	if !validTypeID(l.program, typeID) {
		return false
	}
	info := l.program.Types[typeID-1]
	if info.Kind == air.TypeParam {
		return false
	}
	switch info.Kind {
	case air.TypeVoid:
		return true
	case air.TypeInt, air.TypeFloat64, air.TypeBool, air.TypeByte, air.TypeRune, air.TypeEnum:
		counts.scalars++
		return true
	case air.TypeStr:
		counts.ptrs++
		counts.scalars++
		return true
	case air.TypeList, air.TypeSlice:
		counts.ptrs++
		counts.scalars += 2
		return true
	case air.TypeMaybe, air.TypeReference:
		counts.ptrs++
		return true
	case air.TypeForeignType:
		if info.ForeignPointer {
			counts.ptrs++
			return true
		}
		if info.ForeignInterface {
			counts.refs++
			return true
		}
		l.addOpaqueSlot(typeID, info, counts, visiting)
		return true
	case air.TypeMap, air.TypeFunction, air.TypeChannel, air.TypeReceiver, air.TypeSender, air.TypeAny, air.TypeTraitObject:
		counts.refs++
		return true
	case air.TypeTuple:
		for _, elem := range info.Elems {
			if !l.countMemberSlots(elem, counts, visiting) {
				return false
			}
		}
		return true
	case air.TypeResult:
		if !l.countMemberSlots(info.Value, counts, visiting) {
			return false
		}
		if !l.countMemberSlots(info.Error, counts, visiting) {
			return false
		}
		counts.scalars++ // Ok bool
		return true
	case air.TypeStruct:
		if visiting[typeID] {
			return false
		}
		// Generic definitions cannot be flattened until instantiated.
		if len(info.TypeParams) > 0 && info.Generic == air.NoType {
			return false
		}
		visiting[typeID] = true
		defer delete(visiting, typeID)
		for _, field := range info.Fields {
			if !l.countMemberSlots(field.Type, counts, visiting) {
				return false
			}
		}
		return true
	case air.TypeUnion:
		if visiting[typeID] {
			return false
		}
		inner := l.unionLayoutForSeen(info, visiting)
		if inner.compact {
			counts.scalars += 1 + inner.scalarCount // ArdTag + ArdScalars
			counts.ptrs += inner.ptrCount
			counts.refs += inner.refCount
			for _, f := range inner.opaqueFields {
				counts.opaque[f.key] = f
				counts.opaqueN[f.key]++
			}
			return true
		}
		l.addOpaqueSlot(typeID, info, counts, visiting)
		return true
	default:
		l.addOpaqueSlot(typeID, info, counts, visiting)
		return true
	}
}

func (l *lowerer) addOpaqueSlot(typeID air.TypeID, info air.TypeInfo, counts *unionSlotCounts, visiting map[air.TypeID]bool) {
	key := l.opaqueTypeKey(typeID, info)
	if _, ok := counts.opaque[key]; !ok {
		size, align := l.estimateTypeSizeAlign(typeID, visiting)
		counts.opaque[key] = unionOpaqueField{
			key:    key,
			typeID: typeID,
			size:   size,
			align:  align,
		}
	}
	counts.opaqueN[key]++
}

func (l *lowerer) opaqueTypeKey(typeID air.TypeID, info air.TypeInfo) string {
	switch info.Kind {
	case air.TypeForeignType:
		return fmt.Sprintf("foreign:%s:%s:%t", info.ForeignTarget, info.ForeignSymbol, info.ForeignPointer)
	default:
		return fmt.Sprintf("type:%d:%s:%s", typeID, info.ModulePath, info.Name)
	}
}

func (l *lowerer) estimateTypeSizeAlign(typeID air.TypeID, visiting map[air.TypeID]bool) (int, int) {
	if !validTypeID(l.program, typeID) {
		return 0, 1
	}
	info := l.program.Types[typeID-1]
	switch info.Kind {
	case air.TypeVoid:
		return 0, 1
	case air.TypeBool, air.TypeByte:
		return 1, 1
	case air.TypeRune:
		return 4, 4
	case air.TypeInt, air.TypeFloat64, air.TypeEnum, air.TypeMaybe, air.TypeReference, air.TypeMap, air.TypeFunction, air.TypeChannel, air.TypeReceiver, air.TypeSender:
		return 8, 8
	case air.TypeStr, air.TypeAny, air.TypeTraitObject:
		return 16, 8
	case air.TypeList, air.TypeSlice:
		return 24, 8
	case air.TypeForeignType:
		if info.ForeignPointer || info.ForeignInterface {
			if info.ForeignInterface {
				return 16, 8
			}
			return 8, 8
		}
		// Conservative estimate for opaque foreign value types (e.g. time.Time = 24B).
		return 24, 8
	case air.TypeTuple:
		off, maxAlign := 0, 1
		for _, elem := range info.Elems {
			s, a := l.estimateTypeSizeAlign(elem, visiting)
			if a > maxAlign {
				maxAlign = a
			}
			off = alignUp(off, a) + s
		}
		return alignUp(off, maxAlign), maxAlign
	case air.TypeResult:
		vs, va := l.estimateTypeSizeAlign(info.Value, visiting)
		es, ea := l.estimateTypeSizeAlign(info.Error, visiting)
		maxAlign := 1
		if va > maxAlign {
			maxAlign = va
		}
		if ea > maxAlign {
			maxAlign = ea
		}
		off := alignUp(0, va) + vs
		off = alignUp(off, ea) + es
		off += 1 // Ok bool
		return alignUp(off, maxAlign), maxAlign
	case air.TypeStruct:
		if visiting[typeID] {
			return 8, 8
		}
		visiting[typeID] = true
		defer delete(visiting, typeID)
		off, maxAlign := 0, 1
		for _, field := range info.Fields {
			s, a := l.estimateTypeSizeAlign(field.Type, visiting)
			if a > maxAlign {
				maxAlign = a
			}
			off = alignUp(off, a) + s
		}
		return alignUp(off, maxAlign), maxAlign
	case air.TypeUnion:
		if cached, ok := l.unionLayouts[typeID]; ok {
			if cached.compact {
				return cached.packedSize, 8
			}
			if cached.oldSize > 0 {
				return cached.oldSize, 8
			}
		}
		if visiting[typeID] {
			return 8, 8
		}
		visiting[typeID] = true
		defer delete(visiting, typeID)
		off, maxAlign := 4, 4
		for _, m := range info.Members {
			s, a := l.estimateTypeSizeAlign(m.Type, visiting)
			if a > maxAlign {
				maxAlign = a
			}
			off = alignUp(off, a) + s
		}
		return alignUp(off, maxAlign), maxAlign
	case air.TypeFixedArray:
		es, ea := l.estimateTypeSizeAlign(info.Elem, visiting)
		return es * info.Length, ea
	default:
		return 16, 8
	}
}

func unionWrapFuncName(unionTypeName string, member air.UnionMember) string {
	return fmt.Sprintf("ArdWrap_%s_%d", unionTypeName, member.Tag)
}

func unionMemberAccessorName(member air.UnionMember) string {
	return fmt.Sprintf("ArdMember_%d", member.Tag)
}

func (l *lowerer) unionWrapExpr(typ air.TypeInfo, member air.UnionMember) ast.Expr {
	name := unionWrapFuncName(l.typeName(typ), member)
	if !l.useModulePackages {
		return l.ident(name)
	}
	owner, ok := l.ownerModuleForType(typ.ID)
	if !ok || owner == l.currentModule {
		return l.ident(name)
	}
	return l.moduleQualified(owner, name)
}

func (l *lowerer) unionWrapValueExpr(unionType air.TypeInfo, member air.UnionMember, fieldValue ast.Expr) ast.Expr {
	layout := l.unionLayoutFor(unionType)
	if layout.compact {
		return &ast.CallExpr{
			Fun:  l.unionWrapExpr(unionType, member),
			Args: []ast.Expr{fieldValue},
		}
	}
	return &ast.CompositeLit{Type: l.compositeTypeExpr(unionType), Elts: []ast.Expr{
		&ast.KeyValueExpr{Key: l.ident(unionTagFieldName(unionType)), Value: &ast.BasicLit{Kind: token.INT, Value: fmt.Sprintf("%d", member.Tag)}},
		&ast.KeyValueExpr{Key: l.ident(unionMemberFieldName(unionType, member)), Value: fieldValue},
	}}
}

func (l *lowerer) unionMemberReadExpr(unionType air.TypeInfo, member air.UnionMember, parent ast.Expr) ast.Expr {
	layout := l.unionLayoutFor(unionType)
	if layout.compact {
		return &ast.CallExpr{
			Fun: &ast.SelectorExpr{X: parent, Sel: l.ident(unionMemberAccessorName(member))},
		}
	}
	return &ast.SelectorExpr{X: parent, Sel: l.ident(unionMemberFieldName(unionType, member))}
}

func (l *lowerer) lowerUnionDecls(typ air.TypeInfo) ([]ast.Decl, error) {
	layout := l.unionLayoutFor(typ)
	if !layout.compact {
		fields := []*ast.Field{{Names: []*ast.Ident{l.ident(unionTagFieldName(typ))}, Type: l.ident("uint32")}}
		for _, member := range typ.Members {
			memberType, err := l.goType(member.Type)
			if err != nil {
				return nil, err
			}
			fields = append(fields, &ast.Field{Names: []*ast.Ident{l.ident(unionMemberFieldName(typ, member))}, Type: memberType})
		}
		unionDecl := &ast.GenDecl{Tok: token.TYPE, Specs: []ast.Spec{&ast.TypeSpec{Name: l.ident(l.typeName(typ)), Type: &ast.StructType{Fields: &ast.FieldList{List: fields}}}}}
		return []ast.Decl{unionDecl, l.unionMarshalJSONDecl(typ)}, nil
	}

	fields := []*ast.Field{{Names: []*ast.Ident{l.ident("ArdTag")}, Type: l.ident("uint32")}}
	if layout.scalarCount > 0 {
		fields = append(fields, &ast.Field{
			Names: []*ast.Ident{l.ident("ArdScalars")},
			Type:  &ast.ArrayType{Len: &ast.BasicLit{Kind: token.INT, Value: strconv.Itoa(layout.scalarCount)}, Elt: l.ident("uint64")},
		})
	}
	if layout.ptrCount > 0 {
		fields = append(fields, &ast.Field{
			Names: []*ast.Ident{l.ident("ArdPtrs")},
			Type:  &ast.ArrayType{Len: &ast.BasicLit{Kind: token.INT, Value: strconv.Itoa(layout.ptrCount)}, Elt: l.qualified("unsafe", "unsafe", "Pointer")},
		})
	}
	if layout.refCount > 0 {
		fields = append(fields, &ast.Field{
			Names: []*ast.Ident{l.ident("ArdRefs")},
			Type:  &ast.ArrayType{Len: &ast.BasicLit{Kind: token.INT, Value: strconv.Itoa(layout.refCount)}, Elt: l.ident("any")},
		})
	}
	for _, f := range layout.opaqueFields {
		ft, err := l.goType(f.typeID)
		if err != nil {
			return nil, err
		}
		fields = append(fields, &ast.Field{
			Names: []*ast.Ident{l.ident(f.fieldName)},
			Type:  ft,
		})
	}

	unionDecl := &ast.GenDecl{Tok: token.TYPE, Specs: []ast.Spec{&ast.TypeSpec{Name: l.ident(l.typeName(typ)), Type: &ast.StructType{Fields: &ast.FieldList{List: fields}}}}}
	decls := []ast.Decl{unionDecl}
	for _, member := range typ.Members {
		wrapDecl, err := l.unionMemberWrapDecl(typ, layout, member)
		if err != nil {
			return nil, err
		}
		unwrapDecl, err := l.unionMemberUnwrapDecl(typ, layout, member)
		if err != nil {
			return nil, err
		}
		decls = append(decls, wrapDecl, unwrapDecl)
	}
	copyDecl, err := l.unionCopyDecl(typ)
	if err != nil {
		return nil, err
	}
	decls = append(decls, copyDecl, l.unionMarshalJSONDecl(typ))
	return decls, nil
}

// unionCopyDecl declares ArdCopy on a union packed into slot banks. The
// runtime's deep copy (`value.copy()`) cannot see what the banks hold, so it
// asks the union to unpack its member, copy that, and pack the copy:
//
//	func (u U) ArdCopy() any {
//		switch u.ArdTag {
//		case 1:
//			return ArdWrap_U_1(ardrt.Copy[M1](u.ArdMember_1()))
//		...
//		}
//		return u
//	}
func (l *lowerer) unionCopyDecl(typ air.TypeInfo) (*ast.FuncDecl, error) {
	recv := "u"
	var cases []ast.Stmt
	for _, member := range typ.Members {
		memberType, err := l.goType(member.Type)
		if err != nil {
			return nil, err
		}
		read := &ast.CallExpr{Fun: &ast.SelectorExpr{X: l.ident(recv), Sel: l.ident(unionMemberAccessorName(member))}}
		copied := &ast.CallExpr{Fun: &ast.IndexExpr{X: l.runtimeQualified("Copy"), Index: memberType}, Args: []ast.Expr{read}}
		cases = append(cases, &ast.CaseClause{
			List: []ast.Expr{intLit(int(member.Tag))},
			Body: []ast.Stmt{&ast.ReturnStmt{Results: []ast.Expr{&ast.CallExpr{Fun: l.ident(unionWrapFuncName(l.typeName(typ), member)), Args: []ast.Expr{copied}}}}},
		})
	}
	return &ast.FuncDecl{
		Recv: &ast.FieldList{List: []*ast.Field{{Names: []*ast.Ident{l.ident(recv)}, Type: l.ident(l.typeName(typ))}}},
		Name: l.ident("ArdCopy"),
		Type: &ast.FuncType{Params: &ast.FieldList{}, Results: &ast.FieldList{List: []*ast.Field{{Type: l.ident("any")}}}},
		Body: &ast.BlockStmt{List: []ast.Stmt{
			&ast.SwitchStmt{Tag: &ast.SelectorExpr{X: l.ident(recv), Sel: l.ident("ArdTag")}, Body: &ast.BlockStmt{List: cases}},
			&ast.ReturnStmt{Results: []ast.Expr{l.ident(recv)}},
		}},
	}, nil
}

type unionPackCursor struct {
	l          *lowerer
	layout     *unionLayout
	scalarIdx  int
	ptrIdx     int
	refIdx     int
	opaqueUsed map[string]int
	tmpIdx     int
	stmts      []ast.Stmt
	scalarElts []ast.Expr
	ptrElts    []ast.Expr
	refElts    []ast.Expr
	opaqueElts []ast.Expr
	outVar     string
}

func (c *unionPackCursor) nextTemp() string {
	name := fmt.Sprintf("_up_%d", c.tmpIdx)
	c.tmpIdx++
	return name
}

func (c *unionPackCursor) assignScalar(val ast.Expr) {
	c.scalarElts = append(c.scalarElts, val)
	c.scalarIdx++
}

func (c *unionPackCursor) assignPtr(val ast.Expr) {
	c.ptrElts = append(c.ptrElts, val)
	c.ptrIdx++
}

func (c *unionPackCursor) assignRef(val ast.Expr) {
	c.refElts = append(c.refElts, val)
	c.refIdx++
}

func (c *unionPackCursor) assignOpaque(fieldName string, val ast.Expr) {
	c.opaqueElts = append(c.opaqueElts, &ast.KeyValueExpr{
		Key:   c.l.ident(fieldName),
		Value: val,
	})
}

func (c *unionPackCursor) assignBoolScalar(cond ast.Expr) {
	name := c.nextTemp()
	c.stmts = append(c.stmts,
		&ast.DeclStmt{Decl: &ast.GenDecl{Tok: token.VAR, Specs: []ast.Spec{&ast.ValueSpec{Names: []*ast.Ident{c.l.ident(name)}, Type: c.l.ident("uint64")}}}},
		&ast.IfStmt{
			Cond: cond,
			Body: &ast.BlockStmt{List: []ast.Stmt{&ast.AssignStmt{
				Lhs: []ast.Expr{c.l.ident(name)},
				Tok: token.ASSIGN,
				Rhs: []ast.Expr{intLit(1)},
			}}},
		},
	)
	c.assignScalar(c.l.ident(name))
}

func (c *unionPackCursor) nextOpaqueField(typeID air.TypeID, info air.TypeInfo) string {
	key := c.l.opaqueTypeKey(typeID, info)
	base := c.layout.opaqueByKey[key]
	used := c.opaqueUsed[key]
	c.opaqueUsed[key] = used + 1
	return c.layout.opaqueFields[base+used].fieldName
}

func (c *unionPackCursor) pack(typeID air.TypeID, src ast.Expr) error {
	if !validTypeID(c.l.program, typeID) {
		return fmt.Errorf("invalid union member type id %d", typeID)
	}
	info := c.l.program.Types[typeID-1]
	switch info.Kind {
	case air.TypeVoid:
		return nil
	case air.TypeInt, air.TypeByte, air.TypeRune, air.TypeEnum:
		c.assignScalar(&ast.CallExpr{Fun: c.l.ident("uint64"), Args: []ast.Expr{src}})
		return nil
	case air.TypeFloat64:
		uint64Ptr := &ast.ParenExpr{X: &ast.StarExpr{X: c.l.ident("uint64")}}
		cast := &ast.StarExpr{X: &ast.CallExpr{Fun: uint64Ptr, Args: []ast.Expr{&ast.CallExpr{
			Fun:  c.l.qualified("unsafe", "unsafe", "Pointer"),
			Args: []ast.Expr{&ast.UnaryExpr{Op: token.AND, X: src}},
		}}}}
		c.assignScalar(cast)
		return nil
	case air.TypeBool:
		c.assignBoolScalar(src)
		return nil
	case air.TypeStr:
		sTmp := src
		if !isSimpleASTExpr(src) {
			name := c.nextTemp()
			c.stmts = append(c.stmts, &ast.AssignStmt{Lhs: []ast.Expr{c.l.ident(name)}, Tok: token.DEFINE, Rhs: []ast.Expr{src}})
			sTmp = c.l.ident(name)
		}
		c.assignPtr(&ast.CallExpr{
			Fun:  c.l.qualified("unsafe", "unsafe", "Pointer"),
			Args: []ast.Expr{&ast.CallExpr{Fun: c.l.qualified("unsafe", "unsafe", "StringData"), Args: []ast.Expr{sTmp}}},
		})
		c.assignScalar(&ast.CallExpr{Fun: c.l.ident("uint64"), Args: []ast.Expr{&ast.CallExpr{Fun: c.l.ident("len"), Args: []ast.Expr{sTmp}}}})
		return nil
	case air.TypeList, air.TypeSlice:
		sTmp := src
		if !isSimpleASTExpr(src) {
			name := c.nextTemp()
			c.stmts = append(c.stmts, &ast.AssignStmt{Lhs: []ast.Expr{c.l.ident(name)}, Tok: token.DEFINE, Rhs: []ast.Expr{src}})
			sTmp = c.l.ident(name)
		}
		c.assignPtr(&ast.CallExpr{
			Fun:  c.l.qualified("unsafe", "unsafe", "Pointer"),
			Args: []ast.Expr{&ast.CallExpr{Fun: c.l.qualified("unsafe", "unsafe", "SliceData"), Args: []ast.Expr{sTmp}}},
		})
		c.assignScalar(&ast.CallExpr{Fun: c.l.ident("uint64"), Args: []ast.Expr{&ast.CallExpr{Fun: c.l.ident("len"), Args: []ast.Expr{sTmp}}}})
		c.assignScalar(&ast.CallExpr{Fun: c.l.ident("uint64"), Args: []ast.Expr{&ast.CallExpr{Fun: c.l.ident("cap"), Args: []ast.Expr{sTmp}}}})
		return nil
	case air.TypeMaybe, air.TypeReference:
		c.assignPtr(&ast.CallExpr{Fun: c.l.qualified("unsafe", "unsafe", "Pointer"), Args: []ast.Expr{src}})
		return nil
	case air.TypeForeignType:
		if info.ForeignPointer {
			c.assignPtr(&ast.CallExpr{Fun: c.l.qualified("unsafe", "unsafe", "Pointer"), Args: []ast.Expr{src}})
			return nil
		}
		if info.ForeignInterface {
			c.assignRef(src)
			return nil
		}
		fieldName := c.nextOpaqueField(typeID, info)
		c.assignOpaque(fieldName, src)
		return nil
	case air.TypeMap, air.TypeFunction, air.TypeChannel, air.TypeReceiver, air.TypeSender, air.TypeAny, air.TypeTraitObject:
		c.assignRef(src)
		return nil
	case air.TypeTuple:
		for i, elem := range info.Elems {
			if err := c.pack(elem, &ast.SelectorExpr{X: src, Sel: c.l.ident(air.TupleGoFieldName(i))}); err != nil {
				return err
			}
		}
		return nil
	case air.TypeResult:
		if err := c.pack(info.Value, &ast.SelectorExpr{X: src, Sel: c.l.ident("Value")}); err != nil {
			return err
		}
		if err := c.pack(info.Error, &ast.SelectorExpr{X: src, Sel: c.l.ident("Err")}); err != nil {
			return err
		}
		c.assignBoolScalar(&ast.SelectorExpr{X: src, Sel: c.l.ident("Ok")})
		return nil
	case air.TypeStruct:
		fieldOwner := info
		if info.Generic != air.NoType && validTypeID(c.l.program, info.Generic) {
			fieldOwner = c.l.program.Types[info.Generic-1]
		}
		for _, field := range info.Fields {
			sel := &ast.SelectorExpr{X: src, Sel: c.l.ident(c.l.goFieldName(fieldOwner, field.Name))}
			if err := c.pack(field.Type, sel); err != nil {
				return err
			}
		}
		return nil
	case air.TypeUnion:
		inner := c.l.unionLayoutFor(info)
		if inner.compact {
			c.assignScalar(&ast.CallExpr{Fun: c.l.ident("uint64"), Args: []ast.Expr{&ast.SelectorExpr{X: src, Sel: c.l.ident("ArdTag")}}})
			for i := 0; i < inner.scalarCount; i++ {
				c.assignScalar(&ast.IndexExpr{X: &ast.SelectorExpr{X: src, Sel: c.l.ident("ArdScalars")}, Index: intLit(i)})
			}
			for i := 0; i < inner.ptrCount; i++ {
				c.assignPtr(&ast.IndexExpr{X: &ast.SelectorExpr{X: src, Sel: c.l.ident("ArdPtrs")}, Index: intLit(i)})
			}
			for i := 0; i < inner.refCount; i++ {
				c.assignRef(&ast.IndexExpr{X: &ast.SelectorExpr{X: src, Sel: c.l.ident("ArdRefs")}, Index: intLit(i)})
			}
			for _, f := range inner.opaqueFields {
				fInfo := c.l.program.Types[f.typeID-1]
				dstField := c.nextOpaqueField(f.typeID, fInfo)
				c.assignOpaque(dstField, &ast.SelectorExpr{X: src, Sel: c.l.ident(f.fieldName)})
			}
			return nil
		}
		fieldName := c.nextOpaqueField(typeID, info)
		c.assignOpaque(fieldName, src)
		return nil
	default:
		fieldName := c.nextOpaqueField(typeID, info)
		c.assignOpaque(fieldName, src)
		return nil
	}
}

func (c *unionPackCursor) unpack(typeID air.TypeID) (ast.Expr, error) {
	if !validTypeID(c.l.program, typeID) {
		return nil, fmt.Errorf("invalid union member type id %d", typeID)
	}
	info := c.l.program.Types[typeID-1]
	recv := c.l.ident(c.outVar)
	scalarAt := func(idx int) ast.Expr {
		return &ast.IndexExpr{X: &ast.SelectorExpr{X: recv, Sel: c.l.ident("ArdScalars")}, Index: intLit(idx)}
	}
	ptrAt := func(idx int) ast.Expr {
		return &ast.IndexExpr{X: &ast.SelectorExpr{X: recv, Sel: c.l.ident("ArdPtrs")}, Index: intLit(idx)}
	}
	refAt := func(idx int) ast.Expr {
		return &ast.IndexExpr{X: &ast.SelectorExpr{X: recv, Sel: c.l.ident("ArdRefs")}, Index: intLit(idx)}
	}
	switch info.Kind {
	case air.TypeVoid:
		return &ast.CompositeLit{Type: &ast.StructType{Fields: &ast.FieldList{}}}, nil
	case air.TypeInt:
		idx := c.scalarIdx
		c.scalarIdx++
		return &ast.CallExpr{Fun: c.l.ident("int"), Args: []ast.Expr{scalarAt(idx)}}, nil
	case air.TypeByte:
		idx := c.scalarIdx
		c.scalarIdx++
		return &ast.CallExpr{Fun: c.l.ident("byte"), Args: []ast.Expr{scalarAt(idx)}}, nil
	case air.TypeRune:
		idx := c.scalarIdx
		c.scalarIdx++
		return &ast.CallExpr{Fun: c.l.ident("rune"), Args: []ast.Expr{scalarAt(idx)}}, nil
	case air.TypeEnum:
		idx := c.scalarIdx
		c.scalarIdx++
		et, err := c.l.goType(typeID)
		if err != nil {
			return nil, err
		}
		return &ast.CallExpr{Fun: et, Args: []ast.Expr{scalarAt(idx)}}, nil
	case air.TypeFloat64:
		idx := c.scalarIdx
		c.scalarIdx++
		float64Ptr := &ast.ParenExpr{X: &ast.StarExpr{X: c.l.ident("float64")}}
		return &ast.StarExpr{X: &ast.CallExpr{Fun: float64Ptr, Args: []ast.Expr{&ast.CallExpr{
			Fun:  c.l.qualified("unsafe", "unsafe", "Pointer"),
			Args: []ast.Expr{&ast.UnaryExpr{Op: token.AND, X: scalarAt(idx)}},
		}}}}, nil
	case air.TypeBool:
		idx := c.scalarIdx
		c.scalarIdx++
		return &ast.BinaryExpr{X: scalarAt(idx), Op: token.NEQ, Y: intLit(0)}, nil
	case air.TypeStr:
		pIdx := c.ptrIdx
		c.ptrIdx++
		sIdx := c.scalarIdx
		c.scalarIdx++
		bytePtr := &ast.CallExpr{
			Fun:  &ast.ParenExpr{X: &ast.StarExpr{X: c.l.ident("byte")}},
			Args: []ast.Expr{ptrAt(pIdx)},
		}
		return &ast.CallExpr{
			Fun:  c.l.qualified("unsafe", "unsafe", "String"),
			Args: []ast.Expr{bytePtr, &ast.CallExpr{Fun: c.l.ident("int"), Args: []ast.Expr{scalarAt(sIdx)}}},
		}, nil
	case air.TypeList, air.TypeSlice:
		pIdx := c.ptrIdx
		c.ptrIdx++
		lenIdx := c.scalarIdx
		capIdx := c.scalarIdx + 1
		c.scalarIdx += 2
		elemType, err := c.l.goType(info.Elem)
		if err != nil {
			return nil, err
		}
		elemPtr := &ast.CallExpr{
			Fun:  &ast.ParenExpr{X: &ast.StarExpr{X: elemType}},
			Args: []ast.Expr{ptrAt(pIdx)},
		}
		sliced := &ast.CallExpr{
			Fun:  c.l.qualified("unsafe", "unsafe", "Slice"),
			Args: []ast.Expr{elemPtr, &ast.CallExpr{Fun: c.l.ident("int"), Args: []ast.Expr{scalarAt(capIdx)}}},
		}
		return &ast.SliceExpr{
			X:    sliced,
			High: &ast.CallExpr{Fun: c.l.ident("int"), Args: []ast.Expr{scalarAt(lenIdx)}},
		}, nil
	case air.TypeMaybe, air.TypeReference:
		pIdx := c.ptrIdx
		c.ptrIdx++
		ft, err := c.l.goType(typeID)
		if err != nil {
			return nil, err
		}
		return &ast.CallExpr{Fun: &ast.ParenExpr{X: ft}, Args: []ast.Expr{ptrAt(pIdx)}}, nil
	case air.TypeForeignType:
		if info.ForeignPointer {
			pIdx := c.ptrIdx
			c.ptrIdx++
			ft, err := c.l.goType(typeID)
			if err != nil {
				return nil, err
			}
			return &ast.CallExpr{Fun: &ast.ParenExpr{X: ft}, Args: []ast.Expr{ptrAt(pIdx)}}, nil
		}
		if info.ForeignInterface {
			return c.unpackRef(typeID, refAt)
		}
		fieldName := c.nextOpaqueField(typeID, info)
		return &ast.SelectorExpr{X: recv, Sel: c.l.ident(fieldName)}, nil
	case air.TypeMap, air.TypeFunction, air.TypeChannel, air.TypeReceiver, air.TypeSender, air.TypeAny, air.TypeTraitObject:
		return c.unpackRef(typeID, refAt)
	case air.TypeTuple:
		tt, err := c.l.goType(typeID)
		if err != nil {
			return nil, err
		}
		elts := make([]ast.Expr, 0, len(info.Elems))
		for i, elem := range info.Elems {
			val, err := c.unpack(elem)
			if err != nil {
				return nil, err
			}
			elts = append(elts, &ast.KeyValueExpr{Key: c.l.ident(air.TupleGoFieldName(i)), Value: val})
		}
		return &ast.CompositeLit{Type: tt, Elts: elts}, nil
	case air.TypeResult:
		rt, err := c.l.goType(typeID)
		if err != nil {
			return nil, err
		}
		val, err := c.unpack(info.Value)
		if err != nil {
			return nil, err
		}
		errVal, err := c.unpack(info.Error)
		if err != nil {
			return nil, err
		}
		okIdx := c.scalarIdx
		c.scalarIdx++
		return &ast.CompositeLit{Type: rt, Elts: []ast.Expr{
			&ast.KeyValueExpr{Key: c.l.ident("Value"), Value: val},
			&ast.KeyValueExpr{Key: c.l.ident("Err"), Value: errVal},
			&ast.KeyValueExpr{Key: c.l.ident("Ok"), Value: &ast.BinaryExpr{X: scalarAt(okIdx), Op: token.NEQ, Y: intLit(0)}},
		}}, nil
	case air.TypeStruct:
		st, err := c.l.goType(typeID)
		if err != nil {
			return nil, err
		}
		fieldOwner := info
		if info.Generic != air.NoType && validTypeID(c.l.program, info.Generic) {
			fieldOwner = c.l.program.Types[info.Generic-1]
		}
		elts := make([]ast.Expr, 0, len(info.Fields))
		for _, field := range info.Fields {
			val, err := c.unpack(field.Type)
			if err != nil {
				return nil, err
			}
			elts = append(elts, &ast.KeyValueExpr{Key: c.l.ident(c.l.goFieldName(fieldOwner, field.Name)), Value: val})
		}
		return &ast.CompositeLit{Type: st, Elts: elts}, nil
	case air.TypeUnion:
		inner := c.l.unionLayoutFor(info)
		if inner.compact {
			ut, err := c.l.goType(typeID)
			if err != nil {
				return nil, err
			}
			tagIdx := c.scalarIdx
			c.scalarIdx++
			elts := []ast.Expr{
				&ast.KeyValueExpr{Key: c.l.ident("ArdTag"), Value: &ast.CallExpr{Fun: c.l.ident("uint32"), Args: []ast.Expr{scalarAt(tagIdx)}}},
			}
			if inner.scalarCount > 0 {
				sElts := make([]ast.Expr, 0, inner.scalarCount)
				for i := 0; i < inner.scalarCount; i++ {
					sElts = append(sElts, scalarAt(c.scalarIdx))
					c.scalarIdx++
				}
				elts = append(elts, &ast.KeyValueExpr{
					Key: c.l.ident("ArdScalars"),
					Value: &ast.CompositeLit{
						Type: &ast.ArrayType{Len: intLit(inner.scalarCount), Elt: c.l.ident("uint64")},
						Elts: sElts,
					},
				})
			}
			if inner.ptrCount > 0 {
				pElts := make([]ast.Expr, 0, inner.ptrCount)
				for i := 0; i < inner.ptrCount; i++ {
					pElts = append(pElts, ptrAt(c.ptrIdx))
					c.ptrIdx++
				}
				elts = append(elts, &ast.KeyValueExpr{
					Key: c.l.ident("ArdPtrs"),
					Value: &ast.CompositeLit{
						Type: &ast.ArrayType{Len: intLit(inner.ptrCount), Elt: c.l.qualified("unsafe", "unsafe", "Pointer")},
						Elts: pElts,
					},
				})
			}
			if inner.refCount > 0 {
				rElts := make([]ast.Expr, 0, inner.refCount)
				for i := 0; i < inner.refCount; i++ {
					rElts = append(rElts, refAt(c.refIdx))
					c.refIdx++
				}
				elts = append(elts, &ast.KeyValueExpr{
					Key: c.l.ident("ArdRefs"),
					Value: &ast.CompositeLit{
						Type: &ast.ArrayType{Len: intLit(inner.refCount), Elt: c.l.ident("any")},
						Elts: rElts,
					},
				})
			}
			for _, f := range inner.opaqueFields {
				fInfo := c.l.program.Types[f.typeID-1]
				srcField := c.nextOpaqueField(f.typeID, fInfo)
				elts = append(elts, &ast.KeyValueExpr{
					Key:   c.l.ident(f.fieldName),
					Value: &ast.SelectorExpr{X: recv, Sel: c.l.ident(srcField)},
				})
			}
			return &ast.CompositeLit{Type: ut, Elts: elts}, nil
		}
		fieldName := c.nextOpaqueField(typeID, info)
		return &ast.SelectorExpr{X: recv, Sel: c.l.ident(fieldName)}, nil
	default:
		fieldName := c.nextOpaqueField(typeID, info)
		return &ast.SelectorExpr{X: recv, Sel: c.l.ident(fieldName)}, nil
	}
}

func (c *unionPackCursor) unpackRef(typeID air.TypeID, refAt func(int) ast.Expr) (ast.Expr, error) {
	idx := c.refIdx
	c.refIdx++
	info := c.l.program.Types[typeID-1]
	if info.Kind == air.TypeAny {
		return refAt(idx), nil
	}
	ft, err := c.l.goType(typeID)
	if err != nil {
		return nil, err
	}
	tmp := c.nextTemp()
	c.stmts = append(c.stmts, &ast.DeclStmt{Decl: &ast.GenDecl{Tok: token.VAR, Specs: []ast.Spec{&ast.ValueSpec{Names: []*ast.Ident{c.l.ident(tmp)}, Type: ft}}}})
	rawTmp := c.nextTemp()
	c.stmts = append(c.stmts, &ast.IfStmt{
		Init: &ast.AssignStmt{Lhs: []ast.Expr{c.l.ident(rawTmp)}, Tok: token.DEFINE, Rhs: []ast.Expr{refAt(idx)}},
		Cond: &ast.BinaryExpr{X: c.l.ident(rawTmp), Op: token.NEQ, Y: c.l.ident("nil")},
		Body: &ast.BlockStmt{List: []ast.Stmt{&ast.AssignStmt{
			Lhs: []ast.Expr{c.l.ident(tmp)},
			Tok: token.ASSIGN,
			Rhs: []ast.Expr{&ast.TypeAssertExpr{X: c.l.ident(rawTmp), Type: ft}},
		}}},
	})
	return c.l.ident(tmp), nil
}

func (l *lowerer) unionMemberWrapDecl(typ air.TypeInfo, layout *unionLayout, member air.UnionMember) (*ast.FuncDecl, error) {
	memberType, err := l.goType(member.Type)
	if err != nil {
		return nil, err
	}
	cursor := &unionPackCursor{
		l:          l,
		layout:     layout,
		opaqueUsed: map[string]int{},
	}
	if err := cursor.pack(member.Type, l.ident("v")); err != nil {
		return nil, err
	}
	elts := []ast.Expr{&ast.KeyValueExpr{Key: l.ident("ArdTag"), Value: intLit(int(member.Tag))}}
	if len(cursor.scalarElts) > 0 {
		elts = append(elts, &ast.KeyValueExpr{
			Key: l.ident("ArdScalars"),
			Value: &ast.CompositeLit{
				Type: &ast.ArrayType{Len: intLit(layout.scalarCount), Elt: l.ident("uint64")},
				Elts: cursor.scalarElts,
			},
		})
	}
	if len(cursor.ptrElts) > 0 {
		elts = append(elts, &ast.KeyValueExpr{
			Key: l.ident("ArdPtrs"),
			Value: &ast.CompositeLit{
				Type: &ast.ArrayType{Len: intLit(layout.ptrCount), Elt: l.qualified("unsafe", "unsafe", "Pointer")},
				Elts: cursor.ptrElts,
			},
		})
	}
	if len(cursor.refElts) > 0 {
		elts = append(elts, &ast.KeyValueExpr{
			Key: l.ident("ArdRefs"),
			Value: &ast.CompositeLit{
				Type: &ast.ArrayType{Len: intLit(layout.refCount), Elt: l.ident("any")},
				Elts: cursor.refElts,
			},
		})
	}
	elts = append(elts, cursor.opaqueElts...)
	cursor.stmts = append(cursor.stmts, &ast.ReturnStmt{Results: []ast.Expr{
		&ast.CompositeLit{Type: l.ident(l.typeName(typ)), Elts: elts},
	}})
	return &ast.FuncDecl{
		Name: l.ident(unionWrapFuncName(l.typeName(typ), member)),
		Type: &ast.FuncType{
			Params:  &ast.FieldList{List: []*ast.Field{{Names: []*ast.Ident{l.ident("v")}, Type: memberType}}},
			Results: &ast.FieldList{List: []*ast.Field{{Type: l.ident(l.typeName(typ))}}},
		},
		Body: &ast.BlockStmt{List: cursor.stmts},
	}, nil
}

func (l *lowerer) unionMemberUnwrapDecl(typ air.TypeInfo, layout *unionLayout, member air.UnionMember) (*ast.FuncDecl, error) {
	memberType, err := l.goType(member.Type)
	if err != nil {
		return nil, err
	}
	recv := "u"
	cursor := &unionPackCursor{
		l:          l,
		layout:     layout,
		opaqueUsed: map[string]int{},
		outVar:     recv,
	}
	val, err := cursor.unpack(member.Type)
	if err != nil {
		return nil, err
	}
	cursor.stmts = append(cursor.stmts, &ast.ReturnStmt{Results: []ast.Expr{val}})
	return &ast.FuncDecl{
		Recv: &ast.FieldList{List: []*ast.Field{{Names: []*ast.Ident{l.ident(recv)}, Type: l.ident(l.typeName(typ))}}},
		Name: l.ident(unionMemberAccessorName(member)),
		Type: &ast.FuncType{
			Params:  &ast.FieldList{},
			Results: &ast.FieldList{List: []*ast.Field{{Type: memberType}}},
		},
		Body: &ast.BlockStmt{List: cursor.stmts},
	}, nil
}

func intLit(v int) *ast.BasicLit {
	return &ast.BasicLit{Kind: token.INT, Value: strconv.Itoa(v)}
}

func isSimpleASTExpr(expr ast.Expr) bool {
	switch e := expr.(type) {
	case *ast.Ident:
		return true
	case *ast.SelectorExpr:
		return isSimpleASTExpr(e.X)
	default:
		return false
	}
}

func (l *lowerer) unionTagFieldNameFor(typ air.TypeInfo) string {
	if l.unionLayoutFor(typ).compact {
		return "ArdTag"
	}
	return unionTagFieldName(typ)
}

func (l *lowerer) unionMemberGoNames(info air.TypeInfo) []string {
	layout := l.unionLayoutFor(info)
	if !layout.compact {
		names := append([]string{unionTagFieldName(info)}, unionMemberFieldNames(info)...)
		return names
	}
	names := []string{"ArdTag"}
	if layout.scalarCount > 0 {
		names = append(names, "ArdScalars")
	}
	if layout.ptrCount > 0 {
		names = append(names, "ArdPtrs")
	}
	if layout.refCount > 0 {
		names = append(names, "ArdRefs")
	}
	for _, f := range layout.opaqueFields {
		names = append(names, f.fieldName)
	}
	for _, m := range info.Members {
		names = append(names, unionMemberAccessorName(m))
	}
	return names
}
