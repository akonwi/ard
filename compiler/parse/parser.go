package parse

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
)

type ParseError struct {
	Location Location
	Message  string
}

type ParseResult struct {
	fileName string
	Program  *Program
	Errors   []ParseError
}

func (pr ParseResult) PrintErrors() {
	fmt.Fprintf(os.Stderr, "Parse errors:\n")
	for _, err := range pr.Errors {
		fmt.Fprintf(os.Stderr, "  %s %s %s\n", pr.fileName, err.Location.Start, err.Message)
	}
}

type parser struct {
	tokens                 []token
	index                  int
	errors                 []ParseError
	disallowStructInstance bool
	// structOperandAllowed reports whether we are in a value position where a
	// struct literal may appear (set while structInstance() descends). It lets
	// the `mut <operand>` prefix recognize struct-literal operands in every
	// form (including empty braces) in value positions, while avoiding the
	// struct/block ambiguity in subject positions like `if`, `while`, `for`
	// and `match`, which parse below structInstance(). Reset per statement so
	// it can't leak through anonymous-function bodies. (#285)
	structOperandAllowed bool
	inCallTypeArguments  bool
	// nestedCallTypeArgsFailed records that a `<...>` list nested inside
	// call type arguments did not parse cleanly, so the outer `<` is read as
	// a comparison (see parseCallTypeArguments). A speculative type parse
	// that rolls back its errors must restore this flag too.
	nestedCallTypeArgsFailed bool
	// detachedComments are comments read where the syntax tree has no place
	// for them, such as inside grouping parentheses. The statement list
	// being parsed puts them above the statement that contained them, so
	// they are never lost.
	detachedComments []Comment
}

func Parse(source []byte, fileName string) ParseResult {
	lexer := NewLexer(source)
	p := new(lexer.Scan())
	p.errors = append(p.errors, lexer.errors...)
	program, err := p.parse()

	result := ParseResult{
		fileName: fileName,
		Program:  program,
		Errors:   p.errors,
	}

	// An error that stopped parsing is reported where it happened (#625),
	// after any errors parsing recovered from.
	if err != nil {
		stopped := ParseError{Message: err.Error()}
		var failure *parseFailure
		if errors.As(err, &failure) {
			stopped = failure.ParseError
		}
		result.Errors = append(result.Errors, stopped)
	}

	return result
}

func new(tokens []token) *parser {
	return &parser{
		tokens: tokens,
		index:  0,
		errors: []ParseError{},
	}
}

func (p *parser) addError(at *token, msg string) {
	location := Location{}
	if at != nil {
		location = at.getLocation()
	}

	p.errors = append(p.errors, ParseError{
		Location: location,
		Message:  msg,
	})
}

func (p *parser) skipNewlines() {
	for p.match(new_line) {
		// continue
	}
}

func trimQuotedString(value string) string {
	if len(value) >= 2 && value[0] == '"' && value[len(value)-1] == '"' {
		return value[1 : len(value)-1]
	}
	return value
}

func (p *parser) synchronize() {
	for !p.check(new_line) && !p.isAtEnd() {
		p.advance()
	}
}

// synchronizeToBlockEnd skips tokens until reaching the matching closing brace, accounting for nested blocks
func (p *parser) synchronizeToBlockEnd() {
	braceCount := 1 // We're already inside a block
	for braceCount > 0 && !p.isAtEnd() {
		if p.check(left_brace) {
			braceCount++
		} else if p.check(right_brace) {
			braceCount--
		}
		p.advance()
	}
}

func adjacent(left Location, right *token) bool {
	if right == nil || left.End.Row != right.line {
		return false
	}
	endCol := left.End.Col
	if endCol < left.Start.Col {
		endCol = left.Start.Col
	}
	return endCol+1 == right.column
}

// synchronizeToTokens skips tokens until reaching one of the specified target tokens.
// Automatically handles nesting when targeting closing brackets (}, ], ), >).
func (p *parser) synchronizeToTokens(tokens ...kind) {
	nestingLevel := 0

	// Auto-detect if nesting is needed by checking for closing brackets
	needsNesting := false
	for _, token := range tokens {
		if token == right_paren || token == right_bracket ||
			token == right_brace || token == greater_than {
			needsNesting = true
			break
		}
	}

	for !p.isAtEnd() {
		current := p.peek().kind

		// Stop before consuming a requested top-level delimiter. Check this
		// before decrementing nesting so an unmatched closer at the recovery
		// boundary does not push nesting negative and skip past the delimiter.
		if (!needsNesting || nestingLevel == 0) && slices.Contains(tokens, current) {
			return
		}

		if needsNesting && nestingLevel == 0 && current == right_brace && !slices.Contains(tokens, right_brace) {
			return // Don't consume an enclosing block while recovering an inner delimiter.
		}

		if needsNesting {
			// Track nesting for all bracket types
			switch current {
			case left_paren, left_bracket, left_brace, less_than:
				nestingLevel++
			case right_paren, right_bracket, right_brace, greater_than:
				if nestingLevel > 0 {
					nestingLevel--
				}
			}
		}

		p.advance()
	}
}

func (p *parser) parseComment() *Comment {
	// If not a comment, return nil
	if !p.check(comment) {
		return nil
	}

	trailing := p.followsCode()
	tok := p.advance()
	line_break := p.advance()
	return &Comment{
		Value: tok.text,
		Location: Location{
			Start: tok.getLocation().Start,
			End:   line_break.getLocation().Start,
		},
		Trailing: trailing,
	}
}

// followsCode reports whether the current token shares its line with the
// token before it. The lexer emits a new_line token for every line break, so
// the current token starts its line exactly when the previous token is a
// new_line or there is none.
func (p *parser) followsCode() bool {
	return p.index > 0 && p.tokens[p.index-1].kind != new_line
}

// parseInlineComment parses a comment token and returns a cleaned Comment object.
// Returns nil if the current token is not a comment.
func (p *parser) parseInlineComment() *Comment {
	if !p.check(comment) {
		return nil
	}

	trailing := p.followsCode()
	commentToken := p.advance()
	// Strip "//" and leading whitespace
	commentText := commentToken.text[2:] // Remove "//"
	for len(commentText) > 0 && (commentText[0] == ' ' || commentText[0] == '\t') {
		commentText = commentText[1:]
	}
	// Strip trailing whitespace
	for len(commentText) > 0 && (commentText[len(commentText)-1] == ' ' || commentText[len(commentText)-1] == '\t') {
		commentText = commentText[:len(commentText)-1]
	}

	return &Comment{
		Location: commentToken.getLocation(),
		Value:    commentText,
		Trailing: trailing,
	}
}

func (p *parser) parse() (*Program, error) {
	program := &Program{
		Imports:    []Import{},
		Statements: []Statement{},
	}

	// Parse imports first
	importing := true
	for importing {
		p.skipNewlines()
		if p.check(hash) {
			// Attributes before a `use` belong to the import. Before anything
			// else they belong to the first declaration, so rewind and leave
			// the import phase.
			index, errorCount := p.index, len(p.errors)
			attributes := p.parseDeclarationAttributes()
			if p.check(use) {
				if imp := p.parseImport(); imp != nil {
					imp.Attributes = attributes
					program.Imports = append(program.Imports, *imp)
				}
				continue
			}
			p.index, p.errors = index, p.errors[:errorCount]
			break
		}
		if imp := p.parseImport(); imp != nil {
			program.Imports = append(program.Imports, *imp)
		} else {
			if c := p.parseComment(); c != nil {
				program.Statements = append(program.Statements, c)
			}
			// Continue import phase while the current token is an empty line, 'use', a comment, or an attribute
			importing = p.check(new_line) || p.check(use) || p.check(comment) || p.check(hash)
		}
	}

	// Parse statements
	for !p.isAtEnd() {
		if p.match(new_line) {
			continue
		}
		mark := len(p.detachedComments)
		var attributes []Attribute
		if p.check(hash) {
			attributes = p.parseDeclarationAttributes()
			if p.isAtEnd() {
				p.addError(p.peek(), "Expected declaration after attribute")
				break
			}
		}
		stmt, err := p.parseStatementEndingAt(true)
		if err != nil {
			return nil, err
		}
		if len(attributes) > 0 && !setDeclarationAttributes(stmt, attributes) {
			p.errors = append(p.errors, ParseError{Location: attributes[0].Location, Message: "Attributes must be followed by a declaration"})
		}
		program.Statements = p.placeDetachedComments(program.Statements, mark, stmt)
		if stmt != nil {
			program.Statements = append(program.Statements, stmt)
		}
	}
	// Keep any comment no statement list placed, such as one read before a
	// parse error ended a statement early.
	program.Statements = p.placeDetachedComments(program.Statements, 0, nil)

	return program, nil
}

// parseDeclarationAttributes reads the attributes written before a top-level
// declaration or `use`, each on its own line.
func (p *parser) parseDeclarationAttributes() []Attribute {
	var attributes []Attribute
	for p.check(hash) {
		attribute, ok := p.parseAttribute()
		if ok {
			attributes = append(attributes, attribute)
		}
		if !p.check(new_line) && !p.isAtEnd() {
			if ok {
				p.addError(p.peek(), "Expected new line after attribute")
			}
			p.synchronize()
		}
		p.skipNewlines()
		if p.check(comment) {
			p.addError(p.peek(), "Comments must come before attributes")
			for p.check(comment) || p.check(new_line) {
				p.advance()
			}
		}
	}
	return attributes
}

func (p *parser) parseImport() *Import {
	// Skip any leading newlines
	p.skipNewlines()

	// If not 'use', return nil (end of import section)
	if !p.check(use) {
		return nil
	}

	// We have 'use' - consume it
	useToken := p.advance()
	start := useToken.getLocation().Start

	// Check for missing path
	if !p.check(path) {
		p.addError(p.peek(), "Expected module path after 'use'")
		p.synchronize()
		return nil
	}

	pathToken := p.advance()
	pathLocation := pathToken.getLocation()
	importKind := ImportKindModule
	importPath := pathToken.text
	if strings.HasPrefix(importPath, "go:") {
		importKind = ImportKindGo
		importPath = strings.TrimPrefix(importPath, "go:")
		pathLocation.Start.Col += len("go:")
		if importPath == "" {
			p.addError(&pathToken, "Expected Go package path after 'go:'")
			p.synchronize()
			return nil
		}
	} else if strings.HasPrefix(importPath, "c:") {
		importKind = ImportKindC
		importPath = strings.TrimPrefix(importPath, "c:")
		pathLocation.Start.Col += len("c:")
		if importPath == "" {
			p.addError(&pathToken, "Expected a C library or directory after 'c:'")
			p.synchronize()
			return nil
		}
	}

	// Parse optional alias
	var name string
	if p.match(as) {
		if !p.check(identifier) {
			p.addError(p.peek(), "Expected alias name after 'as'")
			return nil
		} else {
			alias := p.advance()
			name = alias.text
		}
	} else {
		// Default alias is last part of path
		parts := strings.Split(importPath, "/")
		if len(parts) == 1 {
			name = parts[0]
		} else {
			name = parts[len(parts)-1]
		}
		name = strings.ReplaceAll(name, "-", "_")
	}

	endCol := p.previous().column
	if p.match(new_line) {
		endCol = p.previous().column - 1
	}
	end := Point{Row: pathToken.line, Col: endCol}

	return &Import{
		Path:         importPath,
		Name:         name,
		Kind:         importKind,
		PathLocation: pathLocation,
		Location: Location{
			Start: start,
			End:   end,
		},
	}
}

// breakStatement builds a Break after the `break` keyword has been consumed.
// A break is terminated by a newline (consumed), or by a token that ends the
// surrounding construct without belonging to the break itself: a closing
// brace (single-line blocks), a comma (inline match arms), or a trailing
// comment.
func (p *parser) breakStatement() *Break {
	tok := p.previous()
	if p.check(new_line) {
		newLine := p.advance()
		return &Break{
			Location: Location{
				Start: tok.getLocation().Start,
				End:   Point{Row: tok.line, Col: newLine.column - 1},
			},
		}
	}
	if !p.check(right_brace) && !p.check(comma) && !p.check(comment) && !p.check(eof) {
		p.addError(p.peek(), "Expected new line")
		// Recovery: create the Break without consuming, using the keyword span
	}
	return &Break{
		Location: Location{
			Start: tok.getLocation().Start,
			End:   Point{Row: tok.line, Col: tok.column + len("break")},
		},
	}
}

func (p *parser) parseStatement() (Statement, error) {
	return p.parseStatementEndingAt(false)
}

// parseStatementEndingAt parses a statement that may also end at one of the
// given tokens, as the C-style for-loop update ends at `;` or `{`.
func (p *parser) parseStatementEndingAt(topLevel bool, terminators ...kind) (Statement, error) {
	// A statement starts a fresh struct-operand context so a struct-allowing
	// value position doesn't leak into statements nested in it (e.g. an
	// anonymous-function body containing `if mut x { ... }`). (#285)
	prevAllowed := p.structOperandAllowed
	p.structOperandAllowed = false
	defer func() { p.structOperandAllowed = prevAllowed }()

	if c := p.parseComment(); c != nil {
		return c, nil
	}
	if p.match(new_line) {
		return nil, nil
	}
	if p.match(hash) {
		p.addError(p.previous(), "Attributes are only supported on struct fields and top-level declarations")
		p.synchronize()
		return nil, nil
	}
	if p.match(break_) {
		return p.breakStatement(), nil
	}
	if p.match(defer_) {
		return p.deferStatement()
	}
	var visibility *token
	if p.check(private) {
		switch p.peek2().kind {
		case let, mut:
			modifier := p.advance()
			modifier.text = string(private)
			visibility = &modifier
			if !topLevel {
				p.addError(visibility, "'private' is only allowed on top-level variable declarations")
			}
		case impl:
			modifier := p.advance()
			modifier.text = string(private)
			p.addError(&modifier, "'private' is not supported on this statement")
			p.skipRestOfStatement(terminators)
			return nil, nil
		}
	}
	if p.match(let, mut) {
		// A comma after the first name makes this `let a, b = value`.
		if p.check(left_paren) || p.peek2().kind == comma {
			if visibility != nil && topLevel {
				p.addError(visibility, "Tuple destructuring cannot be declared 'private'")
			}
			stmt, err := p.parseTupleDestructure(p.previous(), terminators)
			return p.endStatement(stmt, err, terminators)
		}
		stmt, err := p.parseVariableDef(visibility, terminators)
		return p.endStatement(stmt, err, terminators)
	}
	if p.match(if_) {
		return p.ifStatement()
	}
	if p.match(while_) {
		return p.whileLoop()
	}
	if p.match(for_) {
		return p.forLoop()
	}

	if p.check(identifier, fn) && p.peek().text == "test" {
		p.advance() // consume contextual 'test'
		return p.functionDef(false, true)
	}

	if p.check(private, type_) {
		p.match(private)
		p.match(type_)
		return p.typeUnion(true)
	}
	if p.match(type_) {
		return p.typeUnion(false)
	}

	if p.check(private, enum) {
		p.match(private)
		p.match(enum)
		return p.enumDef(true), nil
	}
	if p.match(enum) {
		return p.enumDef(false), nil
	}

	if p.check(private, struct_) {
		p.match(private)
		p.match(struct_)
		return p.structDef(true), nil
	}
	if p.match(struct_) {
		return p.structDef(false), nil
	}

	if p.check(private, trait) {
		p.match(private)
		p.match(trait)
		return p.traitDef(true), nil
	}
	if p.match(trait) {
		return p.traitDef(false), nil
	}
	if p.match(impl) {
		// if implementing a static reference, it's a trait
		if p.check(identifier, colon_colon) {
			return p.traitImpl()
		}
		// if there's a "for" keyword directly after impl (missing trait name)
		if p.check(for_) {
			return p.traitImpl()
		}
		// if implementing a local reference, could be a regular impl or trait impl
		if p.check(identifier) {
			// Look ahead to see if there's a "for" keyword after the identifier
			if p.peek2().kind == for_ {
				return p.traitImpl()
			}
			// If there's an identifier after the first identifier, treat as malformed trait impl
			// e.g., "impl Display Person" -> should be "impl Display for Person"
			if p.peek2().kind == identifier {
				return p.traitImpl()
			}
		}
		return p.implBlock(), nil
	}
	stmt, err := p.assignment()
	return p.endStatement(stmt, err, terminators)
}

// endStatement requires the statement just parsed to end at a new line
// (consumed), a closing brace, a trailing comment, the end of the file, or
// one of the context's extra terminators (not consumed).
// Without this, leftover tokens on the same line silently became the next
// statement: `let a = 5 & 4` parsed as `let a = 5` and a stray `&4`.
// The rest of the offending line is skipped so it reports once.
func (p *parser) endStatement(stmt Statement, err error, terminators []kind) (Statement, error) {
	if err != nil || stmt == nil {
		return stmt, err
	}
	if p.match(new_line) || slices.Contains(terminators, p.peek().kind) {
		return stmt, nil
	}
	switch p.peek().kind {
	case right_brace, comment, eof:
		return stmt, nil
	}
	p.reportStrayToken(p.index, "Expected new line after statement", true)
	p.skipRestOfStatement(terminators)
	return stmt, nil
}

// reportStrayToken reports the token at index i, which cannot continue what
// precedes it, with the given message. After an expression, `&&`, `||` and
// `&mut` get specific messages: the binary operators leave them unconsumed,
// and they would otherwise read as the start of a separate item.
func (p *parser) reportStrayToken(i int, message string, afterExpression bool) {
	stray := p.tokens[i]
	location := stray.getLocation()
	// Symbol tokens carry no text, so their location ends before it starts.
	if location.End.Row == location.Start.Row && location.End.Col < location.Start.Col {
		location.End = location.Start
	}
	if afterExpression {
		next := &p.tokens[i+1]
		switch {
		case stray.kind == ampersand && p.adjacentTokens(i, ampersand):
			location.End = Point{Row: next.line, Col: next.column}
			message = "Unexpected '&&' after expression; use 'and' for logical and"
		case stray.kind == pipe && p.adjacentTokens(i, pipe):
			location.End = Point{Row: next.line, Col: next.column}
			message = "Unexpected '||' after expression; use 'or' for logical or"
		case stray.kind == ampersand && next.kind == mut:
			location.End = Point{Row: next.line, Col: next.column + len(mut) - 1}
			message = "Unexpected '&mut' after expression"
		}
	}
	p.errors = append(p.errors, ParseError{Location: location, Message: message})
}

// expectSeparator consumes the comma after an item of a delimited list. The
// comma may only be omitted after the last item, i.e. when a closing
// delimiter follows, possibly after new lines and comments. With lineBreaks,
// a new line (or trailing comment) also separates items, as for enum
// variants and match arms. A missing separator is reported at the next item,
// and parsing continues as if the comma were present. Without this, a
// missing comma was silently accepted: `[5 4]` parsed as `[5, 4]`.
func (p *parser) expectSeparator(lineBreaks, afterExpression bool, message string) {
	// A comma consumed as a malformed item (`[1,,2]`) was already reported.
	if p.match(comma) || p.previous().kind == comma {
		return
	}
	i := p.index
	if lineBreaks {
		if k := p.tokens[i].kind; k == new_line || k == comment {
			return
		}
	} else {
		for p.tokens[i].kind == new_line || p.tokens[i].kind == comment {
			i++
		}
	}
	switch p.tokens[i].kind {
	case right_paren, right_bracket, right_brace, eof:
		// The list's own loop reports a mismatched closer.
		return
	}
	p.reportStrayToken(i, message, afterExpression)
}

// skipRestOfStatement skips to the next new line (consumed), or to a closing
// brace of an enclosing block or one of the context's terminators (neither
// consumed). Braces opened by the skipped tokens are skipped through their
// matching close, across lines.
func (p *parser) skipRestOfStatement(terminators []kind) {
	depth := 0
	for !p.isAtEnd() {
		if depth == 0 && slices.Contains(terminators, p.peek().kind) {
			return
		}
		switch p.peek().kind {
		case new_line:
			p.advance()
			if depth == 0 {
				return
			}
			continue
		case left_brace:
			depth++
		case right_brace:
			if depth == 0 {
				return
			}
			depth--
		}
		p.advance()
	}
}

