package formatter

import (
	"fmt"
	"path"
	"sort"
	"strconv"
	"strings"

	"github.com/akonwi/ard/compiler/parse"
)

const indentWidth = 2

type printer struct {
	maxLineWidth int
}

func newPrinter(maxLineWidth int) printer {
	return printer{maxLineWidth: maxLineWidth}
}

// program prints a whole file. removedImports are the unused imports that
// were dropped; their comments are kept.
func (p printer) program(program *parse.Program, removedImports []parse.Import) string {
	if program == nil {
		return ""
	}

	header, imports, statements := p.attachImportComments(program, removedImports)
	lines := make([]string, 0)
	for index, comment := range header {
		if index > 0 && comment.Location.Start.Row-header[index-1].Location.Start.Row > 1 {
			lines = append(lines, "")
		}
		lines = append(lines, p.renderStatementComment(comment.Value))
	}
	if len(header) > 0 && len(imports) > 0 && imports[0].firstRow()-header[len(header)-1].Location.Start.Row > 1 {
		lines = append(lines, "")
	}
	lines = append(lines, p.renderImports(imports)...)

	if len(statements) > 0 {
		if len(lines) > 0 {
			lines = append(lines, "")
		}
		var previous parse.Statement
		haveRendered := false
		for _, statement := range statements {
			if statement == nil {
				continue
			}
			if comment, ok := trailingCommentAfter(previous, statement); ok {
				// A top-level statement is printed on its own, so the comment
				// is appended to its last line rather than as a line suffix.
				lines[len(lines)-1] += " " + p.renderStatementComment(comment.Value)
				continue
			}
			if haveRendered && hasSourceBlankLine(previous, statement) {
				lines = append(lines, "")
			}
			lines = append(lines, p.renderStatement(statement, 0)...)
			previous = statement
			haveRendered = true
		}
	}

	return strings.Join(lines, "\n")
}

// importEntry is an import with the comments that travel with it when
// imports are sorted. A removed import keeps only its comments.
type importEntry struct {
	item     parse.Import
	removed  bool
	leading  []parse.Comment
	trailing *parse.Comment
}

// firstRow is the source row of the entry's first line.
func (entry importEntry) firstRow() int {
	if len(entry.leading) > 0 {
		return entry.leading[0].Location.Start.Row
	}
	if len(entry.item.Attributes) > 0 {
		return entry.item.Attributes[0].Location.Start.Row
	}
	return entry.item.Location.Start.Row
}

// attachImportComments splits the comments the parser read among the imports
// out of the program's statements (#583). Comments above the first import
// are the file header and stay at the top. A comment on a `use` line stays on
// it, and a comment between imports goes with the import below it, so each
// moves with its import when imports are sorted. Comments after the last
// import stay with the statements that follow.
func (p printer) attachImportComments(program *parse.Program, removedImports []parse.Import) (header []parse.Comment, imports []importEntry, statements []parse.Statement) {
	entries := make([]importEntry, 0, len(program.Imports)+len(removedImports))
	for _, item := range program.Imports {
		entries = append(entries, importEntry{item: item})
	}
	for _, item := range removedImports {
		entries = append(entries, importEntry{item: item, removed: true})
	}
	sort.SliceStable(entries, func(i, j int) bool {
		return entries[i].item.Location.Start.Row < entries[j].item.Location.Start.Row
	})

	statements = program.Statements
	if len(entries) == 0 {
		return nil, nil, statements
	}
	firstRow := entries[0].item.Location.Start.Row
	lastRow := entries[len(entries)-1].item.Location.Start.Row
	for len(statements) > 0 {
		comment, ok := statements[0].(*parse.Comment)
		if !ok || comment.Location.Start.Row > lastRow {
			break
		}
		row := comment.Location.Start.Row
		if row < firstRow {
			header = append(header, *comment)
			statements = statements[1:]
			continue
		}
		placed := false
		for index := range entries {
			entry := &entries[index]
			if comment.Trailing && entry.item.Location.Start.Row == row && entry.trailing == nil {
				entry.trailing = comment
				placed = true
				break
			}
			if entry.item.Location.Start.Row > row {
				entry.leading = append(entry.leading, *comment)
				placed = true
				break
			}
		}
		if !placed {
			// Leave it, and the comments after it, with the statements.
			break
		}
		statements = statements[1:]
	}

	for _, entry := range entries {
		if !entry.removed || len(entry.leading) > 0 || entry.trailing != nil {
			imports = append(imports, entry)
		}
	}
	return header, imports, statements
}

func (p printer) renderImports(imports []importEntry) []string {
	if len(imports) == 0 {
		return nil
	}

	groups := map[int][]importEntry{0: {}, 1: {}, 2: {}}
	for _, entry := range imports {
		group := importGroup(entry.item)
		groups[group] = append(groups[group], entry)
	}
	for _, key := range []int{0, 1, 2} {
		sort.SliceStable(groups[key], func(i, j int) bool {
			return groups[key][i].item.Path < groups[key][j].item.Path
		})
	}

	lines := make([]string, 0, len(imports)+2)
	for _, key := range []int{0, 1, 2} {
		if len(groups[key]) == 0 {
			continue
		}
		if len(lines) > 0 {
			lines = append(lines, "")
		}
		for _, entry := range groups[key] {
			for _, comment := range entry.leading {
				lines = append(lines, p.renderStatementComment(comment.Value))
			}
			if !entry.removed {
				for _, attribute := range entry.item.Attributes {
					lines = append(lines, p.printDocAtColumn(p.renderAttributeDoc(attribute), 0))
				}
			}
			switch {
			case !entry.removed && entry.trailing != nil:
				lines = append(lines, p.renderImport(entry.item)+" "+p.renderStatementComment(entry.trailing.Value))
			case !entry.removed:
				lines = append(lines, p.renderImport(entry.item))
			case entry.trailing != nil:
				// The import was unused and removed; its comment stays.
				lines = append(lines, p.renderStatementComment(entry.trailing.Value))
			}
		}
	}

	return lines
}

func (p printer) renderImport(item parse.Import) string {
	path := renderImportPath(item)
	defaultName := defaultImportName(item.Path)
	if item.Name != "" && item.Name != defaultName {
		return fmt.Sprintf("use %s as %s", path, item.Name)
	}
	return fmt.Sprintf("use %s", path)
}

func renderImportPath(item parse.Import) string {
	if item.Kind == parse.ImportKindGo {
		return "go:" + item.Path
	}
	return item.Path
}

func importGroup(item parse.Import) int {
	if strings.HasPrefix(item.Path, "ard/") {
		return 0
	}
	return 1
}

func defaultImportName(importPath string) string {
	leaf := path.Base(importPath)
	leaf = strings.ReplaceAll(leaf, "-", "_")
	leaf = strings.ReplaceAll(leaf, ".", "_")
	return leaf
}

func (p printer) renderStatement(statement parse.Statement, indent int) []string {
	return p.renderDocAtIndent(p.renderStatementDoc(statement), indent)
}

func (p printer) renderStatementDoc(statement parse.Statement) doc {
	if statement == nil {
		return dText("")
	}
	if attributes := parse.DeclarationAttributes(statement); len(attributes) > 0 {
		parts := make([]doc, 0, len(attributes)*2+1)
		for _, attribute := range attributes {
			parts = append(parts, p.renderAttributeDoc(attribute), dHardLine())
		}
		return dConcat(append(parts, p.renderDeclarationDoc(statement))...)
	}
	return p.renderDeclarationDoc(statement)
}

func (p printer) renderDeclarationDoc(statement parse.Statement) doc {
	switch node := statement.(type) {
	case *parse.Comment:
		return dText(p.renderStatementComment(node.Value))
	case *parse.VariableDeclaration:
		return p.renderVariableDeclarationDoc(node)
	case *parse.TupleDestructure:
		return p.renderTupleDestructureDoc(node)
	case *parse.VariableAssignment:
		return p.renderVariableAssignmentDoc(node)
	case *parse.Defer:
		return p.renderDeferDoc(node)
	case *parse.FunctionDeclaration:
		return p.renderFunctionDeclarationDoc(node, false)
	case *parse.StaticFunctionDeclaration:
		return p.renderStaticFunctionDeclarationDoc(node)
	case *parse.StructDefinition:
		return p.renderStructDefinitionDoc(node)
	case *parse.TraitDefinition:
		return p.renderTraitDefinitionDoc(node)
	case *parse.ImplBlock:
		return p.renderImplBlockDoc(node)
	case *parse.TraitImplementation:
		return p.renderTraitImplementationDoc(node)
	case *parse.EnumDefinition:
		return p.renderEnumDefinitionDoc(node)
	case *parse.WhileLoop:
		return p.renderWhileLoopDoc(node)
	case *parse.ForInLoop:
		return p.renderForInLoopDoc(node)
	case *parse.RangeLoop:
		return p.renderRangeLoopDoc(node)
	case *parse.ForLoop:
		return p.renderForLoopDoc(node)
	case *parse.IfStatement:
		return p.renderIfStatementDoc(node)
	case *parse.Break:
		return dText("break")
	case *parse.TypeDeclaration:
		return p.renderTypeDeclarationDoc(node)
	default:
		if expr, ok := statement.(parse.Expression); ok {
			rendered := p.renderExpressionValueDoc(expr, 0)
			if isMutRefExpression(expr) {
				return dConcat(dText("("), rendered, dText(")"))
			}
			return rendered
		}
		return dText(statement.String())
	}
}

func (p printer) renderDeferDoc(node *parse.Defer) doc {
	if node.Expr != nil {
		return dConcat(dText("defer "), dText(p.renderExpression(node.Expr, 0)))
	}
	return dConcat(
		dText("defer {"),
		dIndent(dConcat(dHardLine(), p.renderStatementsDoc(node.Body))),
		dHardLine(),
		dText("}"),
	)
}

func (p printer) renderVariableDeclarationDoc(node *parse.VariableDeclaration) doc {
	binding := "let"
	if node.Mutable {
		binding = "mut"
	}
	prefix := binding + " " + node.Name
	if node.Private {
		prefix = "private " + prefix
	}
	if node.Type != nil {
		prefix += ": " + p.renderType(node.Type)
	}
	prefix += " = "
	return dConcat(dText(prefix), p.renderExpressionValueDoc(node.Value, 0))
}

func (p printer) renderTupleDestructureDoc(node *parse.TupleDestructure) doc {
	binding := "let"
	if node.Mutable {
		binding = "mut"
	}
	names := make([]string, len(node.Names))
	for i, name := range node.Names {
		names[i] = name.Name
	}
	prefix := binding + " " + strings.Join(names, ", ") + " = "
	return dConcat(dText(prefix), p.renderExpressionValueDoc(node.Value, 0))
}

