package guide

import (
	"bytes"
	"fmt"
	"regexp"
	"strings"

	"golang.org/x/net/html"
)

var (
	fenceStart = regexp.MustCompile("^ {0,3}(`{3,}|~{3,})")
	mdxSpace   = regexp.MustCompile(`\{'( +)'\}`)
	mdxImport  = regexp.MustCompile(`^import\s+[\w]+\s+from\s+['"][^'"]+['"];?$`)
)

// The MDX docs use Markdown plus declarative HTML for the splash layout. Drop
// asset imports and translate literal JSX whitespace outside fenced examples;
// never evaluate JSX or import modules in the CLI.
func mdxBody(body []byte) []byte {
	lines := bytes.Split(body, []byte("\n"))
	var fence []byte
	inPre := false
	for i, line := range lines {
		start := fenceStart.FindSubmatch(line)
		if len(fence) > 0 {
			if len(start) > 0 && start[1][0] == fence[0] && len(start[1]) >= len(fence) && len(bytes.TrimSpace(bytes.TrimLeft(bytes.TrimSpace(line), string(fence[0])))) == 0 {
				fence = nil
			}
			continue
		}
		if len(start) > 0 {
			fence = start[1]
			continue
		}
		if mdxImport.Match(bytes.TrimSpace(line)) {
			lines[i] = nil
			continue
		}
		line = mdxSpace.ReplaceAll(line, []byte("$1"))
		// JSX layout tags are often indented more than Markdown permits for
		// HTML blocks. Avoid interpreting layout markup as an indented example.
		if trimmed := bytes.TrimLeft(line, " \t"); !inPre && bytes.HasPrefix(trimmed, []byte("<")) {
			line = trimmed
		}
		if bytes.HasPrefix(line, []byte("<pre")) {
			inPre = true
		}
		if bytes.Contains(line, []byte("</pre>")) {
			inPre = false
		}
		lines[i] = line
	}
	return bytes.Join(lines, []byte("\n"))
}

type textRenderer struct {
	page                    *Page
	seen                    map[string]bool
	section                 Section
	text                    strings.Builder
	pending                 string
	inlineRole              string
	pendingRole             string
	inlineLink, pendingLink inlineLinkRef
}

func (r *textRenderer) flush() {
	r.section.Text = strings.Trim(r.text.String(), "\n")
	r.page.Sections = append(r.page.Sections, r.section)
	r.text.Reset()
	r.pending = ""
	r.pendingRole = ""
	r.pendingLink = inlineLinkRef{}
}

func attr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val
		}
	}
	return ""
}

func nodeText(n *html.Node) string {
	if n.Type == html.TextNode {
		return safeText(n.Data)
	}
	if attr(n, "aria-hidden") == "true" {
		return ""
	}
	if n.Data == "br" {
		return " "
	}
	var b strings.Builder
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		b.WriteString(nodeText(c))
	}
	return b.String()
}

func (r *textRenderer) write(s string) {
	if s == "" {
		return
	}
	if r.text.Len() > 0 {
		r.text.WriteString(r.pending)
	}
	r.pending = ""
	r.pendingRole = ""
	r.pendingLink = inlineLinkRef{}
	r.text.WriteString(s)
}

func (r *textRenderer) writeInline(s string) {
	before := r.text.Len()
	joinSpace := r.pending == " " && r.pendingRole == r.inlineRole && r.pendingLink == r.inlineLink
	r.write(s)
	if s == "" || r.inlineRole == "" {
		return
	}
	end := r.text.Len()
	start := end - len(s)
	spans := r.section.inline
	if len(spans) > 0 {
		last := &spans[len(spans)-1]
		if last.role == r.inlineRole && last.link == r.inlineLink && (last.end == start || (joinSpace && last.end == before)) {
			last.end = end
			return
		}
	}
	r.section.inline = append(spans, inlineSpan{start, end, r.inlineRole, r.inlineLink})
}

func (r *textRenderer) space(s string) {
	if r.pending == "" || (s != " " && len(s) >= len(r.pending)) {
		r.pending = s
		r.pendingRole = r.inlineRole
		r.pendingLink = r.inlineLink
	}
}

func isHeading(tag string) bool {
	return len(tag) == 2 && tag[0] == 'h' && tag[1] >= '1' && tag[1] <= '6'
}

