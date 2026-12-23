package guide

import (
	"strings"
	"testing"
)

func TestDocumentationLayout(t *testing.T) {
	v, err := NewViewer()
	if err != nil {
		t.Fatal(err)
	}
	v.open("/guide/types/#tuples")
	wide := strings.Join(frameText(v, 132, 26), "\n")
	for _, want := range []string{"Documentation", "On this page", "Tuples", "╭─ Ard", "╰", "│ fn min_max"} {
		if !strings.Contains(wide, want) {
			t.Errorf("missing %q in wide reader", want)
		}
	}
	v.Key("tab", "")
	v.Key("down", "")
	v.Key("return", "")
	if v.current.page.Ref == "/guide/types/" {
		t.Fatal("sidebar did not navigate")
	}
	v.Key("escape", "")
	v.PaintFrame(132, 26)
	v.Key("shift+tab", "")
	v.Key("up", "")
	v.Key("return", "")
	if v.current.page.Ref != "/guide/types/" || v.current.section == 0 {
		t.Fatal("outline did not navigate")
	}
	compact := strings.Join(frameText(v, 68, 24), "\n")
	if strings.Contains(compact, "Documentation") || strings.Contains(compact, "On this page") {
		t.Fatal("sidebars should collapse")
	}
	if v.current.focus != focusArticle {
		t.Fatal("resize left focus in a hidden pane")
	}
}
