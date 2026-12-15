package parse

import (
	"reflect"
	"testing"
)

func TestHighlightSpans(t *testing.T) {
	type part struct {
		text string
		kind HighlightKind
	}
	const (
		kw  = HighlightKeyword
		str = HighlightString
		num = HighlightNumber
		com = HighlightComment
	)
	for _, tc := range []struct {
		name  string
		parts []part
	}{
		{"literals, keywords and import path", []part{
			{"use", kw}, {" go:if/else\r\n", 0}, {"let", kw}, {" value = ", 0},
			{"12.3", num}, {"; ", 0}, {"true", num}, {" ", 0}, {"false", num}, {" ", 0},
			{"'é'", str}, {" ", 0}, {"// comment with fn and 42", com}, {"\n", 0},
		}},
		{"quoted and raw interpolation", []part{
			{"\"é {{literal}}\\n", str}, {"{call(", 0}, {`\"x\"`, str}, {", ", 0}, {"9", num}, {" )}", 0}, {"end\"", str},
			{"\n", 0}, {"`\r\n  text // not a comment\r\n  ", str}, {"{", 0}, {"if", kw}, {" x}", 0}, {"\r\n  last\r\n  `", str},
		}},
		{"empty fragments and malformed bytes", []part{
			{"\"", str}, {"{", 0}, {"1", num}, {"}{", 0}, {"2", num}, {"}", 0}, {"\"", str},
			{" \xff 💡 ", 0}, {"let", kw}, {" n = ", 0}, {"'a", str}, {"\n", 0}, {"\"invalid\xff", str},
		}},
		{"unterminated raw string", []part{{"`\n  ", str}, {"{", 0}, {"5", num}, {"}", 0}, {"\nrest", str}}},
		{"unterminated interpolation", []part{{"\"x", str}, {"{", 0}, {"5", num}}},
		{"trailing number punctuation", []part{{"/", 0}, {"0", num}, {".", 0}}},
		{"empty source", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var source []byte
			var want []HighlightSpan
			for _, p := range tc.parts {
				start := len(source)
				source = append(source, p.text...)
				if p.kind != 0 {
					want = append(want, HighlightSpan{Start: start, End: len(source), Kind: p.kind})
				}
			}
			if got := HighlightSpans(source); !reflect.DeepEqual(got, want) {
				t.Fatalf("HighlightSpans(%q) = %v, want %v", source, got, want)
			}
		})
	}
}

func FuzzHighlightSpans(f *testing.F) {
	for _, s := range []string{"", "\"{9}{2}\"", "// x\r\n`\n  {3}\n  `", "\xff 'x\nlet n = 1"} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, src []byte) {
		previous := 0
		for _, span := range HighlightSpans(src) {
			if span.Start < previous || span.Start >= span.End || span.End > len(src) {
				t.Fatalf("invalid span after byte %d for %q: %+v", previous, src, span)
			}
			previous = span.End
		}
	})
}
