package parse

import (
	"strconv"
	"strings"
)

// DumpTokens renders the lexer's tokens and errors for source as text, one
// line each. The Ard lexer renders the same text, so a comparison of the two
// finds where they disagree (ADR 0095). Delete it with the Go parser.
func DumpTokens(source []byte) string {
	lexer := NewLexer(source)
	tokens := lexer.Scan()
	var out strings.Builder
	for _, token := range tokens {
		out.WriteString(strconv.Itoa(token.line))
		out.WriteByte(':')
		out.WriteString(strconv.Itoa(token.column))
		out.WriteByte(' ')
		out.WriteString(string(token.kind))
		out.WriteByte(' ')
		out.WriteString(strconv.Quote(token.text))
		if token.stringForm != StringFormQuoted {
			out.WriteString(" form=")
			out.WriteString(strconv.Itoa(int(token.stringForm)))
		}
		if token.sourceLength != 0 {
			out.WriteString(" len=")
			out.WriteString(strconv.Itoa(token.sourceLength))
		}
		if token.sourceEndLine != 0 || token.sourceEndColumn != 0 {
			out.WriteString(" end=")
			out.WriteString(strconv.Itoa(token.sourceEndLine))
			out.WriteByte(':')
			out.WriteString(strconv.Itoa(token.sourceEndColumn))
		}
		if token.err != "" {
			out.WriteString(" err=")
			out.WriteString(strconv.Quote(token.err))
		}
		out.WriteByte('\n')
	}
	for _, err := range lexer.errors {
		out.WriteString("error ")
		out.WriteString(err.Location.String())
		out.WriteByte(' ')
		out.WriteString(strconv.Quote(err.Message))
		out.WriteByte('\n')
	}
	return out.String()
}

// CountTokens lexes source and returns how many tokens it read. It is for
// timing the Go lexer against the Ard one.
func CountTokens(source []byte) int {
	return len(NewLexer(source).Scan())
}
