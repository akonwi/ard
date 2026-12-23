package guide

import (
	"encoding/json"
	"strings"
	"testing"
	"testing/fstest"
)

func TestEmbeddedCorpus(t *testing.T) {
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	for ref, want := range map[string]string{
		"/#principles-title":                "Ard has dedicated syntax",
		"/guide/error-handling/#with-maybe": "try",
		"/guide/types/#tuples":              "Tuple",
	} {
		page, index, err := c.Resolve(ref)
		if err != nil {
			t.Fatal(err)
		}
		if got := page.Sections[index].Text; !strings.Contains(got, want) {
			t.Errorf("%s: missing %q in %q", ref, want, got)
		}
	}
}

func TestSearchAndReferences(t *testing.T) {
	c, err := readCorpus(fstest.MapFS{
		"docs/a.md":  {Data: []byte("---\ntitle: Alpha\n---\n\n## Other\n\nA pattern can be used for matching a value.\n\n## `Pattern` Matching\n\nSee [examples](#pattern-matching-1).\n\n## Pattern Matching\n\nSome other examples.\n\n```md\n# Not a heading\n```\n")},
		"docs/b.mdx": {Data: []byte("---\ntitle: Beta\n---\n\nUse pattern matching here.\n")},
	})
	if err != nil {
		t.Fatal(err)
	}
	hits, err := c.Search(`"pattern matching"`, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 3 || hits[0].Ref != "/a/#pattern-matching" || hits[1].Ref != "/a/#pattern-matching-1" || hits[2].Ref != "/b/" || !strings.Contains(hits[2].Snippet, "pattern matching") {
		t.Fatalf("unexpected hits: %+v", hits)
	}
	page, i, err := c.Resolve(hits[0].Ref)
	if err != nil || len(page.Sections) != 4 || page.Sections[i].Links[0].Target != hits[1].Ref {
		t.Fatalf("unexpected resolve: %+v %d %v", page, i, err)
	}
}

func TestTableRows(t *testing.T) {
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	p, i, err := c.Resolve("/guide/types/#built-in-types")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(p.Sections[i].Text, "\n") < 10 || !strings.Contains(p.Sections[i].Text, "\nStr | string") {
		t.Fatalf("collapsed table: %s", p.Sections[i].Text)
	}
}

func TestViewerSearchCancelAndBack(t *testing.T) {
	v, err := NewViewer()
	if err != nil {
		t.Fatal(err)
	}
	frameText(v, 90, 24)
	for _, key := range []string{"/", "return"} {
		if key == "return" {
			v.Key("paste", `"tuple groups"`)
		}
		v.Key(key, "")
	}
	if v.current.mode != results || len(v.current.hits) != 1 {
		t.Fatalf("unexpected results: %+v", v.current)
	}
	v.Key("/", "")
	v.Key("backspace", "")
	v.Key("escape", "")
	if v.current.mode != results || v.current.query != `"tuple groups"` {
		t.Fatalf("lost results on cancel: %+v", v.current)
	}
	v.Key("return", "")
	for _, size := range [][2]int{{90, 24}, {48, 10}, {90, 24}} {
		frame := frameText(v, size[0], size[1])
		if len(frame) != size[1] || !strings.Contains(frame[0], "/guide/types/#tuples") {
			t.Fatalf("lost section on resize: %q", frame)
		}
	}
	v.Key("escape", "")
	if v.current.mode != results {
		t.Fatal("did not return to results")
	}
}

func TestEmptyResultAndUsage(t *testing.T) {
	for _, tt := range []struct {
		args []string
		exit int
		want string
	}{
		{[]string{"--help"}, 0, "Usage:"},
		{[]string{"zzguide-no-matches-zz"}, 0, "No matching sections."},
		{[]string{"--open", "/guide/types/#invalid"}, 1, "no section"},
		{[]string{"--limit", "0", "types"}, 1, "--limit requires"},
		{[]string{`"tuple`}, 1, "unclosed quoted phrase"},
	} {
		var out, stderr strings.Builder
		got := run(tt.args, &out, &stderr)
		if got != tt.exit || !strings.Contains(out.String()+stderr.String(), tt.want) || (got == 0 && stderr.Len() != 0) || (got != 0 && out.Len() != 0) {
			t.Errorf("args %q: status %d; stdout %q; stderr %q", tt.args, got, &out, &stderr)
		}
	}
}

func TestSearchJSON(t *testing.T) {
	var out, stderr strings.Builder
	args := []string{"--json", "--limit", "1", `"tuple groups"`}
	if code := run(args, &out, &stderr); code != 0 || stderr.Len() != 0 {
		t.Fatalf("search exit %d: %s", code, &stderr)
	}
	var hits []map[string]string
	if err := json.Unmarshal([]byte(out.String()), &hits); err != nil {
		t.Fatalf("invalid JSON %q: %v", &out, err)
	}
	if len(hits) != 1 || len(hits[0]) != 4 || hits[0]["ref"] != "/guide/types/#tuples" || hits[0]["page"] != "Types" || hits[0]["section"] != "Tuples" || !strings.Contains(hits[0]["snippet"], "tuple groups") {
		t.Fatalf("unexpected hits: %+v", hits)
	}
	out.Reset()
	if code := run([]string{"--json", "zzguide-no-matches-zz"}, &out, &stderr); code != 0 || out.String() != "[]\n" || stderr.Len() != 0 {
		t.Fatalf("empty search exit %d: stdout %q, stderr %q", code, &out, &stderr)
	}
	out.Reset()
	if code := run([]string{"--json", `"tuple`}, &out, &stderr); code != 1 || out.Len() != 0 || !strings.Contains(stderr.String(), "unclosed quoted phrase") {
		t.Fatalf("invalid search exit %d: stdout %q, stderr %q", code, &out, &stderr)
	}
}

func TestReaderEndAndExactHeading(t *testing.T) {
	v, err := NewViewer()
	if err != nil {
		t.Fatal(err)
	}
	hits, err := v.corpus.Search("tuples", 1)
	if err != nil || len(hits) != 1 || hits[0].Ref != "/guide/types/#tuples" {
		t.Errorf("expected exact heading first, got %v, %v", hits, err)
	}
	v.open("/guide/types/")
	frameText(v, 90, 20)
	v.Key("end", "")
	if frame := frameText(v, 90, 20); strings.TrimSpace(strings.Join(frame[1:len(frame)-1], "")) == "" {
		t.Errorf("End hid all content: %q", frame)
	}
}

func frameText(v *Viewer, width, height int) []string {
	var out []string
	for _, line := range v.PaintFrame(width, height) {
		out = append(out, line.text())
	}
	return out
}
