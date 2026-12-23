package guide

import (
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/rockorager/go-uucode"
)

// inlineSpan is a half-open byte range in Section.Text. Spans are sorted and
// disjoint; a more specific role wins when Markdown constructs are nested.
type inlineSpan struct {
	start, end int
	role       string
}

func inlinePriority(role string) int {
	switch role {
	case "inline-code":
		return 4
	case "link":
		return 3
	case "strong":
		return 2
	case "emphasis":
		return 1
	}
	return 0
}

// paintProse keeps the same wrapping as wrapLine while tracking the source
// offsets consumed by each row, including spaces dropped at a soft break.
func paintProse(line string, start, width int, spans []inlineSpan) []PaintLine {
	if width <= 0 {
		return nil
	}
	first := sort.Search(len(spans), func(i int) bool { return spans[i].end > start })
	spans = spans[first:]
	if len(spans) == 0 || spans[0].start >= start+len(line) {
		var rows []PaintLine
		for _, text := range wrapLine(line, width) {
			rows = append(rows, plainPaint(text, ""))
		}
		return rows
	}

	// Only lines with tabs need a lookup from expanded bytes back to source.
	var sourceOffsets []int
	if strings.Contains(line, "\t") {
		var expanded strings.Builder
		for i := 0; i < len(line); i++ {
			if line[i] == '\t' {
				expanded.WriteString("    ")
				sourceOffsets = append(sourceOffsets, i, i, i, i)
			} else {
				expanded.WriteByte(line[i])
				sourceOffsets = append(sourceOffsets, i)
			}
		}
		line = expanded.String()
	}
	roleAt := func(offset int) string {
		if sourceOffsets != nil {
			offset = sourceOffsets[offset]
		}
		offset += start
		for len(spans) != 0 && spans[0].end <= offset {
			spans = spans[1:]
		}
		if len(spans) != 0 && spans[0].start <= offset {
			return spans[0].role
		}
		return ""
	}
	paintRow := func(text string, offset int) PaintLine {
		if text == "" {
			return PaintLine{}
		}
		var row PaintLine
		var runStart, runX, x int
		role := roleAt(offset)
		it := uucode.NewGraphemeWidthIterator(text)
		for g, ok := it.Next(); ok; g, ok = it.Next() {
			style := roleAt(offset + g.Start)
			if style != role {
				row.Runs = append(row.Runs, PaintRun{Text: text[runStart:g.Start], X: runX, Role: role})
				runStart, runX, role = g.Start, x, style
			}
			x += g.Width
		}
		row.Runs = append(row.Runs, PaintRun{Text: text[runStart:], X: runX, Role: role})
		return row
	}

	var rows []PaintLine
	pos := 0
	indented := strings.HasPrefix(line, "    ")
	for uucode.StringWidth(line[pos:]) > width {
		rest := line[pos:]
		n := fit(rest, width)
		if n == 0 {
			_, n = utf8.DecodeRuneInString(rest)
			rows = append(rows, plainPaint("…", roleAt(pos)))
			pos += n
			continue
		}
		if !indented {
			if i := strings.LastIndexByte(rest[:n], ' '); i > 0 {
				n = i
			}
		}
		rows = append(rows, paintRow(rest[:n], pos))
		pos += n
		if !indented {
			for pos < len(line) && line[pos] == ' ' {
				pos++
			}
		}
	}
	return append(rows, paintRow(line[pos:], pos))
}
