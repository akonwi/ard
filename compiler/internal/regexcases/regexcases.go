// Package regexcases writes Ard programs that check `ard/regex` against Go's
// regexp package, which defines the semantics it follows. Each target's
// tests run the same programs.
package regexcases

import (
	"fmt"
	"math/rand"
	"regexp"
	"strconv"
	"strings"
)

// Program returns an Ard program that searches `count` random texts with
// random patterns, made from `seed`, and stops with a panic at the first
// whose matches, groups, replacement or split differ from what Go's regexp
// gives. Otherwise it prints how many it checked.
func Program(seed int64, count int) string {
	g := &generator{r: rand.New(rand.NewSource(seed))}
	var b strings.Builder
	b.WriteString(harness)
	b.WriteString("\nfn main() {\n  mut checked = 0\n")
	written := 0
	for written < count {
		pattern := g.pattern()
		re, err := regexp.Compile(pattern)
		if err != nil {
			continue
		}
		text := g.text()
		fmt.Fprintf(&b, "  checked =+ check(%s, %s, %s, %s, %s)\n",
			quote(pattern), quote(text), quote(spans(re, text)), quote(re.ReplaceAllString(text, "<$1>")), quote(parts(re.Split(text, -1))))
		written++
	}
	b.WriteString("  fmt::Println(\"{checked} patterns agree with Go\")\n}\n")
	return b.String()
}

// spans writes every match and its groups as `[start end ...]`, -1 for a
// group the match did not go through.
func spans(re *regexp.Regexp, text string) string {
	var b strings.Builder
	for _, found := range re.FindAllStringSubmatchIndex(text, -1) {
		b.WriteString("[")
		for i, at := range found {
			if i > 0 {
				b.WriteString(" ")
			}
			b.WriteString(strconv.Itoa(at))
		}
		b.WriteString("]")
	}
	return b.String()
}

func parts(texts []string) string {
	return "<" + strings.Join(texts, "|") + ">"
}

// quote writes text as an Ard string literal.
func quote(text string) string {
	text = strings.ReplaceAll(text, `\`, `\\`)
	text = strings.ReplaceAll(text, `"`, `\"`)
	text = strings.ReplaceAll(text, "{", `\{`)
	text = strings.ReplaceAll(text, "\n", `\n`)
	return `"` + text + `"`
}

type generator struct {
	r *rand.Rand
}

func (g *generator) pick(options ...string) string {
	return options[g.r.Intn(len(options))]
}

func (g *generator) pattern() string {
	if g.r.Intn(4) == 0 {
		return g.pick("(?i)", "(?m)", "(?s)", "(?U)") + g.expr(2)
	}
	return g.expr(2)
}

func (g *generator) expr(depth int) string {
	s := g.concat(depth)
	for g.r.Intn(3) == 0 {
		s += "|" + g.concat(depth)
	}
	return s
}

func (g *generator) concat(depth int) string {
	var b strings.Builder
	for i := 0; i < 1+g.r.Intn(4); i++ {
		b.WriteString(g.piece(depth))
	}
	return b.String()
}

func (g *generator) piece(depth int) string {
	a := g.atom(depth)
	switch a {
	case "^", "$", `\b`, `\B`, `\A`, `\z`:
		return a
	}
	switch g.r.Intn(10) {
	case 0:
		a += "*"
	case 1:
		a += "+"
	case 2:
		a += "?"
	case 3:
		a += g.pick("{2}", "{1,3}", "{0,2}", "{2,}")
	default:
		return a
	}
	if g.r.Intn(3) == 0 {
		a += "?"
	}
	return a
}

func (g *generator) atom(depth int) string {
	switch g.r.Intn(14) {
	case 0, 1, 2, 3:
		return g.pick("a", "b", "A", "B", "1", " ", "é")
	case 4:
		return "."
	case 5:
		return g.pick("[ab]", "[^a]", "[a-c]", `[^ \n]`, "[[:alpha:]]", `\d`, `\w`, `\s`, `\S`, "[é-ë]", "[A-Za-z]", `\.`)
	case 6:
		return g.pick("^", "$", `\b`, `\B`, `\A`, `\z`)
	case 7, 8:
		if depth > 0 {
			return "(" + g.expr(depth-1) + ")"
		}
	case 9:
		if depth > 0 {
			return "(?:" + g.expr(depth-1) + ")"
		}
	case 10:
		if depth > 0 {
			return "(?P<n" + strconv.Itoa(g.r.Intn(1000)) + ">" + g.expr(depth-1) + ")"
		}
	case 11:
		if depth > 0 {
			return "(?" + g.pick("i", "m", "s", "U", "i-s", "-i") + ":" + g.expr(depth-1) + ")"
		}
	}
	return g.pick("a", "b")
}

func (g *generator) text() string {
	var b strings.Builder
	for i := 0; i < g.r.Intn(12); i++ {
		b.WriteString(g.pick("a", "b", "A", "B", "1", " ", "\n", "é", "c", "."))
	}
	return b.String()
}

const harness = `use ard/regex

use go:fmt

fn spans(re: regex::Regex, text: Str) Str {
  mut out = ""
  for found in re.captures_all(text) {
    mut groups = ""
    for mut g = 0; g < found.size(); g =+ 1 {
      if g > 0 {
        groups = "{groups} "
      }
      match found.get(g) {
        m => { groups = "{groups}{m.start} {m.end}" },
        _ => { groups = "{groups}-1 -1" },
      }
    }
    out = "{out}[{groups}]"
  }
  out
}

fn check(pattern: Str, text: Str, want_spans: Str, want_replaced: Str, want_parts: Str) Int {
  let re = regex::compile(pattern).expect(pattern)
  let got_spans = spans(re, text)
  if got_spans != want_spans {
    panic("{pattern} on [{text}]: matches {got_spans}, Go has {want_spans}")
  }
  let got_replaced = re.replace_all(text, "<$1>")
  if got_replaced != want_replaced {
    panic("{pattern} on [{text}]: replaced [{got_replaced}], Go has [{want_replaced}]")
  }
  let got_parts = "<{Str::join(re.split(text), "|")}>"
  if got_parts != want_parts {
    panic("{pattern} on [{text}]: split {got_parts}, Go has {want_parts}")
  }
  1
}
`
