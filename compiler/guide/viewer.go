package guide

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/rockorager/go-uucode"
)

const (
	browse   = "Browse"
	search   = "Search"
	results  = "Results"
	reader   = "Read"
	outline  = "Outline"
	links    = "Links"
	help     = "Help"
	external = "External link"
)

type view struct {
	mode                     string
	page                     *Page
	query, message           string
	hits                     []Hit
	choices                  []choice
	selected, top            int
	section, row, wrapOffset int
}

type choice struct {
	label, ref string
	local      bool
}

type Viewer struct {
	corpus                   *Corpus
	current                  view
	history                  []view
	height, width            int
	end                      bool
	exitCode                 int
	cachedPage               *Page
	cachedWidth, cachedTotal int
	cachedRows               []wrappedRow
}

func NewViewer() (*Viewer, error) {
	c, err := Load()
	if err != nil {
		return nil, err
	}
	return &Viewer{corpus: c, current: view{mode: browse}}, nil
}

func (v *Viewer) Done() bool    { return v.end }
func (v *Viewer) ExitCode() int { return v.exitCode }

func (v *Viewer) push(s view) {
	v.history = append(v.history, v.current)
	v.current = s
}

func (v *Viewer) open(ref string) {
	p, i, err := v.corpus.Resolve(ref)
	if err != nil {
		v.current.message = err.Error()
		return
	}
	row := 0
	for n := 0; n < i; n++ {
		row += len(sectionRows(p.Sections[n], n))
	}
	v.push(view{mode: reader, page: p, row: row, section: i})
}

func (v *Viewer) pick(mode string) {
	s := &v.current
	var items []choice
	if mode == outline {
		for i, h := range s.page.Sections {
			label := strings.Repeat("  ", max(0, h.Level-2)) + h.Title
			items = append(items, choice{label, s.page.sectionRef(i), true})
		}
	} else {
		seen := make(map[Link]bool)
		// Put the links closest to the current reading position first.
		for i := range s.page.Sections {
			section := s.page.Sections[(s.section+i)%len(s.page.Sections)]
			for _, l := range section.Links {
				if !seen[l] {
					items = append(items, choice{l.Label, l.Target, l.Local})
					seen[l] = true
				}
			}
		}
	}
	v.push(view{mode: mode, page: s.page, choices: items})
}

const jumpEnd = 1 << 30

func (v *Viewer) move(delta int) {
	s := &v.current
	switch s.mode {
	case reader:
		rows, _ := v.readerRows(s.page, max(1, v.width))
		idx := rowIndex(rows, s.row, s.wrapOffset)
		// Anchor jumps can already sit beyond the last full viewport; scrolling
		// down from one must not move backwards or land on a blank spacer.
		last := len(rows) - 1
		for last > 0 && strings.TrimSpace(rows[last].line.text()) == "" {
			last--
		}
		if delta == jumpEnd {
			idx = max(0, last-max(0, v.height-3))
		} else {
			bottom := min(last, max(idx, last-max(0, v.height-3)))
			idx = max(0, min(bottom, idx+delta))
		}
		s.row, s.wrapOffset, s.section = rows[idx].logical, rows[idx].wrap, rows[idx].section
	case help, external:
		maxTop := max(0, len(v.overlayRows(max(1, v.width)))-max(1, v.height-2))
		s.top = max(0, min(maxTop, s.top+delta))
	default:
		n := len(s.choices)
		if s.mode == browse {
			n = len(v.corpus.Pages)
		}
		if s.mode == results {
			n = len(s.hits)
		}
		s.selected = max(0, min(n-1, s.selected+delta))
	}
}