func startsListItem(n *html.Node) bool {
	if n.Parent == nil || n.Parent.Data != "li" {
		return false
	}
	for prev := n.PrevSibling; prev != nil; prev = prev.PrevSibling {
		if prev.Type != html.CommentNode && (prev.Type != html.TextNode || strings.TrimSpace(prev.Data) != "") {
			return false
		}
	}
	return true
}

func (r *textRenderer) render(n *html.Node) {
	if n.Type == html.TextNode {
		s := safeText(n.Data)
		fields := strings.Fields(s)
		if strings.TrimLeft(s, " \t\n\r") != s {
			r.space(" ")
		}
		r.writeInline(strings.Join(fields, " "))
		if strings.TrimRight(s, " \t\n\r") != s {
			r.space(" ")
		}
		return
	}
	if n.Type != html.ElementNode || attr(n, "aria-hidden") == "true" {
		return
	}
	if isHeading(n.Data) {
		title := strings.Join(strings.Fields(nodeText(n)), " ")
		anchor := attr(n, "id")
		if anchor == "" {
			base := slugify(title)
			if base == "" {
				base = "section"
			}
			anchor = base
			for i := 1; r.seen[anchor]; i++ {
				anchor = fmt.Sprintf("%s-%d", base, i)
			}
		}
		if attr(n, "id") == "" {
			// Astro removes one final hyphen after resolving duplicate slugs.
			r.seen[anchor] = true
			anchor = strings.TrimSuffix(anchor, "-")
		}
		r.flush()
		r.section = Section{Anchor: anchor, Title: title, Level: int(n.Data[1] - '0')}
		return
	}
	var end, role string
	outerLink := r.inlineLink
	switch n.Data {
	case "style", "script", "template", "img":
		return
	case "br":
		r.space("\n")
		return
	case "p":
		if startsListItem(n) {
			// A loose Markdown list wraps its first paragraph in <p>.
			// Keep it next to the list marker, ignoring HTML whitespace.
			r.pending = ""
		} else {
			r.space("\n\n")
		}
		end = "\n\n"
	case "section", "div", "blockquote", "table", "ul", "ol", "dl", "article", "hr":
		r.space("\n\n")
		end = "\n\n"
	case "li":
		r.space("\n")
		prefix := "• "
		if n.Parent != nil && n.Parent.Data == "ol" {
			num := 1
			if start := attr(n.Parent, "start"); start != "" {
				fmt.Sscanf(start, "%d", &num)
			}
			for p := n.PrevSibling; p != nil; p = p.PrevSibling {
				if p.Data == "li" {
					num++
				}
			}
			prefix = fmt.Sprintf("%d. ", num)
		}
		r.write(prefix)
		end = "\n"
	case "tr":
		r.space("\n")
		end = "\n"
	case "td", "th":
		for prev := n.PrevSibling; prev != nil; prev = prev.PrevSibling {
			if prev.Type != html.ElementNode {
				continue
			}
			r.space(" ")
			r.write("|")
			r.space(" ")
			break
		}
	case "pre":
		r.space("\n\n")
		code := strings.TrimSuffix(nodeText(n), "\n")
		// Indent code rather than using fences, which may occur in examples.
		display := "    " + strings.ReplaceAll(code, "\n", "\n    ")
		r.write(display)
		language := ""
		for child := n.FirstChild; child != nil; child = child.NextSibling {
			if child.Data == "code" {
				for _, class := range strings.Fields(attr(child, "class")) {
					if value, ok := strings.CutPrefix(class, "language-"); ok {
						language = value
						break
					}
				}
				break
			}
		}
		r.section.code = append(r.section.code, codeBlock{start: r.text.Len() - len(display), end: r.text.Len(), tokens: highlightCode(display, language), language: language})
		r.space("\n\n")
		return
	case "code":
		role = "inline-code"
	case "strong", "b":
		role = "strong"
	case "em", "i":
		role = "emphasis"
	case "a":
		if dest := safeText(attr(n, "href")); dest != "" {
			label := strings.Join(strings.Fields(nodeText(n)), " ")
			if label == "" {
				label = dest
			}
			r.section.Links = append(r.section.Links, Link{Label: label, Target: dest})
			role = "link"
			r.inlineLink = inlineLinkRef{section: len(r.page.Sections), index: len(r.section.Links)}
		}
	}
	outer := r.inlineRole
	if inlinePriority(role) > inlinePriority(outer) {
		r.inlineRole = role
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		r.render(c)
	}
	r.inlineRole = outer
	r.inlineLink = outerLink
	if end != "" {
		r.space(end)
	}
}
