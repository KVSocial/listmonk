package antipromo

import (
	"math"
	"regexp"
	"sort"
	"strings"
	"sync"
	"unicode"

	"golang.org/x/net/html"
	"golang.org/x/text/unicode/norm"
)

// The spam word score tells a writer how much of an email is made of spam
// trigger phrases. It is a writing guide: Gmail and other providers don't
// publish such a list, and the sender's reputation matters more.
//
// It follows Mailvio's email writer, which uses the same phrase list and
// levels: the longest phrase wins where phrases overlap, and the score is the
// phrases found per 100 words.

// Score levels.
const (
	ScoreLow    = "low"
	ScoreMedium = "medium"
	ScoreHigh   = "high"

	// Scores under scoreMediumFrom are low, and scores over scoreHighOver
	// are high.
	scoreMediumFrom = 2
	scoreHighOver   = 3
)

// scoreIgnored are listed phrases that aren't counted, because every campaign
// needs an unsubscribe link.
var scoreIgnored = []string{"unsubscribe", "unsubscribe here"}

// scoreGap takes the place of the parts that are left out, such as addresses. A
// phrase can't run across it: "order {{ .Name }} now" isn't "order now".
const scoreGap = "\ufffc"

var (
	reTplBlock = regexp.MustCompile(`(?s)\{\{.*?\}\}`)
	reBlank    = regexp.MustCompile(`\n\s*\n`)

	// reAddress matches web addresses, with or without https://, and email
	// addresses. A domain on its own needs a path, so that a missing space
	// ("today.Get") isn't taken for one.
	reAddress = regexp.MustCompile(`(?i)\b(?:(?:https?://|www\.|(?:[a-z0-9-]+\.)+[a-z]{2,}/)[^\s\p{Z}<>"']*|[\w.+-]+@[\w-]+(?:\.[\w-]+)+)`)
)

// WordScore is the spam word score of an email.
type WordScore struct {
	// Score is the number of spam phrases found per 100 words.
	Score float64 `json:"score"`
	Level string  `json:"level"`
	Words int     `json:"words"`
	Count int     `json:"count"`

	// Matches are the phrases found, most frequent first.
	Matches []PhraseCount `json:"matches"`
}

// PhraseCount is a phrase and how often it was found.
type PhraseCount struct {
	Phrase string `json:"phrase"`
	Count  int    `json:"count"`
}

// Scorer scores emails by the spam phrases in them.
type Scorer struct {
	// phrases are indexed by their first word, longest first.
	phrases map[string][]scorePhrase
}

type scorePhrase struct {
	raw   string
	words []string
}

// DefaultScorer returns the scorer for the built-in phrase list.
var DefaultScorer = sync.OnceValue(func() *Scorer {
	return NewScorer(DefaultSpamWords(), scoreIgnored)
})

// NewScorer returns a scorer for the given phrases, except the ignored ones.
func NewScorer(phrases, ignored []string) *Scorer {
	seen := map[string]bool{}
	for _, p := range ignored {
		seen[strings.Join(scoreWords(p), " ")] = true
	}

	s := &Scorer{phrases: map[string][]scorePhrase{}}
	for _, p := range phrases {
		w := scoreWords(p)
		key := strings.Join(w, " ")
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		s.phrases[w[0]] = append(s.phrases[w[0]], scorePhrase{raw: key, words: w})
	}
	return s
}

// Score scores an email. The body is HTML, or plain text if isHTML is false.
// Template expressions, and web and email addresses, are left out.
func (s *Scorer) Score(subject, body string, isHTML bool) WordScore {
	out := WordScore{Level: ScoreLow, Matches: []PhraseCount{}}
	counts := map[string]int{}

	lines := append([]string{reTplBlock.ReplaceAllString(subject, scoreGap)}, scoreLines(body, isHTML)...)
	for _, l := range lines {
		for _, part := range strings.Split(reAddress.ReplaceAllString(l, scoreGap), scoreGap) {
			words := scoreWords(part)
			out.Words += len(words)
			for _, p := range s.find(words) {
				counts[p]++
				out.Count++
			}
		}
	}

	for p, n := range counts {
		out.Matches = append(out.Matches, PhraseCount{Phrase: p, Count: n})
	}
	sort.Slice(out.Matches, func(i, j int) bool {
		a, b := out.Matches[i], out.Matches[j]
		if a.Count != b.Count {
			return a.Count > b.Count
		}
		return a.Phrase < b.Phrase
	})

	if out.Words > 0 {
		out.Score = math.Round(float64(out.Count)/float64(out.Words)*10000) / 100
	}
	if out.Score > scoreHighOver {
		out.Level = ScoreHigh
	} else if out.Score >= scoreMediumFrom {
		out.Level = ScoreMedium
	}
	return out
}

