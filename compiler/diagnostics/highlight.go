package diagnostics

import (
	"sort"
	"strings"

	"github.com/akonwi/ard/compiler/parse"
)

type snippetSource struct {
	lines      []string
	lineStarts []int
	spans      []parse.HighlightSpan
}

type loadSource func(path string) (snippetSource, error)

// Colored renders lex each file once, even when multiple labels refer to it.
// Plain renders continue to read the source as-is without lexing it.
func sourceLoader(source SourceProvider, color bool) loadSource {
	if source == nil {
		return nil
	}
	load := func(path string) (snippetSource, error) {
		data, err := source(path)
		if err != nil {
			return snippetSource{}, err
		}
		file := snippetSource{lines: strings.Split(string(data), "\n")}
		if color {
			file.spans = parse.HighlightSpans(data)
			if len(file.spans) != 0 {
				file.lineStarts = make([]int, len(file.lines))
				offset := 0
				for i, line := range file.lines {
					file.lineStarts[i] = offset
					offset += len(line) + 1
				}
			}
		}
		return file, nil
	}
	if !color {
		return load
	}
	cache := map[string]snippetSource{}
	return func(path string) (snippetSource, error) {
		if file, ok := cache[path]; ok {
			return file, nil
		}
		file, err := load(path)
		if err == nil {
			cache[path] = file
		}
		return file, err
	}
}

func (s snippetSource) highlightedLine(index int) string {
	line := s.lines[index]
	if len(s.spans) == 0 || line == "" {
		return line
	}
	start := s.lineStarts[index]
	end := start + len(line)
	first := sort.Search(len(s.spans), func(i int) bool { return s.spans[i].End > start })
	var out strings.Builder
	cursor := 0
	for _, span := range s.spans[first:] {
		if span.Start >= end {
			break
		}
		left, right := max(span.Start, start)-start, min(span.End, end)-start
		color := highlightColor(span.Kind)
		if left < cursor || left >= right || color == "" {
			continue
		}
		out.WriteString(line[cursor:left])
		out.WriteString(color)
		out.WriteString(line[left:right])
		out.WriteString(ansiReset)
		cursor = right
	}
	if cursor == 0 {
		return line
	}
	out.WriteString(line[cursor:])
	return out.String()
}

func highlightColor(kind parse.HighlightKind) string {
	switch kind {
	case parse.HighlightKeyword:
		return "\x1b[35m" // magenta
	case parse.HighlightString:
		return "\x1b[32m" // green
	case parse.HighlightNumber:
		return "\x1b[34m" // blue
	case parse.HighlightComment:
		return ansiDim
	default:
		return ""
	}
}