func (p *parser) deferStatement() (Statement, error) {
	start := p.previous()
	if p.check(left_brace) {
		body, err := p.block()
		if err != nil {
			return nil, err
		}
		end := p.previous().getLocation().End
		p.match(new_line)
		return &Defer{Body: body, Location: Location{Start: start.getLocation().Start, End: end}}, nil
	}
	expr, err := p.parseExpression()
	if err != nil {
		return nil, err
	}
	p.match(new_line)
	return &Defer{Expr: expr, Location: Location{Start: start.getLocation().Start, End: expr.GetLocation().End}}, nil
}

const tupleDestructureAnnotationError = "Tuple destructuring cannot have a type annotation"

// parseVariableDef parses `name[: Type] = value` after `let` or `mut`.
// terminators are the tokens that end the statement in the current context.
func (p *parser) parseVariableDef(visibility *token, terminators []kind) (Statement, error) {
	start := p.previous()
	kind := start.kind
	name := p.consumeVariableName(fmt.Sprintf("Expected identifier after '%s'", string(kind)))
	var declaredType DeclaredType = nil
	if p.match(colon) {
		declaredType = p.parseType()
		if declaredType == nil {
			p.recoverFromBadType()
		}
	}
	if declaredType != nil && p.check(comma) {
		// `let a: Int, b = pair` annotates the first name of a destructuring.
		p.addError(p.peek(), tupleDestructureAnnotationError)
		p.skipRestOfStatement(terminators)
		return nil, nil
	}
	if !p.check(equal) {
		p.addError(p.peek(), "Expected '=' after variable name")
		// Recovery: Skip to next statement boundary - missing '=' makes declaration invalid
		return nil, nil
	}

	p.advance() // consume the '='
	value, err := p.parseExpression()
	if err != nil {
		return nil, err
	}
	if visibility != nil {
		start = visibility
	}
	return &VariableDeclaration{
		Mutable:      kind == mut,
		Private:      visibility != nil,
		Name:         name.text,
		NameLocation: name.getLocation(),
		Value:        value,
		Type:         declaredType,
		Location: Location{
			Start: Point{Row: start.line, Col: start.column},
			End:   value.GetLocation().End,
		},
	}, nil
}

// punctuationLocation is the one-column span of a single-character token,
// which carries no text for getLocation to measure.
func punctuationLocation(t *token) Location {
	at := Point{Row: t.line, Col: t.column}
	return Location{Start: at, End: at}
}

// parseTupleDestructure parses `let a, b = value` after the `let` or `mut`
// keyword. Each position takes a plain name or `_`; nested patterns and type
// annotations are not part of the syntax. Parentheses around the names and a
// comma after the last name are accepted and recorded as redundant. A
// malformed header is reported once and the rest of the statement is skipped.
func (p *parser) parseTupleDestructure(start *token, terminators []kind) (Statement, error) {
	fail := func(at *token, message string) (Statement, error) {
		p.addError(at, message)
		p.skipRestOfStatement(terminators)
		return nil, nil
	}
	stmt := &TupleDestructure{Mutable: start.kind == mut}
	var open *token
	if p.match(left_paren) {
		open = p.previous()
	}
	endsNames := func() bool {
		if open != nil {
			return p.check(right_paren)
		}
		return p.check(equal)
	}
	for {
		current := p.peek()
		if current.kind != identifier && !p.isAllowedIdentifierKeyword(current.kind) {
			return fail(current, "Expected a name in tuple destructuring")
		}
		name := p.consumeVariableName("Expected a name in tuple destructuring")
		stmt.Names = append(stmt.Names, TupleBinding{Name: name.text, Location: name.getLocation()})
		if p.check(colon) {
			return fail(p.peek(), tupleDestructureAnnotationError)
		}
		if !p.match(comma) {
			break
		}
		if endsNames() {
			stmt.TrailingComma = true
			stmt.TrailingCommaLocation = punctuationLocation(p.previous())
			break
		}
	}
	if open != nil {
		if !p.match(right_paren) {
			return fail(p.peek(), "Expected ')' after tuple destructuring names")
		}
		stmt.Parenthesized = true
		stmt.ParensLocation = Location{Start: punctuationLocation(open).Start, End: punctuationLocation(p.previous()).End}
	}
	if len(stmt.Names) < 2 {
		return fail(p.previous(), "Tuple destructuring needs at least two names")
	}
	if p.check(colon) {
		return fail(p.peek(), tupleDestructureAnnotationError)
	}
	if !p.match(equal) {
		return fail(p.peek(), "Expected '=' after tuple destructuring names")
	}
	value, err := p.parseExpression()
	if err != nil {
		return nil, err
	}
	if p.check(comma) && !slices.Contains(terminators, comma) {
		// Go's `a, b := 1, 2` has no Ard counterpart: the right side is one
		// tuple value.
		return fail(p.peek(), fmt.Sprintf("Tuple destructuring takes one tuple value: wrap the values in parentheses, as in `%s a, b = (1, 2)`", string(start.kind)))
	}
	stmt.Value = value
	stmt.Location = Location{
		Start: Point{Row: start.line, Col: start.column},
		End:   value.GetLocation().End,
	}
	return stmt, nil
}

func (p *parser) ifStatement() (Statement, error) {
	ifToken := p.previous()
	condition, err := p.or()
	if err != nil {
		return nil, err
	}

	statements, err := p.block()
	if err != nil {
		return nil, err
	}
	blockEnd := p.previous()
	p.match(new_line)

	stmt := &IfStatement{
		Condition: condition,
		Body:      statements,
		Location: Location{
			Start: Point{Row: ifToken.line, Col: ifToken.column},
			End:   Point{Row: blockEnd.line, Col: blockEnd.column},
		},
	}

	if p.match(else_) {
		elseToken := p.previous()
		if p.match(if_) {
			elseIf, err := p.ifStatement()
			if err != nil {
				return nil, err
			}
			stmt.Else = elseIf
			stmt.Location.End = elseIf.GetLocation().End
		} else {
			elseBlock, err := p.block()
			if err != nil {
				return nil, err
			}
			elseEnd := p.previous()
			stmt.Else = &IfStatement{
				Body: elseBlock,
				Location: Location{
					Start: Point{Row: elseToken.line, Col: elseToken.column},
					End:   Point{Row: elseEnd.line, Col: elseEnd.column},
				},
			}
			stmt.Location.End = Point{Row: elseEnd.line, Col: elseEnd.column}
		}
	}

	return stmt, nil
}

func (p *parser) whileLoop() (Statement, error) {
	whileToken := p.previous()
	var condition Expression

	// skip condition for infinite loop - `while { foo() }`
	if !p.match(left_brace) {
		or, err := p.or()
		if err != nil {
			return nil, err
		}
		condition = or
		if !p.check(left_brace) {
			p.addError(p.peek(), "Expected '{' after while condition")
			// Recovery: Skip malformed while loop
			return nil, nil
		}
		p.advance() // consume the '{'
	}

	statements := []Statement{}
	for !p.check(right_brace) && !p.isAtEnd() {
		mark := len(p.detachedComments)
		stmt, err := p.parseStatement()
		if err != nil {
			return nil, err
		}
		statements = p.placeDetachedComments(statements, mark, stmt)
		if stmt != nil {
			statements = append(statements, stmt)
		}
	}
	if !p.check(right_brace) {
		p.addError(p.peek(), "Unclosed while loop")
		// Recovery: Create while loop with statements parsed so far
		return &WhileLoop{
			Condition: condition,
			Body:      statements,
			Location: Location{
				Start: Point{Row: whileToken.line, Col: whileToken.column},
			},
		}, nil
	}
	p.advance() // consume the '}'
	endToken := p.previous()
	p.match(new_line)

	return &WhileLoop{
		Condition: condition,
		Body:      statements,
		Location: Location{
			Start: Point{Row: whileToken.line, Col: whileToken.column},
			End:   Point{Row: endToken.line, Col: endToken.column},
		},
	}, nil
}

func (p *parser) forLoop() (Statement, error) {
	forToken := p.previous()
	// Try to parse a for-in loop by looking ahead
	// `own` before the cursor's name marks a loop that takes what it walks.
	// A cursor may still be called `own`: the word is a marker only when
	// the name it marks follows.
	var own *token
	if next := p.peek2(); next != nil && next.kind != in && next.kind != comma {
		own = p.matchContextualMarker("own")
	}
	current := p.peek()
	if current.kind == identifier || p.isAllowedIdentifierKeyword(current.kind) {
		// Look ahead to see if this is a for-in loop (variable followed by ',' or 'in')
		savedIndex := p.index
		_ = p.advance() // consume the potential variable name

		// Check for for-in pattern: variable [, variable] in ...
		isForIn := p.check(in) || p.check(comma)

		// Restore position
		p.index = savedIndex

		if isForIn {
			id := p.consumeVariableName("Expected variable name")
			cursor := Identifier{
				Name:     id.text,
				Location: id.getLocation(),
			}
			cursor2 := Identifier{}
			if p.match(comma) {
				id := p.consumeVariableName("Expected a name after ','")
				cursor2.Name = id.text
				cursor2.Location = id.getLocation()
			}
			if !p.check(in) {
				p.addError(p.peek(), "Expected 'in' after cursor name")
				// Recovery: Skip malformed for-in loop
				return nil, nil
			}
			p.advance() // consume 'in'
			seq, err := p.forInIterable()
			if err != nil {
				return nil, err
			}
			body, err := p.block()
			if err != nil {
				return nil, err
			}
			endToken := p.previous()
			if seq, ok := seq.(*RangeExpression); ok {
				if own != nil {
					p.addError(own, "A range has no items to take: write the loop without 'own'")
				}
				return &RangeLoop{
					Cursor:  cursor,
					Cursor2: cursor2,
					Start:   seq.Start,
					End:     seq.End,
					Body:    body,
					Location: Location{
						Start: Point{Row: forToken.line, Col: forToken.column},
						End:   Point{Row: endToken.line, Col: endToken.column},
					},
				}, nil
			}

			return &ForInLoop{
				Own:      own != nil,
				Cursor:   cursor,
				Cursor2:  cursor2,
				Iterable: seq,
				Body:     body,
				Location: Location{
					Start: Point{Row: forToken.line, Col: forToken.column},
					End:   Point{Row: endToken.line, Col: endToken.column},
				},
			}, nil
		}
	}

	// Parse C-style for loop: for [let|mut] variable = ...; condition; update
	p.match(let, mut)
	initial, err := p.parseVariableDef(nil, []kind{semicolon})
	if err != nil {
		return nil, err
	}
	if !p.check(semicolon) {
		p.addError(p.peek(), "Expected ';' after loop cursor")
		// Recovery: Skip malformed C-style for loop
		return nil, nil
	}
	p.advance() // consume first ';'

	condition, err := p.or()
	if err != nil {
		return nil, err
	}

	if !p.check(semicolon) {
		p.addError(p.peek(), "Expected ';' after loop condition")
		// Recovery: Skip malformed C-style for loop
		return nil, nil
	}
	p.advance() // consume second ';'
	incrementer, err := p.parseStatementEndingAt(false, semicolon, left_brace)
	if err != nil {
		return nil, err
	}
	p.match(semicolon)
	if p.check(comment) {
		// The header runs up to the body's `{`, so a comment can't end it.
		p.addError(p.peek(), "Comments are not allowed after a for-loop update")
		p.advance()
		p.match(new_line)
	}
	body, err := p.block()
	if err != nil {
		return nil, err
	}
	endToken := p.previous()
	return &ForLoop{
		Init:        initial.(*VariableDeclaration),
		Condition:   condition,
		Incrementer: incrementer,
		Body:        body,
		Location: Location{
			Start: Point{Row: forToken.line, Col: forToken.column},
			End:   Point{Row: endToken.line, Col: endToken.column},
		},
	}, nil
}

func (p *parser) typeUnion(private bool) (Statement, error) {
	typeToken := p.previous()
	decl := &TypeDeclaration{
		Private: private,
		Type:    []DeclaredType{},
		Location: Location{
			Start: Point{Row: typeToken.line, Col: typeToken.column},
		},
	}

	if !p.check(identifier) {
		p.addError(p.peek(), "Expected name after 'type'")
		p.synchronize()
		return nil, nil
	}
	nameToken := p.advance()
	decl.Name = Identifier{Name: nameToken.text, Location: nameToken.getLocation()}

	if !p.check(equal) {
		p.addError(p.peek(), "Expected '=' after type name")
		p.synchronize()
		return nil, nil
	}
	p.advance()

	if p.check(new_line) {
		if !p.matchTypeUnionSeparator() {
			return nil, p.makeError(p.peek(), "Expected type definition after '='")
		}
	}

	hasMore := true
	for hasMore {
		after := "'='"
		if len(decl.Type) > 0 {
			after = "'|'"
		}
		declType := p.parseTypeAfter(after)
		if declType == nil {
			p.recoverFromBadType()
			// recoverFromBadType stops at the type boundary; skip any trailing
			// junk on the line so the next statement parses cleanly.
			p.synchronize()
			return nil, nil
		}
		decl.Type = append(decl.Type, declType)
		hasMore = p.matchTypeUnionSeparator()
	}

	if len(decl.Type) > 0 {
		decl.Location.End = decl.Type[len(decl.Type)-1].GetLocation().End
	} else {
		decl.Location.End = decl.Name.Location.End
	}

	return decl, nil
}

func (p *parser) matchTypeUnionSeparator() bool {
	if p.match(pipe) {
		p.skipNewlines()
		return true
	}

	if !p.check(new_line) {
		return false
	}

	index := p.index
	for index < len(p.tokens) && p.tokens[index].kind == new_line {
		index++
	}
	if index >= len(p.tokens) || p.tokens[index].kind != pipe {
		return false
	}

	p.skipNewlines()
	p.advance() // consume '|'
	p.skipNewlines()
	return true
}

func (p *parser) enumDef(private bool) Statement {
	enumToken := p.previous()
	if !p.check(identifier) {
		p.addError(p.peek(), "Expected name after 'enum'")
		p.synchronize()
		return nil
	}
	nameToken := p.advance()
	enum := &EnumDefinition{
		Name:         nameToken.text,
		NameLocation: nameToken.getLocation(),
		Private:      private,
		Location: Location{
			Start: Point{Row: enumToken.line, Col: enumToken.column},
		},
	}

	if !p.check(left_brace) {
		p.addError(p.peek(), "Expected '{'")
		p.synchronize()
		return nil
	}
	p.advance()

	p.match(new_line)
	for !p.match(right_brace) {
		// Stop at end of input so a missing '}' cannot loop or pass silently
		// (issue #349).
		if p.isAtEnd() {
			p.addError(p.peek(), "Expected '}' to close enum")
			break
		}
		// Parse and collect comments
		if c := p.parseInlineComment(); c != nil {
			enum.Comments = append(enum.Comments, *c)
			p.match(new_line) // consume newline after comment
			continue
		}

		// Skip standalone newlines
		if p.match(new_line) {
			continue
		}

		if !p.check(identifier) {
			// Skip empty variant (graceful recovery)
			if p.match(comma) {
				p.match(new_line)
				continue
			}
			// If not a comma, we might be at end or have other issues
			break
		}
		variantToken := p.advance()
		variant := EnumVariant{Name: variantToken.text, Location: variantToken.getLocation()}

		// Check for explicit value assignment
		if p.match(equal) {
			variant.Value, _ = p.parseExpression()
			if variant.Value == nil {
				p.addError(p.peek(), "Expected expression after '='")
				p.synchronize()
				return nil
			}
			variant.Location.End = variant.Value.GetLocation().End
		}

		enum.Variants = append(enum.Variants, variant)
		p.expectSeparator(true, false, "Expected ',' or new line between enum variants")
		p.match(new_line)
	}

	enum.Location.End = Point{Row: p.previous().line, Col: p.previous().column}

	return enum
}

func (p *parser) recoverMalformedAttributeName() {
	p.synchronize()
	if !p.match(new_line) {
		return
	}
	// A namespaced attribute split after ':' may leave its intended call after
	// blank or comment lines. Skip that continuation without consuming a valid
	// field, whose identifier would instead be followed by ':'.
	for {
		p.skipNewlines()
		if !p.match(comment) {
			break
		}
		p.match(new_line)
	}
	if (p.peek().kind == identifier || p.isKeyword(p.peek().kind)) && p.peek2().kind == left_paren {
		p.synchronize()
	}
}

func (p *parser) parseAttribute() (Attribute, bool) {
	start := p.peek()
	if !p.match(hash) {
		return Attribute{}, false
	}
	attribute := Attribute{Location: start.getLocation()}
	if !p.check(identifier) {
		p.addError(p.peek(), "Expected attribute name after '#'")
		return attribute, false
	}
	name := p.advance()
	parsedName := Identifier{Name: name.text, Location: name.getLocation()}
	if p.match(colon) {
		namespace := parsedName
		attribute.Namespace = &namespace
		if !p.check(identifier) && !p.isKeyword(p.peek().kind) {
			p.addError(p.peek(), "Expected attribute name after ':'")
			p.recoverMalformedAttributeName()
			return attribute, false
		}
		name = p.advance()
		if name.text == "" {
			name.text = string(name.kind)
		}
		parsedName = Identifier{Name: name.text, Location: name.getLocation()}
	}
	attribute.Name = parsedName
	attribute.Location.End = name.getLocation().End
	if p.check(colon) || p.check(colon_colon) {
		p.addError(p.peek(), "Attribute names support at most one namespace")
		p.recoverMalformedAttributeName()
		return attribute, false
	}
	if !p.match(left_paren) {
		return attribute, true
	}

	p.skipNewlines()
	if p.match(right_paren) {
		attribute.Location.End = p.previous().getLocation().End
		return attribute, true
	}
	named := p.check(identifier, colon)
	for !p.check(right_paren) && !p.check(right_brace) && !p.isAtEnd() {
		argumentStart := p.peek()
		argument := AttributeArgument{Location: argumentStart.getLocation()}
		parseValue := true
		if named {
			if !p.check(identifier, colon) {
				p.addError(p.peek(), "Attribute arguments cannot mix named and positional forms")
				p.synchronizeToTokens(comma, right_paren)
				parseValue = false
			} else {
				argumentName := p.advance()
				argument.Name = argumentName.text
				argument.NameLocation = argumentName.getLocation()
				p.advance() // colon
			}
		} else if p.check(identifier, colon) {
			p.addError(p.peek(), "Attribute arguments cannot mix positional and named forms")
			p.synchronizeToTokens(comma, right_paren)
			parseValue = false
		}

		if parseValue {
			value, ok := p.parseAttributeValue()
			if ok {
				argument.Value = value
				argument.Location.End = value.GetLocation().End
				attribute.Arguments = append(attribute.Arguments, argument)
			}
		}
		p.skipNewlines()
		if p.match(comma) {
			p.skipNewlines()
			continue
		}
		if !p.check(right_paren) {
			p.addError(p.peek(), "Expected ',' or ')' after attribute argument")
			p.synchronizeToTokens(right_paren)
		}
	}
	if !p.match(right_paren) {
		p.addError(p.peek(), "Expected ')' after attribute arguments")
		return attribute, true
	}
	attribute.Location.End = p.previous().getLocation().End
	return attribute, true
}