// Key handles a normalized Cooper key (or pasted text), reporting whether the
// viewport needs to repaint. An empty key with nonempty text is also accepted.
func (v *Viewer) Key(key, text string) bool {
	s := &v.current
	if key == "ctrl+c" {
		v.end, v.exitCode = true, 130
		return true
	}
	if key == "escape" || (s.mode != search && key == "backspace") {
		if i := len(v.history) - 1; i >= 0 {
			v.current = v.history[i]
			v.history = v.history[:i]
		} else {
			v.end = true
		}
		return true
	}
	if s.mode == search {
		switch key {
		case "return":
			hits, err := v.corpus.Search(s.query, 0)
			if err != nil {
				s.message = err.Error()
			} else {
				if last := len(v.history) - 1; last >= 0 && v.history[last].mode == results {
					v.history = v.history[:last]
				}
				*s = view{mode: results, query: s.query, hits: hits}
			}
		case "backspace":
			it := uucode.NewGraphemeIterator(s.query)
			start := 0
			for g, ok := it.Next(); ok; g, ok = it.Next() {
				start = g.Start
			}
			s.query = s.query[:start]
			s.message = ""
		default:
			text = strings.NewReplacer("\n", " ", "\r", " ", "\t", " ").Replace(safeText(text))
			if text == "" || len(s.query)+len(text) > 4096 {
				return false
			}
			s.query += text
			s.message = ""
		}
		return true
	}
	if key == "" {
		key = text
	}
	switch key {
	case "q":
		v.end = true
	case "?":
		if s.mode == help && len(v.history) > 0 {
			return v.Key("escape", "")
		}
		v.push(view{mode: help})
	case "/":
		query := ""
		if s.mode == results {
			query = s.query
		}
		v.push(view{mode: search, query: query})
	case "up", "k":
		v.move(-1)
	case "down", "j":
		v.move(1)
	case "page_up":
		v.move(-max(1, v.height-4))
	case "page_down":
		v.move(max(1, v.height-4))
	case "home", "g":
		v.move(-1 << 30)
	case "end", "G":
		v.move(jumpEnd)
	case "o", "l":
		if s.mode != reader {
			return false
		}
		if key == "o" {
			v.pick(outline)
		} else {
			v.pick(links)
		}
	case "return":
		switch s.mode {
		case browse:
			v.open(v.corpus.Pages[s.selected].Ref)
		case results:
			if len(s.hits) > 0 {
				v.open(s.hits[s.selected].Ref)
			}
		case outline, links:
			if len(s.choices) > 0 {
				c := s.choices[s.selected]
				if c.local {
					v.open(c.ref)
				} else {
					v.push(view{mode: external, message: c.ref})
				}
			}
		default:
			return false
		}
	default:
		return false
	}
	return true
}

type wrappedRow struct {
	logical, wrap, section int
	line                   PaintLine
}

func sectionRows(s Section, i int) []string {
	var rows []string
	if i != 0 {
		rows = append(rows, s.Title, "")
	}
	if s.Text != "" {
		rows = append(rows, strings.Split(s.Text, "\n")...)
		rows = append(rows, "")
	}
	return rows
}

func (v *Viewer) readerRows(page *Page, width int) ([]wrappedRow, int) {
	if v.cachedPage == page && v.cachedWidth == width {
		return v.cachedRows, v.cachedTotal
	}
	var rows []wrappedRow
	logical := 0
	for i, s := range page.Sections {
		lines := sectionRows(s, i)
		bodyStart := 0
		if i != 0 {
			bodyStart = 2
		}
		offset, blockIndex := 0, 0
		for n, line := range lines {
			var painted []PaintLine
			if n >= bodyStart {
				for blockIndex < len(s.code) && s.code[blockIndex].end <= offset {
					blockIndex++
				}
				if blockIndex < len(s.code) && s.code[blockIndex].start <= offset {
					block := s.code[blockIndex]
					painted = wrapCode(line, offset-block.start, width, block.tokens)
				}
				offset += len(line) + 1
			}
			if painted == nil {
				role := ""
				if n == 0 && i != 0 {
					role = "heading"
					if s.Level > 2 {
						role = "subheading"
					}
				}
				for _, text := range wrapLine(line, width) {
					painted = append(painted, plainPaint(text, role))
				}
			}
			for j, line := range painted {
				rows = append(rows, wrappedRow{logical, j, i, line})
			}
			logical++
		}
	}
	if len(rows) == 0 {
		rows = append(rows, wrappedRow{})
	}
	v.cachedPage, v.cachedWidth, v.cachedRows, v.cachedTotal = page, width, rows, logical
	return rows, logical
}