func (p printer) renderVariableAssignmentDoc(node *parse.VariableAssignment) doc {
	operator, value := p.assignmentParts(node)
	prefix := p.renderExpression(node.Target, 0) + " " + operator + " "
	return dConcat(dText(prefix), p.renderExpressionValueDoc(value, 0))
}

func (p printer) renderExpressionValueDoc(expression parse.Expression, parentPrecedence int) doc {
	switch node := expression.(type) {
	case *parse.AnonymousFunction:
		return wrapLowestPrecedenceDoc(p.renderAnonymousFunctionDoc(node), parentPrecedence)
	case *parse.Try:
		return p.renderTryDoc(node, parentPrecedence)
	case *parse.BlockExpression:
		return wrapLowestPrecedenceDoc(p.renderBlockExpressionDoc(node), parentPrecedence)
	case *parse.UnsafeBlock:
		return wrapLowestPrecedenceDoc(p.renderUnsafeBlockDoc(node), parentPrecedence)
	default:
		return p.renderExpressionDoc(expression, parentPrecedence)
	}
}

func (p printer) renderVariableAssignment(node *parse.VariableAssignment) string {
	operator, value := p.assignmentParts(node)
	return fmt.Sprintf("%s %s %s", p.renderExpression(node.Target, 0), operator, p.renderExpression(value, 0))
}

func (p printer) assignmentParts(node *parse.VariableAssignment) (string, parse.Expression) {
	if node.Operator == parse.Increment {
		return "=+", node.Value
	}
	if node.Operator == parse.Decrement {
		return "=-", node.Value
	}

	if node.Operator == parse.Assign {
		if bin, ok := node.Value.(*parse.BinaryExpression); ok {
			if sameLocation(bin.Left, node.Target) {
				if bin.Operator == parse.Plus {
					return "=+", bin.Right
				}
				if bin.Operator == parse.Minus {
					return "=-", bin.Right
				}
			}
		}
	}

	return "=", node.Value
}

func sameLocation(left parse.Expression, right parse.Expression) bool {
	l := left.GetLocation()
	r := right.GetLocation()
	return l.Start.Row == r.Start.Row && l.Start.Col == r.Start.Col && l.End.Row == r.End.Row && l.End.Col == r.End.Col
}

func (p printer) renderFunctionDeclarationDoc(node *parse.FunctionDeclaration, traitSignatureOnly bool) doc {
	prefix := ""
	if node.Private {
		prefix += "private "
	}
	if node.IsTest {
		prefix += "test "
	}
	header := prefix + "fn "
	if node.Mutates {
		header += "mut "
	}
	header += node.Name
	header += p.renderTypeParams(node.TypeParams)
	header += p.renderParameterList(node.Parameters, node.Comments, header)
	if node.ReturnType != nil {
		header += " " + p.renderType(node.ReturnType)
	}

	if traitSignatureOnly {
		return dText(header)
	}

	return p.renderBlockDoc(header, node.Body)
}

func (p printer) renderStaticFunctionDeclarationDoc(node *parse.StaticFunctionDeclaration) doc {
	return p.renderBlockDoc(p.staticFunctionHeader(node), node.Body)
}

func (p printer) staticFunctionHeader(node *parse.StaticFunctionDeclaration) string {
	prefix := ""
	if node.Private {
		prefix += "private "
	}
	header := prefix + "fn "
	if node.Mutates {
		header += "mut "
	}
	header += p.renderExpression(&node.Path, 0)
	header += p.renderTypeParams(node.TypeParams)
	header += p.renderParameterList(node.Parameters, node.Comments, header)
	if node.ReturnType != nil {
		header += " " + p.renderType(node.ReturnType)
	}
	return header
}

func (p printer) renderStructDefinitionDoc(node *parse.StructDefinition) doc {
	prefix := ""
	if node.Private {
		prefix = "private "
	}
	header := prefix + "struct " + node.Name.Name + p.renderTypeParams(node.TypeParams)
	if len(node.Fields) == 0 && len(node.Comments) == 0 {
		return dText(header + " {}")
	}

	type structItem struct {
		doc      doc
		startRow int
		endRow   int
	}
	items := make([]structItem, 0, len(node.Fields)+len(node.Comments))
	// trailable is the index in items of the field a trailing comment can
	// follow, or -1 once that field has one or a comment follows it (#583).
	trailable := -1
	addComment := func(comment parse.Comment) {
		text := p.renderComment(comment.Value)
		if comment.Trailing && trailable >= 0 {
			items[trailable].doc = dConcat(items[trailable].doc, dTrailingComment(text))
			trailable = -1
			return
		}
		items = append(items, structItem{
			doc:      dText(text),
			startRow: comment.Location.Start.Row,
			endRow:   comment.Location.End.Row,
		})
		trailable = -1
	}
	commentIndex := 0
	for _, field := range node.Fields {
		fieldRow := field.Name.Location.Start.Row
		if len(field.Attributes) > 0 && field.Attributes[0].Location.Start.Row > 0 {
			fieldRow = field.Attributes[0].Location.Start.Row
		}
		for commentIndex < len(node.Comments) && (fieldRow == 0 || node.Comments[commentIndex].Location.Start.Row < fieldRow) {
			addComment(node.Comments[commentIndex])
			commentIndex++
		}
		fieldEnd := field.Type.GetLocation().End.Row
		if fieldEnd <= 0 {
			fieldEnd = field.Name.Location.End.Row
		}
		fieldDoc := dText(fmt.Sprintf("%s: %s,", field.Name.Name, p.renderType(field.Type)))
		if len(field.Attributes) > 0 {
			type fieldPrefix struct {
				row int
				doc doc
				// trailingText is set for a comment that trails code on
				// its line.
				trailingText string
			}
			prefixes := make([]fieldPrefix, 0, len(field.Attributes))
			for _, attribute := range field.Attributes {
				prefixes = append(prefixes, fieldPrefix{row: attribute.Location.Start.Row, doc: p.renderAttributeDoc(attribute)})
			}
			for commentIndex < len(node.Comments) && node.Comments[commentIndex].Location.Start.Row < field.Name.Location.Start.Row {
				comment := node.Comments[commentIndex]
				prefix := fieldPrefix{row: comment.Location.Start.Row, doc: dText(p.renderComment(comment.Value))}
				if comment.Trailing {
					prefix.trailingText = p.renderComment(comment.Value)
				}
				prefixes = append(prefixes, prefix)
				commentIndex++
			}
			sort.SliceStable(prefixes, func(i, j int) bool { return prefixes[i].row < prefixes[j].row })
			prefixDocs := make([]doc, 0, len(prefixes)*2+1)
			for index, prefix := range prefixes {
				if prefix.trailingText != "" && index > 0 && prefixes[index-1].trailingText == "" {
					// A comment that trails an attribute stays on its line.
					prefixDocs[len(prefixDocs)-2] = dConcat(prefixDocs[len(prefixDocs)-2], dTrailingComment(prefix.trailingText))
					continue
				}
				prefixDocs = append(prefixDocs, prefix.doc, dHardLine())
			}
			prefixDocs = append(prefixDocs, fieldDoc)
			fieldDoc = dConcat(prefixDocs...)
		}
		items = append(items, structItem{
			doc:      fieldDoc,
			startRow: fieldRow,
			endRow:   fieldEnd,
		})
		trailable = len(items) - 1
	}
	for ; commentIndex < len(node.Comments); commentIndex++ {
		addComment(node.Comments[commentIndex])
	}

	parts := make([]doc, 0, len(items)*3)
	for i, item := range items {
		parts = append(parts, item.doc)
		if i < len(items)-1 {
			parts = append(parts, dHardLine())
			next := items[i+1]
			if item.endRow > 0 && next.startRow > 0 && next.startRow-item.endRow > 1 {
				parts = append(parts, dHardLine())
			}
		}
	}
	body := dConcat(parts...)
	return dGroup(dConcat(
		dText(header+" {"),
		dIndent(dConcat(dHardLine(), body)),
		dHardLine(),
		dText("}"),
	))
}

func (p printer) renderAttributeDoc(attribute parse.Attribute) doc {
	prefix := "#"
	if attribute.Namespace != nil {
		prefix += attribute.Namespace.Name + ":"
	}
	prefix += attribute.Name.Name
	if len(attribute.Arguments) == 0 {
		return dText(prefix)
	}
	arguments := make([]doc, 0, len(attribute.Arguments))
	for _, argument := range attribute.Arguments {
		value := p.renderAttributeValueDoc(argument.Value)
		if argument.Name != "" {
			value = dConcat(dText(argument.Name+": "), value)
		}
		arguments = append(arguments, value)
	}
	body := dJoin(dConcat(dText(","), dLine()), arguments)
	body = dConcat(body, dIfBreak(dText(","), dText("")))
	return dGroup(dConcat(
		dText(prefix+"("),
		dIndent(dConcat(dSoftLine(), body)),
		dSoftLine(),
		dText(")"),
	))
}

func (p printer) renderAttributeValueDoc(value parse.AttributeValue) doc {
	switch value.Kind {
	case parse.AttributeString:
		return dText(quoteArdString(value.Text))
	case parse.AttributeInteger, parse.AttributeSymbol:
		return dText(value.Text)
	case parse.AttributeBool:
		return dText(strconv.FormatBool(value.Bool))
	case parse.AttributeList:
		if len(value.Items) == 0 {
			return dText("[]")
		}
		items := make([]doc, 0, len(value.Items))
		for _, item := range value.Items {
			items = append(items, p.renderAttributeValueDoc(item))
		}
		body := dJoin(dConcat(dText(","), dLine()), items)
		body = dConcat(body, dIfBreak(dText(","), dText("")))
		return dGroup(dConcat(
			dText("["),
			dIndent(dConcat(dSoftLine(), body)),
			dSoftLine(),
			dText("]"),
		))
	default:
		return dText("")
	}
}

func (p printer) renderEnumDefinitionDoc(node *parse.EnumDefinition) doc {
	prefix := ""
	if node.Private {
		prefix = "private "
	}
	header := prefix + "enum " + node.Name
	if len(node.Variants) == 0 && len(node.Comments) == 0 {
		return dText(header + " {}")
	}

	variants := make([]armDoc, 0, len(node.Variants))
	for _, variant := range node.Variants {
		text := variant.Name + ","
		if variant.Value != nil {
			text = fmt.Sprintf("%s = %s,", variant.Name, p.renderExpression(variant.Value, 0))
		}
		variants = append(variants, armDoc{doc: dText(text), startRow: variant.Location.Start.Row})
	}
	body := dJoin(dHardLine(), docsOfPlaced(p.placeComments(variants, node.Comments)))
	return dGroup(dConcat(
		dText(header+" {"),
		dIndent(dConcat(dHardLine(), body)),
		dHardLine(),
		dText("}"),
	))
}