func (p *parser) parseAttributeValue() (AttributeValue, bool) {
	start := p.peek()
	if start == nil {
		return AttributeValue{}, false
	}
	if p.match(string_) {
		expression, err := p.string()
		if err != nil {
			p.addError(start, err.Error())
			return AttributeValue{}, false
		}
		literal, ok := expression.(*StrLiteral)
		if !ok {
			p.addError(start, "Attribute strings cannot contain interpolation")
			return AttributeValue{}, false
		}
		return AttributeValue{Location: literal.Location, Kind: AttributeString, Text: literal.Value}, true
	}
	if p.match(minus) {
		minusToken := p.previous()
		if !p.match(number) || strings.Contains(p.previous().text, ".") {
			p.addError(start, "Attribute numbers must be integers")
			return AttributeValue{}, false
		}
		numberToken := p.previous()
		return AttributeValue{
			Location: Location{Start: minusToken.getLocation().Start, End: numberToken.getLocation().End},
			Kind:     AttributeInteger,
			Text:     "-" + numberToken.text,
		}, true
	}
	if p.match(number) {
		numberToken := p.previous()
		if strings.Contains(numberToken.text, ".") {
			p.addError(numberToken, "Attribute numbers must be integers")
			return AttributeValue{}, false
		}
		return AttributeValue{Location: numberToken.getLocation(), Kind: AttributeInteger, Text: numberToken.text}, true
	}
	if p.match(true_, false_) {
		valueToken := p.previous()
		return AttributeValue{Location: valueToken.getLocation(), Kind: AttributeBool, Bool: valueToken.kind == true_}, true
	}
	if p.match(identifier) {
		valueToken := p.previous()
		return AttributeValue{Location: valueToken.getLocation(), Kind: AttributeSymbol, Text: valueToken.text}, true
	}
	if p.match(left_bracket) {
		opening := p.previous()
		value := AttributeValue{Location: opening.getLocation(), Kind: AttributeList, Items: []AttributeValue{}}
		p.skipNewlines()
		for !p.check(right_bracket) && !p.check(right_paren) && !p.check(right_brace) && !p.isAtEnd() {
			item, ok := p.parseAttributeValue()
			if ok {
				value.Items = append(value.Items, item)
			}
			p.skipNewlines()
			if p.match(comma) {
				p.skipNewlines()
				continue
			}
			if !p.check(right_bracket) {
				p.addError(p.peek(), "Expected ',' or ']' after attribute list item")
				p.synchronizeToTokens(right_bracket, right_paren, right_brace)
			}
		}
		if !p.match(right_bracket) {
			p.addError(p.peek(), "Expected ']' after attribute list")
			return value, false
		}
		value.Location.End = p.previous().getLocation().End
		return value, true
	}
	p.addError(start, "Expected static attribute value")
	return AttributeValue{}, false
}

func (p *parser) structDef(private bool) Statement {
	structToken := p.previous()
	if !p.check(identifier) {
		p.addError(p.peek(), "Expected name after 'struct'")
		p.synchronize()
		return nil
	}
	nameToken := p.advance()
	typeParams := p.parseGenericTypeParameters()
	structDef := &StructDefinition{
		Private:    private,
		Name:       Identifier{Name: nameToken.text, Location: nameToken.getLocation()},
		TypeParams: typeParams,
		Fields:     []StructField{},
		Location: Location{
			Start: Point{Row: structToken.line, Col: structToken.column},
		},
	}

	if !p.check(left_brace) {
		p.addError(p.peek(), "Expected '{'")
		p.synchronize()
		return nil
	}
	p.advance()

	p.match(new_line)
	for !p.check(right_brace) {
		// Parse and collect comments
		if c := p.parseInlineComment(); c != nil {
			structDef.Comments = append(structDef.Comments, *c)
			p.match(new_line) // consume newline after comment
			continue
		}

		// Skip standalone newlines
		if p.match(new_line) {
			continue
		}

		var attributes []Attribute
		for p.check(hash) {
			attribute, ok := p.parseAttribute()
			if ok {
				attributes = append(attributes, attribute)
			}
			p.skipNewlines()
			for p.check(comment) {
				if c := p.parseInlineComment(); c != nil {
					structDef.Comments = append(structDef.Comments, *c)
				}
				p.match(new_line)
				p.skipNewlines()
			}
		}
		if len(attributes) > 0 && p.check(right_brace) {
			p.addError(p.peek(), "Expected field after attribute")
			break
		}

		// Check for field name (identifier or allowed keywords)
		current := p.peek()
		if !(current.kind == identifier || p.isAllowedIdentifierKeyword(current.kind)) {
			// If we can't parse a field, skip to end of line and continue
			p.addError(p.peek(), "Expected field name")
			p.synchronize()
			break
		}

		fieldName := p.advance()
		// For keywords, we need to set the text to be the keyword string
		if fieldName.text == "" {
			fieldName.text = string(fieldName.kind)
		}

		if !p.check(colon) {
			p.addError(p.peek(), "Expected ':' after field name")
			// Skip this malformed field and continue with next
			p.synchronize()
			break
		}
		p.advance()
		fieldType := p.parseType()
		if fieldType == nil {
			// Skip the malformed field; recovery keeps the remaining fields
			// parseable without cascading errors (issue #258 bug class).
			p.recoverFromBadType()
			p.match(comma)
			p.match(new_line)
			continue
		}
		structDef.Fields = append(structDef.Fields, StructField{
			Name: Identifier{
				Name:     fieldName.text,
				Location: fieldName.getLocation(),
			},
			Type:       fieldType,
			Attributes: attributes,
		})

		// Check for inline comment after field type
		if c := p.parseInlineComment(); c != nil {
			structDef.Comments = append(structDef.Comments, *c)
		}

		// After parsing field type, we expect either a comma (more fields) or closing brace (end of struct)
		if p.check(comma) {
			p.advance()
			p.match(new_line)
		} else if p.check(right_brace) {
			// End of struct - will be handled by loop condition
			break
		} else if p.check(new_line) {
			// Allow newline without comma for last field
			p.advance()
		} else {
			p.addError(p.peek(), "Expected ',' or '}' after field type")
			p.synchronize()
			break
		}
	}

	if !p.check(right_brace) {
		p.addError(p.peek(), "Expected '}'")
		structDef.Location.End = Point{Row: p.previous().line, Col: p.previous().column}
		return structDef
	}
	p.advance()
	structDef.Location.End = Point{Row: p.previous().line, Col: p.previous().column}

	return structDef
}

func (p *parser) implBlock() *ImplBlock {
	impl := &ImplBlock{}
	implToken := p.previous()

	if !p.check(identifier) {
		p.addError(p.peek(), "Expected type name after 'impl'")
		p.synchronize()
		return nil
	}
	nameToken := p.advance()
	impl.Target = Identifier{
		Name: nameToken.text,
		Location: Location{
			Start: Point{nameToken.line, nameToken.column},
			End:   Point{nameToken.line, nameToken.column + len(nameToken.text)},
		},
	}
	impl.Receiver = Identifier{
		Name: "self",
		Location: Location{
			Start: Point{nameToken.line, nameToken.column},
			End:   Point{nameToken.line, nameToken.column + len(nameToken.text)},
		},
	}

	if p.match(as) {
		if !p.check(identifier) {
			p.addError(p.peek(), "Expected receiver name after 'as'")
			p.synchronize()
			return nil
		}
		receiverToken := p.advance()
		impl.Receiver = Identifier{
			Name: receiverToken.text,
			Location: Location{
				Start: Point{receiverToken.line, receiverToken.column},
				End:   Point{receiverToken.line, receiverToken.column + len(receiverToken.text)},
			},
		}
	}

	if !p.check(left_brace) {
		p.addError(p.peek(), "Expected '{'")
		p.synchronize()
		return nil
	}
	p.advance()

	// An empty body is `{}` on one line, as the formatter prints it.
	if !p.check(right_brace) {
		p.newLineAfterOpenBrace()
	}

	for !p.match(right_brace) {
		// Parse and collect comments
		if c := p.parseInlineComment(); c != nil {
			impl.Comments = append(impl.Comments, *c)
			p.match(new_line) // consume newline after comment
			continue
		}

		// Skip standalone newlines
		if p.match(new_line) {
			continue
		}

		stmt, err := p.functionDef(true, false)
		if err != nil {
			// For now, keep the old error handling until functionDef is converted
			p.addError(p.peek(), err.Error())
			p.synchronizeToBlockEnd()
			break
		}
		fn, ok := stmt.(*FunctionDeclaration)
		if !ok {
			p.addError(p.peek(), "Expected function declaration in impl block")
			p.synchronizeToBlockEnd()
			break
		}
		impl.Methods = append(impl.Methods, *fn)
	}

	// Set location
	impl.Location = Location{
		Start: Point{implToken.line, implToken.column},
		End:   Point{p.previous().line, p.previous().column},
	}

	return impl
}

func (p *parser) traitDef(private bool) *TraitDefinition {
	traitToken := p.previous()
	traitDef := &TraitDefinition{Private: private}

	if !p.check(identifier) {
		p.addError(p.peek(), "Expected trait name after 'trait'")
		p.synchronize()
		return nil
	}
	nameToken := p.advance()
	traitDef.Name = Identifier{
		Name: nameToken.text,
		Location: Location{
			Start: Point{nameToken.line, nameToken.column},
			End:   Point{nameToken.line, nameToken.column + len(nameToken.text)},
		},
	}

	if !p.check(left_brace) {
		p.addError(p.peek(), "Expected '{'")
		p.synchronize()
		return nil
	}
	p.advance()

	// An empty body is `{}` on one line, as the formatter prints it.
	if !p.check(right_brace) {
		p.newLineAfterOpenBrace()
	}

	for !p.match(right_brace) {
		// Parse and collect comments
		if c := p.parseInlineComment(); c != nil {
			traitDef.Comments = append(traitDef.Comments, *c)
			p.match(new_line) // consume newline after comment
			continue
		}

		// Skip standalone newlines
		if p.match(new_line) {
			continue
		}

		// Parse function declaration without body (signature only)
		if !p.check(fn) {
			p.addError(p.peek(), "Expected function declaration in trait block")
			p.synchronizeToBlockEnd()
			break
		}
		fnToken := p.advance()
		mutates := p.check(mut) && !p.check(mut, left_paren)
		if mutates {
			p.advance()
		}

		if !p.check(identifier) && !p.isKeyword(p.peek().kind) {
			p.addError(p.peek(), "Expected function name")
			p.synchronizeToBlockEnd()
			break
		}
		name := p.advance()
		if name.text == "" {
			name.text = string(name.kind)
		}

		if !p.check(left_paren) {
			p.addError(p.peek(), "Expected '(' after function name")
			p.synchronizeToBlockEnd()
			break
		}
		p.advance()

		// Parse parameters
		params := []Parameter{}
		for !p.check(right_paren) {
			if len(params) > 0 {
				if !p.check(comma) {
					p.addError(p.peek(), "Expected ',' between parameters")
					break
				}
				p.advance()
			}

			own := p.matchContextualMarker("own")

			// Use same logic as struct fields for parameter name parsing
			current := p.peek()
			if !(current.kind == identifier || p.isAllowedIdentifierKeyword(current.kind)) {
				p.addError(p.peek(), "Expected parameter name")
				break
			}
			paramName := p.advance()
			if paramName.text == "" {
				paramName.text = string(paramName.kind)
			}

			if !p.check(colon) {
				p.addError(p.peek(), "Expected ':' after parameter name")
				break
			}
			p.advance()

			paramType := p.parseType()
			params = append(params, Parameter{
				Location: paramName.getLocation(),
				Name:     paramName.text,
				Type:     paramType,
				Own:      own != nil,
			})
		}

		if !p.check(right_paren) {
			p.addError(p.peek(), "Expected ')' after parameters")
			p.synchronizeToBlockEnd()
			break
		}
		p.advance()

		// The return type is optional: a newline or closing brace means the
		// method implicitly returns Void. Recovery must stop before braces:
		// a following '{' would be a default-body block, not a type shape.
		var returnType DeclaredType = nil
		if !p.check(new_line) && !p.check(right_brace) {
			returnType = p.parseType()
			if returnType == nil {
				p.synchronizeToTokens(left_brace, right_brace, new_line)
			}
		}

		fnLocation := Location{
			Start: Point{fnToken.line, fnToken.column},
			End:   Point{p.previous().line, p.previous().column},
		}

		// Add method to trait definition (without body since it's just a signature)
		traitDef.Methods = append(traitDef.Methods, FunctionDeclaration{
			Location:   fnLocation,
			Name:       name.text,
			Mutates:    mutates,
			Parameters: params,
			ReturnType: returnType,
			Body:       nil, // No body for trait method signatures
		})

		// Check for inline comment after method signature
		if c := p.parseInlineComment(); c != nil {
			traitDef.Comments = append(traitDef.Comments, *c)
		}

		p.match(new_line)
	}

	// Set location
	traitDef.Location = Location{
		Start: Point{traitToken.line, traitToken.column},
		End:   Point{p.previous().line, p.previous().column},
	}

	return traitDef
}

func (p *parser) traitImpl() (*TraitImplementation, error) {
	implToken := p.previous()
	traitImpl := &TraitImplementation{}

	// Parse trait name (already consumed 'impl' token)
	if path := p.parseStaticPath(); path != nil {
		traitImpl.Trait = *path
	} else {
		if p.check(identifier) {
			traitToken := p.advance()
			traitImpl.Trait = Identifier{
				Name: traitToken.text,
				Location: Location{
					Start: Point{traitToken.line, traitToken.column},
					End:   Point{traitToken.line, traitToken.column + len(traitToken.text)},
				},
			}
		} else {
			p.addError(p.peek(), "Expected trait name after 'impl'")
			// Create placeholder identifier to maintain AST structure
			current := p.peek()
			traitImpl.Trait = Identifier{
				Name: "",
				Location: Location{
					Start: Point{current.line, current.column},
					End:   Point{current.line, current.column},
				},
			}
			p.synchronizeToBlockEnd()
			return traitImpl, nil
		}
	}

	// Parse 'for'
	if !p.match(for_) {
		p.addError(p.peek(), "Expected 'for' after trait name")
		p.synchronizeToBlockEnd()
		return traitImpl, nil
	}

	// Parse type name
	if p.check(identifier) {
		typeToken := p.advance()
		traitImpl.ForType = Identifier{
			Name: typeToken.text,
			Location: Location{
				Start: Point{typeToken.line, typeToken.column},
				End:   Point{typeToken.line, typeToken.column + len(typeToken.text)},
			},
		}
	} else {
		p.addError(p.peek(), "Expected type name after 'for'")
		// Create placeholder identifier to maintain AST structure
		current := p.peek()
		traitImpl.ForType = Identifier{
			Name: "",
			Location: Location{
				Start: Point{current.line, current.column},
				End:   Point{current.line, current.column},
			},
		}
		p.synchronizeToBlockEnd()
		return traitImpl, nil
	}

	traitImpl.Receiver = Identifier{
		Name:     "self",
		Location: traitImpl.ForType.Location,
	}

	if p.match(as) {
		if !p.check(identifier) {
			p.addError(p.peek(), "Expected receiver name after 'as'")
			p.synchronizeToBlockEnd()
			return traitImpl, nil
		}
		receiverToken := p.advance()
		traitImpl.Receiver = Identifier{
			Name: receiverToken.text,
			Location: Location{
				Start: Point{receiverToken.line, receiverToken.column},
				End:   Point{receiverToken.line, receiverToken.column + len(receiverToken.text)},
			},
		}
	}

	if !p.match(left_brace) {
		p.addError(p.peek(), "Expected '{' after type name")
		p.synchronizeToBlockEnd()
		return traitImpl, nil
	}

	// A comment may follow the '{'; the loop collects it. An empty body is
	// `{}` on one line, as the formatter prints it.
	if !p.check(comment) && !p.check(right_brace) && !p.match(new_line) {
		p.addError(p.peek(), "Expected new line")
		// Continue parsing block contents even without newline
	}

	for !p.match(right_brace) {
		if c := p.parseInlineComment(); c != nil {
			traitImpl.Comments = append(traitImpl.Comments, *c)
			p.match(new_line)
			continue
		}
		if p.match(new_line) {
			continue
		}
		memberStart := p.peek()
		stmt, err := p.functionDef(true, false)
		if err != nil {
			return nil, err
		}
		fn, ok := stmt.(*FunctionDeclaration)
		if !ok {
			return nil, p.makeError(memberStart, "Expected function declaration in trait implementation block")
		}
		traitImpl.Methods = append(traitImpl.Methods, *fn)
	}

	// Set location
	traitImpl.Location = Location{
		Start: Point{implToken.line, implToken.column},
		End:   Point{p.previous().line, p.previous().column},
	}

	return traitImpl, nil
}

func (p *parser) block() ([]Statement, error) {
	if !p.check(left_brace) {
		p.addError(p.peek(), "Expected '{'")
		p.synchronizeToTokens(left_brace)
		if !p.check(left_brace) {
			// Could not find opening brace, return empty block
			return []Statement{}, nil
		}
	}
	p.advance() // consume the '{'
	return p.blockStatements()
}

func (p *parser) blockStatements() ([]Statement, error) {
	p.match(new_line)
	statements := []Statement{}
	for !p.check(right_brace) {
		// Prevent infinite loops when closing brace is missing
		if p.isAtEnd() {
			p.addError(p.peek(), "Expected '}' to close block")
			break
		}

		mark := len(p.detachedComments)
		stmt, err := p.parseStatement()
		if err != nil {
			return nil, err
		}
		statements = p.placeDetachedComments(statements, mark, stmt)
		statements = append(statements, stmt)
	}

	if !p.check(right_brace) {
		p.addError(p.peek(), "Expected '}' to close block")
		// Return statements we've parsed so far
		return statements, nil
	}
	p.advance() // consume the '}'

	return statements, nil
}

func (p *parser) assignment() (Statement, error) {
	expr, err := p.parseExpression()
	if err != nil {
		return nil, err
	}
	if p.match(equal, increment, decrement) {
		opToken := p.previous()
		value, err := p.parseExpression()
		if err != nil {
			return nil, err
		}

		switch opToken.kind {
		case increment:
			return &VariableAssignment{
				Location: Location{
					Start: expr.GetLocation().Start,
					End:   value.GetLocation().End,
				},
				Operator: Assign,
				Target:   expr,
				Value: &BinaryExpression{
					Location: Location{
						Start: expr.GetLocation().Start,
						End:   value.GetLocation().End,
					},
					Operator: Plus,
					Left:     expr,
					Right:    value,
				},
			}, nil
		case decrement:
			return &VariableAssignment{
				Location: Location{
					Start: expr.GetLocation().Start,
					End:   value.GetLocation().End,
				},
				Operator: Assign,
				Target:   expr,
				Value: &BinaryExpression{
					Location: Location{
						Start: expr.GetLocation().Start,
						End:   value.GetLocation().End,
					},
					Operator: Minus,
					Left:     expr,
					Right:    value,
				},
			}, nil
		default:
			return &VariableAssignment{
				Location: Location{
					Start: expr.GetLocation().Start,
					End:   value.GetLocation().End,
				},
				Operator: Assign,
				Target:   expr,
				Value:    value,
			}, nil
		}
	}
	return expr, nil
}

// parseType parses a type in a required position. When no type can be
// parsed it reports "Expected a type" — unless an inner required slot
// already reported — and returns nil. Callers own recovery only; they must
// not add their own missing-type diagnostics (issue #258 bug class).
func (p *parser) parseType() DeclaredType {
	return p.parseTypeExpecting("Expected a type")
}

// parseTypeAfter is parseType with positional context in the diagnostic,
// e.g. parseTypeAfter("'='") reports "Expected a type after '='".
func (p *parser) parseTypeAfter(context string) DeclaredType {
	return p.parseTypeExpecting(fmt.Sprintf("Expected a type after %s", context))
}

// parseTypeExpecting relies on an invariant of tryParseType: it never both
// adds an error and rolls tokens/errors back. A speculative branch inside
// tryParseType must restore p.errors along with p.index (see
// startsAdjacentCallArgsAfterFunctionType), otherwise a suppressed report
// here could leave a phantom diagnostic for a valid program.
func (p *parser) parseTypeExpecting(message string) DeclaredType {
	errorsBefore := len(p.errors)
	parsed := p.tryParseType()
	if parsed == nil && len(p.errors) == errorsBefore {
		p.addError(p.peek(), message)
	}
	return parsed
}

