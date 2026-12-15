package parse

// HighlightKind classifies a source span without requiring a successful parse.
type HighlightKind uint8

const (
	HighlightKeyword HighlightKind = iota + 1
	HighlightString
	HighlightNumber // Includes boolean literals.
	HighlightComment
)

// HighlightSpan is a nonempty, half-open byte range in the original source.
type HighlightSpan struct {
	Start, End int
	Kind       HighlightKind
}

// HighlightSpans scans a complete Ard source file and returns sorted,
// nonoverlapping spans. Unclassified text, including interpolation delimiters,
// stays unstyled. Malformed source may produce partial highlighting.
func HighlightSpans(source []byte) []HighlightSpan {
	l := NewLexer(source)
	var spans []HighlightSpan
	l.highlights = &spans
	l.scanHighlights()
	return spans
}

func (l *lexer) scanHighlights() {
	for l.hasMore() {
		start := l.cursor
		if tok, ok := l.take(); ok {
			l.tokens = append(l.tokens, tok)
			// A closing interpolation brace can return a resumed quoted
			// fragment. The brace itself is not part of that fragment.
			if tok.kind == string_ && l.source[start] == '}' {
				start++
			}
			l.recordHighlight(tok.kind, start, l.cursor)
		}
	}
}

func (l *lexer) recordHighlight(k kind, start, end int) {
	if start >= end {
		return
	}
	var class HighlightKind
	switch k {
	case and, not, or, struct_, enum, impl, trait, fn, let, mut, break_,
		match, select_, while_, for_, use, as, in, if_, else_, type_, private, defer_:
		class = HighlightKeyword
	case string_, rune_:
		class = HighlightString
	case number, true_, false_:
		class = HighlightNumber
	case comment:
		class = HighlightComment
	default:
		return
	}
	*l.highlights = append(*l.highlights, HighlightSpan{Start: start, End: end, Kind: class})
}