func (p printer) renderTraitDefinitionDoc(node *parse.TraitDefinition) doc {
	prefix := ""
	if node.Private {
		prefix = "private "
	}
	header := prefix + "trait " + node.Name.Name
	if len(node.Methods) == 0 && len(node.Comments) == 0 {
		return dText(header + " {}")
	}

	items := p.interleaveMethodDocs(node.Methods, node.Comments, true)
	body := dJoin(dHardLine(), items)
	return dGroup(dConcat(
		dText(header+" {"),
		dIndent(dConcat(dHardLine(), body)),
		dHardLine(),
		dText("}"),
	))
}

func (p printer) renderImplBlockDoc(node *parse.ImplBlock) doc {
	header := "impl " + node.Target.Name
	if node.Receiver.Name != "" && node.Receiver.Name != "self" {
		header += " as " + node.Receiver.Name
	}
	if len(node.Methods) == 0 && len(node.Comments) == 0 {
		return dText(header + " {}")
	}

	items := p.interleaveMethodDocs(node.Methods, node.Comments, false)
	body := dJoin(dHardLine(), items)
	return dGroup(dConcat(
		dText(header+" {"),
		dIndent(dConcat(dHardLine(), body)),
		dHardLine(),
		dText("}"),
	))
}

func (p printer) renderTraitImplementationDoc(node *parse.TraitImplementation) doc {
	header := fmt.Sprintf("impl %s for %s", p.renderExpression(node.Trait, 0), node.ForType.Name)
	if node.Receiver.Name != "" && node.Receiver.Name != "self" {
		header += " as " + node.Receiver.Name
	}
	if len(node.Methods) == 0 && len(node.Comments) == 0 {
		return dText(header + " {}")
	}

	body := dJoin(dHardLine(), p.interleaveMethodDocs(node.Methods, node.Comments, false))
	return dGroup(dConcat(
		dText(header+" {"),
		dIndent(dConcat(dHardLine(), body)),
		dHardLine(),
		dText("}"),
	))
}

// interleaveMethodDocs places comments among methods with placeComments and
// separates each method from what follows it with a blank line. A comment
// after a method's closing brace or a trait signature stays on that line
// (#583).
func (p printer) interleaveMethodDocs(methods []parse.FunctionDeclaration, comments []parse.Comment, traitSignatureOnly bool) []doc {
	if len(methods) == 0 && len(comments) == 0 {
		return nil
	}

	items := make([]armDoc, 0, len(methods))
	for index := range methods {
		method := &methods[index]
		items = append(items, armDoc{doc: p.renderFunctionDeclarationDoc(method, traitSignatureOnly), startRow: method.Location.Start.Row})
	}
	placed := p.placeComments(items, comments)
	docs := make([]doc, 0, len(placed)*2)
	for index, entry := range placed {
		if index > 0 && !placed[index-1].comment {
			docs = append(docs, dText(""))
		}
		docs = append(docs, entry.doc)
	}
	return docs
}

func (p printer) renderTypeDeclaration(node *parse.TypeDeclaration) string {
	prefix := ""
	if node.Private {
		prefix = "private "
	}
	parts := p.renderUnionMembers(node.Type)
	return fmt.Sprintf("%stype %s = %s", prefix, node.Name.Name, strings.Join(parts, " | "))
}

func (p printer) renderTypeDeclarationDoc(node *parse.TypeDeclaration) doc {
	prefix := ""
	if node.Private {
		prefix = "private "
	}
	header := fmt.Sprintf("%stype %s", prefix, node.Name.Name)
	if len(node.Type) == 0 {
		return dText(header + " =")
	}

	parts := p.renderUnionMembers(node.Type)
	brokenParts := make([]doc, 0, len(parts))
	for _, rendered := range parts {
		brokenParts = append(brokenParts, dText("| "+rendered))
	}

	flat := dText(" = " + strings.Join(parts, " | "))
	broken := dConcat(
		dText(" ="),
		dIndent(dConcat(dLine(), dJoin(dLine(), brokenParts))),
	)
	return dGroup(dConcat(dText(header), dIfBreak(broken, flat)))
}

func (p printer) renderWhileLoopDoc(node *parse.WhileLoop) doc {
	header := "while"
	if node.Condition != nil {
		header += " " + p.renderExpression(node.Condition, 0)
	}
	return p.renderBlockDoc(header, node.Body)
}

func (p printer) renderRangeLoopDoc(node *parse.RangeLoop) doc {
	header := fmt.Sprintf("for %s", node.Cursor.Name)
	if node.Cursor2.Name != "" {
		header += fmt.Sprintf(", %s", node.Cursor2.Name)
	}
	header += fmt.Sprintf(" in %s..%s", p.renderExpression(node.Start, 0), p.renderExpression(node.End, 0))
	return p.renderBlockDoc(header, node.Body)
}

func (p printer) renderForInLoopDoc(node *parse.ForInLoop) doc {
	header := fmt.Sprintf("for %s", node.Cursor.Name)
	if node.Cursor2.Name != "" {
		header += fmt.Sprintf(", %s", node.Cursor2.Name)
	}
	header += " in " + p.renderExpression(node.Iterable, 0)
	return p.renderBlockDoc(header, node.Body)
}

func (p printer) renderForLoopDoc(node *parse.ForLoop) doc {
	init := ""
	if node.Init != nil {
		binding := "let"
		if node.Init.Mutable {
			binding = "mut"
		}
		init = fmt.Sprintf("%s %s = %s", binding, node.Init.Name, p.renderExpression(node.Init.Value, 0))
	}
	condition := ""
	if node.Condition != nil {
		condition = p.renderExpression(node.Condition, 0)
	}
	increment := ""
	if node.Incrementer != nil {
		if inc, ok := node.Incrementer.(*parse.VariableAssignment); ok {
			increment = p.renderVariableAssignment(inc)
		} else if inc, ok := node.Incrementer.(parse.VariableAssignment); ok {
			copy := inc
			increment = p.renderVariableAssignment(&copy)
		} else if incrementExpr, ok := node.Incrementer.(parse.Expression); ok {
			increment = p.renderExpression(incrementExpr, 0)
		}
	}
	header := fmt.Sprintf("for %s; %s; %s", init, condition, increment)
	return p.renderBlockDoc(header, node.Body)
}

func (p printer) renderIfStatementDoc(node *parse.IfStatement) doc {
	if node.Condition == nil {
		return p.renderBlockDoc("else", node.Body)
	}

	head := "if " + p.renderExpression(node.Condition, 0)
	current := p.renderBlockDoc(head, node.Body)
	if node.Else == nil {
		return current
	}

	if elseIf, ok := node.Else.(*parse.IfStatement); ok {
		if elseIf.Condition == nil {
			return dConcat(current, dText(" "), p.renderBlockDoc("else", elseIf.Body))
		}
		return dConcat(current, dText(" else "), p.renderIfStatementDoc(elseIf))
	}

	return dConcat(current, dText(" else "), p.renderBlockDoc("else", []parse.Statement{node.Else}))
}

func (p printer) renderBlockDoc(header string, statements []parse.Statement) doc {
	if len(statements) == 0 {
		return dText(header + " {}")
	}

	return dGroup(dConcat(
		dText(header+" {"),
		dIndent(dConcat(dHardLine(), p.renderStatementsDoc(statements))),
		dHardLine(),
		dText("}"),
	))
}

func (p printer) renderBlockWithHeader(header string, statements []parse.Statement, indent int) []string {
	if len(statements) == 0 {
		return []string{p.indent(indent) + header + " {}"}
	}
	lines := []string{p.indent(indent) + header + " {"}
	lines = append(lines, p.renderStatements(statements, indent+1)...)
	lines = append(lines, p.indent(indent)+"}")
	return lines
}

func (p printer) renderStatements(statements []parse.Statement, indent int) []string {
	return p.renderDocAtIndent(p.renderStatementsDoc(statements), indent)
}

func (p printer) renderStatementsDoc(statements []parse.Statement) doc {
	if len(statements) == 0 {
		return dText("")
	}

	parts := make([]doc, 0, len(statements)*2)
	var previous parse.Statement
	haveRendered := false
	for _, statement := range statements {
		if statement == nil {
			continue
		}
		if comment, ok := trailingCommentAfter(previous, statement); ok {
			parts[len(parts)-1] = dConcat(parts[len(parts)-1], dTrailingComment(p.renderStatementComment(comment.Value)))
			continue
		}
		if haveRendered {
			parts = append(parts, dHardLine())
			if hasSourceBlankLine(previous, statement) {
				parts = append(parts, dHardLine())
			}
		}
		parts = append(parts, p.renderStatementDoc(statement))
		previous = statement
		haveRendered = true
	}
	if len(parts) == 0 {
		return dText("")
	}
	return dConcat(parts...)
}

// trailingCommentAfter reports whether statement is a comment that trails
// previous on its last line, as in `let x = 1 // one`, and should stay there
// (#583). A trailing comment with no statement before it in the list, such
// as one after a block's `{`, goes on a line of its own.
func trailingCommentAfter(previous parse.Statement, statement parse.Statement) (*parse.Comment, bool) {
	comment, ok := statement.(*parse.Comment)
	if !ok || !comment.Trailing || previous == nil {
		return nil, false
	}
	if _, previousIsComment := previous.(*parse.Comment); previousIsComment {
		return nil, false
	}
	return comment, true
}

func (p printer) renderDocAtIndent(document doc, indent int) []string {
	rendered := p.printDocAtColumn(document, indent*indentWidth)
	if rendered == "" {
		return nil
	}
	parts := strings.Split(rendered, "\n")
	lines := make([]string, 0, len(parts))
	for _, part := range parts {
		if part == "" {
			lines = append(lines, "")
			continue
		}
		lines = append(lines, p.indent(indent)+part)
	}
	return lines
}

func (p printer) renderTypeParams(params []string) string {
	if len(params) == 0 {
		return ""
	}
	parts := make([]string, 0, len(params))
	for _, item := range params {
		parts = append(parts, "$"+item)
	}
	return "<" + strings.Join(parts, ", ") + ">"
}