// recoverFromBadType skips past an unparseable type form. A brace-delimited
// shape (the struct-shape alias mistake) skips its whole balanced block so
// the body lines do not cascade unrelated errors; otherwise it stops at the
// nearest type boundary.
func (p *parser) recoverFromBadType() {
	if p.check(left_brace) {
		p.advance()
		p.synchronizeToBlockEnd()
		return
	}
	p.synchronizeToTokens(equal, new_line, comma, right_paren, right_bracket, greater_than)
}

// tryParseType parses a type when one is present, returning nil without a
// diagnostic when the next tokens cannot start a type. It is the probing
// form used by speculative parses; required positions use parseType. Inner
// slots of composite forms are required once their prefix is consumed, so
// they recurse through the reporting parseType and propagate nil upward
// without adding further diagnostics.
func (p *parser) tryParseType() DeclaredType {
	if p.match(ampersand) {
		ampersandToken := p.previous()
		writable := p.match(mut)
		inner := p.parseType()
		if inner == nil {
			return nil
		}
		return &MutableType{
			Location: Location{Start: ampersandToken.getLocation().Start, End: inner.GetLocation().End},
			Inner:    inner,
			Pointer:  true,
			ReadOnly: !writable,
		}
	}

	if p.match(mut) {
		mutToken := p.previous()
		inner := p.parseType()
		if inner == nil {
			// A `mut` with no valid inner type is not a type; let the caller
			// report its contextual diagnostic instead of carrying a
			// MutableType with a nil inner into the checker (issue #258).
			return nil
		}
		return &MutableType{
			Location: Location{Start: mutToken.getLocation().Start, End: inner.GetLocation().End},
			Inner:    inner,
		}
	}

	if p.match(left_paren) {
		openParen := p.previous()
		inner := p.parseType()
		if inner == nil {
			if p.match(right_paren) {
				p.match(question_mark)
			} else {
				p.synchronizeToTokens(equal, new_line, right_paren)
				if p.match(right_paren) {
					p.match(question_mark)
				}
			}
			return nil
		}
		if p.check(comma) {
			inner = p.finishTupleType(openParen, inner)
		} else if !p.match(right_paren) {
			p.addError(p.peek(), "Expected ')' after grouped type")
			p.synchronizeToTokens(equal, new_line, right_paren)
			if p.match(right_paren) {
				p.match(question_mark)
			}
			return inner
		}
		if p.match(bang) {
			bangToken := p.previous()
			errType := p.parseType()
			nullable := p.match(question_mark)
			end := bangToken.getLocation().End
			if errType != nil {
				end = errType.GetLocation().End
			}
			return &ResultType{
				Location: Location{Start: inner.GetLocation().Start, End: end},
				Val:      inner,
				Err:      errType,
				nullable: nullable,
			}
		}
		if p.match(question_mark) {
			if inner.IsNullable() {
				p.addError(p.previous(), "Grouped type is already nullable")
				return inner
			}
			return nullableDeclaredType(inner)
		}
		return inner
	}

	static := p.parseStaticPath()
	if static != nil {
		// Parse generic type arguments if present
		var typeArgs []DeclaredType
		if p.check(less_than) {
			typeArgs = p.parseTypeArguments()
		}
		valType := &CustomType{
			Name:     static.String(),
			Location: static.Location,
			Type:     *static,
			nullable: p.match(question_mark),
			TypeArgs: typeArgs,
		}

		// Check for Result sugar syntax
		if p.match(bang) {
			// Parse the error type
			errType := p.parseType()
			// Check for nullable
			nullable := p.match(question_mark)
			// Return ResultType using sugar syntax
			return &ResultType{
				Val:      valType,
				Err:      errType,
				nullable: nullable,
				Location: Location{
					Start: static.Location.Start,
					End:   Point{Row: p.previous().line, Col: p.previous().column},
				},
			}
		}
		return valType
	}

	// Check for function type: fn(ParamType) ReturnType
	if p.match(fn) {
		fnToken := p.previous()

		// Expect opening paren
		hasLeftParen := p.match(left_paren)
		if !hasLeftParen {
			p.addError(p.peek(), "Expected '(' after 'fn' in function type")
			// Skip until we find type boundaries
			p.synchronizeToTokens(equal, new_line)
		}

		// Parse parameter types
		paramTypes := []DeclaredType{}
		paramMutability := []bool{}
		paramMutLocations := []Location{}
		paramOwn := []bool{}
		variadic := false
		if hasLeftParen && !p.check(right_paren) {
			for {
				isVariadic := p.match(ellipsis)
				isOwn := p.matchOwnParameterType()
				// Skip 'mut' keyword if present (marks mutable parameters in type signatures)
				isMutable := p.match(mut)
				var mutLocation Location
				if isMutable {
					mutLocation = p.previous().getLocation()
				}
				paramType := p.parseType()
				if paramType == nil {
					p.recoverFromBadType()
					if !p.match(comma) {
						break
					}
					continue
				}
				paramTypes = append(paramTypes, paramType)
				paramMutability = append(paramMutability, isMutable)
				paramMutLocations = append(paramMutLocations, mutLocation)
				paramOwn = append(paramOwn, isOwn)
				if isVariadic {
					variadic = true
				}
				if !p.match(comma) {
					break
				}
				if isVariadic {
					p.addError(p.previous(), "Variadic function type parameter must be final")
				}
			}
		}

		hasMutableParam := false
		for _, isMutable := range paramMutability {
			if isMutable {
				hasMutableParam = true
				break
			}
		}
		if !hasMutableParam {
			paramMutability = nil
			paramMutLocations = nil
		}
		if !slices.Contains(paramOwn, true) {
			paramOwn = nil
		}

		// Expect closing paren (only if we had opening paren)
		hasRightParen := false
		var paramClose token
		if hasLeftParen {
			hasRightParen = p.match(right_paren)
			if hasRightParen {
				paramClose = *p.previous()
			}
			if !hasRightParen {
				p.addError(p.peek(), "Expected ')' after function parameters")
				// Skip until we find type boundaries
				p.synchronizeToTokens(equal, new_line)
			}
		}

		// Parse return type directly (no arrow in Ard syntax)
		// Return type is optional - if omitted, implicitly returns Void
		var returnType DeclaredType
		returnStartsAdjacentCallArgs := p.startsAdjacentCallArgsAfterFunctionType(paramClose, hasRightParen)
		// The return type is optional: every token that can legally follow a
		// function type must be excluded here, because parseType reports when
		// it cannot parse a type.
		if !p.check(right_bracket) && !p.check(right_paren) && !p.check(comma) && !p.check(equal) && !p.check(new_line) && !p.check(greater_than) && !p.check(left_brace) && !p.check(right_brace) && !p.check(colon) && !p.check(bang) && !p.check(question_mark) && !returnStartsAdjacentCallArgs {
			returnType = p.parseType()
		}

		if isNullableVoidType(returnType) {
			p.addError(p.previous(), "Function type return cannot be Void?; use (fn(...) Void)? for a nullable function")
		}

		// Check for nullable
		nullable := p.match(question_mark)

		return &FunctionType{
			Params:            paramTypes,
			ParamMutability:   paramMutability,
			ParamMutLocations: paramMutLocations,
			ParamOwn:          paramOwn,
			Variadic:          variadic,
			Return:            returnType,
			Nullable:          nullable,
			Location: Location{
				Start: Point{Row: fnToken.line, Col: fnToken.column},
				End:   Point{Row: p.previous().line, Col: p.previous().column},
			},
		}
	}

	if _type := p.parseNamedType(); _type != nil {
		if p.match(bang) {
			valType := _type
			errType := p.parseType()

			if p.match(question_mark) {
				p.addError(p.previous(), "Unexpected '?': Result can't be nullable")
			}

			return &ResultType{
				Val:      valType,
				Err:      errType,
				nullable: false,
				Location: Location{
					Start: valType.GetLocation().Start,
					End:   Point{Row: p.previous().line, Col: p.previous().column},
				},
			}
		}

		return _type
	}

	if p.match(left_bracket) {
		bracket := p.previous()
		elementType := p.parseType()
		if p.match(colon) {
			valElementType := p.parseType()
			if !p.match(right_bracket) {
				p.addError(p.peek(), "Expected ']'")
				p.synchronizeToTokens(equal, new_line, comma, right_paren)
			}
			endBracket := p.previous()

			// Check for Result sugar syntax: [Key:Value]!ErrorType
			if p.match(bang) {
				errType := p.parseType()
				nullable := p.match(question_mark)
				mapType := &Map{
					Location: Location{
						Start: bracket.getLocation().Start,
						End:   endBracket.getLocation().Start,
					},
					Key:      elementType,
					Value:    valElementType,
					nullable: false,
				}
				return &ResultType{
					Val:      mapType,
					Err:      errType,
					nullable: nullable,
					Location: Location{
						Start: bracket.getLocation().Start,
						End:   Point{Row: p.previous().line, Col: p.previous().column},
					},
				}
			}

			return &Map{
				Key:      elementType,
				Value:    valElementType,
				nullable: p.match(question_mark),
				Location: Location{
					Start: bracket.getLocation().Start,
					End:   endBracket.getLocation().Start,
				},
			}
		}
		if p.match(semicolon) {
			lengthToken := p.peek()
			length := 0
			if !p.match(number) {
				p.addError(p.peek(), "Expected fixed array length")
				p.synchronizeToTokens(right_bracket, equal, new_line, comma, right_paren)
			} else {
				parsedLength, err := strconv.Atoi(strings.ReplaceAll(lengthToken.text, "_", ""))
				if err != nil || parsedLength < 0 {
					p.addError(lengthToken, "Expected non-negative fixed array length")
				} else {
					length = parsedLength
				}
			}
			if !p.match(right_bracket) {
				p.addError(p.peek(), "Expected ']'")
				p.synchronizeToTokens(equal, new_line, comma, right_paren)
			}
			endBracket := p.previous()
			arrayType := &FixedArray{
				Location: Location{
					Start: bracket.getLocation().Start,
					End:   endBracket.getLocation().Start,
				},
				Element:  elementType,
				Length:   length,
				nullable: false,
			}
			// Check for Result sugar syntax: [Type; N]!ErrorType
			if p.match(bang) {
				errType := p.parseType()
				nullable := p.match(question_mark)
				return &ResultType{
					Val:      arrayType,
					Err:      errType,
					nullable: nullable,
					Location: Location{
						Start: bracket.getLocation().Start,
						End:   Point{Row: p.previous().line, Col: p.previous().column},
					},
				}
			}
			arrayType.nullable = p.match(question_mark)
			return arrayType
		}
		if !p.match(right_bracket) {
			p.addError(p.peek(), "Expected ']'")
			p.synchronizeToTokens(equal, new_line, comma, right_paren)
		}

		// Check for Result sugar syntax: [Type]!ErrorType
		if p.match(bang) {
			errType := p.parseType()
			nullable := p.match(question_mark)
			listType := &List{
				Location: bracket.getLocation(),
				Element:  elementType,
				nullable: false,
			}
			return &ResultType{
				Val:      listType,
				Err:      errType,
				nullable: nullable,
				Location: Location{
					Start: bracket.getLocation().Start,
					End:   Point{Row: p.previous().line, Col: p.previous().column},
				},
			}
		}

		return &List{
			Location: bracket.getLocation(),
			Element:  elementType,
			nullable: p.match(question_mark),
		}
	}

	return nil
}

// finishTupleType parses the rest of a tuple type after its first element,
// with the parser positioned at the comma that distinguishes `(A, B)` from the
// grouped type `(A)`. It always returns a TupleType so the surrounding `!` and
// `?` suffix handling applies to the tuple as a whole.
func (p *parser) finishTupleType(openParen *token, first DeclaredType) DeclaredType {
	elements := []DeclaredType{first}
	for p.match(comma) {
		p.match(new_line)
		if p.check(right_paren) {
			break
		}
		element := p.parseType()
		if element == nil {
			p.recoverFromBadType()
			continue
		}
		elements = append(elements, element)
		p.match(new_line)
	}
	if !p.match(right_paren) {
		p.addError(p.peek(), "Expected ')' after tuple type")
		p.synchronizeToTokens(equal, new_line, right_paren)
		p.match(right_paren)
	} else if len(elements) < 2 {
		p.addError(p.previous(), "A tuple type needs at least two elements")
	}
	return &TupleType{
		Location: Location{Start: openParen.getLocation().Start, End: p.previous().getLocation().End},
		Elements: elements,
	}
}

func (p *parser) startsAdjacentCallArgsAfterFunctionType(paramClose token, hasRightParen bool) bool {
	if !p.inCallTypeArguments || !hasRightParen || !p.check(left_paren) || !adjacent(paramClose.getLocation(), p.peek()) {
		return false
	}

	savedIndex := p.index
	savedErrorCount := len(p.errors)
	savedNestedFailure := p.nestedCallTypeArgsFailed
	groupedReturn := p.tryParseType()
	canBeGroupedReturn := groupedReturn != nil && len(p.errors) == savedErrorCount && p.isCallTypeArgumentDelimiter()
	p.index = savedIndex
	p.errors = p.errors[:savedErrorCount]
	p.nestedCallTypeArgsFailed = savedNestedFailure

	return !canBeGroupedReturn
}

func (p *parser) isCallTypeArgumentDelimiter() bool {
	return p.check(greater_than) || p.check(comma) || p.check(right_bracket) || p.check(right_paren)
}

func isNullableVoidType(t DeclaredType) bool {
	if t == nil || !t.IsNullable() {
		return false
	}
	_, ok := t.(*VoidType)
	return ok
}

func nullableDeclaredType(t DeclaredType) DeclaredType {
	switch ty := t.(type) {
	case *StringType:
		ty.nullable = true
	case *IntType:
		ty.nullable = true
	case *FloatType:
		ty.nullable = true
	case *BooleanType:
		ty.nullable = true
	case *VoidType:
		ty.nullable = true
	case *List:
		ty.nullable = true
	case *Map:
		ty.nullable = true
	case *CustomType:
		ty.nullable = true
	case *GenericType:
		ty.nullable = true
	case *ResultType:
		ty.nullable = true
	case *FunctionType:
		ty.Nullable = true
	case *MutableType:
		ty.nullable = true
	case *TupleType:
		ty.nullable = true
	}
	return t
}

func (p *parser) parseNamedType() DeclaredType {
	if !p.match(identifier) {
		return nil
	}

	id := p.previous()

	// Check for generic arguments
	var typeArgs []DeclaredType
	if p.match(less_than) {
		defer p.noteNestedCallTypeArgErrors(len(p.errors))
		// Loop to parse comma-separated types until '>'
		for !p.check(greater_than) && !p.isAtEnd() {
			typeArg := p.parseType()
			if typeArg == nil {
				p.recoverFromBadType()
				if !p.match(comma) {
					break
				}
				continue
			}
			typeArgs = append(typeArgs, typeArg)
			if !p.match(comma) {
				break // No comma, so expect '>' next
			}
		}
		if !p.match(greater_than) {
			p.addError(p.peek(), "Expected '>' to close generic type arguments")
		}
	}

	nullable := p.match(question_mark)

	// Check if this is a generic (starts with $)
	if len(id.text) > 0 && id.text[0] == '$' {
		return &GenericType{
			Location: id.getLocation(),
			Name:     id.text[1:], // Remove the leading '$'
			nullable: nullable,
		}
	}

	switch id.text {
	case "Int":
		return &IntType{
			Location: id.getLocation(),
			nullable: nullable,
		}
	case "Float64":
		return &FloatType{
			Location: id.getLocation(),
			nullable: nullable,
		}
	case "Str":
		return &StringType{
			Location: id.getLocation(),
			nullable: nullable,
		}
	case "Bool":
		return &BooleanType{
			Location: id.getLocation(),
			nullable: nullable,
		}
	case "Void":
		return &VoidType{
			Location: id.getLocation(),
			nullable: nullable,
		}
	default:
		return &CustomType{
			Location: id.getLocation(),
			Name:     id.text,
			nullable: nullable,
			TypeArgs: typeArgs,
		}
	}
}

func (p *parser) parseStaticPath() *StaticProperty {
	if !p.check(identifier, colon_colon, identifier) {
		return nil
	}

	namespace := p.advance()
	joint := p.advance()
	propName := p.advance()

	prop := &StaticProperty{
		Location: Location{
			Start: Point{namespace.line, namespace.column},
			End:   Point{propName.line, propName.column + len(propName.text)},
		},
	}
	prop.Target = &Identifier{
		Location: Location{
			Start: Point{namespace.line, namespace.column},
			End:   Point{joint.line, joint.column - 1},
		},
		Name: namespace.text,
	}
	prop.Property = &Identifier{
		Location: Location{
			Start: Point{propName.line, propName.column},
			End:   Point{propName.line, propName.column + len(propName.text)},
		},
		Name: propName.text,
	}

	for p.match(colon_colon) {
		if p.check(identifier) {
			propName := p.advance()
			prop = &StaticProperty{
				Location: Location{
					Start: prop.Location.Start,
					End:   Point{propName.line, propName.column + len(propName.text)},
				},
				Target: prop,
				Property: &Identifier{
					Location: Location{
						Start: Point{propName.line, propName.column},
						End:   Point{propName.line, propName.column + len(propName.text)},
					},
					Name: propName.text,
				},
			}
		} else {
			p.addError(p.peek(), "Expected an identifier after '::'")
			// Just break - don't create placeholder, let higher level handle it
			break
		}
	}

	return prop
}

func (p *parser) parseTypeArguments() []DeclaredType {
	if !p.match(less_than) {
		return nil
	}
	defer p.noteNestedCallTypeArgErrors(len(p.errors))

	var typeArgs []DeclaredType
	if !p.check(greater_than) {
		for {
			typeArg := p.parseType()
			if typeArg == nil {
				p.recoverFromBadType()
				if !p.match(comma) {
					break
				}
				continue
			}
			typeArgs = append(typeArgs, typeArg)
			if !p.match(comma) {
				break
			}
		}
	}

	if !p.match(greater_than) {
		p.addError(p.peek(), "Expected '>' to close generic type arguments")
	}

	return typeArgs
}

// noteNestedCallTypeArgErrors runs after a type's own `<...>` list. Inside
// call type arguments, errors since errorCount mean that list was not made of
// types, so the enclosing call type arguments are rejected.
func (p *parser) noteNestedCallTypeArgErrors(errorCount int) {
	if p.inCallTypeArguments && len(p.errors) > errorCount {
		p.nestedCallTypeArgsFailed = true
	}
}

func (p *parser) parseGenericTypeParameters() []string {
	if !p.match(less_than) {
		return nil
	}

	var typeParams []string
	if !p.check(greater_than) {
		for {
			if !p.check(identifier) {
				p.addError(p.peek(), "Expected generic type parameter starting with '$'")
				break
			}
			paramToken := p.peek()
			// Check if this is a generic parameter (starts with $)
			if len(paramToken.text) == 0 || paramToken.text[0] != '$' {
				p.addError(paramToken, "Expected generic type parameter starting with '$'")
				break
			}
			p.advance() // consume the token
			// paramToken.text will be like "$T", we need just "T"
			paramName := paramToken.text[1:] // Remove the leading '$'
			typeParams = append(typeParams, paramName)
			if !p.match(comma) {
				break
			}
		}
	}

	if !p.match(greater_than) {
		p.addError(p.peek(), "Expected '>' to close generic type parameters")
	}

	return typeParams
}

func (p *parser) parseExpression() (Expression, error) {
	if p.check(select_) {
		return p.selectExpr()
	}
	return p.matchExpr()
}

