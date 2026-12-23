package guide

import "strings"

const (
	focusArticle = iota
	focusNav
	focusOutline
)

type readerLayout struct {
	nav, article, outline int
	inset, spare          int
}

func layoutReader(width, height int) readerLayout {
	l := readerLayout{}
	if width >= 24 {
		l.inset = 1
	}
	if width >= 40 {
		l.inset = 2
	}
	if height >= 8 && width >= 76 {
		l.nav = min(28, 18+(width-76)/5)
	}
	if height >= 8 && width >= 117 {
		l.outline = min(28, 18+(width-117)/4)
	}
	available := width - l.nav - l.outline - 2*l.inset
	l.article = min(94, available)
	l.spare = available - l.article
	return l
}

func (v *Viewer) traverseReader(back bool) bool {
	l := layoutReader(v.width, v.height)
	if l.nav == 0 {
		return false
	}
	s := &v.current
	order := []int{focusArticle, focusNav}
	if l.outline > 0 {
		order = append(order, focusOutline)
	}
	for i, f := range order {
		if s.focus == f {
			delta := 1
			if back {
				delta = len(order) - 1
			}
			v.focusReader(order[(i+delta)%len(order)])
			return true
		}
	}
	return false
}

func (v *Viewer) focusReader(focus int) {
	s := &v.current
	if s.focus == focus {
		return
	}
	s.focus = focus
	if focus == focusNav {
		s.nav = v.pageIndex()
	}
	if focus == focusOutline {
		s.toc = s.section
	}
}

func (v *Viewer) pageIndex() int {
	for i, p := range v.corpus.Pages {
		if p == v.current.page {
			return i
		}
	}
	return 0
}

func navGroup(ref string) string {
	switch strings.Split(strings.Trim(ref, "/"), "/")[0] {
	case "guide":
		return "Language guide"
	case "advanced":
		return "Advanced"
	case "stdlib":
		return "Standard library"
	default:
		return "Get started"
	}
}

type railItem struct {
	title string
	index int
}

func (v *Viewer) navItems(spaced bool) []railItem {
	var items []railItem
	group := ""
	for i, p := range v.corpus.Pages {
		if g := navGroup(p.Ref); g != group {
			if spaced && group != "" {
				items = append(items, railItem{index: -1})
			}
			items = append(items, railItem{g, -1})
			group = g
		}
		items = append(items, railItem{p.Title, i})
	}
	return items
}

func outlineItems(page *Page) []railItem {
	list := make([]railItem, len(page.Sections))
	for i, s := range page.Sections {
		list[i] = railItem{strings.Repeat("  ", max(0, s.Level-2)) + s.Title, i}
	}
	return list
}

func drawRail(title, kind string, items []railItem, width, height, active, selection int, focused bool, top *int) []PaintLine {
	if width == 0 || height < 2 {
		return nil
	}
	labelRole := "muted"
	if focused {
		labelRole = "accent"
	}
	rows := []PaintLine{plainPaint(clip("  "+title, width), labelRole), {}}
	capacity := max(1, height-len(rows))
	target := active
	if focused {
		target = selection
	}
	for i, item := range items {
		if item.index != target {
			continue
		}
		*top = max(0, min(*top, max(0, len(items)-capacity)))
		if i < *top {
			*top = i
		}
		if i >= *top+capacity {
			*top = i - capacity + 1
		}
		break
	}
	start := *top
	if start < len(items) && items[start].title == "" && items[start].index < 0 {
		start++ // Do not start a scrolled rail on a group spacer.
	}
	end := min(len(items), start+capacity)
	for end > start && items[end-1].index < 0 {
		end-- // Leave the group heading with its first page.
	}
	for _, item := range items[start:end] {
		if item.title == "" && item.index < 0 {
			rows = append(rows, PaintLine{})
			continue
		}
		prefix, role := "  ", ""
		if item.index < 0 {
			role = "subheading"
		} else if item.index == active {
			prefix, role = "▸ ", "accent"
		}
		if focused && item.index == selection {
			prefix, role = "> ", "selected"
		}
		row := plainPaint(clip(prefix+item.title, width-2), role)
		if item.index >= 0 {
			row.hits = []mouseHit{{right: width - 1, kind: kind, index: item.index}}
		}
		rows = append(rows, row)
	}
	return rows
}

func mergePanels(dst *PaintLine, src PaintLine, x int) {
	for _, hit := range src.hits {
		hit.left += x
		hit.right += x
		dst.hits = append(dst.hits, hit)
	}
	for _, run := range src.Runs {
		run.X += x
		dst.Runs = append(dst.Runs, run)
	}
}

func (v *Viewer) readerBody(layout readerLayout, height int) ([]PaintLine, int, int) {
	s := &v.current
	rows, total := v.readerRows(s.page, layout.article)
	off := rowIndex(rows, s.row, s.wrapOffset)
	s.section = rows[off].section
	body := make([]PaintLine, height)
	left := drawRail("Documentation", "nav", v.navItems(height >= 12), layout.nav, height, v.pageIndex(), s.nav, s.focus == focusNav, &s.navTop)
	right := drawRail("On this page", "outline", outlineItems(s.page), layout.outline, height, s.section, s.toc, s.focus == focusOutline, &s.tocTop)
	for i := range body {
		if i < len(left) {
			mergePanels(&body[i], left[i], 0)
		}
		if layout.nav > 0 {
			mergePanels(&body[i], plainPaint("│", "muted"), layout.nav-1)
		}
		if off+i < len(rows) {
			mergePanels(&body[i], rows[off+i].line, layout.nav+layout.inset+layout.spare/2)
		}
		if layout.outline > 0 {
			x := layout.nav + layout.article + 2*layout.inset + layout.spare
			mergePanels(&body[i], plainPaint("│", "muted"), x)
			if i < len(right) {
				mergePanels(&body[i], right[i], x+1)
			}
		}
	}
	return body, rows[off].logical, total
}