func rowIndex(rows []wrappedRow, logical, wrap int) int {
	idx := 0
	for i, r := range rows {
		if r.logical > logical || (r.logical == logical && r.wrap > wrap) {
			break
		}
		idx = i
	}
	return idx
}

// PaintFrame returns the full viewport in cell-width-aware lines. No ANSI escapes:
// Cooper owns rendering and terminal restoration.
func (v *Viewer) PaintFrame(width, height int) []PaintLine {
	if width <= 0 || height <= 0 {
		return nil
	}
	v.width, v.height = width, height
	s := &v.current
	header := "Ard Guide  /  " + s.mode
	if s.page != nil {
		header += "  /  " + s.page.Title
	}
	if s.mode == results {
		header += fmt.Sprintf("  (%d)", len(s.hits))
	}
	footer := "↑↓ Move   Enter Open   / Search   ? Help   q Quit"
	if s.mode == reader {
		footer = "↑↓ Scroll   o Outline   l Links   Esc Back   ? Help"
	}
	if s.mode == reader && width >= 65 {
		footer = "↑↓ Scroll   o Outline   l Links   / Search   Esc Back   ? Help"
	}
	if s.mode == search {
		footer = "Enter Search   Esc Back   Ctrl+C Quit"
	}
	if s.mode == outline || s.mode == links || s.mode == results {
		footer = "↑↓ Move   Enter Open   Esc Back   / Search   ? Help"
	}
	if s.mode == help || s.mode == external {
		footer = "Esc Back   q Quit"
	}
	if width < 54 {
		footer = "? Help  Esc Back  q Quit"
		if s.mode == search {
			footer = "Enter Search  Esc Back"
		}
	}
	if height == 1 {
		return []PaintLine{paintChrome(header, width, "header")}
	}
	available := height - 2
	frame := []PaintLine{paintChrome(header, width, "header")}
	var body []PaintLine
	switch s.mode {
	case reader:
		rows, total := v.readerRows(s.page, width)
		off := rowIndex(rows, s.row, s.wrapOffset)
		s.section = rows[off].section
		ref := s.page.sectionRef(s.section)
		header = s.page.Title + "  " + ref
		if width >= uucode.StringWidth(header)+10 {
			header += fmt.Sprintf("  %d%%", min(100, 100*(rows[off].logical+1)/max(1, total)))
		}
		frame[0] = paintChrome(header, width, "header")
		for _, r := range rows[off:min(off+available, len(rows))] {
			body = append(body, r.line)
		}
	case search:
		body = append(body, PaintLine{}, plainPaint(clip("> "+tail(s.query, max(1, width-2)), width), "accent"))
		if s.message != "" {
			body = append(body, PaintLine{}, plainPaint(clip(s.message, width), "accent"))
		}
	case help, external:
		rows := v.overlayRows(width)
		s.top = min(s.top, max(0, len(rows)-available))
		for _, line := range rows[s.top:] {
			body = append(body, plainPaint(line, ""))
		}
	default:
		body = v.listRows(width, available)
	}
	for i := 0; i < available; i++ {
		if i < len(body) {
			frame = append(frame, body[i])
		} else {
			frame = append(frame, PaintLine{})
		}
	}
	return append(frame, paintChrome(footer, width, "footer"))
}

func (v *Viewer) overlayRows(width int) []string {
	var lines []string
	if v.current.mode == help {
		lines = []string{"", "↑ / ↓ or j / k     Move or scroll", "Page Up / Down     Move one screen", "Home / End, g / G  Start or end", "Enter              Open selected page, section, or link", "/                  Search the embedded docs", "o / l              Page outline / links", "Esc / Backspace    Back", "?                  Toggle this help", "q / Ctrl+C         Quit", "", "External links show their URL without going online."}
	} else {
		lines = []string{"", "Open this URL in your browser:", v.current.message}
	}
	var rows []string
	for _, line := range lines {
		rows = append(rows, wrapLine(line, width)...)
	}
	return rows
}