func (p *parser) selectExpr() (Expression, error) {
	keyword := p.advance() // consume 'select'
	sel := &SelectExpression{
		Location: Location{Start: Point{Row: keyword.line, Col: keyword.column}},
	}

	if !p.check(left_brace) {
		p.addError(p.peek(), "Expected '{' after 'select'")
		p.synchronizeToTokens(left_brace, new_line)
		if !p.check(left_brace) {
			return sel, nil
		}
	}
	openBrace := p.advance() // consume '{'

	// An empty select is `{}` on one line, as the formatter prints it; the
	// checker reports the missing cases (issue #595).
	if !p.check(right_brace) {
		p.newLineAfterOpenBrace()
	}

	for !p.match(right_brace) {
		// Stop at end of input so a missing '}' cannot loop forever (issue #349).
		if p.isAtEnd() {
			p.addError(p.peek(), "Expected '}' to close select")
			break
		}
		if c := p.parseInlineComment(); c != nil {
			sel.Comments = append(sel.Comments, *c)
			p.match(new_line)
			continue
		}
		if p.match(new_line) {
			continue
		}

		selCase := SelectCase{
			Location: Location{Start: Point{Row: p.peek().line, Col: p.peek().column}},
		}

		// Optional `let name =` receive binding.
		if p.match(let) {
			if !p.check(identifier) {
				p.addError(p.peek(), "Expected identifier after 'let'")
			} else {
				name := p.advance()
				selCase.Binding = &Identifier{
					Location: Location{Start: Point{Row: name.line, Col: name.column}},
					Name:     name.text,
				}
			}
			if p.check(equal) {
				p.advance()
			} else {
				p.addError(p.peek(), "Expected '=' after select binding")
			}
		}

		// The channel operation expression, or `_` for the default arm.
		op, err := p.or()
		if err != nil {
			return nil, err
		}
		selCase.Op = op

		if !p.check(fat_arrow) {
			p.addError(p.peek(), "Expected '=>' after select arm")
			p.synchronizeToTokens(fat_arrow, new_line, right_brace)
			if !p.check(fat_arrow) {
				continue
			}
		}
		p.advance() // consume '=>'

		body := []Statement{}
		if p.check(left_brace) {
			b, err := p.block()
			if err != nil {
				return nil, err
			}
			body = b
		} else {
			stmt, err := p.parseExpression()
			if err != nil {
				return nil, err
			}
			body = append(body, stmt)
		}
		selCase.Body = body
		selCase.Location.End = Point{Row: p.previous().line, Col: p.previous().column}
		sel.Cases = append(sel.Cases, selCase)
		p.expectSeparator(true, true, "Expected ',' or new line between select cases")
	}

	sel.Location.End = Point{Row: p.previous().line, Col: p.previous().column}
	sel.BracesLocation = Location{Start: Point{Row: openBrace.line, Col: openBrace.column}, End: sel.Location.End}
	return sel, nil
}

func (p *parser) matchExpr() (Expression, error) {
	if p.match(match) {
		keyword := p.previous()

		// Check if this is a conditional match (no subject expression)
		if p.check(left_brace) {
			return p.parseConditionalMatch(*keyword)
		}

		// Regular match with subject expression
		matchExpr := &MatchExpression{
			Location: Location{
				Start: Point{Row: keyword.line, Col: keyword.column},
			},
		}
		// The match subject is a subject position (a following `{` opens the
		// arms block), so struct-literal operands aren't allowed here even when
		// the match itself is a value expression. (#285)
		prevAllowed := p.structOperandAllowed
		p.structOperandAllowed = false
		expr, err := p.try(false, "Try catch handlers are not allowed in match subjects; handle the error before matching")
		p.structOperandAllowed = prevAllowed
		if err != nil {
			return nil, err
		}

		if !p.check(left_brace) {
			p.addError(p.peek(), "Expected '{'")
			p.synchronizeToTokens(left_brace, new_line)
			if !p.check(left_brace) {
				// Could not find opening brace, return incomplete match expression
				matchExpr.Subject = expr
				return matchExpr, nil
			}
		}
		openBrace := p.advance() // consume the '{'

		// An empty match is `{}` on one line, as the formatter prints it;
		// the checker reports the missing cases (issue #595).
		if !p.check(right_brace) {
			p.newLineAfterOpenBrace()
		}

		for !p.isAtEnd() && !p.match(right_brace) {
			// Parse and collect comments
			if c := p.parseInlineComment(); c != nil {
				matchExpr.Comments = append(matchExpr.Comments, *c)
				p.match(new_line) // consume newline after comment
				continue
			}

			// Skip standalone newlines
			if p.match(new_line) {
				continue
			}
			caseStart := Point{Row: p.peek().line, Col: p.peek().column}
			pattern, err := p.iterRange()
			if err != nil {
				return nil, err
			}

			if !p.check(fat_arrow) {
				p.addError(p.peek(), "Expected '=>' after pattern")
				p.synchronizeToTokens(fat_arrow, new_line, right_brace)
				if !p.check(fat_arrow) {
					// Could not find fat arrow, skip to next case or end
					continue
				}
			}
			p.advance() // consume the '=>'
			body := []Statement{}
			if p.check(left_brace) {
				b, err := p.block()
				if err != nil {
					return nil, err
				}
				body = b
			} else if p.match(break_) {
				// An inline break arm exits the enclosing loop; the checker
				// validates loop context and statement position.
				body = append(body, p.breakStatement())
			} else {
				stmt, err := p.parseExpression()
				if err != nil {
					return nil, err
				}
				body = append(body, stmt)
			}

			matchExpr.Cases = append(matchExpr.Cases, MatchCase{
				Location: Location{Start: caseStart, End: Point{Row: p.previous().line, Col: p.previous().column}},
				Pattern:  pattern,
				Body:     body,
			})
			p.expectSeparator(true, true, "Expected ',' or new line between match arms")
		}

		matchExpr.Location.End = Point{Row: p.previous().line, Col: p.previous().column}
		matchExpr.BracesLocation = Location{Start: Point{Row: openBrace.line, Col: openBrace.column}, End: matchExpr.Location.End}
		matchExpr.Subject = expr
		return matchExpr, nil
	}

	return p.try(true, "")
}

func (p *parser) parseConditionalMatch(keyword token) (Expression, error) {
	conditionalMatch := &ConditionalMatchExpression{
		Location: Location{
			Start: Point{Row: keyword.line, Col: keyword.column},
		},
	}

	if !p.check(left_brace) {
		p.addError(p.peek(), "Expected '{'")
		return conditionalMatch, nil
	}
	openBrace := p.advance() // consume the '{'

	// An empty match is `{}` on one line, as the formatter prints it; the
	// checker reports the missing cases (issue #595).
	if !p.check(right_brace) {
		p.newLineAfterOpenBrace()
	}

	for !p.isAtEnd() && !p.match(right_brace) {
		// Parse and collect comments
		if c := p.parseInlineComment(); c != nil {
			conditionalMatch.Comments = append(conditionalMatch.Comments, *c)
			p.match(new_line) // consume newline after comment
			continue
		}

		// Skip standalone newlines
		if p.match(new_line) {
			continue
		}

		caseStart := Point{Row: p.peek().line, Col: p.peek().column}
		var condition Expression
		var err error

		// Check for catch-all case (_)
		if p.check(identifier) && p.peek().text == "_" {
			p.advance()     // consume '_'
			condition = nil // nil condition indicates catch-all
		} else {
			// Parse the condition expression
			condition, err = p.or()
			if err != nil {
				return nil, err
			}
		}

		if !p.check(fat_arrow) {
			p.addError(p.peek(), "Expected '=>' after condition")
			p.synchronizeToTokens(fat_arrow, new_line, right_brace)
			if !p.check(fat_arrow) {
				// Could not find fat arrow, skip to next case or end
				continue
			}
		}
		p.advance() // consume the '=>'

		// Parse the body
		body := []Statement{}
		if p.check(left_brace) {
			b, err := p.block()
			if err != nil {
				return nil, err
			}
			body = b
		} else if p.match(break_) {
			// An inline break arm exits the enclosing loop; the checker
			// validates loop context and statement position.
			body = append(body, p.breakStatement())
		} else {
			stmt, err := p.parseExpression()
			if err != nil {
				return nil, err
			}
			body = append(body, stmt)
		}

		conditionalMatch.Cases = append(conditionalMatch.Cases, ConditionalMatchCase{
			Location:  Location{Start: caseStart, End: Point{Row: p.previous().line, Col: p.previous().column}},
			Condition: condition,
			Body:      body,
		})
		p.expectSeparator(true, true, "Expected ',' or new line between match arms")
	}

	conditionalMatch.Location.End = Point{Row: p.previous().line, Col: p.previous().column}
	conditionalMatch.BracesLocation = Location{Start: Point{Row: openBrace.line, Col: openBrace.column}, End: conditionalMatch.Location.End}
	return conditionalMatch, nil
}

func (p *parser) try(allowCatch bool, noCatchError string) (Expression, error) {
	// Handle the explicit `try` keyword first
	if p.check(identifier) && p.peek().text == "try" {
		idToken := p.advance()
		keyword := Identifier{
			Name:     idToken.text,
			Location: idToken.getLocation(),
		}
		var expr Expression
		var err error
		if allowCatch {
			expr, err = p.functionDef(false, false)
		} else {
			expr, err = p.or()
		}
		if err != nil {
			return nil, err
		}

		if !allowCatch && p.check(thin_arrow) {
			p.addError(p.peek(), noCatchError)
			p.advance()
			if p.check(identifier) {
				p.advance()
				for p.match(colon_colon) {
					if !p.check(identifier) {
						break
					}
					p.advance()
				}
			}
		}

		var catchVar *Identifier
		var catchBlock []Statement
		var catchEnd Point

		// Check for catch clause: -> varname { ... } or -> function_name or -> qualified::function
		if allowCatch && p.match(thin_arrow) {
			if !p.check(identifier) {
				return nil, p.makeError(p.peek(), "Expected identifier after '->' in try-catch")
			}
			idToken := p.advance()

			// Check if this is a function reference (no block) or variable binding (with block)
			if p.check(left_brace) {
				// Block syntax: -> var { ... }
				catchVar = &Identifier{
					Name:     idToken.text,
					Location: idToken.getLocation(),
				}

				block, err := p.block()
				if err != nil {
					return nil, err
				}
				catchBlock = block
				catchEnd = p.previous().getLocation().End
			} else {
				// Function syntax: -> function_name or -> qualified::function
				// Desugar to: -> err { function_name(err) } or -> err { qualified::function(err) }
				catchVar = &Identifier{
					Name:     "err",
					Location: idToken.getLocation(),
				}

				// Build the function expression - could be qualified with ::
				var functionExpr Expression

				// Start with the first identifier
				functionExpr = &Identifier{
					Name:     idToken.text,
					Location: idToken.getLocation(),
				}

				// Parse qualified path (e.g., module::function or Type::method)
				startLoc := idToken.getLocation()
				endLoc := startLoc

				for p.match(colon_colon) {
					if !p.check(identifier) {
						p.addError(p.peek(), "Expected an identifier after '::'")
						break
					}
					propToken := p.advance()

					functionExpr = &StaticProperty{
						Location: Location{
							Start: startLoc.Start,
							End:   propToken.getLocation().End,
						},
						Target: functionExpr,
						Property: &Identifier{
							Location: propToken.getLocation(),
							Name:     propToken.text,
						},
					}
					endLoc = propToken.getLocation()
				}

				// Create the appropriate call node
				var callStmt Statement

				// If we have a qualified path, create a StaticFunction
				if _, isQualified := functionExpr.(*StaticProperty); isQualified {
					// Extract the final function name and target from the chain
					var finalName string
					var target Expression

					// Walk to the last StaticProperty to get the final name
					current := functionExpr
					if sp, ok := current.(*StaticProperty); ok {
						if id, ok := sp.Property.(*Identifier); ok {
							finalName = id.Name
						}
						target = sp.Target
					}

					callStmt = &StaticFunction{
						Location: Location{
							Start: startLoc.Start,
							End:   endLoc.End,
						},
						Target: target,
						Function: FunctionCall{
							Location: endLoc,
							Name:     finalName,
							Args: []Argument{
								{
									Location: endLoc,
									Name:     "",
									Value: &Identifier{
										Name:     "err",
										Location: endLoc,
									},
								},
							},
						},
					}
				} else {
					// Simple function name - create FunctionCall
					callStmt = &FunctionCall{
						Location: endLoc,
						Name:     idToken.text,
						Args: []Argument{
							{
								Location: endLoc,
								Name:     "",
								Value: &Identifier{
									Name:     "err",
									Location: endLoc,
								},
							},
						},
					}
				}

				// Wrap in a statement
				catchBlock = []Statement{
					callStmt,
				}
				catchEnd = callStmt.GetLocation().End
			}
		}

		// Calculate the end location based on what we parsed
		endLoc := expr.GetLocation().End
		if catchEnd.Row > 0 {
			endLoc = catchEnd
		} else if len(catchBlock) > 0 {
			// If we have a catch block, use the last statement's location
			lastStmt := catchBlock[len(catchBlock)-1]
			endLoc = lastStmt.GetLocation().End
		} else if catchVar != nil {
			// If we only have a catch variable, use its location
			endLoc = catchVar.Location.End
		}

		return &Try{
			Location: Location{
				Start: keyword.Location.Start,
				End:   endLoc,
			},
			keyword:    keyword,
			Expression: expr,
			CatchVar:   catchVar,
			CatchBlock: catchBlock,
		}, nil
	}

	// Match subjects enter at this level only to recognize a leading `try`;
	// ordinary subjects retain their existing struct/block disambiguation.
	if !allowCatch {
		return p.or()
	}

	// Not a `try` expression: parse the underlying expression as usual.
	expr, err := p.functionDef(false, false)
	if err != nil {
		return nil, err
	}

	// If we now see a `->` after a non-`try` expression, this is
	// syntactically invalid: the catch block will never be evaluated.
	if p.check(thin_arrow) {
		p.addError(p.peek(), "Missing 'try' keyword: the catch block after '->' will never be evaluated")

		// Best-effort recovery: consume the arrow, optional identifier,
		// and an optional `{ ... }` block so parsing can continue.
		p.advance() // consume '->'

		if p.check(identifier) {
			p.advance()
		}

		if p.check(left_brace) {
			if _, err := p.block(); err != nil {
				return nil, err
			}
		}
	}

	return expr, nil
}

func (p *parser) functionDef(asMethod bool, isTest bool) (Statement, error) {
	private := p.check(private, fn)
	if private {
		p.advance()
	}

	if p.match(fn) {
		keyword := p.previous()
		var name any = ""
		var nameLocation Location
		mutates := p.check(mut) && !(asMethod && p.check(mut, left_paren))
		if mutates {
			p.advance()
		}
		if !asMethod {
			// should this signal warning of unnecessary `mut`?
		}

		pathStart := p.peek()
		if path := p.parseStaticPath(); path != nil {
			name = path
			nameLocation = Location{Start: pathStart.getLocation().Start, End: p.previous().getLocation().End}
		} else if p.check(identifier) || (asMethod && p.isKeyword(p.peek().kind)) {
			nameToken := p.advance()
			nameLocation = nameToken.getLocation()
			if nameToken.text == "" {
				name = string(nameToken.kind)
			} else {
				name = nameToken.text
			}
		} else if p.check(left_paren) {
			// This is a valid anonymous function fn(...) pattern
			name = "" // Anonymous function
		} else {
			// Missing function name and no immediate parameters - add error but continue as anonymous
			p.addError(p.peek(), "Expected function name or '(' after 'fn'")
			name = "" // Treat as anonymous function
		}

		if p.check(less_than) {
			p.addError(p.peek(), "Generic declaration lists are not supported; use $T in the function signature")
			p.parseGenericTypeParameters()
		}

		if !p.check(left_paren) {
			p.addError(p.peek(), "Expected '(' for parameters list")
			p.synchronizeToTokens(left_paren, left_brace)
			if !p.check(left_paren) {
				// Could not find opening paren, assume empty parameters and continue
				params := []Parameter{}
				// Try to parse function body if we found '{'
				if p.check(left_brace) {
					statements, err := p.block()
					if err != nil {
						return nil, err
					}
					return &AnonymousFunction{
						Parameters: params,
						ReturnType: &StringType{}, // Default type
						Body:       statements,
						Location: Location{
							Start: Point{Row: keyword.line, Col: keyword.column},
							End:   Point{Row: p.previous().line, Col: p.previous().column},
						},
					}, nil
				}
				// No body found either, return minimal function
				return &AnonymousFunction{
					Parameters: params,
					ReturnType: &StringType{}, // Default type
					Body:       []Statement{},
					Location: Location{
						Start: Point{Row: keyword.line, Col: keyword.column},
						End:   Point{Row: keyword.line, Col: keyword.column},
					},
				}, nil
			}
		}
		p.advance() // consume the '('
		params := []Parameter{}
		var functionComments []Comment
		for !p.match(right_paren) {
			// Prevent infinite loops when closing paren is missing
			if p.isAtEnd() {
				p.addError(p.peek(), "Expected ')' to close parameter list")
				break
			}

			// Parse and collect comments between parameters
			if c := p.parseInlineComment(); c != nil {
				functionComments = append(functionComments, *c)
				p.match(new_line)
				continue
			}

			// Skip standalone newlines
			if p.match(new_line) {
				continue
			}

			// `mut` may not prefix a parameter name. Parameters are
			// immutable bindings (ADR 0073): caller-visible mutation uses a
			// `&mut T` parameter, and local mutation shadows the parameter.
			// Named functions already reject `mut name: T` via the
			// missing-colon path, but `consumeVariableName` treats `mut`
			// as an identifier, so anonymous functions would otherwise
			// swallow it as an untyped parameter and miscount arguments.
			// Reject it explicitly and recover by parsing the real
			// parameter that follows. (#286)
			if p.check(mut) {
				p.addError(p.peek(), "parameters are immutable; use a '&mut T' parameter type or shadow it with 'mut name = name'")
				p.advance() // consume 'mut' and continue with the parameter name
			}
			own := p.matchContextualMarker("own")
			nameToken := p.consumeVariableName("Expected parameter name")

			// Check if this is a simple parameter list in an anonymous function
			// In case of anonymous functions with unnamed params, we don't need types
			var paramType DeclaredType
			if p.check(colon) {
				p.advance() // consume ':'
				paramType = p.parseType()
			} else if name == "" { // Anonymous function with untyped params
				// For anonymous functions, allow simple parameter names without types
				// Leave paramType as nil so the checker can infer the type from context
				paramType = nil
			} else {
				// Replace makeError with addError and recovery
				p.addError(p.peek(), "Expected ':' after parameter name")
				p.synchronizeToTokens(colon, comma, right_paren, left_brace)
				if p.check(colon) {
					p.advance() // consume ':'
					paramType = p.parseType()
				} else {
					// No colon found, use nil type so checker can infer it
					paramType = nil
				}
			}

			params = append(params, Parameter{
				Location: nameToken.getLocation(),
				Name:     nameToken.text,
				Type:     paramType,
				Own:      own != nil,
			})

			// Check for inline comment after parameter
			if c := p.parseInlineComment(); c != nil {
				functionComments = append(functionComments, *c)
			}

			p.expectSeparator(false, false, "Expected ',' between parameters")
		}

		// The return type is optional: a '{' (or newline before it) means the
		// function implicitly returns Void, so only call the reporting
		// parseType when a type must follow. Recovery must stop before '{'
		// because the next brace is the function body, not a type shape.
		var returnType DeclaredType = nil
		if !p.check(left_brace) && !p.check(new_line) {
			returnType = p.parseType()
			if returnType == nil {
				p.synchronizeToTokens(left_brace, new_line)
			}
		}

		statements, err := p.block()
		if err != nil {
			return nil, err
		}

		if name == "" {
			return &AnonymousFunction{
				Parameters: params,
				ReturnType: returnType,
				Body:       statements,
				Comments:   functionComments,
				Location: Location{
					Start: Point{Row: keyword.line, Col: keyword.column},
					End:   Point{Row: p.previous().line, Col: p.previous().column},
				},
			}, nil
		}

		fnDef := &FunctionDeclaration{
			Private:    private,
			Mutates:    asMethod && mutates,
			IsTest:     isTest,
			Parameters: params,
			ReturnType: returnType,
			Body:       statements,
			Comments:   functionComments, // Add collected comments
			Location: Location{
				Start: Point{Row: keyword.line, Col: keyword.column},
				End:   Point{Row: p.previous().line, Col: p.previous().column},
			},
		}

		fnDef.NameLocation = nameLocation

		switch name := name.(type) {
		case string:
			fnDef.Name = name
			return fnDef, nil
		case *StaticProperty:
			return &StaticFunctionDeclaration{
				FunctionDeclaration: *fnDef,
				Path:                *name,
			}, nil
		}
	}

	return p.structInstance()
}

