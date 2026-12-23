package guide

import (
	"reflect"
	"strings"
	"testing"
	"testing/fstest"
)

func TestInlineRenderingPreservesTextAndLinks(t *testing.T) {
	corpus, err := readCorpus(fstest.MapFS{"docs/a.md": {Data: []byte(`---
title: Sample
---
# With ` + "`code`" + `

Prose **bold words, *still bold*** and *emphasis*. [Link &amp; **bold** ` + "`T?`" + `](/a/#with-code).

` + "```ard\nlet n = 42\n```\n" + `
**After** the block.

## Next

` + "`青`" + ` &amp; <b>HTML bold</b> and <i>HTML emphasis</i>.
`)}})
	if err != nil {
		t.Fatal(err)
	}
	page, index, err := corpus.Resolve("/a/#with-code")
	if err != nil {
		t.Fatal(err)
	}
	section := page.Sections[index]
	const text = "Prose bold words, still bold and emphasis. Link & bold T?.\n\n    let n = 42\n\nAfter the block."
	if section.Title != "With code" || section.Text != text {
		t.Fatalf("rendered title/text changed: %q, %q", section.Title, section.Text)
	}
	if want := []Link{{Label: "Link & bold T?", Target: "/a/#with-code", Local: true}}; !reflect.DeepEqual(section.Links, want) {
		t.Fatalf("links = %+v, want %+v", section.Links, want)
	}
	assertInlineSpans(t, section, [][2]string{
		{"strong", "bold words, still bold"}, {"emphasis", "emphasis"},
		{"link", "Link & bold"}, {"inline-code", "T?"}, {"strong", "After"},
	})
	assertInlineSpans(t, page.Sections[index+1], [][2]string{
		{"inline-code", "青"}, {"strong", "HTML bold"}, {"emphasis", "HTML emphasis"},
	})
	var output, stderr strings.Builder
	// The body is still plain; the terminal styling lives only in the spans.
	if status := run([]string{"--open", "/guide/types/#tuples"}, &output, &stderr); status != 0 || strings.Contains(output.String(), "\x1b") {
		t.Fatalf("unexpected headless output: status %d stderr %q", status, stderr.String())
	}
}

func assertInlineSpans(t *testing.T, section Section, want [][2]string) {
	t.Helper()
	var got [][2]string
	offset := 0
	for _, span := range section.inline {
		if span.start < offset || span.start >= span.end || span.end > len(section.Text) {
			t.Fatalf("invalid inline span %+v for %q", span, section.Text)
		}
		got = append(got, [2]string{span.role, section.Text[span.start:span.end]})
		offset = span.end
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("spans in %q = %v, want %v", section.Title, got, want)
	}
}

func TestPaintProseUsesSourceAndCellOffsets(t *testing.T) {
	line := "α 青e\u0301 beta gamma"
	start := len("First line.\n")
	spans := []inlineSpan{
		{0, 5, "strong", inlineLinkRef{}},
		{start + len("α "), start + len("α 青e\u0301"), "inline-code", inlineLinkRef{}},
		{start + len("α 青e\u0301 "), start + len(line), "link", inlineLinkRef{}},
	}
	want := []PaintLine{
		{Runs: []PaintRun{{Text: "α ", X: 0, Role: ""}, {Text: "青e\u0301", X: 2, Role: "inline-code"}}},
		{Runs: []PaintRun{{Text: "beta", X: 0, Role: "link"}}},
		{Runs: []PaintRun{{Text: "gamma", X: 0, Role: "link"}}},
	}
	if got := paintProse(line, start, 6, spans); !reflect.DeepEqual(got, want) {
		t.Fatalf("paint = %+v, want %+v", got, want)
	}
	line = "A\t青Z"
	spans = []inlineSpan{{len("A\t青"), len(line), "strong", inlineLinkRef{}}}
	want = []PaintLine{{Runs: []PaintRun{{Text: "A    青", X: 0, Role: ""}, {Text: "Z", X: 7, Role: "strong"}}}}
	if got := paintProse(line, 0, 10, spans); !reflect.DeepEqual(got, want) {
		t.Fatalf("paint after a tab = %+v, want %+v", got, want)
	}
}

func TestPaintProseRetainsPlainWrap(t *testing.T) {
	for _, line := range []string{"", "   ", "a   β c", "    code\tindent", "青 … then", "\t*word*", "a👩‍💻b", "青\tZ"} {
		for _, width := range []int{1, 2, 4, 8, 30} {
			var got []string
			for _, painted := range paintProse(line, 0, width, []inlineSpan{{0, len(line), "emphasis", inlineLinkRef{}}}) {
				got = append(got, painted.text())
			}
			if want := wrapLine(line, width); !reflect.DeepEqual(got, want) {
				t.Errorf("%q at width %d: got %q, want %q", line, width, got, want)
			}
		}
	}
}

func TestLooseListKeepsMarkerOnFirstParagraph(t *testing.T) {
	corpus, err := readCorpus(fstest.MapFS{"docs/a.md": {Data: []byte(`---
title: Sample
---
- **First item.**

  Another paragraph.

  ` + "```ard\n  let n = 42\n  ```" + `

- Second item.

3. Third item.

4. Fourth item.
`)}})
	if err != nil {
		t.Fatal(err)
	}
	page, _, err := corpus.Resolve("/a/")
	if err != nil {
		t.Fatal(err)
	}
	section := page.Sections[0]
	want := "• First item.\n\nAnother paragraph.\n\n    let n = 42\n\n• Second item.\n\n3. Third item.\n\n4. Fourth item."
	if section.Text != want {
		t.Fatalf("loose list = %q, want %q", section.Text, want)
	}
	assertInlineSpans(t, section, [][2]string{{"strong", "First item."}})
}