func (p printer) renderParameterList(params []parse.Parameter, comments []parse.Comment, header string) string {
	parts := make([]string, 0, len(params))
	for _, parameter := range params {
		part := parameter.Name
		if parameter.Type != nil {
			part += ": " + p.renderType(parameter.Type)
		}
		parts = append(parts, part)
	}
	if len(comments) > 0 {
		rows := make([]armDoc, 0, len(params))
		for index, parameter := range params {
			rows = append(rows, armDoc{doc: dText(parts[index]), startRow: parameter.Location.Start.Row})
		}
		return p.printDoc(dGroup(p.renderSequenceDoc("(", rows, comments, ")")))
	}
	oneLine := "(" + strings.Join(parts, ", ") + ")"
	if len(parts) == 0 || len(header)+len(oneLine) <= p.maxLineWidth {
		return oneLine
	}

	lines := []string{"("}
	for _, part := range parts {
		lines = append(lines, p.indent(1)+part+",")
	}
	lines = append(lines, ")")
	return strings.Join(lines, "\n")
}

func (p printer) renderType(declared parse.DeclaredType) string {
	switch node := declared.(type) {
	case *parse.StringType:
		return maybeNullable("Str", node.IsNullable())
	case *parse.IntType:
		return maybeNullable("Int", node.IsNullable())
	case *parse.FloatType:
		return maybeNullable("Float64", node.IsNullable())
	case *parse.BooleanType:
		return maybeNullable("Bool", node.IsNullable())
	case *parse.VoidType:
		return maybeNullable("Void", node.IsNullable())
	case *parse.GenericType:
		return maybeNullable("$"+node.Name, node.IsNullable())
	case *parse.MutableType:
		prefix := "mut "
		if node.Pointer {
			prefix = "&mut "
			if node.ReadOnly {
				prefix = "&"
			}
		}
		name := prefix + p.renderPrefixedType(node.Inner)
		if node.IsNullable() {
			return "(" + name + ")?"
		}
		return name
	case *parse.CustomType:
		name := node.Name
		if node.Type.Target != nil {
			name = p.renderExpression(&node.Type, 0)
		}
		if len(node.TypeArgs) > 0 {
			args := make([]string, 0, len(node.TypeArgs))
			for _, arg := range node.TypeArgs {
				args = append(args, p.renderType(arg))
			}
			name += "<" + strings.Join(args, ", ") + ">"
		}
		return maybeNullable(name, node.IsNullable())
	case *parse.List:
		return maybeNullable("["+p.renderType(node.Element)+"]", node.IsNullable())
	case *parse.FixedArray:
		return maybeNullable(fmt.Sprintf("[%s; %d]", p.renderTypeBefore(node.Element), node.Length), node.IsNullable())
	case *parse.TupleType:
		elements := make([]string, 0, len(node.Elements))
		for _, element := range node.Elements {
			elements = append(elements, p.renderType(element))
		}
		return maybeNullable("("+strings.Join(elements, ", ")+")", node.IsNullable())
	case *parse.Map:
		return maybeNullable("["+p.renderType(node.Key)+": "+p.renderType(node.Value)+"]", node.IsNullable())
	case *parse.ResultType:
		value := p.renderType(node.Val)
		if needsGroupingAsResultValue(node.Val) {
			value = "(" + value + ")"
		}
		name := value + "!" + p.renderType(node.Err)
		if node.IsNullable() {
			return "(" + name + ")?"
		}
		return name
	case *parse.FunctionType:
		params := make([]string, 0, len(node.Params))
		for i, item := range node.Params {
			param := p.renderPrefixedType(item)
			if i < len(node.ParamMutability) && node.ParamMutability[i] {
				param = "mut " + param
			}
			if node.Variadic && i == len(node.Params)-1 {
				param = "..." + param
			}
			params = append(params, param)
		}
		name := "fn(" + strings.Join(params, ", ") + ")"
		if node.Return != nil {
			name += " " + p.renderType(node.Return)
		}
		if node.IsNullable() && node.Return != nil {
			return "(" + name + ")?"
		}
		return maybeNullable(name, node.IsNullable())
	default:
		return declared.GetName()
	}
}

// The parser keeps no node for a parenthesized type, so the printer adds
// parentheses wherever printing a nested type bare would let the parser
// group it differently (#621). The parser's type grammar is greedy: the
// error type after `!`, a function's return type, and the type after `&`,
// `&mut`, or `mut` each extend as far right as they can.

// needsGroupingAsResultValue reports whether a Result's ok type must be
// parenthesized before `!`. Only types that end in a closing name or bracket
// may precede `!`: a Result there would make `!` right-associate, a function
// or pointer would take `!E` into its return or referent, and the parser does
// not accept `?!` after most types. Nullable ok types are always grouped, as
// `(T?)!E`, so the rule is uniform and the tree-sitter grammar parses it.
func needsGroupingAsResultValue(declared parse.DeclaredType) bool {
	if declared == nil {
		return false
	}
	if declared.IsNullable() {
		return true
	}
	switch declared.(type) {
	case *parse.ResultType, parse.ResultType,
		*parse.FunctionType, parse.FunctionType,
		*parse.MutableType, parse.MutableType:
		return true
	}
	return false
}

// endsWithBareFunctionType reports whether the printed type ends in a function
// type with no return type, such as `fn()` or `Int!fn(Str)`. The parser would
// read a following `|` or `;` as the start of that function's return type.
func endsWithBareFunctionType(declared parse.DeclaredType) bool {
	if declared == nil || declared.IsNullable() {
		// Nullable composite types print as `(...)?` or `fn(...)?`.
		return false
	}
	switch node := declared.(type) {
	case *parse.FunctionType:
		return node.Return == nil || endsWithBareFunctionType(node.Return)
	case *parse.ResultType:
		return endsWithBareFunctionType(node.Err)
	case *parse.MutableType:
		return endsWithBareFunctionType(node.Inner)
	}
	return false
}

// renderTypeBefore prints a type that is followed by `|` or `;`.
func (p printer) renderTypeBefore(declared parse.DeclaredType) string {
	rendered := p.renderType(declared)
	if endsWithBareFunctionType(declared) {
		return "(" + rendered + ")"
	}
	return rendered
}

// renderPrefixedType prints a type that follows `&` or begins a function type
// parameter, where a legacy `mut T` would merge into `&mut T` or into the
// parameter's own `mut` marker.
func (p printer) renderPrefixedType(declared parse.DeclaredType) string {
	rendered := p.renderType(declared)
	if mutable, ok := declared.(*parse.MutableType); ok && !mutable.Pointer && !mutable.IsNullable() {
		return "(" + rendered + ")"
	}
	return rendered
}

// renderUnionMembers prints the members of a type union, each followed by `|`
// except the last.
func (p printer) renderUnionMembers(types []parse.DeclaredType) []string {
	parts := make([]string, 0, len(types))
	for i, item := range types {
		if i < len(types)-1 {
			parts = append(parts, p.renderTypeBefore(item))
		} else {
			parts = append(parts, p.renderType(item))
		}
	}
	return parts
}

func maybeNullable(base string, nullable bool) string {
	if nullable {
		return base + "?"
	}
	return base
}

func (p printer) renderExpression(expression parse.Expression, parentPrecedence int) string {
	return p.printDoc(p.renderExpressionDoc(expression, parentPrecedence))
}

func renderableExpressionStatement(statement parse.Statement) (parse.Expression, bool) {
	// parse.Expression currently has no marker method, so every Statement satisfies it.
	// Keep formatter expression inlining limited to AST nodes renderExpressionDoc supports.
	switch statement.(type) {
	case *parse.Identifier, parse.Identifier,
		*parse.StrLiteral, parse.StrLiteral,
		*parse.RuneLiteral, parse.RuneLiteral,
		*parse.InterpolatedStr, parse.InterpolatedStr,
		*parse.NumLiteral, parse.NumLiteral,
		*parse.BoolLiteral, parse.BoolLiteral,
		*parse.VoidLiteral, parse.VoidLiteral,
		*parse.UnaryExpression, parse.UnaryExpression,
		*parse.BinaryExpression, parse.BinaryExpression,
		*parse.ChainedComparison,
		*parse.RangeExpression, parse.RangeExpression,
		*parse.ListLiteral, parse.ListLiteral,
		*parse.TupleLiteral,
		*parse.MapLiteral, parse.MapLiteral,
		*parse.StructInstance, parse.StructInstance,
		*parse.FunctionCall, parse.FunctionCall,
		*parse.FunctionValueCall, parse.FunctionValueCall,
		*parse.VariableAssignment, parse.VariableAssignment,
		*parse.VariableDeclaration, parse.VariableDeclaration,
		*parse.InstanceProperty, parse.InstanceProperty,
		*parse.InstanceMethod, parse.InstanceMethod,
		*parse.StaticProperty, parse.StaticProperty,
		*parse.StaticFunction, parse.StaticFunction,
		*parse.MatchExpression,
		*parse.SelectExpression,
		*parse.ConditionalMatchExpression,
		*parse.AnonymousFunction,
		*parse.Try,
		*parse.BlockExpression,
		*parse.MutRef, parse.MutRef,
		*parse.Deref, parse.Deref,
		*parse.UnsafeBlock:
		return statement.(parse.Expression), true
	default:
		return nil, false
	}
}