func (v *Viewer) listRows(width, available int) []PaintLine {
	s := &v.current
	var items []string
	var detail []string
	switch s.mode {
	case browse:
		for _, p := range v.corpus.Pages {
			items = append(items, p.Title+"  ·  "+p.Ref)
		}
		if available >= 10 {
			detail = wrapLine(v.corpus.Pages[s.selected].Description, width)
		}
	case results:
		for _, h := range s.hits {
			title := h.Page
			if h.Section != h.Page {
				title += "  ›  " + h.Section
			}
			items = append(items, title)
		}
		if len(items) == 0 {
			return []PaintLine{{}, plainPaint(clip("No matching sections.", width), "heading"), plainPaint(clip("Press / to edit the query.", width), "muted")}
		}
		if available >= 6 {
			h := s.hits[s.selected]
			detail = append([]string{h.Ref}, wrapLine(h.Snippet, width)...)
		}
	default:
		for _, c := range s.choices {
			label := c.label
			if s.mode == links {
				label += "  →  " + c.ref
			}
			items = append(items, label)
		}
		if len(items) == 0 {
			return []PaintLine{{}, plainPaint(clip("No links on this page.", width), "muted")}
		}
	}
	if available <= 0 {
		return nil
	}
	var rows []PaintLine
	if s.message != "" && available > 2 {
		rows = append(rows, plainPaint(clip(s.message, width), "accent"))
	}
	if s.mode == results && available > 3 {
		rows = append(rows, plainPaint(clip("Query: "+s.query, width), "accent"))
	}
	remaining := available - len(rows)
	if len(detail) > 0 && remaining >= 4 {
		detail = detail[:min(len(detail), min(4, remaining-3))]
		remaining -= len(detail) + 1
	} else {
		detail = nil
	}
	s.top = max(0, min(s.top, max(0, len(items)-remaining)))
	if s.selected < s.top {
		s.top = s.selected
	}
	if s.selected >= s.top+remaining {
		s.top = s.selected - remaining + 1
	}
	for i := s.top; i < min(s.top+remaining, len(items)); i++ {
		marker := "  "
		if i == s.selected {
			text := clip("> "+items[i], width)
			rows = append(rows, plainPaint(text+strings.Repeat(" ", width-uucode.StringWidth(text)), "selected"))
		} else {
			rows = append(rows, paintChrome(marker+items[i], width, ""))
		}
	}
	if len(detail) > 0 {
		rows = append(rows, PaintLine{})
		for i, line := range detail {
			role := "muted"
			if s.mode == results && i == 0 {
				role = "accent"
			}
			rows = append(rows, plainPaint(clip(line, width), role))
		}
	}
	return rows
}

func clip(s string, width int) string {
	if width <= 0 {
		return ""
	}
	if uucode.StringWidth(s) <= width {
		return s
	}
	i := fit(s, width-1)
	return s[:i] + "…"
}

func tail(s string, width int) string {
	if uucode.StringWidth(s) <= width {
		return s
	}
	it := uucode.NewGraphemeIterator(s)
	remaining := uucode.StringWidth(s)
	for g, ok := it.Next(); ok; g, ok = it.Next() {
		remaining -= uucode.StringWidth(s[g.Start:g.End])
		if remaining < width {
			return "…" + s[g.End:]
		}
	}
	return "…"
}

func fit(s string, width int) int {
	it := uucode.NewGraphemeIterator(s)
	end := 0
	for g, ok := it.Next(); ok; g, ok = it.Next() {
		width -= uucode.StringWidth(s[g.Start:g.End])
		if width < 0 {
			break
		}
		end = g.End
	}
	return end
}

func wrapLine(s string, width int) []string {
	s = strings.ReplaceAll(s, "\t", "    ")
	var rows []string
	code := strings.HasPrefix(s, "    ")
	for uucode.StringWidth(s) > width {
		n := fit(s, width)
		if n == 0 {
			_, n = utf8.DecodeRuneInString(s)
			rows = append(rows, "…")
			s = s[n:]
			continue
		}
		if !code {
			if i := strings.LastIndexByte(s[:n], ' '); i > 0 {
				n = i
			}
		}
		rows = append(rows, s[:n])
		s = s[n:]
		if !code {
			s = strings.TrimLeft(s, " ")
		}
	}
	return append(rows, s)
}
