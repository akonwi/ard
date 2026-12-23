package guide

import (
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"golang.org/x/net/html"
)

func TestEmbeddedLinksResolve(t *testing.T) {
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range c.Pages {
		seen := make(map[string]bool)
		for _, s := range p.Sections {
			if seen[s.Anchor] {
				t.Errorf("%s: duplicate anchor %q", p.Ref, s.Anchor)
			}
			seen[s.Anchor] = true
			for _, l := range s.Links {
				if l.Local {
					if _, _, err := c.Resolve(l.Target); err != nil {
						t.Errorf("%s: %s: %v", p.Ref, l.Label, err)
					}
				}
			}
		}
	}
}

// Run after Astro builds the official website to compare its actual routes and
// heading IDs, not a second manifest or snapshots maintained by hand.
func TestWebsiteParity(t *testing.T) {
	dist := os.Getenv("ARD_GUIDE_SITE")
	if dist == "" {
		t.Skip("set ARD_GUIDE_SITE to the built website's dist directory")
	}
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	routes := make(map[string]bool)
	err = filepath.WalkDir(dist, func(file string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Name() != "index.html" {
			return nil
		}
		rel, err := filepath.Rel(dist, filepath.Dir(file))
		if err != nil {
			return err
		}
		if rel == "." {
			rel = ""
		}
		routes[route(filepath.ToSlash(rel))] = true
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range c.Pages {
		t.Run(p.Ref, func(t *testing.T) {
			delete(routes, p.Ref)
			file, err := os.Open(filepath.Join(dist, strings.Trim(p.Ref, "/"), "index.html"))
			if err != nil {
				t.Fatal(err)
			}
			defer file.Close()
			doc, err := html.Parse(file)
			if err != nil {
				t.Fatal(err)
			}
			content := findContent(doc)
			if content == nil {
				t.Fatal("no Starlight document body")
			}
			var got, want []string
			var visit func(*html.Node)
			visit = func(n *html.Node) {
				if isHeading(n.Data) {
					if id := attr(n, "id"); id != "" {
						want = append(want, id)
					} else {
						t.Errorf("website heading lacks an anchor: %q", nodeText(n))
					}
				}
				for child := n.FirstChild; child != nil; child = child.NextSibling {
					visit(child)
				}
			}
			visit(content)
			for _, s := range p.Sections[1:] {
				got = append(got, s.Anchor)
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("guide anchors differ from website\n got: %v\nwant: %v", got, want)
			}
		})
	}
	for ref := range routes {
		t.Errorf("website route not embedded: %s", ref)
	}
}

func findContent(n *html.Node) *html.Node {
	if n.Type == html.ElementNode {
		for _, class := range strings.Fields(attr(n, "class")) {
			if class == "sl-markdown-content" {
				return n
			}
		}
	}
	for child := n.FirstChild; child != nil; child = child.NextSibling {
		if content := findContent(child); content != nil {
			return content
		}
	}
	return nil
}