func (p printer) renderExpressionDoc(expression parse.Expression, parentPrecedence int) doc {
	if expression == nil {
		return dText("")
	}

	switch node := expression.(type) {
	case *parse.Identifier:
		return dText(node.Name)
	case parse.Identifier:
		return dText(node.Name)
	case *parse.StrLiteral:
		return p.renderStringLiteralDoc(node)
	case parse.StrLiteral:
		copy := node
		return p.renderStringLiteralDoc(&copy)
	case *parse.RuneLiteral:
		return dText(quoteArdRune(node.Value))
	case parse.RuneLiteral:
		return dText(quoteArdRune(node.Value))
	case *parse.InterpolatedStr:
		return p.renderInterpolatedStringDoc(node)
	case parse.InterpolatedStr:
		copy := node
		return p.renderInterpolatedStringDoc(&copy)
	case *parse.NumLiteral:
		return dText(node.Value)
	case parse.NumLiteral:
		return dText(node.Value)
	case *parse.BoolLiteral:
		if node.Value {
			return dText("true")
		}
		return dText("false")
	case parse.BoolLiteral:
		if node.Value {
			return dText("true")
		}
		return dText("false")
	case *parse.VoidLiteral:
		return dText("()")
	case parse.VoidLiteral:
		return dText("()")
	case *parse.MutRef:
		return p.renderMutRefDoc(*node, parentPrecedence)
	case parse.MutRef:
		return p.renderMutRefDoc(node, parentPrecedence)
	case *parse.Deref:
		return p.renderDerefDoc(*node, parentPrecedence)
	case parse.Deref:
		return p.renderDerefDoc(node, parentPrecedence)
	case *parse.UnaryExpression:
		return dText(p.renderUnary(node, parentPrecedence))
	case parse.UnaryExpression:
		copy := node
		return dText(p.renderUnary(&copy, parentPrecedence))
	case *parse.BinaryExpression:
		return dText(p.renderBinary(node, parentPrecedence))
	case parse.BinaryExpression:
		copy := node
		return dText(p.renderBinary(&copy, parentPrecedence))
	case *parse.ChainedComparison:
		// Comparisons are non-associative, so comparison operands keep their
		// parentheses and the chain itself is wrapped when nested under another
		// comparison (#519).
		parts := make([]string, 0, len(node.Operands)*2)
		for i, operand := range node.Operands {
			if i > 0 {
				parts = append(parts, p.operatorString(node.Operators[i-1]))
			}
			parts = append(parts, p.renderExpression(operand, precedenceCompare+1))
		}
		text := strings.Join(parts, " ")
		if precedenceCompare < parentPrecedence {
			text = "(" + text + ")"
		}
		return dText(text)
	case *parse.RangeExpression:
		return p.renderRangeDoc(*node, parentPrecedence)
	case parse.RangeExpression:
		return p.renderRangeDoc(node, parentPrecedence)
	case *parse.ListLiteral:
		return p.renderListLiteralDoc(node)
	case parse.ListLiteral:
		copy := node
		return p.renderListLiteralDoc(&copy)
	case *parse.TupleLiteral:
		return p.renderTupleLiteralDoc(node)
	case *parse.MapLiteral:
		return p.renderMapLiteralDoc(node)
	case parse.MapLiteral:
		copy := node
		return p.renderMapLiteralDoc(&copy)
	case *parse.StructInstance:
		// Not every struct literal parses inline as an operand.
		return wrapLowestPrecedenceDoc(p.renderStructInstanceDoc(node), parentPrecedence)
	case parse.StructInstance:
		return p.renderExpressionDoc(&node, parentPrecedence)
	case *parse.FunctionCall:
		return p.renderFunctionCallDoc(node)
	case parse.FunctionCall:
		copy := node
		return p.renderFunctionCallDoc(&copy)
	case *parse.FunctionValueCall:
		return p.renderFunctionValueCallDoc(node)
	case parse.FunctionValueCall:
		copy := node
		return p.renderFunctionValueCallDoc(&copy)
	case *parse.VariableAssignment:
		return p.renderVariableAssignmentDoc(node)
	case parse.VariableAssignment:
		copy := node
		return p.renderVariableAssignmentDoc(&copy)
	case *parse.VariableDeclaration:
		return p.renderVariableDeclarationDoc(node)
	case parse.VariableDeclaration:
		copy := node
		return p.renderVariableDeclarationDoc(&copy)
	case *parse.InstanceProperty:
		return dConcat(p.renderExpressionDoc(node.Target, precedenceCall), dText("."+node.Property.Name))
	case parse.InstanceProperty:
		copy := node
		return p.renderExpressionDoc(&copy, parentPrecedence)
	case *parse.InstanceMethod:
		return dConcat(p.renderExpressionDoc(node.Target, precedenceCall), dText("."), p.renderFunctionCallDoc(&node.Method))
	case parse.InstanceMethod:
		copy := node
		return p.renderExpressionDoc(&copy, parentPrecedence)
	case *parse.StaticProperty:
		target := p.renderExpressionDoc(node.Target, precedenceCall)
		if isStructLiteral(node.Property) {
			// Group the entire qualified literal, not only the part after `::`.
			return wrapLowestPrecedenceDoc(dConcat(target, dText("::"), p.renderExpressionDoc(node.Property, precedenceLowest)), parentPrecedence)
		}
		return dConcat(target, dText("::"), p.renderExpressionDoc(node.Property, precedenceCall))
	case parse.StaticProperty:
		copy := node
		return p.renderExpressionDoc(&copy, parentPrecedence)
	case *parse.StaticFunction:
		return dConcat(p.renderExpressionDoc(node.Target, precedenceCall), dText("::"), p.renderFunctionCallDoc(&node.Function))
	case parse.StaticFunction:
		copy := node
		return p.renderExpressionDoc(&copy, parentPrecedence)
	// Block-like expressions bind loosest of all: as an operand they keep
	// their parentheses, or the parser reads the operand differently, for
	// example `a or match m { ... }` as `m` followed by a struct literal (#546).
	case *parse.MatchExpression:
		return wrapLowestPrecedenceDoc(p.renderMatchExpressionDoc(node), parentPrecedence)
	case *parse.SelectExpression:
		return wrapLowestPrecedenceDoc(p.renderSelectExpressionDoc(node), parentPrecedence)
	case *parse.ConditionalMatchExpression:
		return wrapLowestPrecedenceDoc(p.renderConditionalMatchExpressionDoc(node), parentPrecedence)
	case *parse.AnonymousFunction:
		return wrapLowestPrecedenceDoc(p.renderAnonymousFunctionDoc(node), parentPrecedence)
	case *parse.Try:
		return p.renderTryDoc(node, parentPrecedence)
	case *parse.BlockExpression:
		return wrapLowestPrecedenceDoc(p.renderBlockExpressionDoc(node), parentPrecedence)
	case *parse.UnsafeBlock:
		return wrapLowestPrecedenceDoc(p.renderUnsafeBlockDoc(node), parentPrecedence)
	default:
		return dText(expression.String())
	}
}

func (p printer) renderAnonymousFunctionDoc(node *parse.AnonymousFunction) doc {
	header := "fn" + p.renderParameterList(node.Parameters, node.Comments, "fn")
	if node.ReturnType != nil {
		header += " " + p.renderType(node.ReturnType)
	}
	if len(node.Body) == 0 {
		return dText(header + " {}")
	}
	return dGroup(dConcat(
		dText(header+" {"),
		dIndent(dConcat(dHardLine(), p.renderStatementsDoc(node.Body))),
		dHardLine(),
		dText("}"),
	))
}

func (p printer) renderTryDoc(node *parse.Try, parentPrecedence int) doc {
	prefix := "try " + p.renderExpression(node.Expression, precedenceUnary)
	if node.CatchVar == nil {
		return wrapLowestPrecedenceDoc(dText(prefix), parentPrecedence)
	}
	prefix += " -> " + node.CatchVar.Name
	if len(node.CatchBlock) == 0 {
		return wrapLowestPrecedenceDoc(dText(prefix+" {}"), parentPrecedence)
	}
	if len(node.CatchBlock) == 1 {
		if expr, ok := renderableExpressionStatement(node.CatchBlock[0]); ok {
			rendered := p.renderExpression(expr, 0)
			if !strings.Contains(rendered, "\n") {
				oneLine := prefix + " { " + rendered + " }"
				if len(oneLine) <= p.maxLineWidth {
					return wrapLowestPrecedenceDoc(dText(oneLine), parentPrecedence)
				}
			}
		}
	}
	return wrapLowestPrecedenceDoc(dGroup(dConcat(
		dText(prefix+" {"),
		dIndent(dConcat(dHardLine(), p.renderStatementsDoc(node.CatchBlock))),
		dHardLine(),
		dText("}"),
	)), parentPrecedence)
}

// wrapLowestPrecedenceDoc parenthesizes an expression that binds loosest of
// all (try and the block-like expressions) when it appears as an operand.
func wrapLowestPrecedenceDoc(rendered doc, parentPrecedence int) doc {
	if precedenceLowest < parentPrecedence {
		return dConcat(dText("("), rendered, dText(")"))
	}
	return rendered
}

func (p printer) renderBlockExpressionDoc(node *parse.BlockExpression) doc {
	if len(node.Statements) == 0 {
		return dText("{}")
	}
	return dGroup(dConcat(
		dText("{"),
		dIndent(dConcat(dHardLine(), p.renderStatementsDoc(node.Statements))),
		dHardLine(),
		dText("}"),
	))
}

func (p printer) renderUnsafeBlockDoc(node *parse.UnsafeBlock) doc {
	if len(node.Statements) == 0 {
		return dText("unsafe {}")
	}
	return dGroup(dConcat(
		dText("unsafe {"),
		dIndent(dConcat(dHardLine(), p.renderStatementsDoc(node.Statements))),
		dHardLine(),
		dText("}"),
	))
}

func (p printer) renderStringLiteralDoc(value *parse.StrLiteral) doc {
	if value.Form == parse.StringFormQuoted {
		return dText(quoteArdString(value.Value))
	}
	return renderRawStringDoc(value.Form, escapeRawStringText(value.Value))
}

func (p printer) renderInterpolatedStringDoc(value *parse.InterpolatedStr) doc {
	var builder strings.Builder
	if value.Form != parse.StringFormQuoted {
		p.writeRawInterpolatedChunks(&builder, value)
		return renderRawStringDoc(value.Form, builder.String())
	}
	builder.WriteByte('"')
	p.writeInterpolatedChunks(&builder, value.Chunks)
	builder.WriteByte('"')
	return dText(builder.String())
}

func renderRawStringDoc(form parse.StringForm, content string) doc {
	if form == parse.StringFormRawSingleLine {
		return dText("`" + content + "`")
	}
	parts := []doc{dHardLine()}
	if content != "" {
		parts = append(parts, dText(content), dHardLine())
	}
	parts = append(parts, dText("`"))
	return dConcat(dText("`"), dIndent(dConcat(parts...)))
}

func (p printer) writeRawInterpolatedChunks(builder *strings.Builder, value *parse.InterpolatedStr) {
	for index, chunk := range value.Chunks {
		isInterpolation := index < len(value.Interpolations) && value.Interpolations[index]
		if isInterpolation {
			builder.WriteByte('{')
			builder.WriteString(p.renderExpression(chunk, 0))
			builder.WriteByte('}')
			continue
		}
		if literal, ok := chunk.(*parse.StrLiteral); ok {
			builder.WriteString(escapeRawStringText(literal.Value))
		}
	}
}

func escapeRawStringText(value string) string {
	var escaped strings.Builder
	for _, char := range value {
		if char == '{' || char == '}' {
			escaped.WriteRune(char)
		}
		escaped.WriteRune(char)
	}
	return escaped.String()
}

func (p printer) writeInterpolatedChunks(builder *strings.Builder, chunks []parse.Expression) {
	for _, chunk := range chunks {
		if literal, ok := chunk.(*parse.StrLiteral); ok {
			builder.WriteString(escapeInterpolatedText(literal.Value))
			continue
		}
		if nested, ok := chunk.(*parse.InterpolatedStr); ok {
			p.writeInterpolatedChunks(builder, nested.Chunks)
			continue
		}
		builder.WriteByte('{')
		builder.WriteString(p.renderExpression(chunk, 0))
		builder.WriteByte('}')
	}
}