func (p *parser) structInstance() (Expression, error) {
	return p.structInstanceOr(p.iterRange)
}

// structInstanceOr parses a struct literal when one starts here, and
// otherwise parses the expression with fallback.
func (p *parser) structInstanceOr(fallback func() (Expression, error)) (Expression, error) {
	if p.disallowStructInstance {
		return fallback()
	}
	// We are in a struct-allowing value position; let a nested `mut <operand>`
	// pick up struct-literal operands in all forms. (#285)
	prevAllowed := p.structOperandAllowed
	p.structOperandAllowed = true
	defer func() { p.structOperandAllowed = prevAllowed }()
	index := p.index
	static := p.parseStaticPath()
	if static != nil {
		// go back 1 so the last identifier can be checked as starting the below expression
		p.index = p.index - 1
	}

	if instance, ok, err := p.tryGenericStructInstance(index, static); ok || err != nil {
		return instance, err
	}

	if p.check(identifier, left_brace) {
		if p.peek().text == "unsafe" {
			p.index = index
			return fallback()
		}
		if !p.check(identifier) {
			p.addError(p.peek(), "Expected struct name")
			// No anonymous structs - skip this struct instantiation attempt
			p.index = index // Reset to original position
			return nil, nil
		}
		nameToken := p.advance()

		if !p.check(left_brace) {
			p.addError(p.peek(), "Expected '{'")
			// Missing brace means this isn't a struct instantiation - skip
			p.index = index // Reset to original position
			return nil, nil
		}

		name := &Identifier{
			Name: nameToken.text,
			Location: Location{
				Start: Point{Row: nameToken.line, Col: nameToken.column},
				End:   Point{Row: nameToken.line, Col: nameToken.column + len(nameToken.text)},
			},
		}
		instance, err := p.parseStructFields(name)
		if err != nil {
			return nil, err
		}

		if static != nil {
			static.Property = instance
			static.Location.End = instance.GetLocation().End
			return static, nil
		}

		return instance, nil
	} else {
		// rewind after static parsing
		p.index = index
	}

	return fallback()
}

// tryGenericStructInstance speculatively parses a struct instantiation with
// call-site type arguments, such as Name<Str>{...} or pkg::Name<ui::Theme>{...}.
// It commits only when the type arguments are followed by '>' and '{', so
// comparison chains like a < b are left untouched. On failure it rewinds to
// index and reports ok=false.
func (p *parser) tryGenericStructInstance(index int, static *StaticProperty) (Expression, bool, error) {
	if !p.check(identifier, less_than) || p.check(identifier, less_than, less_than) || !adjacent(p.peek().getLocation(), &p.tokens[p.index+1]) {
		return nil, false, nil
	}

	savedErrorCount := len(p.errors)
	nameToken := p.advance()
	p.advance() // consume the '<'
	typeArgs, typeArgsOK := p.parseCallTypeArguments()

	// Commit when the `>` `{` shape is clear, even if the type arguments had
	// diagnostics, mirroring tryStaticGenericFunctionCall's recovery policy.
	hasTypeArgsOrErrors := len(typeArgs) > 0 || len(p.errors) > savedErrorCount
	hasGenericStructShape := typeArgsOK && hasTypeArgsOrErrors && p.check(greater_than, left_brace)
	if !hasGenericStructShape {
		p.index = index
		p.errors = p.errors[:savedErrorCount]
		return nil, false, nil
	}
	p.advance() // consume the '>'

	name := &Identifier{
		Name: nameToken.text,
		Location: Location{
			Start: Point{Row: nameToken.line, Col: nameToken.column},
			End:   Point{Row: nameToken.line, Col: nameToken.column + len(nameToken.text)},
		},
	}
	instance, err := p.parseStructFields(name)
	if err != nil {
		return nil, true, err
	}
	instance.TypeArgs = typeArgs

	if static != nil {
		static.Property = instance
		static.Location.End = instance.GetLocation().End
		return static, true, nil
	}
	return instance, true, nil
}

// parseStructInstantiationFromIdentifier parses a struct instantiation given an identifier.
// This is called from call() when we encounter Name { ... } in expressions.
func (p *parser) parseStructInstantiationFromIdentifier(name *Identifier) (Expression, error) {
	if !p.check(left_brace) {
		return name, nil
	}
	return p.parseStructFields(name)
}

// parseStructFields parses the field definitions within a struct instantiation.
// Assumes the opening { is about to be consumed. The struct name must be provided.
func (p *parser) parseStructFields(name *Identifier) (*StructInstance, error) {
	p.advance() // consume the '{'
	instance := &StructInstance{
		Name:       *name,
		Properties: []StructValue{},
		Location: Location{
			Start: name.GetLocation().Start,
		},
	}

	p.match(new_line)

	for !p.match(right_brace) {
		// Stop at end of input so a missing '}' cannot loop forever (issue #349).
		if p.isAtEnd() {
			p.addError(p.peek(), "Expected '}' to close struct literal")
			break
		}
		// Parse and collect comments between properties
		if c := p.parseInlineComment(); c != nil {
			instance.Comments = append(instance.Comments, *c)
			p.match(new_line)
			continue
		}

		// Skip standalone newlines
		if p.match(new_line) {
			continue
		}

		propToken := p.consumeVariableName("Expected name")
		shorthand := propToken.kind == identifier && (p.check(comma) || p.check(new_line) || p.check(comment) || p.check(right_brace))

		var val Expression
		if shorthand {
			val = &Identifier{Location: propToken.getLocation(), Name: propToken.text}
		} else {
			if !p.check(colon) {
				p.addError(p.peek(), "Expected ':' after field name - assuming it")
				// Continue parsing without consuming colon - assume it was meant to be there
			} else {
				p.advance() // consume the ':'
			}

			var err error
			val, err = p.parseExpression()
			if err != nil {
				return nil, err
			}
		}
		propLocation := propToken.getLocation()
		if val != nil {
			propLocation.End = val.GetLocation().End
		}
		instance.Properties = append(instance.Properties, StructValue{
			Location:  propLocation,
			Name:      Identifier{Location: propToken.getLocation(), Name: propToken.text},
			Value:     val,
			Shorthand: shorthand,
		})

		// Check for inline comment after property
		if c := p.parseInlineComment(); c != nil {
			instance.Comments = append(instance.Comments, *c)
		}

		p.expectSeparator(false, true, "Expected ',' between fields")
		p.match(new_line)
	}
	instance.Location.End = Point{Row: p.previous().line, Col: p.previous().column}

	return instance, nil
}

func (p *parser) forInIterable() (Expression, error) {
	const noCatchError = "Try catch handlers are not allowed in for-in iterables; handle the error before the loop"
	start, err := p.try(false, noCatchError)
	if err != nil {
		return nil, err
	}

	if p.match(dot_dot) {
		end, err := p.try(false, noCatchError)
		if err != nil {
			return nil, err
		}

		return &RangeExpression{
			Location: Location{
				Start: start.GetLocation().Start,
				End:   end.GetLocation().End,
			},
			Start: start,
			End:   end,
		}, nil
	}

	return start, nil
}

func (p *parser) iterRange() (Expression, error) {
	start, err := p.or()
	if err != nil {
		return nil, err
	}

	if p.match(dot_dot) {
		end, err := p.or()
		if err != nil {
			return nil, err
		}

		return &RangeExpression{
			Location: Location{
				Start: start.GetLocation().Start,
				End:   end.GetLocation().End,
			},
			Start: start,
			End:   end,
		}, nil
	}

	return start, nil
}

func (p *parser) or() (Expression, error) {
	left, err := p.and()
	if err != nil {
		return nil, err
	}

	if p.match(or) {
		right, err := p.or()
		if err != nil {
			return nil, err
		}
		return &BinaryExpression{
			Location: Location{
				Start: left.GetLocation().Start,
				End:   right.GetLocation().End,
			},
			Operator: Or,
			Left:     left,
			Right:    right,
		}, nil
	}
	return left, nil
}

func (p *parser) and() (Expression, error) {
	left, err := p.comparison()
	if err != nil {
		return nil, err
	}
	if p.match(and) {
		right, err := p.and()
		if err != nil {
			return nil, err
		}
		return &BinaryExpression{
			Location: Location{
				Start: left.GetLocation().Start,
				End:   right.GetLocation().End,
			},
			Operator: And,
			Left:     left,
			Right:    right,
		}, nil
	}
	return left, nil
}

func (p *parser) comparison() (Expression, error) {
	left, err := p.addition()
	if err != nil {
		return nil, err
	}

	// Check if first token is a comparison operator
	if !p.match(greater_than, greater_than_equal, less_than, less_than_equal, equal_equal, bang_equal) {
		return left, nil
	}

	// Parse first comparison
	opToken := p.previous()
	var operator Operator
	switch opToken.kind {
	case greater_than:
		operator = GreaterThan
	case greater_than_equal:
		operator = GreaterThanOrEqual
	case less_than:
		operator = LessThan
	case less_than_equal:
		operator = LessThanOrEqual
	case equal_equal:
		operator = Equal
	case bang_equal:
		operator = NotEqual
	}

	right, err := p.addition()
	if err != nil {
		return nil, err
	}

	// Check for chained comparisons (is the next token also a comparison operator?)
	comparisonOps := []kind{greater_than, greater_than_equal, less_than, less_than_equal, equal_equal, bang_equal}
	if slices.Contains(comparisonOps, p.peek().kind) {
		// This is a chained comparison
		operands := []Expression{left, right}
		operators := []Operator{operator}
		startLoc := left.GetLocation().Start

		// Keep consuming comparison operators and operands
		for slices.Contains(comparisonOps, p.peek().kind) {
			if !p.match(greater_than, greater_than_equal, less_than, less_than_equal, equal_equal, bang_equal) {
				break
			}

			opToken := p.previous()
			var op Operator
			switch opToken.kind {
			case greater_than:
				op = GreaterThan
			case greater_than_equal:
				op = GreaterThanOrEqual
			case less_than:
				op = LessThan
			case less_than_equal:
				op = LessThanOrEqual
			case equal_equal:
				op = Equal
			case bang_equal:
				op = NotEqual
			}

			nextRight, err := p.addition()
			if err != nil {
				return nil, err
			}

			operands = append(operands, nextRight)
			operators = append(operators, op)
		}

		return &ChainedComparison{
			Location: Location{
				Start: startLoc,
				End:   operands[len(operands)-1].GetLocation().End,
			},
			Operands:  operands,
			Operators: operators,
		}, nil
	}

	// Single comparison
	return &BinaryExpression{
		Location: Location{
			Start: left.GetLocation().Start,
			End:   right.GetLocation().End,
		},
		Operator: operator,
		Left:     left,
		Right:    right,
	}, nil
}

// addition parses the additive level of Go's precedence ladder, which also
// holds `|` and `^` (ADR 0080).
func (p *parser) addition() (Expression, error) {
	left, err := p.multiplication()
	if err != nil {
		return nil, err
	}

	for {
		operator, ok := p.matchAdditiveOperator()
		if !ok {
			return left, nil
		}
		right, err := p.multiplication()
		if err != nil {
			return nil, err
		}
		left = &BinaryExpression{
			Location: Location{
				Start: left.GetLocation().Start,
				End:   right.GetLocation().End,
			},
			Operator: operator,
			Left:     left,
			Right:    right,
		}
	}
}

func (p *parser) matchAdditiveOperator() (Operator, bool) {
	switch p.peek().kind {
	case plus:
		p.advance()
		return Plus, true
	case minus:
		p.advance()
		return Minus, true
	case caret:
		p.advance()
		return BitXor, true
	case pipe:
		// `||` is left for reportStrayToken, which suggests `or`.
		if p.adjacentTokens(p.index, pipe) {
			return InvalidOp, false
		}
		p.advance()
		return BitOr, true
	}
	return InvalidOp, false
}

// multiplication parses the multiplicative level of Go's precedence ladder,
// which also holds `&`, `<<` and `>>` (ADR 0080).
func (p *parser) multiplication() (Expression, error) {
	left, err := p.unary()
	if err != nil {
		return nil, err
	}
	for {
		operator, ok := p.matchMultiplicativeOperator()
		if !ok {
			return left, nil
		}
		right, err := p.unary()
		if err != nil {
			return nil, err
		}
		left = &BinaryExpression{
			Location: Location{
				Start: left.GetLocation().Start,
				End:   right.GetLocation().End,
			},
			Operator: operator,
			Left:     left,
			Right:    right,
		}
	}
}

func (p *parser) matchMultiplicativeOperator() (Operator, bool) {
	switch p.peek().kind {
	case star:
		p.advance()
		return Multiply, true
	case slash:
		p.advance()
		return Divide, true
	case percent:
		p.advance()
		return Modulo, true
	case ampersand:
		// `&&` and `&mut` are left for reportStrayToken; `a & &b` (spaced) is
		// an and with an address-of operand.
		if p.adjacentTokens(p.index, ampersand) || p.check(ampersand, mut) {
			return InvalidOp, false
		}
		p.advance()
		return BitAnd, true
	case less_than:
		// `<<` is two adjacent `<` tokens, so type arguments never see it.
		if !p.adjacentTokens(p.index, less_than) {
			return InvalidOp, false
		}
		p.advance()
		p.advance()
		return ShiftLeft, true
	case greater_than:
		// `>>` is two adjacent `>` tokens, so `List<List<Int>>` still closes
		// one type argument list per token.
		if !p.adjacentTokens(p.index, greater_than) {
			return InvalidOp, false
		}
		first := p.advance()
		p.advance()
		if p.adjacentTokens(p.index-1, greater_than) {
			third := p.advance()
			p.errors = append(p.errors, ParseError{
				Location: Location{Start: first.getLocation().Start, End: Point{Row: third.line, Col: third.column}},
				Message:  "Ard has no '>>>' operator; shift an unsigned value for a logical shift",
			})
		}
		return ShiftRight, true
	}
	return InvalidOp, false
}

// adjacentTokens reports whether the token after index i has the given kind
// and directly follows it with no space.
func (p *parser) adjacentTokens(i int, next kind) bool {
	if i+1 >= len(p.tokens) || p.tokens[i+1].kind != next {
		return false
	}
	return adjacent(p.tokens[i].getLocation(), &p.tokens[i+1])
}

// addressOfOperand parses the operand of `&` or `&mut`. The operator binds
// like other prefix unary operators: postfix operations belong to the
// operand, while binary operators apply to the resulting pointer. In a value
// position, a struct literal is parsed in every form (`&mut Name{}`,
// `&mut pkg::Name{}`, generic literals); call()'s inline detection only sees
// non-empty `Name{ field: ... }` on a bare identifier. In subject positions
// (if/while/for/match) a following `{ ... }` is a block, not a struct. (#285)
func (p *parser) addressOfOperand() (Expression, error) {
	if p.structOperandAllowed {
		return p.structInstanceOr(p.unary)
	}
	return p.unary()
}

// legacyMutRefOperand parses the operand of the removed `mut <operand>`
// expression, preserving its original broad precedence, so the checker can
// reject the whole expression.
func (p *parser) legacyMutRefOperand() (Expression, error) {
	if p.structOperandAllowed {
		return p.structInstance()
	}
	return p.unary()
}

func (p *parser) unary() (Expression, error) {
	if p.match(tilde) {
		return p.finishPrefixOperator(BitNot)
	}
	if p.check(caret) || p.check(bang) || p.check(pipe) {
		// Go spells bitwise not `^x`, C and Rust spell negation `!x`, and a
		// stray `|` cannot start an expression. Report and recover.
		stray := p.advance()
		var message string
		operator := BitNot
		switch stray.kind {
		case caret:
			message = "Unexpected '^'; use '~' for bitwise not"
		case bang:
			message = "Unexpected '!'; use 'not' for logical not or '~' for bitwise not"
			operator = Not
		default:
			message = "Unexpected '|'; expected an expression"
		}
		location := stray.getLocation()
		location.End = location.Start
		if stray.kind == pipe && p.check(pipe) && adjacent(location, p.peek()) {
			// `||`: both bars are skipped together.
			p.advance()
		}
		// A list item or argument starting at a stray `||` was already
		// reported by reportStrayToken.
		if n := len(p.errors); n == 0 || p.errors[n-1].Location.Start != location.Start {
			p.errors = append(p.errors, ParseError{Location: location, Message: message})
		}
		if stray.kind == pipe {
			return p.unary()
		}
		return p.finishPrefixOperator(operator)
	}
	if p.match(ampersand) {
		ampersandToken := p.previous()
		writable := p.match(mut)
		operand, err := p.addressOfOperand()
		if err != nil {
			return nil, err
		}
		return &MutRef{
			Location: Location{
				Start: ampersandToken.getLocation().Start,
				End:   operand.GetLocation().End,
			},
			Operand:   operand,
			Ampersand: true,
			ReadOnly:  !writable,
		}, nil
	}
	if p.match(mut) {
		mutToken := p.previous()
		operand, err := p.legacyMutRefOperand()
		if err != nil {
			return nil, err
		}
		return &MutRef{
			Location: Location{
				Start: mutToken.getLocation().Start,
				End:   operand.GetLocation().End,
			},
			Operand: operand,
		}, nil
	}
	if p.match(minus, not) {
		opToken := p.previous()
		if opToken.kind == not {
			previousDisallowStructInstance := p.disallowStructInstance
			p.disallowStructInstance = true
			operand, err := p.parseExpression()
			p.disallowStructInstance = previousDisallowStructInstance
			if err != nil {
				return nil, err
			}
			return &UnaryExpression{
				Location: Location{
					Start: opToken.getLocation().Start,
					End:   operand.GetLocation().End,
				},
				Operator: Not,
				Operand:  operand,
			}, nil
		} else {
			operand, err := p.unary()
			if err != nil {
				return nil, err
			}
			return &UnaryExpression{
				Location: Location{
					Start: opToken.getLocation().Start,
					End:   operand.GetLocation().End,
				},
				Operator: Minus,
				Operand:  operand,
			}, nil
		}
	}
	return p.memberAccess()
}

// finishPrefixOperator parses the operand of the prefix operator just
// consumed. It binds like unary minus.
func (p *parser) finishPrefixOperator(operator Operator) (Expression, error) {
	opToken := p.previous()
	operand, err := p.unary()
	if err != nil {
		return nil, err
	}
	return &UnaryExpression{
		Location: Location{
			Start: opToken.getLocation().Start,
			End:   operand.GetLocation().End,
		},
		Operator: operator,
		Operand:  operand,
	}, nil
}

