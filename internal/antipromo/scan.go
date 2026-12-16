package antipromo

import (
	"sort"
	"strings"

	"golang.org/x/text/unicode/norm"
)

// Scanner finds spam trigger phrases in sentences. Matching follows the n8n
// workflow: the sentence and every phrase are normalised (lower case, accents
// and most punctuation removed), then a phrase matches when it appears with a
// space, or the start or end of the sentence, on both sides.
type Scanner struct {
	phrases []phrase
}

type phrase struct {
	raw  string
	norm string
}

// NewScanner returns a scanner for the given phrases. Blank phrases and
// phrases that normalise to the same text are dropped.
func NewScanner(phrases []string) *Scanner {
	s := &Scanner{}
	seen := map[string]bool{}
	for _, p := range phrases {
		n := normalize(p)
		if n == "" || seen[n] {
			continue
		}
		seen[n] = true
		s.phrases = append(s.phrases, phrase{raw: strings.TrimSpace(p), norm: n})
	}
	return s
}

// Len returns the number of phrases.
func (s *Scanner) Len() int {
	return len(s.phrases)
}

// Phrases returns the phrases as given.
func (s *Scanner) Phrases() []string {
	out := make([]string, len(s.phrases))
	for i, p := range s.phrases {
		out[i] = p.raw
	}
	return out
}

// Matches returns the sorted, distinct phrases found in text.
func (s *Scanner) Matches(text string) []string {
	n := normalize(text)
	if n == "" {
		return nil
	}
	hay := " " + n + " "

	var out []string
	for _, p := range s.phrases {
		if strings.Contains(hay, " "+p.norm+" ") {
			out = append(out, p.raw)
		}
	}
	sort.Strings(out)
	return out
}

// normalize lower-cases s, strips accents, straightens quotes, and replaces
// every character other than a-z, 0-9, %, $, €, £, # and - with a space,
// then collapses spaces. It matches normalize() in the n8n workflow.
func normalize(s string) string {
	s = strings.ToLower(s)

	// NFD splits accented letters into the letter and its combining mark,
	// which is then dropped as punctuation below.
	s = norm.NFD.String(s)

	var b strings.Builder
	b.Grow(len(s))
	space := true
	for _, r := range s {
		switch r {
		case '‘', '’':
			r = '\''
		case '“', '”':
			r = '"'
		}

		keep := (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') ||
			r == '%' || r == '$' || r == '€' || r == '£' || r == '#' || r == '-'
		if (r >= 0x300 && r <= 0x36f) && !keep {
			// Combining accent marks are removed outright.
			continue
		}
		if !keep {
			if !space {
				b.WriteByte(' ')
				space = true
			}
			continue
		}
		b.WriteRune(r)
		space = false
	}

	return strings.TrimSpace(b.String())
}