func escapeInterpolatedText(value string) string {
	quoted := strconv.Quote(value)
	quoted = strings.TrimPrefix(quoted, "\"")
	quoted = strings.TrimSuffix(quoted, "\"")
	return escapeArdBraces(quoted)
}

func quoteArdString(value string) string {
	quoted := strconv.Quote(value)
	if len(quoted) < 2 {
		return quoted
	}
	inner := quoted[1 : len(quoted)-1]
	return `"` + escapeArdBraces(inner) + `"`
}

func quoteArdRune(value string) string {
	runes := []rune(value)
	if len(runes) == 1 {
		return strconv.QuoteRune(runes[0])
	}
	quoted := strconv.Quote(value)
	if len(quoted) < 2 {
		return "'" + value + "'"
	}
	inner := quoted[1 : len(quoted)-1]
	inner = strings.ReplaceAll(inner, `'`, `\'`)
	return "'" + inner + "'"
}

func escapeArdBraces(value string) string {
	var builder strings.Builder
	builder.Grow(len(value) * 2)

	for i := 0; i < len(value); i++ {
		ch := value[i]
		if ch == '{' || ch == '}' {
			builder.WriteByte(ch)
		}
		builder.WriteByte(ch)
	}

	return builder.String()
}

func (p printer) renderListLiteralDoc(list *parse.ListLiteral) doc {
	items := make([]string, 0, len(list.Items))
	itemRows := make([]armDoc, 0, len(list.Items))
	for _, item := range list.Items {
		items = append(items, p.renderExpression(item, 0))
	}
	if len(items) == 0 && len(list.Comments) == 0 {
		return dText("[]")
	}

	for index, item := range list.Items {
		itemRows = append(itemRows, armDoc{doc: dText(items[index]), startRow: startRowOf(item)})
	}

	return dGroup(p.renderSequenceDoc("[", itemRows, list.Comments, "]"))
}

// renderTupleLiteralDoc lays a tuple out like a list: on one line when it
// fits, otherwise one element per line with a trailing comma.
func (p printer) renderTupleLiteralDoc(tuple *parse.TupleLiteral) doc {
	itemRows := make([]armDoc, 0, len(tuple.Items))
	for _, item := range tuple.Items {
		itemRows = append(itemRows, armDoc{doc: dText(p.renderExpression(item, 0)), startRow: startRowOf(item)})
	}

	return dGroup(p.renderSequenceDoc("(", itemRows, tuple.Comments, ")"))
}

func (p printer) renderMapLiteralDoc(m *parse.MapLiteral) doc {
	if len(m.Entries) == 0 {
		return dText("[:]")
	}

	parts := make([]string, 0, len(m.Entries))
	for _, entry := range m.Entries {
		parts = append(parts, p.renderExpression(entry.Key, 0)+": "+p.renderExpression(entry.Value, 0))
	}

	partRows := make([]armDoc, 0, len(parts))
	for index, entry := range m.Entries {
		partRows = append(partRows, armDoc{doc: dText(parts[index]), startRow: startRowOf(entry.Key)})
	}

	return dGroup(p.renderSequenceDoc("[", partRows, m.Comments, "]"))
}

func (p printer) renderStructInstanceDoc(node *parse.StructInstance) doc {
	head := node.Name.Name
	if len(node.TypeArgs) > 0 {
		types := make([]string, 0, len(node.TypeArgs))
		for _, item := range node.TypeArgs {
			types = append(types, p.renderType(item))
		}
		head += "<" + strings.Join(types, ", ") + ">"
	}
	if len(node.Properties) == 0 && len(node.Comments) == 0 {
		return dText(head + "{}")
	}

	parts := make([]string, 0, len(node.Properties))
	for _, property := range node.Properties {
		if property.Shorthand {
			parts = append(parts, property.Name.Name)
			continue
		}
		parts = append(parts, property.Name.Name+": "+p.renderExpression(property.Value, 0))
	}
	oneLine := head + "{" + strings.Join(parts, ", ") + "}"
	if len(node.Properties) <= 2 && len(node.Comments) == 0 && len(oneLine) <= p.maxLineWidth {
		return dText(oneLine)
	}

	if len(node.Comments) > 0 {
		rows := make([]armDoc, 0, len(parts))
		for index, property := range node.Properties {
			rows = append(rows, armDoc{doc: dText(parts[index]), startRow: property.Location.Start.Row})
		}
		return dGroup(p.renderSequenceDoc(head+"{", rows, node.Comments, "}"))
	}

	items := make([]doc, 0, len(parts))
	for _, part := range parts {
		items = append(items, dText(part+","))
	}
	body := dJoin(dHardLine(), items)

	return dConcat(
		dText(head+"{"),
		dIndent(dConcat(dHardLine(), body)),
		dHardLine(),
		dText("}"),
	)
}

func (p printer) renderFunctionCallDoc(node *parse.FunctionCall) doc {
	return p.renderCallDoc(node.Name, node.TypeArgs, node.Args, node.Comments)
}

func (p printer) renderFunctionValueCallDoc(node *parse.FunctionValueCall) doc {
	head := p.renderExpressionDoc(node.Callee, precedenceCall)
	if _, ok := node.Callee.(*parse.Deref); !ok {
		head = dConcat(dText("("), p.renderExpressionDoc(node.Callee, 0), dText(")"))
	}
	return p.renderCallHeadDoc(head, "", node.TypeArgs, node.Args, node.Comments)
}

func (p printer) renderCallDoc(head string, typeArgs []parse.DeclaredType, args []parse.Argument, comments []parse.Comment) doc {
	return p.renderCallHeadDoc(dText(head), head, typeArgs, args, comments)
}

func (p printer) renderCallHeadDoc(head doc, headText string, typeArgs []parse.DeclaredType, args []parse.Argument, comments []parse.Comment) doc {
	if len(typeArgs) > 0 {
		types := make([]string, 0, len(typeArgs))
		for _, item := range typeArgs {
			types = append(types, p.renderType(item))
		}
		suffix := "<" + strings.Join(types, ", ") + ">"
		head = dConcat(head, dText(suffix))
		if headText != "" {
			headText += suffix
		}
	}
	argDocs := make([]doc, 0, len(args))
	for _, arg := range args {
		prefix := ""
		if arg.Name != "" {
			prefix += arg.Name + ": "
		}
		value := p.renderExpressionValueDoc(arg.Value, 0)
		if arg.Spread {
			if isMutRefExpression(arg.Value) {
				value = dConcat(dText("("), value, dText(")"))
			}
			value = dConcat(value, dText("..."))
		}
		argDocs = append(argDocs, dConcat(dText(prefix), value))
	}
	if len(argDocs) == 0 && len(comments) == 0 {
		return dConcat(head, dText("()"))
	}

	argRows := make([]armDoc, 0, len(argDocs))
	for index, arg := range args {
		argRows = append(argRows, armDoc{doc: argDocs[index], startRow: arg.Location.Start.Row})
	}
	fallback := dGroup(dConcat(head, p.renderSequenceDoc("(", argRows, comments, ")")))

	if headText != "" && len(comments) == 0 && len(args) > 0 {
		last := len(args) - 1
		if closure, ok := args[last].Value.(*parse.AnonymousFunction); ok && !args[last].Spread && len(closure.Body) > 0 {
			prior := make([]string, 0, last)
			canHug := true
			for _, argDoc := range argDocs[:last] {
				rendered := p.printDoc(argDoc)
				if strings.Contains(rendered, "\n") {
					canHug = false
					break
				}
				prior = append(prior, rendered)
			}
			closureRendered := p.printDoc(argDocs[last])
			closureFirstLine, _, multiline := strings.Cut(closureRendered, "\n")
			if !multiline || !strings.HasSuffix(closureFirstLine, "{") {
				canHug = false
			}
			if canHug {
				prefix := headText + "("
				if len(prior) > 0 {
					prefix += strings.Join(prior, ", ") + ", "
				}
				preferred := dConcat(dText(prefix), argDocs[last], dText(")"))
				return dIfFits(len(prefix)+len(closureFirstLine), preferred, fallback)
			}
		}
	}

	return fallback
}

// armDoc is a rendered match or select arm with the source row it starts on,
// used to keep comments next to the arm they precede.
type armDoc struct {
	doc      doc
	startRow int
}

// startRowOf reports the first row an expression occupies, or 0 when the
// expression carries no position. Formatting uses it to keep a comment above
// the element it describes rather than hoisting it (#548).
func startRowOf(node any) int {
	located, ok := node.(interface{ GetLocation() parse.Location })
	if !ok {
		return 0
	}
	return located.GetLocation().Start.Row
}

// renderSequenceDoc lays out a bracketed, comma-separated sequence and the
// comments inside it. Without comments the sequence fits on one line when it
// can, and otherwise puts one element per line with a trailing comma. The
// caller wraps the result in a group.
func (p printer) renderSequenceDoc(open string, rows []armDoc, comments []parse.Comment, close string) doc {
	return dConcat(
		dText(open),
		dIndent(dConcat(dSoftLine(), p.renderCommentRows(rows, comments, dText(",")))),
		dSoftLine(),
		dText(close),
	)
}

// renderCommentRows joins one-line element rows with their comments, placed
// by placeComments. Rows are joined with hard lines and get a trailing
// separator, so the sequence always breaks across lines when comments are
// present, and a trailing comment follows its element's separator.
func (p printer) renderCommentRows(rows []armDoc, comments []parse.Comment, separator doc) doc {
	if len(comments) == 0 {
		if len(rows) == 0 {
			return dText("")
		}
		joined := dJoin(dConcat(separator, dLine()), docsOf(rows))
		return dConcat(joined, dIfBreak(separator, dText("")))
	}

	items := make([]armDoc, 0, len(rows))
	for _, row := range rows {
		items = append(items, armDoc{doc: dConcat(row.doc, separator), startRow: row.startRow})
	}
	// Comments are only ever correct across multiple lines, so the enclosing
	// sequence must break even when the content would fit flat.
	return dForceBreak(dJoin(dHardLine(), docsOfPlaced(p.placeComments(items, comments))))
}

// placedDoc is an item or a comment on a line of its own, in output order.
type placedDoc struct {
	doc     doc
	comment bool
	// item is the index of the item in the input, or -1 for a comment.
	item int
}

