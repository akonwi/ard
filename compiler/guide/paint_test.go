package guide

import (
	"strings"
	"testing"
	"testing/fstest"

	"github.com/rockorager/go-uucode"
)

func TestGuideCodePaint(t *testing.T) {
	c, err := readCorpus(fstest.MapFS{"docs/a.md": {Data: []byte("---\ntitle: Code\n---\n## Examples\n\n`inline` text stays prose.\n\n```ard\nlet thing = \"青少年\" // notes\nlet count = 42\n```\n\n```go\nvar name = `first\nsecond`\n```\n\n```text\nlet plain = 42\n```\n")}})
	if err != nil {
		t.Fatal(err)
	}
	v := &Viewer{corpus: c, current: view{mode: browse}}
	v.open("/a/#examples")
	for _, width := range []int{13, 72} {
		frame := v.PaintFrame(width, 40)
		var tokens = make(map[string]string)
		for _, line := range frame {
			var cells int
			for _, r := range line.Runs {
				if r.X < cells || r.X+uucode.StringWidth(r.Text) > width {
					t.Fatalf("width %d: invalid run %+v in %+v", width, r, line)
				}
				cells = r.X + uucode.StringWidth(r.Text)
				tokens[r.Role] += r.Text
			}
		}
		for role, text := range map[string]string{"heading": "Examples", "keyword": "letletvar", "string": "青少年", "comment": "// notes", "number": "42", "code": "plain"} {
			if !strings.Contains(tokens[role], text) {
				t.Errorf("width %d: role %s got %q, want %q", width, role, tokens[role], text)
			}
		}
		if !strings.Contains(tokens["string"], "second`") || strings.Contains(tokens["keyword"], "plain") {
			t.Errorf("invalid language scope: %v", tokens)
		}
	}
}

func TestGuideCodeTabsWrapLikeSpaces(t *testing.T) {
	for _, width := range []int{1, 3, 5, 9} {
		tab, spaces := wrapCode("    a\tb", 0, width, nil), wrapCode("    a    b", 0, width, nil)
		if len(tab) != len(spaces) {
			t.Errorf("width %d: tab creates %d rows; equivalent spaces create %d", width, len(tab), len(spaces))
			continue
		}
		for i := range tab {
			if tab[i].text() != spaces[i].text() {
				t.Errorf("width %d row %d: tab %q, spaces %q", width, i, tab[i].text(), spaces[i].text())
			}
		}
	}
}
