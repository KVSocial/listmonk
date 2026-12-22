package antipromo

import (
	"reflect"
	"strings"
	"testing"
)

func found(w WordScore) []string {
	var out []string
	for _, m := range w.Matches {
		out = append(out, strings.TrimSpace(strings.Repeat(m.Phrase+"|", m.Count)))
	}
	return out
}

func TestScore(t *testing.T) {
	s := NewScorer([]string{"act now!", "act", "now", "free", "won", "100%", "99.90%", "can’t live without",
		"call free/now", "unsubscribe", "#1", "café", "buy now"}, []string{"unsubscribe"})

	cases := []struct {
		name, subject, body string
		html                bool
		words               int
		want                []string
	}{
		{"longest phrase wins", "", "Now act now, or act.", false, 5, []string{"act|", "act now|", "now|"}},
		{"counts repeats, most first", "Free", "free act", false, 3, []string{"free|free|", "act|"}},
		{"parts of words", "", "You won't get risk-free freedom", false, 5, nil},
		{"quotes and apostrophes", "", "‘Free’ I can't live without it", false, 6, []string{"can't live without|", "free|"}},
		{"numbers and signs", "", "#1 with 99.90% or $1,000.", false, 5, []string{"#1|", "99.90%|"}},
		{"slash", "", "Call free/now", false, 3, []string{"call free now|"}},
		{"accents", "", "A CAFE, a café", false, 4, []string{"cafe|cafe|"}},
		{"unsubscribe is ignored", "", `<a href="x">Unsubscribe</a>`, true, 1, nil},
		{"markup inside a phrase", "", "<p><b>A</b>ct <a href='https://x.com/free'>now</a></p>", true, 2, []string{"act now|"}},
		{"line break in the source", "", "<p>act\n  now</p>", true, 2, []string{"act now|"}},
		{"phrases don't cross blocks", "act", "<h1>buy</h1><p>now</p>", true, 3, []string{"act|", "now|"}},
		{"hidden and template parts", "Hi {{ .Subscriber.Free }}", "<style>.free{}</style><!-- free --><!--[if mso]><b>free</b><![endif]-->" +
			"{{ if\n .Free }}hello&nbsp;free{{ end }}", true, 3, []string{"free|"}},
		{"web addresses", "", "See https://x.com/buy/now?free=1 here", false, 2, nil},
		{"tags in plain text stay", "", "5 < 6 free > 4", false, 4, []string{"free|"}},
		{"other scripts count as words", "", "Привет мир free", false, 3, []string{"free|"}},
		{"empty", "", "", true, 0, nil},
	}
	for _, c := range cases {
		got := s.Score(c.subject, c.body, c.html)
		if got.Words != c.words || !reflect.DeepEqual(found(got), c.want) {
			t.Errorf("%s: %d words, found %v; want %d, %v", c.name, got.Words, found(got), c.words, c.want)
		}
	}
}

func TestScoreLevels(t *testing.T) {
	s := NewScorer([]string{"free"}, nil)
	for _, c := range []struct {
		free, plain int
		score       float64
		level       string
	}{
		{0, 0, 0, ScoreLow},
		{0, 10, 0, ScoreLow},
		{199, 9801, 1.99, ScoreLow},
		{2, 98, 2, ScoreMedium},
		{3, 97, 3, ScoreMedium},
		{301, 9699, 3.01, ScoreHigh},
		{1, 2, 33.33, ScoreHigh},
	} {
		got := s.Score("", strings.Repeat("free ", c.free)+strings.Repeat("word ", c.plain), false)
		if got.Score != c.score || got.Level != c.level {
			t.Errorf("%d of %d: %v %s, want %v %s", c.free, c.free+c.plain, got.Score, got.Level, c.score, c.level)
		}
	}
}

// Every listed phrase must be found in itself, except the ignored ones.
func TestDefaultScorer(t *testing.T) {
	s := DefaultScorer()
	for _, p := range DefaultSpamWords() {
		n := s.Score(p, "", false).Count
		if strings.HasPrefix(p, "unsubscribe") {
			if n != 0 {
				t.Errorf("%q is counted", p)
			}
		} else if n != 1 {
			t.Errorf("%q: found %d phrases, want 1", p, n)
		}
	}
}