// placeComments merges comments into items, which are in source order, by
// source position. A comment on a line of its own goes before the first item
// that starts on a later row, so it stays with the item it describes (#548);
// an item without a recorded row keeps every pending comment above it. A
// comment that trails code on its line stays at the end of the item before
// it (#583), after anything that item's doc already ends with, such as a
// separator. A trailing comment with no item before it, such as one after an
// opening bracket, goes on a line of its own, and an item takes at most one
// trailing comment; a second one goes on the next line.
func (p printer) placeComments(items []armDoc, comments []parse.Comment) []placedDoc {
	placed := make([]placedDoc, 0, len(items)+len(comments))
	// trailable is the index in placed of the item a trailing comment can
	// follow, or -1 once that item has one or a comment follows it.
	trailable := -1
	place := func(comment parse.Comment) {
		text := p.renderComment(comment.Value)
		if comment.Trailing && trailable >= 0 {
			placed[trailable].doc = dConcat(placed[trailable].doc, dTrailingComment(text))
			trailable = -1
			return
		}
		placed = append(placed, placedDoc{doc: dText(text), comment: true, item: -1})
		trailable = -1
	}

	commentIndex := 0
	for index, item := range items {
		for commentIndex < len(comments) && (item.startRow <= 0 || comments[commentIndex].Location.Start.Row < item.startRow) {
			place(comments[commentIndex])
			commentIndex++
		}
		placed = append(placed, placedDoc{doc: item.doc, item: index})
		trailable = len(placed) - 1
	}
	for ; commentIndex < len(comments); commentIndex++ {
		place(comments[commentIndex])
	}
	return placed
}

func docsOfPlaced(placed []placedDoc) []doc {
	docs := make([]doc, 0, len(placed))
	for _, entry := range placed {
		docs = append(docs, entry.doc)
	}
	return docs
}

func docsOf(rows []armDoc) []doc {
	docs := make([]doc, 0, len(rows))
	for _, row := range rows {
		docs = append(docs, row.doc)
	}
	return docs
}

// renderArmsWithComments joins arms one per line with their comments,
// placed by placeComments: a comment on a line of its own stays with the arm
// that follows it (#543), and a trailing comment stays on its arm's line
// (#583).
func (p printer) renderArmsWithComments(arms []armDoc, comments []parse.Comment) doc {
	placed := p.placeComments(arms, comments)
	if len(placed) == 0 {
		return dText("")
	}
	return dJoin(dHardLine(), docsOfPlaced(placed))
}

func (p printer) renderMatchExpressionDoc(node *parse.MatchExpression) doc {
	arms := make([]armDoc, 0, len(node.Cases))
	for _, matchCase := range node.Cases {
		arms = append(arms, armDoc{doc: dConcat(p.renderMatchCaseDoc(matchCase), dText(",")), startRow: matchCase.Location.Start.Row})
	}
	return p.renderArmsBlockDoc("match "+p.renderExpression(node.Subject, 0), arms, node.Comments)
}

func (p printer) renderConditionalMatchExpressionDoc(node *parse.ConditionalMatchExpression) doc {
	arms := make([]armDoc, 0, len(node.Cases))
	for _, matchCase := range node.Cases {
		arms = append(arms, armDoc{doc: dConcat(p.renderConditionalMatchCaseDoc(matchCase), dText(",")), startRow: matchCase.Location.Start.Row})
	}
	return p.renderArmsBlockDoc("match", arms, node.Comments)
}

func (p printer) renderConditionalMatchCaseDoc(matchCase parse.ConditionalMatchCase) doc {
	pattern := "_"
	if matchCase.Condition != nil {
		pattern = p.renderExpression(matchCase.Condition, 0)
	}
	if len(matchCase.Body) == 0 {
		return dText(pattern + " => ()")
	}
	if len(matchCase.Body) == 1 {
		if _, ok := matchCase.Body[0].(*parse.Break); ok {
			return dText(pattern + " => break")
		}
		if expr, ok := renderableExpressionStatement(matchCase.Body[0]); ok {
			rendered := p.renderExpression(expr, 0)
			if canInlineMatchBlockExpression(expr) && !strings.Contains(rendered, "\n") {
				line := pattern + " => { " + rendered + " }"
				if len(line) <= p.maxLineWidth {
					return dText(line)
				}
			}
			if canInlineMatchExpression(expr) {
				rendered := p.renderExpression(expr, 0)
				if !strings.Contains(rendered, "\n") {
					line := pattern + " => " + rendered
					if len(line) <= p.maxLineWidth {
						return dText(line)
					}
				}
			}
		}
	}

	return dGroup(dConcat(
		dText(pattern+" => {"),
		dIndent(dConcat(dHardLine(), p.renderStatementsDoc(matchCase.Body))),
		dHardLine(),
		dText("}"),
	))
}

func (p printer) renderMatchCaseDoc(matchCase parse.MatchCase) doc {
	return p.renderArmWithPattern(p.renderExpression(matchCase.Pattern, 0), matchCase.Body)
}

// renderArmWithPattern renders a `pattern => body` arm shared by match and
// select cases.
func (p printer) renderArmWithPattern(pattern string, body []parse.Statement) doc {
	if len(body) == 0 {
		return dText(pattern + " => ()")
	}
	if len(body) == 1 {
		if _, ok := body[0].(*parse.Break); ok {
			return dText(pattern + " => break")
		}
		if expr, ok := renderableExpressionStatement(body[0]); ok {
			rendered := p.renderExpression(expr, 0)
			// `mut <expr>` cannot be a block's final expression, so a mut-ref arm
			// body must stay inline (`=> mut x`) and never be wrapped in a block
			// or fall through to the multi-line block form below.
			if isMutRefExpression(expr) {
				return dText(pattern + " => " + rendered)
			}
			if canInlineMatchBlockExpression(expr) && !strings.Contains(rendered, "\n") {
				line := pattern + " => { " + rendered + " }"
				if len(line) <= p.maxLineWidth {
					return dText(line)
				}
			}
			if canInlineMatchExpression(expr) {
				rendered := p.renderExpression(expr, 0)
				if !strings.Contains(rendered, "\n") {
					line := pattern + " => " + rendered
					if len(line) <= p.maxLineWidth {
						return dText(line)
					}
				}
			}
		}
	}

	return dGroup(dConcat(
		dText(pattern+" => {"),
		dIndent(dConcat(dHardLine(), p.renderStatementsDoc(body))),
		dHardLine(),
		dText("}"),
	))
}

func (p printer) renderSelectExpressionDoc(node *parse.SelectExpression) doc {
	arms := make([]armDoc, 0, len(node.Cases))
	for _, arm := range node.Cases {
		arms = append(arms, armDoc{doc: dConcat(p.renderSelectCaseDoc(arm), dText(",")), startRow: arm.Location.Start.Row})
	}
	return p.renderArmsBlockDoc("select", arms, node.Comments)
}

// renderArmsBlockDoc renders `head {`, one arm per line, then `}`. A block
// with no arms and no comments prints as `head {}`, which parses again; the
// checker reports the missing cases (issue #595).
func (p printer) renderArmsBlockDoc(head string, arms []armDoc, comments []parse.Comment) doc {
	if len(arms) == 0 && len(comments) == 0 {
		return dText(head + " {}")
	}
	return dGroup(dConcat(
		dText(head+" {"),
		dIndent(dConcat(dHardLine(), p.renderArmsWithComments(arms, comments))),
		dHardLine(),
		dText("}"),
	))
}

func (p printer) renderSelectCaseDoc(arm parse.SelectCase) doc {
	pattern := p.renderExpression(arm.Op, 0)
	if arm.Binding != nil {
		pattern = "let " + arm.Binding.Name + " = " + pattern
	}
	return p.renderArmWithPattern(pattern, arm.Body)
}

const (
	precedenceLowest = iota
	precedenceOr
	precedenceAnd
	precedenceNot
	precedenceCompare
	precedenceAdd
	precedenceMul
	precedenceUnary
	precedenceCall
)

func isStructLiteral(expression parse.Expression) bool {
	switch node := expression.(type) {
	case *parse.StructInstance, parse.StructInstance:
		return true
	case *parse.StaticProperty:
		return isStructLiteral(node.Property)
	case parse.StaticProperty:
		return isStructLiteral(node.Property)
	default:
		return false
	}
}

func (p printer) renderMutRefDoc(node parse.MutRef, parentPrecedence int) doc {
	// Block-like operands parenthesize themselves (wrapLowestPrecedenceDoc).
	operandPrecedence := precedenceUnary
	if parentPrecedence == precedenceLowest && isStructLiteral(node.Operand) {
		// The borrow parser accepts bare literals in value positions,
		// but not always in an operand (e.g. in an if condition).
		operandPrecedence = precedenceLowest
	}
	operandDoc := p.renderExpressionValueDoc(node.Operand, operandPrecedence)
	operator := "mut "
	if node.Ampersand {
		operator = "&mut "
		if node.ReadOnly {
			operator = "&"
		}
	}
	result := dConcat(dText(operator), operandDoc)
	if precedenceUnary < parentPrecedence {
		return dConcat(dText("("), result, dText(")"))
	}
	return result
}

func (p printer) renderDerefDoc(node parse.Deref, parentPrecedence int) doc {
	// Block-like operands parenthesize themselves (wrapLowestPrecedenceDoc).
	operandDoc := p.renderExpressionValueDoc(node.Operand, precedenceCall)
	result := dConcat(operandDoc, dText(".*"))
	if precedenceCall < parentPrecedence {
		return dConcat(dText("("), result, dText(")"))
	}
	return result
}

func (p printer) renderRangeDoc(node parse.RangeExpression, parentPrecedence int) doc {
	// Range endpoints parse at the `or` level. A range itself needs grouping
	// in an operand position (such as `not (a..b)`).
	return wrapLowestPrecedenceDoc(dConcat(
		p.renderExpressionDoc(node.Start, precedenceOr),
		dText(".."),
		p.renderExpressionDoc(node.End, precedenceOr),
	), parentPrecedence)
}

func (p printer) renderUnary(node *parse.UnaryExpression, parentPrecedence int) string {
	operator := p.operatorString(node.Operator)
	if operator == "" {
		operator = "-"
	}
	precedence := precedenceUnary
	if node.Operator == parse.Not {
		precedence = precedenceNot
		operator += " "
	}
	text := operator + p.renderExpression(node.Operand, precedence)
	if precedence < parentPrecedence {
		return "(" + text + ")"
	}
	return text
}

func (p printer) renderBinary(node *parse.BinaryExpression, parentPrecedence int) string {
	precedence := p.binaryPrecedence(node.Operator)
	leftPrecedence := precedence
	if isComparisonOperator(node.Operator) {
		// Comparisons are non-associative: the parser folds `a op b op c` into a
		// ChainedComparison, so a comparison on the left must keep its
		// parentheses to preserve the tree (#519).
		leftPrecedence = precedence + 1
	}
	left := p.renderExpression(node.Left, leftPrecedence)
	rightPrecedence := precedence + 1
	if node.Operator == parse.Or || node.Operator == parse.And {
		rightPrecedence = precedence
	}
	right := p.renderExpression(node.Right, rightPrecedence)
	operator := p.operatorString(node.Operator)
	separator := " "
	if node.Operator == parse.Range {
		separator = ""
	}
	text := left + separator + operator + separator + right
	if node.Operator == parse.Range {
		text = left + ".." + right
	}
	if precedence < parentPrecedence {
		return "(" + text + ")"
	}
	return text
}

