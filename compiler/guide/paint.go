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
type PaintLine struct {
	Runs []PaintRun
	hits []mouseHit
}
type PaintRun struct {
	Text string
	X    int
	Role string
	Code bool
}

type codeBlock struct {
	start, end int // byte range in Section.Text, including the display indentation
	tokens     []codeToken
	language   string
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
			row = append(row, PaintRun{Text: pending.String(), X: runX, Role: role})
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
			lines = append(lines, PaintLine{Runs: row})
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

		if text == "\t" {
			for range 4 {
				emit(" ", style)
			}
		} else {
			emit(text, style)
		}
	}
	flush()
	return append(lines, PaintLine{Runs: row})
}

func plainPaint(text, role string) PaintLine {
	if text == "" {
		return PaintLine{}
	}
	return PaintLine{Runs: []PaintRun{{Text: text, Role: role}}}
}

func (line PaintLine) text() string {
	var s strings.Builder
	for _, r := range line.Runs {
		s.WriteString(r.Text)
	}
	return s.String()
}

func viewportRule(width int, layout readerLayout, junction rune) PaintLine {
	var rule strings.Builder
	for x := range width {
		if x == layout.nav-1 || x == width-layout.outline {
			rule.WriteRune(junction)
		} else {
			rule.WriteRune('─')
		}
	}
	return plainPaint(rule.String(), "muted")
}

func paintChrome(text string, width int, role string) PaintLine {
	text = clip(text, width)
	var runs []PaintRun
	var hits []mouseHit
	x := 0
	add := func(s, role string) {
		if s != "" {
			runs = append(runs, PaintRun{Text: s, X: x, Role: role})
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
			binding := strings.ToLower(key)
			if binding == "enter" {
				binding = "return"
			}
			if binding == "esc" {
				binding = "escape"
			}
			switch binding {
			case "return", "escape", "tab", "?", "/", "b", "o", "l", "q":
				hits = append(hits, mouseHit{left: x, right: x + uucode.StringWidth(item), kind: "key", key: binding})
			}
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
				return PaintLine{Runs: runs}
			}
		}
		add(text, role)
	}
	return PaintLine{Runs: runs, hits: hits}
}

// cardLine makes the padding explicit so Cooper paints one continuous surface.
func cardLine(source PaintLine, width int) PaintLine {
	var line PaintLine
	add := func(text string, x int, role string) {
		if text != "" {
			line.Runs = append(line.Runs, PaintRun{Text: text, X: x, Role: role, Code: true})
		}
	}
	add("│ ", 0, "code-frame")
	end := 2
	for _, r := range source.Runs {
		r.X += 2
		r.Code = true
		line.Runs = append(line.Runs, r)
		end = r.X + uucode.StringWidth(r.Text)
	}
	add(strings.Repeat(" ", max(0, width-1-end)), end, "code")
	add("│", width-1, "code-frame")
	return line
}

func cardEdge(width int, language string, bottom bool) PaintLine {
	if bottom {
		return PaintLine{Runs: []PaintRun{{Text: "╰" + strings.Repeat("─", width-2) + "╯", Role: "code-frame", Code: true}}}
	}
	label := clip(codeLabel(language), width-6)
	prefix := "╭─ "
	right := width - 4 - uucode.StringWidth(label)
	return PaintLine{Runs: []PaintRun{
		{Text: prefix, Role: "code-frame", Code: true},
		{Text: label, X: 3, Role: "code-label", Code: true},
		{Text: " " + strings.Repeat("─", right-1) + "╮", X: 3 + uucode.StringWidth(label), Role: "code-frame", Code: true},
	}}
}

func codeLabel(language string) string {
	switch language {
	case "ard":
		return "Ard"
	case "go":
		return "Go"
	case "sh", "bash":
		return "Shell"
	case "toml":
		return "TOML"
	case "text", "":
		return "Text"
	default:
		return language
	}
}
