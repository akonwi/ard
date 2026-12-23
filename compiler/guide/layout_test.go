package guide

import (
	"github.com/rockorager/go-uucode"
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

func TestResponsiveGuide(t *testing.T) {
	v, err := NewViewer()
	if err != nil {
		t.Fatal(err)
	}
	v.open("/guide/types/#tuples")
	for _, tt := range []struct {
		width, height int
		nav, toc      bool
	}{
		{160, 32, true, true}, {117, 20, true, true}, {116, 20, true, false}, {76, 14, true, false}, {75, 14, false, false}, {132, 6, false, false}, {40, 8, false, false}, {14, 2, false, false}, {1, 1, false, false}, {132, 30, true, true},
	} {
		frame := v.PaintFrame(tt.width, tt.height)
		text := strings.Join(frameText(v, tt.width, tt.height), "\n")
		if len(frame) != tt.height || strings.Contains(text, "Documentation") != tt.nav || strings.Contains(text, "On this page") != tt.toc {
			t.Errorf("%dx%d: wrong frame geometry: %q", tt.width, tt.height, text)
		}
		for _, line := range frame {
			end := 0
			for _, run := range line.Runs {
				if run.X < end || run.X+uucode.StringWidth(run.Text) > tt.width {
					t.Errorf("%dx%d: run outside viewport: %+v", tt.width, tt.height, run)
				}
				end = run.X + uucode.StringWidth(run.Text)
			}
		}
		if v.current.page.sectionRef(v.current.section) != "/guide/types/#tuples" {
			t.Errorf("%dx%d: lost section: %d", tt.width, tt.height, v.current.section)
		}
	}
	v.Key("/", "")
	v.Key("paste", "tuple")
	for _, height := range []int{1, 2, 3} {
		if text := strings.Join(frameText(v, 20, height), "\n"); !strings.Contains(text, "tuple") {
			t.Errorf("height %d hid query: %q", height, text)
		}
	}
}