func isComparisonOperator(operator parse.Operator) bool {
	switch operator {
	case parse.Equal, parse.NotEqual, parse.GreaterThan, parse.GreaterThanOrEqual, parse.LessThan, parse.LessThanOrEqual:
		return true
	default:
		return false
	}
}

func (p printer) binaryPrecedence(operator parse.Operator) int {
	switch operator {
	case parse.Or:
		return precedenceOr
	case parse.And:
		return precedenceAnd
	case parse.Equal, parse.NotEqual, parse.GreaterThan, parse.GreaterThanOrEqual, parse.LessThan, parse.LessThanOrEqual, parse.Range:
		return precedenceCompare
	case parse.Plus, parse.Minus, parse.BitOr, parse.BitXor:
		return precedenceAdd
	case parse.Multiply, parse.Divide, parse.Modulo, parse.BitAnd, parse.ShiftLeft, parse.ShiftRight:
		return precedenceMul
	default:
		return precedenceLowest
	}
}

func (p printer) operatorString(operator parse.Operator) string {
	switch operator {
	case parse.Bang:
		return "!"
	case parse.Minus:
		return "-"
	case parse.Decrement:
		return "=-"
	case parse.Plus:
		return "+"
	case parse.Increment:
		return "=+"
	case parse.Divide:
		return "/"
	case parse.Multiply:
		return "*"
	case parse.Modulo:
		return "%"
	case parse.GreaterThan:
		return ">"
	case parse.GreaterThanOrEqual:
		return ">="
	case parse.LessThan:
		return "<"
	case parse.LessThanOrEqual:
		return "<="
	case parse.Equal:
		return "=="
	case parse.NotEqual:
		return "!="
	case parse.And:
		return "and"
	case parse.Not:
		return "not"
	case parse.Or:
		return "or"
	case parse.Range:
		return ".."
	case parse.Assign:
		return "="
	case parse.BitAnd:
		return "&"
	case parse.BitOr:
		return "|"
	case parse.BitXor:
		return "^"
	case parse.BitNot:
		return "~"
	case parse.ShiftLeft:
		return "<<"
	case parse.ShiftRight:
		return ">>"
	default:
		return ""
	}
}

// renderComment renders a comment held in a construct's Comments, whose
// value is the comment's text without the `//` marker. The text is printed
// as is, even when it starts with `//` itself.
func (p printer) renderComment(value string) string {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		// An empty comment is `//` with nothing after it. Adding the usual
		// separating space would leave trailing whitespace (#548).
		return "//"
	}
	return "// " + trimmed
}

// renderStatementComment renders a comment that is a statement of its own,
// whose value is the comment's full source text, `//` marker included.
func (p printer) renderStatementComment(value string) string {
	trimmed := strings.TrimSpace(value)
	if !strings.HasPrefix(trimmed, "//") {
		return p.renderComment(trimmed)
	}
	return trimmed
}

func (p printer) indent(level int) string {
	if level <= 0 {
		return ""
	}
	return strings.Repeat(" ", level*indentWidth)
}

// isMutRefExpression reports whether expression is a legacy `mut <operand>`
// reference expression. Its leading `mut` keyword would read as a binding
// declaration at statement start, so it needs parentheses or inline placement
// there. The ADR 0073 `&` spelling has no such ambiguity.
func isMutRefExpression(expression parse.Expression) bool {
	switch e := expression.(type) {
	case *parse.MutRef:
		return !e.Ampersand
	case parse.MutRef:
		return !e.Ampersand
	default:
		return false
	}
}

func canInlineMatchExpression(expression parse.Expression) bool {
	switch expression.(type) {
	case *parse.VariableAssignment, parse.VariableAssignment, *parse.VariableDeclaration, parse.VariableDeclaration:
		return false
	default:
		return true
	}
}

func canInlineMatchBlockExpression(expression parse.Expression) bool {
	switch expression.(type) {
	case *parse.VariableAssignment, parse.VariableAssignment:
		return true
	default:
		return false
	}
}

func hasSourceBlankLine(previous parse.Statement, current parse.Statement) bool {
	if previous == nil || current == nil {
		return false
	}
	prevEnd := statementEndRow(previous)
	currStart := statementStartRow(current)
	if prevEnd <= 0 || currStart <= 0 {
		return false
	}
	return currStart-prevEnd > 1
}

func statementStartRow(statement parse.Statement) int {
	if attributes := parse.DeclarationAttributes(statement); len(attributes) > 0 && attributes[0].Location.Start.Row > 0 {
		return attributes[0].Location.Start.Row
	}
	loc := statement.GetLocation()
	if loc.Start.Row > 0 {
		return loc.Start.Row
	}
	if loc.End.Row > 0 {
		return loc.End.Row
	}

	switch node := statement.(type) {
	case *parse.IfStatement:
		if node.Condition != nil {
			return expressionStartRow(node.Condition)
		}
		return statementsStartRow(node.Body)
	case *parse.WhileLoop:
		if node.Condition != nil {
			return expressionStartRow(node.Condition)
		}
		return statementsStartRow(node.Body)
	case *parse.ForInLoop:
		if node.Iterable != nil {
			return expressionStartRow(node.Iterable)
		}
		return statementsStartRow(node.Body)
	case *parse.RangeLoop:
		if node.Start != nil {
			return expressionStartRow(node.Start)
		}
		return statementsStartRow(node.Body)
	case *parse.ForLoop:
		if node.Init != nil {
			return statementStartRow(node.Init)
		}
		if node.Condition != nil {
			return expressionStartRow(node.Condition)
		}
		return statementsStartRow(node.Body)
	}

	if expr, ok := statement.(parse.Expression); ok {
		return expressionStartRow(expr)
	}
	return 0
}

func statementEndRow(statement parse.Statement) int {
	loc := statement.GetLocation()
	if loc.End.Row > 0 {
		return loc.End.Row
	}
	if loc.Start.Row > 0 {
		return loc.Start.Row
	}

	switch node := statement.(type) {
	case *parse.IfStatement:
		if node.Else != nil {
			if row := statementEndRow(node.Else); row > 0 {
				return row
			}
		}
		if row := statementsEndRow(node.Body); row > 0 {
			return row
		}
		if node.Condition != nil {
			return expressionEndRow(node.Condition)
		}
	case *parse.WhileLoop:
		if row := statementsEndRow(node.Body); row > 0 {
			return row
		}
		if node.Condition != nil {
			return expressionEndRow(node.Condition)
		}
	case *parse.ForInLoop:
		if row := statementsEndRow(node.Body); row > 0 {
			return row
		}
		if node.Iterable != nil {
			return expressionEndRow(node.Iterable)
		}
	case *parse.RangeLoop:
		if row := statementsEndRow(node.Body); row > 0 {
			return row
		}
		if node.End != nil {
			return expressionEndRow(node.End)
		}
	case *parse.ForLoop:
		if row := statementsEndRow(node.Body); row > 0 {
			return row
		}
		if node.Incrementer != nil {
			return statementEndRow(node.Incrementer)
		}
	}

	if expr, ok := statement.(parse.Expression); ok {
		return expressionEndRow(expr)
	}
	return 0
}

func statementsStartRow(statements []parse.Statement) int {
	for _, statement := range statements {
		if statement == nil {
			continue
		}
		if row := statementStartRow(statement); row > 0 {
			return row
		}
	}
	return 0
}

func statementsEndRow(statements []parse.Statement) int {
	for i := len(statements) - 1; i >= 0; i-- {
		statement := statements[i]
		if statement == nil {
			continue
		}
		if row := statementEndRow(statement); row > 0 {
			return row
		}
	}
	return 0
}

func expressionStartRow(expression parse.Expression) int {
	if expression == nil {
		return 0
	}
	loc := expression.GetLocation()
	if loc.Start.Row > 0 {
		return loc.Start.Row
	}
	if loc.End.Row > 0 {
		return loc.End.Row
	}

	switch node := expression.(type) {
	case *parse.InstanceMethod:
		if node.Target != nil {
			return expressionStartRow(node.Target)
		}
		return expressionStartRow(&node.Method)
	case *parse.StaticFunction:
		if node.Target != nil {
			return expressionStartRow(node.Target)
		}
		return expressionStartRow(&node.Function)
	case *parse.StaticProperty:
		if node.Target != nil {
			return expressionStartRow(node.Target)
		}
		return expressionStartRow(node.Property)
	case *parse.FunctionCall:
		for _, arg := range node.Args {
			if arg.Value != nil {
				return expressionStartRow(arg.Value)
			}
		}
	case *parse.FunctionValueCall:
		if node.Callee != nil {
			return expressionStartRow(node.Callee)
		}
		for _, arg := range node.Args {
			if arg.Value != nil {
				return expressionStartRow(arg.Value)
			}
		}
	}
	return 0
}

func expressionEndRow(expression parse.Expression) int {
	if expression == nil {
		return 0
	}
	loc := expression.GetLocation()
	if loc.End.Row > 0 {
		return loc.End.Row
	}
	if loc.Start.Row > 0 {
		return loc.Start.Row
	}

	switch node := expression.(type) {
	case *parse.InstanceMethod:
		if row := expressionEndRow(&node.Method); row > 0 {
			return row
		}
		if node.Target != nil {
			return expressionEndRow(node.Target)
		}
	case *parse.StaticFunction:
		if row := expressionEndRow(&node.Function); row > 0 {
			return row
		}
		if node.Target != nil {
			return expressionEndRow(node.Target)
		}
	case *parse.StaticProperty:
		if row := expressionEndRow(node.Property); row > 0 {
			return row
		}
		if node.Target != nil {
			return expressionEndRow(node.Target)
		}
	case *parse.FunctionCall:
		for i := len(node.Args) - 1; i >= 0; i-- {
			if node.Args[i].Value != nil {
				if row := expressionEndRow(node.Args[i].Value); row > 0 {
					return row
				}
			}
		}
	case *parse.FunctionValueCall:
		for i := len(node.Args) - 1; i >= 0; i-- {
			if node.Args[i].Value != nil {
				if row := expressionEndRow(node.Args[i].Value); row > 0 {
					return row
				}
			}
		}
		if node.Callee != nil {
			return expressionEndRow(node.Callee)
		}
	}
	return 0
}
