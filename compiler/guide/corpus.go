// Package guide serves the website documentation from the current compiler revision.
package guide

import (
	"bytes"
	"embed"
	"fmt"
	"io/fs"
	"net/url"
	"path"
	"sort"
	"strings"
	"sync"
	"unicode"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/renderer/html"
	nethtml "golang.org/x/net/html"
	"golang.org/x/net/html/atom"
	"golang.org/x/text/cases"
	"golang.org/x/text/language"
	"gopkg.in/yaml.v3"
)

//go:embed docs
var sources embed.FS

var load = sync.OnceValues(func() (*Corpus, error) { return readCorpus(sources) })

// Load builds the read-only corpus from the embedded canonical sources.
func Load() (*Corpus, error) { return load() }

type Corpus struct {
	Pages []*Page
	byRef map[string]*Page
}

type Page struct {
	Ref, Title, Description string
	Sections                []Section
}

type Section struct {
	Anchor, Title, Text string
	Level               int
	Links               []Link
	code                []codeBlock
	inline              []inlineSpan
}

type Link struct {
	Label, Target string
	Local         bool
}

func (p *Page) sectionRef(i int) string {
	if anchor := p.Sections[i].Anchor; anchor != "" {
		return p.Ref + "#" + (&url.URL{Fragment: anchor}).EscapedFragment()
	}
	return p.Ref
}

func readCorpus(files fs.FS) (*Corpus, error) {
	c := &Corpus{byRef: make(map[string]*Page)}
	md := goldmark.New(goldmark.WithExtensions(extension.GFM), goldmark.WithRendererOptions(html.WithUnsafe()))
	err := fs.WalkDir(files, "docs", func(file string, ent fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if ent.IsDir() || strings.HasPrefix(ent.Name(), "_") {
			return nil
		}
		ext := path.Ext(file)
		if ext != ".md" && ext != ".mdx" {
			return nil
		}
		src, err := fs.ReadFile(files, file)
		if err != nil {
			return err
		}
		p, err := readPage(md, strings.TrimPrefix(file, "docs/"), src)
		if err != nil {
			return fmt.Errorf("%s: %w", file, err)
		}
		if _, ok := c.byRef[p.Ref]; ok {
			return fmt.Errorf("duplicate guide page %s", p.Ref)
		}
		c.byRef[p.Ref] = p
		c.Pages = append(c.Pages, p)
		return nil
	})
	if err != nil {
		return nil, err
	}
	// Start with entry points rather than alphabetically jumping to Advanced.
	sort.Slice(c.Pages, func(i, j int) bool {
		a, b := c.Pages[i].Ref, c.Pages[j].Ref
		if orderA, orderB := browseOrder(a), browseOrder(b); orderA != orderB {
			return orderA < orderB
		}
		return a < b
	})
	for _, p := range c.Pages {
		for i := range p.Sections {
			for j, l := range p.Sections[i].Links {
				if u, err := url.Parse(l.Target); err == nil && u.Scheme == "" && u.Host == "" && l.Target != "" {
					base, _ := url.Parse(p.Ref)
					u = base.ResolveReference(u)
					ref := route(u.Path)
					if target := c.byRef[ref]; target != nil {
						l.Target, l.Local = ref, true
						if u.Fragment != "" && u.Fragment != "_top" {
							l.Target += "#" + u.EscapedFragment()
						}
					} else {
						l.Target = "https://ard-lang.dev" + u.String()
					}
				}
				p.Sections[i].Links[j] = l
			}
		}
	}
	return c, nil
}

func browseOrder(ref string) int {
	switch {
	case ref == "/":
		return 0
	case strings.HasPrefix(ref, "/getting-started/"):
		return 1
	case ref == "/guide/overview/":
		return 2
	case strings.HasPrefix(ref, "/guide/"):
		return 3
	case strings.HasPrefix(ref, "/advanced/"):
		return 4
	case strings.HasPrefix(ref, "/stdlib/"):
		return 5
	default:
		return 6
	}
}

func route(slug string) string {
	slug = strings.Trim(slug, "/")
	if slug == "" {
		return "/"
	}
	return "/" + slug + "/"
}

func readPage(md goldmark.Markdown, file string, src []byte) (*Page, error) {
	src = bytes.ReplaceAll(src, []byte("\r\n"), []byte("\n"))
	front, ok := bytes.CutPrefix(src, []byte("---\n"))
	if !ok {
		return nil, fmt.Errorf("expected frontmatter")
	}
	meta, body, ok := bytes.Cut(front, []byte("\n---\n"))
	if !ok {
		return nil, fmt.Errorf("unterminated frontmatter")
	}
	var info struct{ Title, Description, Slug string }
	if err := yaml.Unmarshal(meta, &info); err != nil {
		return nil, err
	}
	if strings.TrimSpace(info.Title) == "" {
		return nil, fmt.Errorf("missing title")
	}
	slug := info.Slug
	if slug == "" {
		segments := strings.Split(strings.TrimSuffix(file, path.Ext(file)), "/")
		for i, segment := range segments {
			segments[i] = slugify(segment)
		}
		slug = strings.Join(segments, "/")
		if slug == "index" {
			slug = ""
		} else {
			slug = strings.TrimSuffix(slug, "/index")
		}
	}
	if path.Ext(file) == ".mdx" {
		body = mdxBody(body)
	}
	var rendered bytes.Buffer
	if err := md.Convert(body, &rendered); err != nil {
		return nil, err
	}
	nodes, err := nethtml.ParseFragment(&rendered, &nethtml.Node{Type: nethtml.ElementNode, Data: "div", DataAtom: atom.Div})
	if err != nil {
		return nil, err
	}
	p := &Page{Ref: route(slug), Title: safeText(info.Title), Description: safeText(info.Description)}
	r := textRenderer{page: p, seen: map[string]bool{"_top": true}, section: Section{Title: p.Title}}
	for _, n := range nodes {
		r.render(n)
	}
	r.flush()
	return p, nil
}

// Resolve accepts the printed website-style path (with optional section anchor).
func (c *Corpus) Resolve(ref string) (*Page, int, error) {
	u, err := url.Parse(ref)
	if err != nil || u.Host != "" || u.Scheme != "" || u.RawQuery != "" || ref == "" {
		return nil, 0, fmt.Errorf("invalid guide reference %q", ref)
	}
	p := c.byRef[route(u.Path)]
	if p == nil {
		return nil, 0, fmt.Errorf("no guide page %q", u.Path)
	}
	if u.Fragment == "" || u.Fragment == "_top" {
		return p, 0, nil
	}
	for i, s := range p.Sections {
		if s.Anchor == u.Fragment {
			return p, i, nil
		}
	}
	return nil, 0, fmt.Errorf("no section %q in %s", u.Fragment, p.Ref)
}

// slugify follows the website's GitHub-style headings (heading text without
// markup, lowercase, punctuation removed except hyphens and underscores).
func slugify(s string) string {
	return strings.Map(func(r rune) rune {
		if r == ' ' {
			return '-'
		}
		if r == '-' || r == '_' || unicode.IsLetter(r) || unicode.IsNumber(r) || unicode.IsMark(r) {
			return r
		}
		return -1
	}, cases.Lower(language.Und).String(s))
}

func safeText(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\t' || r == '\n' {
			return r
		}
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
}