func (p *parser) memberAccess() (Expression, error) {
	expr, err := p.call()
	if err != nil {
		return nil, err
	}

	for {
		if p.check(left_paren) {
			expr, err = p.finishCall(expr)
			if err != nil {
				return nil, err
			}
			continue
		}
		// An index touches what it indexes: `xs[i]`. A list after a space,
		// or at the start of the next line, is not an index.
		if p.check(left_bracket) && adjacent(expr.GetLocation(), p.peek()) {
			p.advance()
			p.skipNewlines()
			index, err := p.parseExpression()
			if err != nil {
				return nil, err
			}
			p.skipNewlines()
			if !p.match(right_bracket) {
				p.addError(p.peek(), "Expected ']' after index")
				return expr, nil
			}
			expr = &IndexAccess{
				Location: Location{
					Start: expr.GetLocation().Start,
					End:   Point{Row: p.previous().line, Col: p.previous().column},
				},
				Target: expr,
				Index:  index,
			}
			continue
		}

		// Allow dot-chaining across newlines: skip newlines and check for a
		// leading dot, but restore position if the next non-newline token
		// isn't a dot (so we don't swallow newlines that act as statement
		// terminators).
		savedIndex := p.index
		p.skipNewlines()
		if !p.match(dot, colon_colon) {
			p.index = savedIndex
			break
		}

		if p.previous().kind == dot {
			dotToken := p.previous()
			if p.check(star) && adjacent(dotToken.getLocation(), p.peek()) {
				operatorToken := p.advance()
				operatorLocation := Location{
					Start: Point{Row: dotToken.line, Col: dotToken.column},
					End:   Point{Row: operatorToken.line, Col: operatorToken.column},
				}
				expr = &Deref{
					Location: Location{
						Start: expr.GetLocation().Start,
						End:   operatorLocation.End,
					},
					Operand:          expr,
					OperatorLocation: operatorLocation,
				}
				continue
			}

			memberToken := p.peek()
			validName := p.atMemberName()
			errorCount := len(p.errors)
			call, err := p.memberCall()
			if err != nil {
				return nil, err
			}
			if !validName {
				p.reportInvalidMember(memberToken, errorCount, invalidInstanceMemberMessage(expr, memberToken))
				continue
			}

			switch prop := call.(type) {
			case *Identifier:
				expr = &InstanceProperty{
					Target:   expr,
					Property: *prop,
					Location: Location{
						Start: expr.GetLocation().Start,
						End:   prop.GetLocation().End,
					},
				}
			case *FunctionCall:
				expr = &InstanceMethod{
					Target: expr,
					Method: *prop,
					Location: Location{
						Start: expr.GetLocation().Start,
						End:   prop.GetLocation().End,
					},
				}
			default:
				p.reportInvalidMember(memberToken, errorCount, invalidInstanceMemberMessage(expr, memberToken))
			}
		} else {
			if staticCall, ok, err := p.tryStaticGenericFunctionCall(expr); err != nil {
				return nil, err
			} else if ok {
				expr = staticCall
			} else {
				memberToken := p.peek()
				validName := p.atMemberName()
				errorCount := len(p.errors)
				call, err := p.memberCall()
				if err != nil {
					return nil, err
				}
				if !validName {
					p.reportInvalidMember(memberToken, errorCount, invalidStaticMemberMessage)
					continue
				}

				switch prop := call.(type) {
				case *Identifier:
					expr = &StaticProperty{
						Location: Location{
							Start: expr.GetLocation().Start,
							End:   prop.GetLocation().End,
						},
						Target:   expr,
						Property: prop,
					}
				case *FunctionCall:
					expr = &StaticFunction{
						Location: Location{
							Start: expr.GetLocation().Start,
							End:   prop.GetLocation().End,
						},
						Target:   expr,
						Function: *prop,
					}
				default:
					p.reportInvalidMember(memberToken, errorCount, invalidStaticMemberMessage)
				}
			}
		}
	}
	return expr, nil
}

func (p *parser) memberCall() (Expression, error) {
	restore := p.normalizeMemberName()
	defer restore()
	return p.call()
}

// atMemberName reports whether the next token can name a member after `.` or
// `::`. Keywords count, as normalizeMemberName reclassifies them there.
func (p *parser) atMemberName() bool {
	next := p.peek()
	return next != nil && (next.kind == identifier || p.isKeyword(next.kind))
}

// reportInvalidMember reports a member after `.` or `::` that is not a name.
// Errors raised at the member token while memberCall consumed it (such as
// "Unexpected token" for a missing member) say the same thing less clearly,
// so they are replaced; errors elsewhere in the consumed input are kept.
func (p *parser) reportInvalidMember(member *token, errorCount int, msg string) {
	var at Point
	if member != nil {
		at = member.getLocation().Start
	}
	kept := p.errors[:errorCount]
	for _, err := range p.errors[errorCount:] {
		if member == nil || err.Location.Start != at {
			kept = append(kept, err)
		}
	}
	p.errors = kept
	p.addError(member, msg)
}

const invalidStaticMemberMessage = "Expected a name after '::'"

// invalidInstanceMemberMessage describes a member after `.` that is not a
// name. memberCall still parses whatever primary expression is there, to
// recover, but it is reported rather than silently dropped (#606). A number
// gets a tuple hint, since that is how positional access is spelled
// elsewhere; tuples are read by destructuring or `match` (ADR 0077).
func invalidInstanceMemberMessage(receiver Expression, member *token) string {
	const expected = "Expected a field or method name after '.'"
	if member == nil || member.kind != number {
		return expected
	}
	tuple := "tuple"
	if id, ok := receiver.(*Identifier); ok {
		tuple = id.Name
	}
	return fmt.Sprintf("%s; Ard has no positional access like `.%s`. Read a tuple by destructuring it (`let first, second = %s`) or with `match`", expected, member.text, tuple)
}

func (p *parser) tryStaticGenericFunctionCall(target Expression) (Expression, bool, error) {
	restore := p.normalizeMemberName()
	defer restore()

	if !p.check(identifier, less_than) || p.check(identifier, less_than, less_than) || !adjacent(p.peek().getLocation(), &p.tokens[p.index+1]) {
		return nil, false, nil
	}

	savedIndex := p.index
	savedErrorCount := len(p.errors)

	funcName := p.advance()
	p.advance() // consume the '<'
	typeArgs, typeArgsOK := p.parseCallTypeArguments()

	hasTypeArgsOrErrors := len(typeArgs) > 0 || len(p.errors) > savedErrorCount
	hasGreaterThenCall := p.check(greater_than) && p.index+1 < len(p.tokens) && p.tokens[p.index+1].kind == left_paren && hasTypeArgsOrErrors
	missingGreaterBeforeCall := !p.check(greater_than) && p.check(left_paren) && (hasUnambiguousCallTypeArgs(typeArgs) || len(p.errors) > savedErrorCount)
	if !typeArgsOK || (!hasGreaterThenCall && !missingGreaterBeforeCall) {
		p.index = savedIndex
		p.errors = p.errors[:savedErrorCount]
		return nil, false, nil
	}

	if hasGreaterThenCall {
		p.advance() // consume the '>'
	} else {
		p.addError(p.peek(), "Expected '>' after type arguments")
	}
	p.advance() // consume the '('
	p.match(new_line)
	args, argComments, err := p.parseFunctionArguments()
	if err != nil {
		return nil, true, err
	}

	if !p.check(right_paren) {
		p.addError(p.peek(), "Expected ')' to close function call")
		p.synchronizeToTokens(right_paren)
		if !p.check(right_paren) {
			return &StaticFunction{
				Location: Location{
					Start: target.GetLocation().Start,
					End:   Point{Row: funcName.line, Col: funcName.column},
				},
				Target: target,
				Function: FunctionCall{
					Name:     funcName.text,
					TypeArgs: typeArgs,
					Args:     args,
					Comments: argComments,
					Location: Location{
						Start: target.GetLocation().Start,
						End:   Point{Row: funcName.line, Col: funcName.column},
					},
				},
			}, true, nil
		}
	}
	p.advance() // consume the ')'

	return &StaticFunction{
		Location: Location{
			Start: target.GetLocation().Start,
			End:   Point{Row: p.previous().line, Col: p.previous().column},
		},
		Target: target,
		Function: FunctionCall{
			Name:     funcName.text,
			TypeArgs: typeArgs,
			Args:     args,
			Comments: argComments,
			Location: Location{
				Start: Point{Row: funcName.line, Col: funcName.column},
				End:   Point{Row: p.previous().line, Col: p.previous().column},
			},
		},
	}, true, nil
}

func (p *parser) normalizeMemberName() func() {
	if !p.isKeyword(p.peek().kind) {
		return func() {}
	}

	// A member name is unambiguous after `.` or `::`. Reclassify only that
	// token so keywords in call arguments retain their normal meaning.
	index := p.index
	keyword := p.tokens[index]
	p.tokens[index].kind = identifier
	p.tokens[index].text = string(keyword.kind)
	return func() { p.tokens[index] = keyword }
}

// parseCallTypeArguments parses the type arguments after a call's `<`. ok is
// false when a `<...>` list nested in them does not parse cleanly as types,
// as in `a<b<1>>(c)`: the outer `<` is then a comparison and the caller
// rewinds. Errors at the top level are kept so a clear call shape such as
// `f<fn(1)>(x)` still reports them.
func (p *parser) parseCallTypeArguments() (typeArgs []DeclaredType, ok bool) {
	wasInCallTypeArguments := p.inCallTypeArguments
	hadNestedFailure := p.nestedCallTypeArgsFailed
	p.inCallTypeArguments = true
	p.nestedCallTypeArgsFailed = false
	defer func() {
		ok = !p.nestedCallTypeArgsFailed
		p.inCallTypeArguments = wasInCallTypeArguments
		p.nestedCallTypeArgsFailed = hadNestedFailure
	}()

	typeArgs = []DeclaredType{}
	if p.check(greater_than) {
		p.addError(p.peek(), "Expected type argument")
		return typeArgs, true
	}

	for {
		if p.check(greater_than) {
			p.addError(p.peek(), "Expected type argument")
			break
		}
		typeArg := p.parseType()
		if typeArg == nil {
			p.recoverFromBadType()
			if !p.match(comma) {
				break
			}
			continue
		}
		typeArgs = append(typeArgs, typeArg)
		if !p.match(comma) {
			break
		}
	}
	return typeArgs, true
}

func hasUnambiguousCallTypeArgs(typeArgs []DeclaredType) bool {
	if len(typeArgs) == 0 {
		return false
	}
	for _, typeArg := range typeArgs {
		if !isUnambiguousCallTypeArg(typeArg) {
			return false
		}
	}
	return true
}

func hasFunctionTypeCallTypeArgs(typeArgs []DeclaredType) bool {
	if len(typeArgs) == 0 {
		return false
	}
	for _, typeArg := range typeArgs {
		if _, ok := typeArg.(*FunctionType); !ok {
			return false
		}
	}
	return true
}

func isUnambiguousCallTypeArg(typeArg DeclaredType) bool {
	switch ty := typeArg.(type) {
	case *IntType, *FloatType, *StringType, *BooleanType, *VoidType, *GenericType, *FunctionType, *List, *Map, *ResultType, *MutableType:
		return true
	case *CustomType:
		return strings.Contains(ty.Name, "::") || startsUppercase(ty.Name) || len(ty.TypeArgs) > 0
	default:
		return false
	}
}

func startsUppercase(name string) bool {
	return len(name) > 0 && name[0] >= 'A' && name[0] <= 'Z'
}

func (p *parser) call() (Expression, error) {
	expr, err := p.primary()
	if err != nil {
		return nil, err
	}

	// Additional calls are consumed by memberAccess's postfix loop, allowing
	// left-to-right chains such as reference.*() and foo()().

	// Check if it's a function call with potential type arguments
	// Only parse as type arguments if we have an identifier followed by <
	_, isIdentifier := expr.(*Identifier)

	// Type arguments never start with `<` or a number, so `a<<b` is a shift
	// and `a<1` a comparison. A nested generic such as `f<Box<Int>>(x)` is
	// tried like any other type argument; parseCallTypeArguments rejects it
	// when the nested list is not made of types (`a<b<1>>(c)`).
	if isIdentifier && p.check(less_than) && !p.check(less_than, number) && !p.check(less_than, less_than) && adjacent(expr.GetLocation(), p.peek()) {
		// Look ahead to see if this is a type argument or a comparison
		p.advance() // consume the '<'

		// Save position and errors so we can rewind if this isn't a type argument
		savedIndex := p.index
		savedErrorCount := len(p.errors)

		// Try to parse type arguments
		typeArgs, typeArgsOK := p.parseCallTypeArguments()

		// If type arguments are followed by a call, this is a generic call. Keep
		// type diagnostics when the call shape is otherwise clear, including recovery
		// for a missing '>' before the argument list.
		hasTypeArgsOrErrors := len(typeArgs) > 0 || len(p.errors) > savedErrorCount
		hasGreaterThenCall := p.check(greater_than) && p.index+1 < len(p.tokens) && p.tokens[p.index+1].kind == left_paren && hasTypeArgsOrErrors
		missingGreaterBeforeCall := !p.check(greater_than) && p.check(left_paren) && hasFunctionTypeCallTypeArgs(typeArgs)
		if typeArgsOK && (hasGreaterThenCall || missingGreaterBeforeCall) {
			if hasGreaterThenCall {
				p.advance() // consume the '>'
			} else {
				p.addError(p.peek(), "Expected '>' after type arguments")
			}

			// If a left parenthesis follows, this is definitely a generic function call
			if p.check(left_paren) {
				// Parse arguments
				if !p.check(left_paren) {
					p.addError(p.peek(), "Expected '(' after type arguments")
					p.synchronizeToTokens(left_paren)
					if !p.check(left_paren) {
						// Could not find '(', skip this function call
						return nil, nil
					}
				}
				p.advance() // consume the '('

				args, argComments, err := p.parseFunctionArguments()
				if err != nil {
					return nil, err
				}

				if !p.check(right_paren) {
					p.addError(p.peek(), "Expected ')' to close function call")
					p.synchronizeToTokens(right_paren)
					if !p.check(right_paren) {
						// Could not find ')', return partial function call
						return &FunctionCall{
							Name:     expr.(*Identifier).Name,
							TypeArgs: typeArgs,
							Args:     args,
							Comments: argComments,
							Location: Location{
								Start: expr.GetLocation().Start,
								End:   Point{Row: p.previous().line, Col: p.previous().column},
							},
						}, nil
					}
				}
				p.advance() // consume the ')'

				return &FunctionCall{
					Name:     expr.(*Identifier).Name,
					TypeArgs: typeArgs,
					Args:     args,
					Comments: argComments,
					Location: Location{
						Start: expr.GetLocation().Start,
						End:   Point{Row: p.previous().line, Col: p.previous().column},
					},
				}, nil
			}
		}

		// Rewind if this wasn't a type argument
		p.index = savedIndex - 1 // go back to before the '<'
		p.errors = p.errors[:savedErrorCount]
	}

	// Check for struct instantiation syntax: Name { field: value, ... }
	// Only parse as struct if we see { followed by optional newline, then identifier, then colon
	if idExpr, isIdentifier := expr.(*Identifier); isIdentifier && p.check(left_brace) {
		// Look ahead to distinguish from match/if blocks: struct has { identifier : pattern
		savedIndex := p.index
		p.advance() // consume {
		p.match(new_line)
		isStructInstance := p.check(identifier) && p.peek().text != "_"
		// Additional check: if it's an identifier followed by colon, it's definitely a struct field
		if isStructInstance && p.index+1 < len(p.tokens) {
			nextAfterID := p.tokens[p.index+1]
			if nextAfterID.kind != colon {
				// Not a struct field assignment, so not a struct instantiation
				isStructInstance = false
			}
		}
		p.index = savedIndex // rewind

		if isStructInstance {
			return p.parseStructInstantiationFromIdentifier(idExpr)
		}
	}

	if p.check(left_paren) {
		return p.finishCall(expr)
	}

	return expr, nil
}

func (p *parser) finishCall(callee Expression) (Expression, error) {
	p.advance() // consume '('
	p.match(new_line)
	args, argComments, err := p.parseFunctionArguments()
	if err != nil {
		return nil, err
	}

	callEnd := Point{Row: p.previous().line, Col: p.previous().column}
	if !p.check(right_paren) {
		p.addError(p.peek(), "Expected ')' to close function call")
		p.synchronizeToTokens(right_paren)
		if !p.check(right_paren) {
			return functionCallForCallee(callee, nil, args, argComments, Location{
				Start: callee.GetLocation().Start,
				End:   callEnd,
			}), nil
		}
	}
	p.advance() // consume ')'

	return functionCallForCallee(callee, nil, args, argComments, Location{
		Start: callee.GetLocation().Start,
		End:   Point{Row: p.previous().line, Col: p.previous().column},
	}), nil
}

func functionCallForCallee(callee Expression, typeArgs []DeclaredType, args []Argument, comments []Comment, location Location) Expression {
	if id, ok := callee.(*Identifier); ok {
		return &FunctionCall{
			Name:     id.Name,
			TypeArgs: typeArgs,
			Args:     args,
			Comments: comments,
			Location: location,
		}
	}
	return &FunctionValueCall{
		Callee:   callee,
		TypeArgs: typeArgs,
		Args:     args,
		Comments: comments,
		Location: location,
	}
}

func (p *parser) primary() (Expression, error) {
	if p.check(identifier, left_brace) && p.peek().text == "unsafe" {
		startToken := p.advance()
		statements, err := p.block()
		if err != nil {
			return nil, err
		}
		end := startToken.getLocation().End
		if previous := p.previous(); previous != nil {
			end = previous.getLocation().End
		}
		return &UnsafeBlock{
			Location: Location{
				Start: startToken.getLocation().Start,
				End:   end,
			},
			Statements: statements,
		}, nil
	}
	if p.match(number) {
		tok := p.previous()
		return &NumLiteral{
			Value:    tok.text,
			Location: tok.getLocation(),
		}, nil
	}
	if p.match(string_) {
		return p.string()
	}
	if p.match(rune_) {
		tok := p.previous()
		if tok.err != "" {
			p.addError(tok, tok.err)
		}
		return &RuneLiteral{
			Value:    tok.text,
			Location: tok.getLocation(),
		}, nil
	}
	if p.match(true_, false_) {
		tok := p.previous()
		return &BoolLiteral{
			Value:    tok.text == "true",
			Location: tok.getLocation(),
		}, nil
	}
	if p.match(identifier) {
		tok := p.previous()
		return &Identifier{
			Name:     tok.text,
			Location: tok.getLocation(),
		}, nil
	}
	if p.match(left_paren) {
		// Check for empty parentheses (void literal)
		if p.check(right_paren) {
			location := p.previous().getLocation()
			p.advance() // consume the ')'
			return &VoidLiteral{
				Location: location,
			}, nil
		}

		openParen := p.previous()
		leading := p.skipTupleLayout(nil)
		// Grouping parentheses have no node to hold comments, so detach
		// them now, before any comments in the expression inside, to keep
		// their source order.
		mark := len(p.detachedComments)
		p.detachedComments = append(p.detachedComments, leading...)
		expr, err := p.parseExpression()
		if err != nil {
			return nil, err
		}
		if p.startsTupleRest() {
			// A tuple holds its own comments; take them back.
			p.detachedComments = slices.Delete(p.detachedComments, mark, mark+len(leading))
			return p.finishTupleLiteral(openParen, expr, leading)
		}

		if !p.check(right_paren) {
			p.addError(p.peek(), "Expected ')' after expression")
			p.synchronizeToTokens(right_paren)
			if !p.check(right_paren) {
				// Could not find closing paren, return the expression anyway
				return expr, nil
			}
		}
		p.advance() // consume the ')'
		return expr, nil
	}
	if p.match(left_bracket) {
		return p.list()
	}
	if p.match(left_brace) {
		// Block expression: rewind and parse as block
		startToken := p.previous()
		statements, err := p.blockStatements()
		if err != nil {
			return nil, err
		}
		return &BlockExpression{
			Location: Location{
				Start: Point{Row: startToken.line, Col: startToken.column},
				End:   Point{Row: p.previous().line, Col: p.previous().column},
			},
			Statements: statements,
		}, nil
	}
	switch tok := p.peek(); tok.kind {
	// Handle keywords as identifiers when used as variables
	case and, not, or, true_, false_, struct_, enum, impl, trait, fn, let, mut,
		break_, match, while_, for_, use, as, in, if_, else_, type_, private:
		tok := p.advance()
		if tok.text == "" {
			tok.text = string(tok.kind)
		}
		return &Identifier{
			Name:     tok.text,
			Location: tok.getLocation(),
		}, nil
	default:
		peek := p.peek()
		p.addError(peek, fmt.Sprintf("Unexpected token: %s", peek.kind))
		// Advance past the unexpected token to prevent infinite loops
		p.advance()
		return &Identifier{
			Name:     peek.text,
			Location: peek.getLocation(),
		}, nil
	}
}

