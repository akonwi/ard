package guide

// A hit is a half-open cell range in the last painted frame. Keeping hit
// regions alongside paint runs keeps clipping and responsive layout in sync.
type mouseHit struct {
	left, right int
	kind        string
	index       int
	link        inlineLinkRef
	key         string
}

// Mouse handles a viewport-relative click or wheel event.
func (v *Viewer) Mouse(x, y int, action string) bool {
	if x < 0 || y < 0 || x >= v.width || y >= len(v.mouseHits) {
		return false
	}
	switch action {
	case "click":
		for _, hit := range v.mouseHits[y] {
			if x < hit.left || x >= hit.right {
				continue
			}
			s := &v.current
			switch hit.kind {
			case "key":
				return v.Key(hit.key, "")
			case "nav":
				v.open(v.corpus.Pages[hit.index].Ref)
			case "outline":
				v.open(s.page.sectionRef(hit.index))
			case "list":
				s.selected = hit.index
				return v.Key("return", "")
			case "link":
				ref := hit.link
				if s.page == nil || ref.section < 0 || ref.section >= len(s.page.Sections) {
					return false
				}
				links := s.page.Sections[ref.section].Links
				if ref.index <= 0 || ref.index > len(links) {
					return false
				}
				v.follow(links[ref.index-1])
			default:
				return false
			}
			v.mouseHits = nil
			return true
		}
	case "wheel-up", "wheel-down":
		if v.height > 1 && y == 0 || v.height >= 3 && y == v.height-1 {
			return false
		}
		s := &v.current
		if s.mode == search {
			return false
		}
		if s.mode == reader {
			l := layoutReader(v.width, v.height)
			focus := focusArticle
			if (l.nav > 0 && x == l.nav-1) || (l.outline > 0 && x == v.width-l.outline) {
				return false
			}
			if x < l.nav-1 {
				focus = focusNav
			} else if l.outline > 0 && x > v.width-l.outline {
				focus = focusOutline
			}
			v.focusReader(focus)
		}
		delta := 3
		if action == "wheel-up" {
			delta = -delta
		}
		v.move(delta)
		// A burst of wheel events can keep scrolling this pane, but clicks
		// must wait for the rows to be repainted.
		clear(v.mouseHits)
		return true
	}
	return false
}
