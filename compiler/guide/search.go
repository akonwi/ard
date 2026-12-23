package guide

import (
	"fmt"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

const DefaultLimit = 8

type Hit struct {
	Ref     string `json:"ref"`
	Page    string `json:"page"`
	Section string `json:"section"`
	Snippet string `json:"snippet"`
}

type word struct {
	text       string
	start, end int
}

func words(s string) []word {
	var out []word
	start := -1
	for i, r := range s {
		if unicode.IsLetter(r) || unicode.IsNumber(r) || unicode.IsMark(r) || r == '_' {
			if start < 0 {
				start = i
			}
		} else if start >= 0 {
			out = append(out, word{strings.ToLower(s[start:i]), start, i})
			start = -1
		}
	}
	if start >= 0 {
		out = append(out, word{strings.ToLower(s[start:]), start, len(s)})
	}
	return out
}

type term struct {
	words  []word
	prefix bool
}

func queryTerms(query string) ([]term, error) {
	if len(query) > 4096 {
		return nil, fmt.Errorf("query exceeds 4096 bytes")
	}
	var terms []term
	for i, s := range strings.Split(query, `"`) {
		if i%2 == 1 {
			w := words(s)
			if len(w) == 0 {
				return nil, fmt.Errorf("empty quoted phrase")
			}
			terms = append(terms, term{words: w})
			continue
		}
		for _, part := range strings.Fields(s) {
			prefix := strings.HasSuffix(part, "*")
			ws := words(part)
			if prefix && (len(ws) == 0 || ws[len(ws)-1].end != len(part)-1) {
				return nil, fmt.Errorf("expected a word before '*'")
			}
			for i, w := range ws {
				terms = append(terms, term{words: []word{w}, prefix: prefix && i == len(ws)-1})
			}
		}
	}
	if strings.Count(query, `"`)%2 == 1 {
		return nil, fmt.Errorf("unclosed quoted phrase")
	}
	if len(terms) == 0 {
		return nil, fmt.Errorf("enter a word or phrase to search")
	}
	if len(terms) > 64 {
		return nil, fmt.Errorf("query exceeds 64 terms")
	}
	return terms, nil
}

func matches(haystack []word, i int, t term) bool {
	if i+len(t.words) > len(haystack) {
		return false
	}
	for j, w := range t.words {
		got := haystack[i+j].text
		if t.prefix && j == len(t.words)-1 {
			if !strings.HasPrefix(got, w.text) {
				return false
			}
		} else if got != w.text {
			return false
		}
	}
	return true
}

// Search requires all terms in a section or its headings. Section headings
// outweigh page titles, which outweigh body matches. Body frequency is capped
// so long reference sections don't eclipse focused answers.
func (c *Corpus) Search(query string, limit int) ([]Hit, error) {
	terms, err := queryTerms(query)
	if err != nil {
		return nil, err
	}
	type ranked struct {
		hit   Hit
		score int
	}
	var results []ranked
	phrase := term{words: words(query), prefix: terms[len(terms)-1].prefix}
	for _, page := range c.Pages {
		pageWords := words(page.Title)
		for i, section := range page.Sections {
			heading := words(section.Title)
			body := strings.Join(strings.Fields(section.Text), " ")
			if i == 0 && body == "" {
				body = page.Description
			}
			bodyWords := words(body)
			score := 0
			matchedAll, ownMatch := true, false
			focusScores := make([]int, len(bodyWords))
			for _, t := range terms {
				weight := 0
				for k := range heading {
					if matches(heading, k, t) {
						weight += 32
						ownMatch = true
						break
					}
				}
				if i != 0 {
					for k := range pageWords {
						if matches(pageWords, k, t) {
							weight += 10
							break
						}
					}
				}
				freq := 0
				for k := range bodyWords {
					if matches(bodyWords, k, t) {
						freq++
						ownMatch = true
						focusScores[k] += 1 + 2*len(t.words)
					}
				}
				weight += min(freq, 4) * 2
				if weight == 0 {
					matchedAll = false
					break
				}
				score += weight
			}
			if !matchedAll || !ownMatch {
				continue
			}
			if len(phrase.words) == len(heading) && matches(heading, 0, phrase) {
				score += 20
			}
			if len(phrase.words) > 1 {
				for k := range heading {
					if matches(heading, k, phrase) {
						score += 24
						break
					}
				}
				found := false
				for k := range bodyWords {
					if matches(bodyWords, k, phrase) {
						found = true
						focusScores[k] += 8
					}
				}
				if found {
					score += 12
				}
			}
			// Prefer a snippet window covering several query hits, not necessarily
			// the first occurrence of the most common term.
			focus, best := 0, 0
			for k, w := range bodyWords {
				if focusScores[k] == 0 {
					continue
				}
				weight := focusScores[k]
				for j := k + 1; j < len(bodyWords) && bodyWords[j].start-w.start <= 105; j++ {
					weight += focusScores[j]
				}
				if weight > best {
					best, focus = weight, w.start
				}
			}
			if body == "" {
				body = section.Title
			}
			results = append(results, ranked{Hit{page.sectionRef(i), page.Title, section.Title, snippet(body, focus)}, score})
		}
	}
	sort.Slice(results, func(i, j int) bool {
		if results[i].score != results[j].score {
			return results[i].score > results[j].score
		}
		return results[i].hit.Ref < results[j].hit.Ref
	})
	if limit > 0 && len(results) > limit {
		results = results[:limit]
	}
	hits := make([]Hit, len(results))
	for i, r := range results {
		hits[i] = r.hit
	}
	return hits, nil
}

func snippet(s string, focus int) string {
	const width = 184
	if utf8.RuneCountInString(s) <= width {
		return s
	}
	before, after := []rune(s[:focus]), []rune(s[focus:])
	start := max(0, len(before)-42)
	all := append(before, after...)
	end := min(len(all), start+width)
	if end == len(all) {
		start = max(0, end-width)
	}
	for i := start; start > 0 && i < min(len(before), start+20); i++ {
		if all[i] == ' ' {
			start = i + 1
			break
		}
	}
	for i := end - 1; end < len(all) && i > max(start, end-20); i-- {
		if all[i] == ' ' {
			end = i
			break
		}
	}
	out := strings.TrimSpace(string(all[start:end]))
	if start > 0 {
		out = "…" + out
	}
	if end < len(all) {
		out += "…"
	}
	return out
}
