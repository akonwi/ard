package guide

import (
	"go/scanner"
	"go/token"
	"strings"

	"github.com/rockorager/go-uucode"

	"github.com/akonwi/ard/compiler/parse"
)

// PaintLine and PaintRun describe a cell-positioned row without terminal escape
// sequences. Cooper supplies the color palette and paints each run.
type PaintLine struct{ Runs []PaintRun }
type PaintRun struct {
	Text string
	X    int
	Role string
}

type codeBlock struct {
	start, end int // byte range in Section.Text, including the display indentation
	tokens     []codeToken
}
type codeToken struct {
	start, end int // byte range relative to the code block
	role       string
}

func highlightCode(source, language string) []codeToken {
	var spans []codeToken
	switch language {
	case "ard":
		for _, s := range parse.HighlightSpans([]byte(source)) {
			var role string
			switch s.Kind {
			case parse.HighlightKeyword:
				role = "keyword"
			case parse.HighlightString:
				role = "string"
			case parse.HighlightNumber:
				role = "number"
			case parse.HighlightComment:
				role = "comment"
			}
			if role != "" {
				spans = append(spans, codeToken{s.Start, s.End, role})
			}
		}
	case "go":
		var lexer scanner.Scanner
		file := token.NewFileSet().AddFile("guide.go", -1, len(source))
		lexer.Init(file, []byte(source), func(token.Position, string) {}, scanner.ScanComments)
		for {
			pos, tok, lit := lexer.Scan()
			if tok == token.EOF {
				break
			}
			var role string
			switch {
			case tok.IsKeyword():
				role = "keyword"
			case tok == token.STRING || tok == token.CHAR:
				role = "string"
			case tok == token.INT || tok == token.FLOAT || tok == token.IMAG || lit == "true" || lit == "false":
				role = "number"
			case tok == token.COMMENT:
				role = "comment"
			}
			if role != "" && len(lit) > 0 {
				start := file.Offset(pos)
				spans = append(spans, codeToken{start, start + len(lit), role})
			}
		}
	}
	return spans
}

// wrapCode preserves indentation and only wraps between graphemes. Tokens may
// span several rows; styling follows their source byte ranges, while x is in
// terminal cells (not bytes or runes).
func wrapCode(line string, start, width int, tokens []codeToken) []PaintLine {
	var lines []PaintLine
	var row []PaintRun
	var pending strings.Builder
	x, runX := 0, 0
	role := ""
	flush := func() {
		if pending.Len() != 0 {
			row = append(row, PaintRun{pending.String(), runX, role})
			pending.Reset()
		}
	}
	emit := func(text, style string) {
		cells := uucode.StringWidth(text)
		if cells > width {
			text, cells = "…", 1
		}
		if x+cells > width {
			flush()
			lines = append(lines, PaintLine{row})
			row = nil
			x = 0
			role = ""
		}
		if style != role {
			flush()
			role, runX = style, x
		}
		pending.WriteString(text)
		x += cells
	}
	it := uucode.NewGraphemeIterator(line)
	for g, ok := it.Next(); ok; g, ok = it.Next() {
		text := line[g.Start:g.End]
		style := "code"
		offset := start + g.Start
		for len(tokens) > 0 && tokens[0].end <= offset {
			tokens = tokens[1:]
		}
		if len(tokens) > 0 && tokens[0].start <= offset {
			style = tokens[0].role
		}
		if g.Start == 0 && width >= 8 {
			text, style = "│", "muted"
		}
		if text == "\t" {
			for range 4 {
				emit(" ", style)
			}
		} else {
			emit(text, style)
		}
	}
	flush()
	return append(lines, PaintLine{row})
}

func plainPaint(text, role string) PaintLine {
	if text == "" {
		return PaintLine{}
	}
	return PaintLine{[]PaintRun{{Text: text, Role: role}}}
}

func (line PaintLine) text() string {
	var s strings.Builder
	for _, r := range line.Runs {
		s.WriteString(r.Text)
	}
	return s.String()
}

func paintChrome(text string, width int, role string) PaintLine {
	text = clip(text, width)
	var runs []PaintRun
	x := 0
	add := func(s, role string) {
		if s != "" {
			runs = append(runs, PaintRun{s, x, role})
			x += uucode.StringWidth(s)
		}
	}
	switch role {
	case "header":
		title, rest, ok := strings.Cut(text, "  ")
		add(title, "header")
		if ok {
			add("  "+rest, "muted")
		}
	case "footer":
		for i, item := range strings.Split(text, "   ") {
			if i > 0 {
				add("   ", "footer")
			}
			key, label, ok := strings.Cut(item, " ")
			add(key, "accent")
			if ok {
				add(" "+label, "footer")
			}
		}
	default:
		for _, sep := range []string{"  ·  ", "  →  "} {
			if label, ref, ok := strings.Cut(text, sep); ok {
				add(label, role)
				add(sep+ref, "muted")
				return PaintLine{runs}
			}
		}
		add(text, role)
	}
	return PaintLine{runs}
}
