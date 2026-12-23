package guide

import (
	"strings"
	"testing"
	"testing/fstest"
)

func TestMouseGuideNavigation(t *testing.T) {
	v, err := NewViewer()
	if err != nil {
		t.Fatal(err)
	}
	click := func(role, text string) {
		t.Helper()
		for y, line := range v.PaintFrame(132, 44) {
			for _, r := range line.Runs {
				if r.Role == role && strings.Contains(r.Text, text) {
					if !v.Mouse(r.X, y, "click") {
						t.Fatalf("click on %q ignored", text)
					}
					return
				}
			}
		}
		t.Fatalf("no visible target %q (%s)", text, role)
	}
	click("", "Types")
	if v.current.page.Ref != "/guide/types/" {
		t.Fatal("sidebar click did not open Types")
	}
	if v.Mouse(40, 8, "wheel-down") {
		t.Fatal("wheel handled before the new page was painted")
	}
	click("", "Tuples")
	if got := v.current.page.sectionRef(v.current.section); got != "/guide/types/#tuples" {
		t.Fatalf("outline click opened %s", got)
	}
	v.PaintFrame(132, 44)
	before := v.current.row
	if !v.Mouse(40, 8, "wheel-down") || v.current.row <= before {
		t.Fatal("wheel did not scroll article")
	}
	if !v.Mouse(1, 8, "wheel-down") || v.current.focus != focusNav {
		t.Fatal("wheel did not scroll sidebar")
	}
	v.Key("escape", "")
	v.open("/guide/types/#tuples")
	click("link", "Matching on Tuples")
	if v.current.page.Ref != "/guide/pattern-matching/" {
		t.Fatal("inline link did not open")
	}
	click("accent", "/")
	if v.current.mode != search {
		t.Fatal("footer click did not activate search")
	}
	v.Key("paste", "tuple")
	v.Key("return", "")
	click("selected", "> ")
	if v.current.mode != reader {
		t.Fatal("result click did not open page")
	}
}

func TestMouseLinkAcrossHeading(t *testing.T) {
	corpus, err := readCorpus(fstest.MapFS{"docs/a.md": {Data: []byte(`---
title: Sample
---
<a href="/a/">
<h2>Heading</h2>
Read more
</a>
`)}})
	if err != nil {
		t.Fatal(err)
	}
	v := Viewer{corpus: corpus}
	v.open("/a/#heading")
	for y, line := range v.PaintFrame(48, 20) {
		for _, run := range line.Runs {
			if run.Text == "Read more" {
				if !v.Mouse(run.X, y, "click") || v.current.page.sectionRef(v.current.section) != "/a/" {
					t.Fatal("link did not open its target")
				}
				return
			}
		}
	}
	t.Fatal("linked text not visible")
}