// find returns the phrases in words. Where phrases overlap, the one with the
// most words wins, and then the first.
func (s *Scorer) find(words []string) []string {
	type hit struct {
		at, n int
		raw   string
	}
	var hits []hit
	for i, w := range words {
		for _, p := range s.phrases[w] {
			if i+len(p.words) <= len(words) && equalWords(words[i:i+len(p.words)], p.words) {
				hits = append(hits, hit{i, len(p.words), p.raw})
			}
		}
	}
	sort.SliceStable(hits, func(i, j int) bool { return hits[i].n > hits[j].n })

	var out []string
	used := make([]bool, len(words))
next:
	for _, h := range hits {
		for i := h.at; i < h.at+h.n; i++ {
			if used[i] {
				continue next
			}
		}
		for i := h.at; i < h.at+h.n; i++ {
			used[i] = true
		}
		out = append(out, h.raw)
	}
	return out
}

func equalWords(a, b []string) bool {
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// scoreLines returns the visible text of a body, one string for each block of
// text.
func scoreLines(body string, isHTML bool) []string {
	if !isHTML {
		// A single line break may only wrap a long line.
		return reBlank.Split(reTplBlock.ReplaceAllString(body, scoreGap), -1)
	}

	// Keep a template out of the tag name in <b{{ if ... }} ...>.
	// Remove only this padding from visible text so URLs stay intact.
	const paddedGap = " " + scoreGap + " "
	s := reTplBlock.ReplaceAllString(body, paddedGap)

	// Read only text tokens. Quoted attributes can contain '>' and text
	// tokens are already entity-decoded. Match the editor's block boundaries.
	var lines []string
	var line strings.Builder
	flush := func() {
		if line.Len() > 0 {
			lines = append(lines, strings.ReplaceAll(line.String(), paddedGap, scoreGap))
			line.Reset()
		}
	}

	z := html.NewTokenizer(strings.NewReader(s))
	hiddenDepth := 0
	for {
		switch kind := z.Next(); kind {
		case html.ErrorToken: // End of the input string.
			flush()
			return lines
		case html.TextToken:
			if hiddenDepth == 0 {
				line.Write(z.Text())
			}
		case html.StartTagToken, html.EndTagToken, html.SelfClosingTagToken:
			name, _ := z.TagName()
			tag := string(name)
			// Skip the metadata elements themselves. Both </head> and
			// <body> can be omitted, and templates can be nested.
			switch tag {
			case "script", "style", "title", "template", "noscript":
				if kind == html.StartTagToken {
					hiddenDepth++
				} else if kind == html.EndTagToken && hiddenDepth > 0 {
					hiddenDepth--
				}
			case "a", "abbr", "b", "bdi", "bdo", "big", "cite", "code", "del", "dfn", "em", "font",
				"i", "ins", "kbd", "mark", "q", "s", "samp", "small", "span", "strike", "strong",
				"sub", "sup", "tt", "u", "var", "wbr":
				// Inline formatting can split a word or phrase.
			default:
				if hiddenDepth == 0 {
					flush()
				}
			}
		}
	}
}

// scoreWords splits text into lower-case words without accents. Apostrophes
// and hyphens inside a word are part of it, so "won't" isn't "won" and
// "risk-free" isn't "free". So are %, #, currency signs, and the point or
// comma inside a number. The highlighter in frontend/src/spamWords.js splits
// words the same way.
func scoreWords(text string) []string {
	runes := []rune(norm.NFD.String(strings.ToLower(text)))
	isDigit := func(i int) bool { return i >= 0 && i < len(runes) && unicode.IsDigit(runes[i]) }

	var (
		out []string
		cur strings.Builder
	)
	flush := func() {
		if w := strings.Trim(cur.String(), "-'"); w != "" {
			out = append(out, w)
		}
		cur.Reset()
	}
	for i, r := range runes {
		switch {
		case unicode.Is(unicode.Mn, r), r == '\u200b', r == '\u200c', r == '\u200d', r == '\u00ad', r == '\ufeff':
			// Accents, and the invisible characters that emails use.
		case r == '‘', r == '’':
			cur.WriteByte('\'')
		case unicode.IsLetter(r), unicode.IsDigit(r), strings.ContainsRune("%#$€£-'", r):
			cur.WriteRune(r)
		case (r == '.' || r == ',') && isDigit(i-1) && isDigit(i+1):
			cur.WriteRune(r)
		default:
			flush()
		}
	}
	flush()
	return out
}
