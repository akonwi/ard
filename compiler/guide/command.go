package guide

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
)

const Usage = `Usage: ard guide [--json] [--limit N] [query ...]
       ard guide --open <page[#section]>

Browse the embedded docs in a terminal or list pages when redirected.
Search words together, put a phrase in double quotes, or use a trailing * for a prefix.
Use --json for a ranked array of search hits (empty array when nothing matches).
Use ? for keyboard help in the viewer.

Examples:
  ard guide pattern matching
  ard guide --json '"pattern matching"'
  ard guide --open '/guide/types/#tuples'
`

// Run is the non-interactive handler shared by the bootstrap and release CLI.
func Run(args []string) int { return run(args, os.Stdout, os.Stderr) }

func run(args []string, out, errOut io.Writer) int {
	fail := func(err error) int {
		fmt.Fprintf(errOut, "error: %s\nhint: run `ard guide --help`\n", safeText(err.Error()))
		return 1
	}
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
		if _, err := fmt.Fprint(out, Usage); err != nil {
			return fail(err)
		}
		return 0
	}
	c, err := Load()
	if err != nil {
		return fail(err)
	}
	var text strings.Builder
	switch {
	case len(args) == 0:
		fmt.Fprintln(&text, "Ard Guide")
		for _, p := range c.Pages {
			fmt.Fprintf(&text, "%s\t%s\n", p.Ref, p.Title)
		}
		fmt.Fprintln(&text, "\nRead a page with ard guide --open <page>, or search with ard guide <words>.")
	case args[0] == "--open":
		if len(args) != 2 {
			return fail(fmt.Errorf("--open requires one page or section reference"))
		}
		p, start, err := c.Resolve(args[1])
		if err != nil {
			return fail(err)
		}
		fmt.Fprintf(&text, "%s  %s\n", p.Title, p.sectionRef(start))
		for i := start; i < len(p.Sections); i++ {
			s := p.Sections[i]
			if start != 0 && i > start && s.Level <= p.Sections[start].Level {
				break
			}
			if i != 0 {
				fmt.Fprintf(&text, "\n%s\n", s.Title)
			}
			if s.Text != "" {
				fmt.Fprintf(&text, "\n%s\n", s.Text)
			}
			for _, l := range s.Links {
				fmt.Fprintf(&text, "  %s → %s\n", l.Label, l.Target)
			}
		}
	default:
		limit := DefaultLimit
		asJSON := false
		var query []string
		for i := 0; i < len(args); i++ {
			arg := args[i]
			switch {
			case arg == "--":
				query = append(query, args[i+1:]...)
				i = len(args)
			case arg == "--json":
				asJSON = true
			case arg == "--limit":
				i++
				if i == len(args) {
					return fail(fmt.Errorf("--limit requires a number from 1 to 100"))
				}
				limit, err = strconv.Atoi(args[i])
				if err != nil || limit < 1 || limit > 100 {
					return fail(fmt.Errorf("--limit requires a number from 1 to 100"))
				}
			case strings.HasPrefix(arg, "-"):
				return fail(fmt.Errorf("unknown flag %q", arg))
			default:
				query = append(query, arg)
			}
		}
		hits, err := c.Search(strings.Join(query, " "), limit)
		if err != nil {
			return fail(err)
		}
		if asJSON {
			encoder := json.NewEncoder(out)
			encoder.SetEscapeHTML(false)
			if err := encoder.Encode(hits); err != nil {
				return fail(err)
			}
			return 0
		}
		if len(hits) == 0 {
			fmt.Fprintln(&text, "No matching sections.")
		}
		for i, h := range hits {
			if i > 0 {
				fmt.Fprintln(&text)
			}
			title := h.Page
			if h.Section != h.Page {
				title += " › " + h.Section
			}
			fmt.Fprintf(&text, "%s\n%s\n  %s\n", h.Ref, title, h.Snippet)
		}
	}
	if _, err := io.WriteString(out, text.String()); err != nil {
		return fail(err)
	}
	return 0
}
