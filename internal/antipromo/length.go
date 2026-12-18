package antipromo

import (
	"errors"
	"html"
	"strings"
	"unicode"
)

// The writer is asked for about TargetWords words but sometimes writes far
// more: one campaign got 6,323 words for a 3,000-word target, which took five
// minutes and left more sentences to rewrite. The whole hidden text, the
// disclaimer included, is kept to maxWordsPct percent of the target: the
// essay gets what the disclaimer leaves, and a longer essay is cut.
const maxWordsPct = 130

// keepPct is how much of its word budget a cut must keep to end at a
// paragraph, or else at a sentence. Below it the cut is at the last word
// that fits, so one huge paragraph or sentence can't empty the essay.
const keepPct = 90

// ErrNoRoom is returned when the disclaimer leaves too few words of the
// limit for an essay. It is a configuration error: retrying won't help.
var ErrNoRoom = errors.New("the anti-promo disclaimer leaves no room for the essay")

// maxWords is the most words the whole hidden text may have.
func (g *Generator) maxWords() int {
	return g.cfg.TargetWords * maxWordsPct / 100
}

// cutPoint is where a text can be cut: after the first n tokens and then
// part, the escaped start of token n.
type cutPoint struct {
	n     int
	part  string
	words int
	ok    bool
}

// capWords cuts HTML text to at most max words and returns it with how many
// words it removed. It cuts after the last whole paragraph that fits when
// that keeps at least keepPct percent of max; else after the last whole
// sentence that does; else after the last word that fits. Tags left open by
// the cut are closed and stray closing tags dropped, so the result is
// balanced HTML.
func capWords(text string, max int) (string, int) {
	total := countWords(text)
	if total <= max {
		return text, 0
	}
	if max <= 0 {
		return "", total
	}

	var para, sent, word cutPoint
	tokens := tokenize(text)
	words := 0
walk:
	for i, t := range tokens {
		if t.tag {
			if m := reTagName.FindStringSubmatch(t.text); m != nil && m[1] == "/" && strings.EqualFold(m[2], "p") {
				para = cutPoint{n: i + 1, words: words, ok: true}
			}
			continue
		}

		u := html.UnescapeString(t.text)
		ends := sentenceEnds(u)
		for _, end := range wordEnds(u) {
			if words+1 > max {
				break walk
			}
			words++
			word = cutPoint{n: i, part: html.EscapeString(u[:end]), words: words, ok: true}
			for len(ends) > 0 && ends[0] <= end {
				if ends[0] == end {
					sent = word
				}
				ends = ends[1:]
			}
		}
	}

	keep := max * keepPct / 100
	// A paragraph or sentence boundary must not take a valid essay below
	// the minimum when a word cut would fit.
	if max >= minWords && keep < minWords {
		keep = minWords
	}
	c := word
	switch {
	case para.ok && para.words >= keep:
		c = para
	case sent.ok && sent.words >= keep:
		c = sent
	}
	if !c.ok {
		return "", total
	}

	kept := append(append([]token{}, tokens[:c.n]...), token{text: c.part})
	out := strings.TrimSpace(balance(kept))
	return out, total - countWords(out)
}

// wordEnds returns where each word of s ends, split as countWords splits
// them.
func wordEnds(s string) []int {
	var out []int
	in := false
	for i, r := range s {
		sp := unicode.IsSpace(r)
		if in && sp {
			out = append(out, i)
		}
		in = !sp
	}
	if in {
		out = append(out, len(s))
	}
	return out
}

// sentenceEnds returns where each sentence of s ends with its own
// punctuation, closing quotes and brackets included.
func sentenceEnds(s string) []int {
	var out []int
	for _, loc := range reSentenceEnd.FindAllStringIndex(s, -1) {
		out = append(out, len(strings.TrimRightFunc(s[:loc[1]], unicode.IsSpace)))
	}
	return out
}

// balance joins tokens into HTML in which every tag the tokens open is
// closed and closing tags with no open tag are dropped.
func balance(tokens []token) string {
	var (
		b     strings.Builder
		stack []string
	)
	for _, t := range tokens {
		if !t.tag {
			b.WriteString(t.text)
			continue
		}
		m := reTagName.FindStringSubmatch(t.text)
		if m == nil {
			b.WriteString(t.text)
			continue
		}
		name := strings.ToLower(m[2])
		switch {
		case name == "br" || strings.HasSuffix(t.text, "/>"):
			b.WriteString(t.text)
		case m[1] != "/":
			stack = append(stack, name)
			b.WriteString(t.text)
		default:
			// Close the tag, and any tags opened inside it that weren't.
			at := -1
			for j := len(stack) - 1; j >= 0; j-- {
				if stack[j] == name {
					at = j
					break
				}
			}
			if at < 0 {
				continue
			}
			for j := len(stack) - 1; j > at; j-- {
				b.WriteString("</" + stack[j] + ">")
			}
			b.WriteString(t.text)
			stack = stack[:at]
		}
	}

	// Close what is still open, after the spaces left before the cut.
	out := strings.TrimRightFunc(b.String(), unicode.IsSpace)
	for j := len(stack) - 1; j >= 0; j-- {
		out += "</" + stack[j] + ">"
	}
	return out
}
