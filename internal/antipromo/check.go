package antipromo

import (
	"regexp"
	"strings"
)

// The writer sometimes copies the campaign's own email into its text, links
// and sign-off included, which puts the promotion back into the hidden text.
// It also sometimes writes about its instructions ("I am supposed to steer
// clear of..."), which tells a filter that the text was written to dodge it.
// Paragraphs that do either are dropped.

var reParagraph = regexp.MustCompile(`(?is)<p>.*?</p>`)

const (
	// copyRun is how many words in a row count as copied from the email, and
	// copyMaxWords how many copied words a paragraph may have. A paragraph is
	// also copied when half its words are, or, when it is shorter than
	// copyRun, when all of it is in the email ("Thanks, Neil"). Quoting the
	// subject line in a longer paragraph is fine; retelling the email is not.
	copyRun      = 8
	copyMaxWords = 20
)

// leakPhrases show the writer talking about its instructions instead of the
// subject.
var leakPhrases = normalizeAll([]string{
	"trigger word", "trigger words", "trigger list", "trigger phrase", "trigger phrases",
	"spam trigger", "spam triggers", "spam word", "spam words", "spam phrase", "spam phrases",
	"spam filter", "spam filters", "junk filter", "junk filters", "junk-filter",
	"writing rules", "these instructions", "my instructions", "blocklist",
	"forbidden word", "forbidden words", "banned word", "banned words",
	"i am supposed to", "i'm supposed to", "word count", "dead giveaway", "dead giveaways",
	"wilderness principles",
})

func normalizeAll(in []string) []string {
	out := make([]string, len(in))
	for i, s := range in {
		out[i] = normalize(s)
	}
	return out
}

// dropBadParagraphs removes the paragraphs of text that copy src, the
// campaign's own subject and text, or talk about the writing instructions. It
// returns the rest and how many paragraphs it removed. Text without
// paragraphs is checked as one paragraph.
func dropBadParagraphs(text, src string) (string, int) {
	locs := reParagraph.FindAllStringIndex(text, -1)
	if len(locs) == 0 {
		locs = [][]int{{0, len(text)}}
	}
	srcNorm := normalize(src)
	srcRuns := wordRuns(strings.Fields(srcNorm), copyRun)

	var b strings.Builder
	last, dropped := 0, 0
	for _, l := range locs {
		if !badParagraph(text[l[0]:l[1]], srcNorm, srcRuns) {
			continue
		}
		b.WriteString(text[last:l[0]])
		last = l[1]
		dropped++
	}
	if dropped == 0 {
		return text, 0
	}
	b.WriteString(text[last:])
	return strings.TrimSpace(b.String()), dropped
}

func badParagraph(p, srcNorm string, srcRuns map[string]bool) bool {
	n := normalize(toText(p))
	hay := " " + n + " "
	for _, l := range leakPhrases {
		if strings.Contains(hay, " "+l+" ") {
			return true
		}
	}

	words := strings.Fields(n)
	if len(words) < copyRun {
		return len(words) >= 3 && strings.Contains(" "+srcNorm+" ", hay)
	}

	// Count the words covered by runs that also appear in the email.
	copied, coveredTo := 0, 0
	for i := 0; i+copyRun <= len(words); i++ {
		if !srcRuns[strings.Join(words[i:i+copyRun], " ")] {
			continue
		}
		copied += i + copyRun - max(i, coveredTo)
		coveredTo = i + copyRun
		if copied > copyMaxWords {
			return true
		}
	}
	return copied*2 >= len(words)
}

// wordRuns returns every run of n words in a row in words.
func wordRuns(words []string, n int) map[string]bool {
	out := map[string]bool{}
	for i := 0; i+n <= len(words); i++ {
		out[strings.Join(words[i:i+n], " ")] = true
	}
	return out
}