// skipTupleLayout consumes the new lines and comments that may sit between
// the elements of a parenthesized expression, collecting the comments.
func (p *parser) skipTupleLayout(comments []Comment) []Comment {
	for {
		if c := p.parseInlineComment(); c != nil {
			comments = append(comments, *c)
			continue
		}
		if !p.match(new_line) {
			return comments
		}
	}
}

// startsTupleRest reports whether the parenthesized expression just parsed is
// the first element of a tuple literal: a comma follows it, possibly after a
// trailing comment. A lone expression before `)` stays a grouping.
func (p *parser) startsTupleRest() bool {
	i := p.index
	for p.tokens[i].kind == comment {
		i++
	}
	return p.tokens[i].kind == comma
}

// finishTupleLiteral parses the rest of a tuple literal after its first
// element. Elements are comma separated and may span lines; a trailing comma
// is allowed.
func (p *parser) finishTupleLiteral(openParen *token, first Expression, comments []Comment) (Expression, error) {
	items := []Expression{first}
	for {
		if c := p.parseInlineComment(); c != nil {
			comments = append(comments, *c)
		}
		p.expectSeparator(false, true, "Expected ',' between tuple elements")
		comments = p.skipTupleLayout(comments)
		if p.match(right_paren) {
			break
		}
		if p.isAtEnd() {
			p.addError(p.peek(), "Expected ')' to close tuple")
			break
		}
		item, err := p.parseExpression()
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	if len(items) < 2 {
		p.addError(p.previous(), "A tuple needs at least two elements")
	}
	result := &TupleLiteral{
		Items: items,
		Location: Location{
			Start: openParen.getLocation().Start,
			End:   p.previous().getLocation().End,
		},
	}
	if len(comments) > 0 {
		result.Comments = comments
	}
	return result, nil
}

func (p *parser) list() (Expression, error) {
	startToken := p.previous()
	if p.check(colon) {
		return p.emptyMap(startToken)
	}

	p.match(new_line)

	items := []Expression{}
	comments := []Comment{}
	for !p.match(right_bracket) {
		// Stop at end of input so a missing ']' cannot loop forever (issue #349).
		if p.isAtEnd() {
			p.addError(p.peek(), "Expected ']' to close list")
			break
		}
		// Parse and collect comments
		if c := p.parseInlineComment(); c != nil {
			comments = append(comments, *c)
			p.match(new_line) // consume newline after comment
			continue
		}

		// Skip standalone newlines
		if p.match(new_line) {
			continue
		}

		item, err := p.functionDef(false, false)
		if err != nil {
			return nil, err
		}
		if p.check(colon) {
			// A ':' after the first element makes this a map literal. The
			// element is already parsed as a full expression, so it becomes
			// the first key instead of being parsed again (#581).
			if len(items) == 0 {
				return p.finishMap(startToken, item, comments)
			}
			p.addError(p.peek(), "Unexpected ':' in list literal")
			p.advance() // consume the ':'
			// Skip the would-be value so the list can continue.
			if _, err := p.functionDef(false, false); err != nil {
				return nil, err
			}
		}

		items = append(items, item)

		// Check for inline comment after list element
		if c := p.parseInlineComment(); c != nil {
			comments = append(comments, *c)
		}

		p.expectSeparator(false, true, "Expected ',' between list items")
		p.match(new_line)
	}
	endToken := p.previous()
	result := &ListLiteral{
		Items: items,
		Location: Location{
			Start: startToken.getLocation().Start,
			End:   endToken.getLocation().End,
		},
	}
	if len(comments) > 0 {
		result.Comments = comments
	}
	return result, nil
}

// emptyMap parses the `:]` of an empty map literal `[:]`.
func (p *parser) emptyMap(startToken *token) (Expression, error) {
	node := &MapLiteral{
		Location: startToken.getLocation(),
		Entries:  []MapEntry{},
	}
	p.advance() // consume the ':'
	if !p.match(right_bracket) {
		p.addError(p.peek(), "Expected ']' after ':' in empty map")
		p.synchronizeToTokens(equal, new_line, comma, right_paren)
	}
	node.Location.End = p.previous().getLocation().End
	return node, nil
}

// finishMap parses the rest of a map literal once list() has parsed its first
// key and seen the ':' after it. Keys are full expressions, like values.
func (p *parser) finishMap(startToken *token, firstKey Expression, comments []Comment) (Expression, error) {
	node := &MapLiteral{
		Location: startToken.getLocation(),
		Entries:  []MapEntry{},
		Comments: comments,
	}
	if err := p.mapEntry(node, firstKey); err != nil {
		return nil, err
	}

	for !p.match(right_bracket) {
		// Stop at end of input so a missing ']' cannot loop forever (issue #349).
		if p.isAtEnd() {
			p.addError(p.peek(), "Expected ']' to close map")
			break
		}
		// Parse and collect comments
		if c := p.parseInlineComment(); c != nil {
			node.Comments = append(node.Comments, *c)
			p.match(new_line) // consume newline after comment
			continue
		}

		// Skip standalone newlines
		if p.match(new_line) {
			continue
		}

		key, err := p.functionDef(false, false)
		if err != nil {
			return nil, err
		}
		if err := p.mapEntry(node, key); err != nil {
			return nil, err
		}
	}

	if len(node.Comments) == 0 {
		node.Comments = nil // Keep nil for backward compatibility
	}
	node.Location.End = p.previous().getLocation().End
	return node, nil
}

// mapEntry parses the ':' and value that follow a parsed map key, then the
// separator after the entry.
func (p *parser) mapEntry(node *MapLiteral, key Expression) error {
	if !p.check(colon) {
		p.addError(p.peek(), "Expected ':' after map key")
		p.synchronizeToTokens(colon, comma, right_bracket)
		if !p.check(colon) {
			// Could not find ':', skip this map entry
			return nil
		}
	}
	p.advance() // consume the ':'
	val, err := p.functionDef(false, false)
	if err != nil {
		return err
	}
	node.Entries = append(node.Entries, MapEntry{
		Key:   key,
		Value: val,
	})

	// Check for inline comment after map entry
	if c := p.parseInlineComment(); c != nil {
		node.Comments = append(node.Comments, *c)
	}

	p.expectSeparator(false, true, "Expected ',' between map entries")
	p.match(new_line)
	return nil
}

func (p *parser) string() (Expression, error) {
	firstToken := p.previous()
	first := &StrLiteral{
		Value:    firstToken.text,
		Form:     firstToken.stringForm,
		Location: firstToken.getLocation(),
	}
	if first.Form == StringFormQuoted {
		return p.quotedString(first)
	}
	return p.rawString(first)
}

func (p *parser) quotedString(first *StrLiteral) (Expression, error) {
	if p.match(expr_open) {
		chunks := []Expression{first}
		for !p.check(expr_close) {
			if p.isAtEnd() {
				p.addError(p.previous(), "Unterminated string interpolation")
				break
			}
			expr, err := p.or()
			if err != nil {
				return nil, err
			}
			chunks = append(chunks, expr)
		}
		p.match(expr_close)
		for p.match(string_) {
			more, err := p.string()
			if err != nil {
				return nil, err
			}
			if more.String() != "" {
				chunks = append(chunks, more)
			}
		}
		return &InterpolatedStr{
			Chunks: chunks,
			Location: Location{
				Start: first.GetLocation().Start,
				End:   p.previous().getLocation().End,
			},
		}, nil
	}
	return first, nil
}

func (p *parser) rawString(first *StrLiteral) (Expression, error) {
	if !p.check(expr_open) {
		return first, nil
	}

	chunks := []Expression{first}
	interpolations := []bool{false}
	end := first.GetLocation().End
	for p.match(expr_open) {
		opening := p.previous()
		if p.isAtEnd() {
			return p.unterminatedRawInterpolation(first, opening, chunks, interpolations), nil
		}
		if p.check(expr_close) {
			p.addError(p.peek(), "Expected an expression inside string interpolation")
		} else {
			expr, err := p.parseExpression()
			if err != nil {
				return nil, err
			}
			chunks = append(chunks, expr)
			interpolations = append(interpolations, true)
		}

		if p.isAtEnd() {
			return p.unterminatedRawInterpolation(first, opening, chunks, interpolations), nil
		}
		if !p.check(expr_close) {
			p.addError(p.peek(), "Expected '}' after string interpolation expression")
			p.synchronizeToTokens(expr_close)
			if p.isAtEnd() {
				return p.unterminatedRawInterpolation(first, opening, chunks, interpolations), nil
			}
		}
		p.advance() // consume expr_close
		end = p.previous().getLocation().End

		if !p.match(string_) {
			break
		}
		continuationToken := p.previous()
		continuation := &StrLiteral{
			Value:    continuationToken.text,
			Form:     continuationToken.stringForm,
			Location: continuationToken.getLocation(),
		}
		end = continuation.GetLocation().End
		if continuation.Value != "" {
			chunks = append(chunks, continuation)
			interpolations = append(interpolations, false)
		}
	}

	return &InterpolatedStr{
		Chunks:         chunks,
		Form:           first.Form,
		Interpolations: interpolations,
		Location: Location{
			Start: first.GetLocation().Start,
			End:   end,
		},
	}, nil
}

func (p *parser) unterminatedRawInterpolation(first *StrLiteral, opening *token, chunks []Expression, interpolations []bool) Expression {
	location := opening.getLocation()
	if previous := p.previous(); previous != nil && previous.getLocation().End.Row > 0 {
		location.End = previous.getLocation().End
	}
	p.errors = append(p.errors, ParseError{
		Location: location,
		Message:  "Unterminated string interpolation",
	})
	return &InterpolatedStr{
		Chunks:         chunks,
		Form:           first.Form,
		Interpolations: interpolations,
		Location: Location{
			Start: first.GetLocation().Start,
			End:   location.End,
		},
	}
}

func (p *parser) advance() token {
	if !p.isAtEnd() {
		p.index++
	}
	return p.tokens[p.index-1]
}

/* consume a token that can be used as a variable name (identifier or keyword) */
// matchContextualMarker consumes word when it is written as a marker before a
// name, as in `own xs: [Int]` or `move xs`, and returns its token. `own` and
// `move` are ordinary identifiers everywhere else, so a parameter or binding
// may still be called either: the word is a marker only when a name follows.
func (p *parser) matchContextualMarker(word string) *token {
	current := p.peek()
	if current == nil || current.kind != identifier || current.text != word {
		return nil
	}
	next := p.peek2()
	if next == nil || !(next.kind == identifier || p.isAllowedIdentifierKeyword(next.kind)) {
		return nil
	}
	marker := p.advance()
	return &marker
}

// matchOwnParameterType consumes `own` when it marks a parameter of a
// function type, as in `fn(own [Int]) Int`. A function type's parameters
// have no names, so the marker is the word `own` with a type after it; `own`
// alone is still a type of that name.
func (p *parser) matchOwnParameterType() bool {
	current := p.peek()
	if current == nil || current.kind != identifier || current.text != "own" {
		return false
	}
	next := p.peek2()
	if next == nil || next.kind == comma || next.kind == right_paren {
		return false
	}
	p.advance()
	return true
}

// markMovedArgument records a `move` marker on arg. Only a binding can be
// given up, so anything else after the marker is an error.
func (p *parser) markMovedArgument(arg *Argument, marker *token) {
	if marker == nil {
		return
	}
	arg.Move = true
	arg.MoveLocation = marker.getLocation()
	if _, ok := arg.Value.(*Identifier); !ok {
		p.errors = append(p.errors, ParseError{
			Location: arg.Value.GetLocation(),
			Message:  "'move' gives up a binding, so it must be followed by a name alone",
		})
	}
}

func (p *parser) consumeVariableName(message string) token {
	if p.isAtEnd() {
		p.addError(nil, "Unexpected end of input")
		// Return a dummy token to allow parsing to continue
		return token{
			kind:   identifier,
			text:   "missing_name",
			line:   0,
			column: 0,
		}
	}

	current := p.peek()
	// Allow both identifiers and keywords as variable names
	if current.kind == identifier || p.isAllowedIdentifierKeyword(current.kind) {
		token := p.advance()
		// For keywords, we need to set the text to be the keyword string
		if token.text == "" {
			token.text = string(token.kind)
		}
		return token
	}

	p.addError(current, message)
	p.advance() // CRITICAL: Must advance past the invalid token to prevent infinite loops
	// Return a dummy token to allow parsing to continue
	return token{
		kind:   identifier,
		text:   "invalid_name",
		line:   current.line,
		column: current.column,
	}
}

/* check if a token kind is an allowed keyword */
/* `match` is excluded because it can be confusing in assignments `let foo = match.thing` */
func (p *parser) isAllowedIdentifierKeyword(k kind) bool {
	keywords := []kind{
		and, not, or, true_, false_, struct_, enum, impl, trait, fn, let, mut,
		break_, while_, for_, use, as, in, if_, else_, type_, private,
	}
	return slices.Contains(keywords, k)
}

func (p *parser) isKeyword(k kind) bool {
	switch k {
	case and, not, or, true_, false_, struct_, enum, impl, trait, fn, let, mut,
		break_, match, select_, while_, for_, use, as, in, if_, else_, type_, private, defer_:
		return true
	default:
		return false
	}
}

// parseFailure is an error that stops parsing. It keeps the location of the
// token it was raised at, so Parse reports it there rather than at the start
// of the file.
type parseFailure struct {
	ParseError
}

func (f *parseFailure) Error() string {
	return f.Message
}

/* Error creation helpers */
func (p *parser) makeError(at *token, msg string) error {
	return &parseFailure{ParseError{Location: at.getLocation(), Message: msg}}
}

/* conditionally advance if the current token is one of those provided */
func (p *parser) match(kinds ...kind) bool {
	if slices.Contains(kinds, p.peek().kind) {
		p.advance()
		return true
	}
	return false
}

func (p *parser) match2(kinds ...kind) bool {
	if slices.Contains(kinds, p.peek().kind) && slices.Contains(kinds, p.peek2().kind) {
		p.advance()
		p.advance()
		return true
	}
	return false
}

// check if the provided sequence of tokens is next
func (p *parser) check(kind ...kind) bool {
	for i, k := range kind {
		if p.index+i >= len(p.tokens) {
			return false
		}
		if p.tokens[p.index+i].kind != k {
			return false
		}
	}
	return true
}

func (p *parser) peek() *token {
	if p.index >= len(p.tokens) {
		return nil
	}
	return &p.tokens[p.index]
}

func (p *parser) peek2() *token {
	if p.index+1 >= len(p.tokens) {
		return nil
	}
	return &p.tokens[p.index+1]
}

func (p *parser) previous() *token {
	if p.index == 0 {
		return nil
	}
	return &p.tokens[p.index-1]
}

// closesAfterLayout reports whether the next token after any new lines and
// comments is closer or the end of input, so a comment after the last
// element of a sequence does not count as another element.
func (p *parser) closesAfterLayout(closer kind) bool {
	i := p.index
	for p.tokens[i].kind == new_line || p.tokens[i].kind == comment {
		i++
	}
	return p.tokens[i].kind == closer || p.tokens[i].kind == eof
}

// placeDetachedComments appends to statements, as statements of their own,
// the comments detached while parsing stmt: those from index mark on, since
// a statement list nested in stmt, such as a closure body, places its own
// first. They take stmt's start position, so a formatter prints them on the
// lines directly above it.
func (p *parser) placeDetachedComments(statements []Statement, mark int, stmt Statement) []Statement {
	if len(p.detachedComments) <= mark {
		return statements
	}
	var at Point
	if stmt != nil {
		at = stmt.GetLocation().Start
	}
	for _, comment := range p.detachedComments[mark:] {
		comment.Trailing = false
		// A comment statement holds its full source text, marker included.
		comment.Value = "// " + comment.Value
		if comment.Value == "// " {
			comment.Value = "//"
		}
		if at.Row > 0 {
			comment.Location = Location{Start: at, End: at}
		}
		statements = append(statements, &comment)
	}
	p.detachedComments = p.detachedComments[:mark]
	return statements
}

// newLineAfterOpenBrace consumes the new line after the `{` of a construct
// whose body is one item per line, such as a match or an impl block. A
// comment may come first, on the brace's line; it is left for the
// construct's loop to collect along with the new line after it.
func (p *parser) newLineAfterOpenBrace() {
	if p.check(comment) {
		return
	}
	if !p.check(new_line) {
		// Not critical: parsing continues with the construct's body.
		p.addError(p.peek(), "Expected new line after '{'")
		return
	}
	p.advance()
}

func (p *parser) isAtEnd() bool {
	return p.tokens[p.index].kind == eof
}

func (p *parser) parseFunctionArguments() ([]Argument, []Comment, error) {
	args := []Argument{}
	comments := []Comment{}
	hasNamedArgs := false

	for !p.check(right_paren) {
		if p.isAtEnd() || p.check(right_brace) {
			p.addError(p.peek(), "Expected ')' to close function call")
			break
		}
		iterationStart := p.index

		// Parse and collect comments between arguments
		if c := p.parseInlineComment(); c != nil {
			comments = append(comments, *c)
			p.match(new_line)
			continue
		}

		// Skip standalone newlines
		if p.match(new_line) {
			continue
		}

		start := p.peek().getLocation().Start

		// Check if this is a named argument (identifier followed by colon)
		if p.check(identifier) && p.peek2() != nil && p.peek2().kind == colon {
			hasNamedArgs = true
			name := p.advance().text

			if !p.check(colon) {
				p.addError(p.peek(), "Expected ':' after parameter name")
				p.synchronizeToTokens(colon, comma, right_paren)
				if !p.check(colon) {
					// Could not find ':', skip this parameter
					continue
				}
			}
			p.advance() // consume the ':'

			move := p.matchContextualMarker("move")
			value, err := p.parseExpression()
			if err != nil {
				return nil, nil, err
			}

			args = append(args, Argument{
				Location: Location{
					Start: start,
					End:   value.GetLocation().End,
				},
				Name:  name,
				Value: value,
			})
			p.markMovedArgument(&args[len(args)-1], move)
		} else {
			move := p.matchContextualMarker("move")
			arg, err := p.parseExpression()
			if err != nil {
				return nil, nil, err
			}
			// Keep the argument so parsing continues, but report it (#625).
			if hasNamedArgs {
				p.errors = append(p.errors, ParseError{
					Location: Location{Start: start, End: arg.GetLocation().End},
					Message:  "positional arguments cannot follow named arguments",
				})
			}

			// Add as Argument with empty name (positional)
			args = append(args, Argument{
				Location: Location{
					Start: start,
					End:   arg.GetLocation().End,
				},
				Name:  "",
				Value: arg,
			})
			p.markMovedArgument(&args[len(args)-1], move)
		}

		spread := false
		if p.match(ellipsis) {
			spread = true
			index := len(args) - 1
			args[index].Spread = true
			args[index].EllipsisLocation = p.previous().getLocation()
			args[index].Location.End = args[index].EllipsisLocation.End
		}

		// Check for inline comment after argument
		if c := p.parseInlineComment(); c != nil {
			comments = append(comments, *c)
		}

		p.expectSeparator(false, true, "Expected ',' between arguments")
		p.match(new_line)
		if spread && !p.closesAfterLayout(right_paren) {
			p.addError(p.previous(), "Spread argument must be final")
		}

		if p.index == iterationStart {
			p.addError(p.peek(), "Could not parse function argument")
			break
		}
	}

	return args, comments, nil
}
