package antipromo

import "strings"

// The writer is asked for about TargetWords words but sometimes writes far
// more: one campaign got 6,323 words for a 3,000-word target, which took five
// minutes and left more sentences to rewrite. An essay longer than
// maxWordsPct percent of the target is cut at the end of a paragraph.
const maxWordsPct = 130

// maxWords is the most words an essay may have.
func (g *Generator) maxWords() int {
	return g.cfg.TargetWords * maxWordsPct / 100
}

// capWords cuts text to at most max words, after the last whole paragraph
// that fits, or after the last whole sentence that fits when the text has
// no paragraphs. It returns the text and how many words it removed. The
// first paragraph or sentence is always kept, so the result is never empty.
func capWords(text string, max int) (string, int) {
	total := countWords(text)
	if total <= max {
		return text, 0
	}

	var ends []int
	if locs := reParagraph.FindAllStringIndex(text, -1); len(locs) > 0 {
		for _, l := range locs {
			ends = append(ends, l[1])
		}
	} else {
		for _, s := range sentenceSpans(text) {
			ends = append(ends, s.end)
		}
	}
	if len(ends) == 0 {
		return text, 0
	}

	end := ends[0]
	for _, e := range ends[1:] {
		if countWords(text[:e]) > max {
			break
		}
		end = e
	}

	out := strings.TrimSpace(text[:end])
	return out, total - countWords(out)
}
