package antipromo

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"reflect"
	"strings"
	"testing"

	"github.com/knadh/listmonk/internal/llm"
)

func TestScannerMatches(t *testing.T) {
	s := NewScanner([]string{"act now", "free", "100%", "Click Here", "", "free", "café"})

	cases := []struct {
		in   string
		want []string
	}{
		{"Act now, it's FREE!", []string{"act now", "free"}},
		{"Freedom is not free-ish", nil},
		{"Get 100% of it", []string{"100%"}},
		{"Please click   here.", []string{"Click Here"}},
		{"A cafe by the sea", []string{"café"}},
		{"Nothing to see", nil},
	}
	for _, c := range cases {
		if got := s.Matches(c.in); !reflect.DeepEqual(got, c.want) {
			t.Errorf("Matches(%q) = %v, want %v", c.in, got, c.want)
		}
	}
	if s.Len() != 5 {
		t.Errorf("Len() = %d, want 5 (blank and duplicate dropped)", s.Len())
	}
}

func TestDefaultLists(t *testing.T) {
	if n := len(DefaultSpamWords()); n != 911 {
		t.Errorf("DefaultSpamWords() has %d phrases, want 911", n)
	}
	d := DefaultDisclaimer()
	if strings.Contains(strings.ToLower(d), "mailvio") {
		t.Error("the disclaimer still names Mailvio")
	}
	if strings.Contains(d, `\n`) {
		t.Error("the disclaimer contains a literal \\n")
	}
	out, err := Spin(d, func(int) int { return 0 })
	if err != nil {
		t.Fatalf("Spin(disclaimer): %v", err)
	}
	if strings.ContainsAny(out, "{}|") {
		t.Errorf("spun disclaimer still has spintax: %q", out[:200])
	}
}

func TestSpin(t *testing.T) {
	first := func(int) int { return 0 }
	last := func(n int) int { return n - 1 }

	cases := []struct {
		in   string
		intn func(int) int
		want string
	}{
		{"{Hi|Hello} {there|friend}", first, "Hi there"},
		{"{Hi|Hello} {there|friend}", last, "Hello friend"},
		{"{a {b|c}|d}", first, "a b"},
		{"{a {b|c}|d}", last, "d"},
		{`price \{x\} {1\|2|3}`, first, "price {x} 1|2"},
		{"no spintax", first, "no spintax"},
		{"{|empty}", first, ""},
	}
	for _, c := range cases {
		got, err := Spin(c.in, c.intn)
		if err != nil || got != c.want {
			t.Errorf("Spin(%q) = %q, %v; want %q", c.in, got, err, c.want)
		}
	}

	if _, err := Spin("{a|b", first); err == nil {
		t.Error("Spin accepted unbalanced braces")
	}
}

func TestSanitize(t *testing.T) {
	in := "```html\n<p class=\"x\">Hello <a href=\"https://evil\">world</a> &amp; you<br>" +
		"<script>alert(1)</script><img src=x></p>\n```"
	want := `<p>Hello world &amp; you<br />alert(1)</p>`
	if got := sanitize(in); got != want {
		t.Errorf("sanitize() = %q, want %q", got, want)
	}
}

func TestToText(t *testing.T) {
	in := `<html><head><title>T</title><style>p{color:red}</style></head><body>` +
		`<p>Hi {{ .Subscriber.FirstName }},</p><p>Fish &amp; chips</p></body></html>`
	if got, want := toText(in), "Hi , Fish & chips"; got != want {
		t.Errorf("toText() = %q, want %q", got, want)
	}
}

func TestInject(t *testing.T) {
	got := string(Inject([]byte("<html><body><p>x</p></BODY></html>"), "<p>hidden</p>"))
	if !strings.Contains(got, `<p>x</p>`+"\n"+`<div class="kvs-ap" style="display:none;`) ||
		!strings.HasSuffix(got, "</div>\n</BODY></html>") {
		t.Errorf("Inject() = %q", got)
	}

	if got := string(Inject([]byte("<p>x</p>"), "<p>h</p>")); !strings.HasPrefix(got, "<p>x</p>\n<div") {
		t.Errorf("Inject() without </body> = %q", got)
	}
	if got := string(Inject([]byte("<p>x</p>"), "  ")); got != "<p>x</p>" {
		t.Errorf("Inject() with empty text = %q", got)
	}
}

// fakeAI answers the writer with a fixed essay and the rewriter by applying
// a replacement table to each sentence.
type fakeAI struct {
	essay    string
	replace  [][2]string // applied in order
	failRewr bool
	// emptyThinking makes the writer return nothing while thinking.
	emptyThinking bool
	calls         []llm.Request
}

func (f *fakeAI) Chat(_ context.Context, r llm.Request) (string, error) {
	f.calls = append(f.calls, r)
	if !r.JSON {
		if f.emptyThinking && r.Reasoning != llm.ReasoningOff {
			return "", fmt.Errorf("%w (finish reason: %q)", llm.ErrEmptyReply, "length")
		}
		return f.essay, nil
	}
	if f.failRewr {
		return "", errors.New("boom")
	}

	user := r.Messages[1].Content
	var items []rewriteItem
	if err := json.Unmarshal([]byte(user[strings.LastIndex(user, "Sentences:\n")+len("Sentences:\n"):]), &items); err != nil {
		return "", err
	}

	var out rewriteReply
	for _, it := range items {
		text := it.Sentence
		for _, r := range f.replace {
			text = strings.ReplaceAll(text, r[0], r[1])
		}
		out.Items = append(out.Items, struct {
			ID   int    `json:"id"`
			Text string `json:"text"`
		}{it.ID, text})
	}
	b, _ := json.Marshal(out)
	return string(b), nil
}

func testGenerator(ai llm.Chatter) *Generator {
	g := New(Config{
		SpamWords:  []string{"free", "act now", "guarantee"},
		Disclaimer: "<p>{Thanks|Thank you} for reading.</p>",
	}, ai, log.New(io.Discard, "", 0))
	g.intn = func(int) int { return 0 }
	return g
}

func essay(sentences ...string) string {
	pad := strings.Repeat("Plain words about gardens and soil. ", 60)
	return "<p>" + strings.Join(sentences, " ") + "</p><p>" + pad + "</p>"
}

func TestGenerate(t *testing.T) {
	ai := &fakeAI{
		essay: essay("Soil is free to improve.", "We act now on weeds.", "Water is a guarantee of growth."),
		// "guarantee" is rewritten into another listed phrase, so that sentence stays.
		replace: [][2]string{{"free", "easy"}, {"act now", "move quickly"}, {"guarantee", "free"}},
	}
	var steps []Progress
	res, err := testGenerator(ai).Generate(context.Background(), Input{Subject: "Gardening", Body: "<p>Tips</p>",
		Progress: func(p Progress) { steps = append(steps, p) }})
	if err != nil {
		t.Fatal(err)
	}

	// Writing, rewriting 3 sentences in one batch, then one retry.
	wantSteps := []Progress{{StepWriting, 0, 0}, {StepRewriting, 0, 3}, {StepRewriting, 3, 3}, {StepRetrying, 0, 1}, {StepRetrying, 1, 1}}
	if fmt.Sprint(steps) != fmt.Sprint(wantSteps) {
		t.Errorf("progress = %v, want %v", steps, wantSteps)
	}

	h := res.HTML
	for _, want := range []string{"Soil is easy to improve.", "We move quickly on weeds.",
		"Water is a guarantee of growth.", "<p>Thanks for reading.</p>"} {
		if !strings.Contains(h, want) {
			t.Errorf("result lacks %q", want)
		}
	}
	if res.Stats.Flagged != 3 || res.Stats.Rewritten != 2 || res.Stats.Remaining != 1 {
		t.Errorf("stats = %+v, want flagged 3, rewritten 2, remaining 1", res.Stats)
	}

	// One writer call, one rewrite batch, then one retry for the unclean sentence.
	if len(ai.calls) != 3 {
		t.Errorf("made %d AI calls, want 3", len(ai.calls))
	}
	if sys := ai.calls[0].Messages[0].Content; !strings.Contains(sys, "act now") || !strings.Contains(sys, "3000 words") {
		t.Error("the writer prompt lacks the spam list or the word target")
	}
	if !strings.Contains(ai.calls[0].Messages[1].Content, "Gardening") {
		t.Error("the writer did not get the campaign subject")
	}
	// By default the writer thinks a little and the rewriter doesn't.
	for i, c := range ai.calls {
		want := llm.ReasoningOff
		if i == 0 {
			want = llm.ReasoningLow
		}
		if c.Reasoning != want {
			t.Errorf("call %d: reasoning = %q, want %q", i, c.Reasoning, want)
		}
	}
}

func TestGenerateReasoningSetting(t *testing.T) {
	for _, tc := range []struct {
		setting string
		want    string
	}{{"on", "on"}, {"off", "off"}, {"high", "high"}, {ReasoningModel, ""}, {"nonsense", "off"}} {
		ai := &fakeAI{essay: essay("Soil is free to improve.")}
		g := New(Config{SpamWords: []string{"free"}, Disclaimer: "-", WriterReasoning: tc.setting, RewriterReasoning: tc.setting},
			ai, log.New(io.Discard, "", 0))
		if _, err := g.Generate(context.Background(), Input{Subject: "Gardening"}); err != nil {
			t.Fatal(err)
		}
		for i, c := range ai.calls {
			if c.Reasoning != tc.want {
				t.Errorf("%s: call %d reasoning = %q, want %q", tc.setting, i, c.Reasoning, tc.want)
			}
		}
	}
}

func TestGenerateKeepsTextWhenRewriterFails(t *testing.T) {
	ai := &fakeAI{essay: essay("Soil is free to improve."), failRewr: true}
	res, err := testGenerator(ai).Generate(context.Background(), Input{Subject: "Gardening"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.HTML, "Soil is free to improve.") || res.Stats.RewriteErrors != 2 || res.Stats.Remaining != 1 {
		t.Errorf("got stats %+v", res.Stats)
	}
}

func TestGenerateRejectsShortEssay(t *testing.T) {
	ai := &fakeAI{essay: "<p>Too short.</p>"}
	if _, err := testGenerator(ai).Generate(context.Background(), Input{Subject: "x"}); err == nil {
		t.Error("accepted a too-short essay")
	}
}

func TestGenerateWritesAgainWithoutThinking(t *testing.T) {
	ai := &fakeAI{essay: essay("Soil is good."), emptyThinking: true}
	res, err := testGenerator(ai).Generate(context.Background(), Input{Subject: "Gardening"})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Stats.WriterNoThinking || !strings.Contains(res.HTML, "Soil is good.") {
		t.Fatalf("stats = %+v", res.Stats)
	}
	if len(ai.calls) != 2 || ai.calls[0].MaxTokens != writerMaxTokens ||
		ai.calls[1].Reasoning != llm.ReasoningOff || ai.calls[1].MaxTokens != 0 {
		t.Fatalf("writer calls = %+v", ai.calls)
	}
}

func TestSplitSentences(t *testing.T) {
	in := "Rated 4.2 on draw.io, really. “It works.” Then   wait... Is it? Yes!"
	want := []string{"Rated 4.2 on draw.io, really.", "“It works.”", "Then wait...", "Is it?", "Yes!"}
	if got := splitSentences(in); !reflect.DeepEqual(got, want) {
		t.Errorf("splitSentences = %q, want %q", got, want)
	}
	if got := splitSentences("  "); len(got) != 0 {
		t.Errorf("splitSentences(blank) = %q", got)
	}
	if got := splitSentences("No end punctuation"); !reflect.DeepEqual(got, []string{"No end punctuation"}) {
		t.Errorf("splitSentences(no end) = %q", got)
	}
}

func TestReplaceSentences(t *testing.T) {
	// Only the replaced sentence changes; spacing, quotes and numbers elsewhere stay.
	in := "A 4.2 rating.  “We help businesses grow.” That line is free.\nExport to draw.io."
	got, n := replaceSentences(in, map[int]string{2: "That line is plain.", 9: "out of range"})
	want := "A 4.2 rating.  “We help businesses grow.” That line is plain.\nExport to draw.io."
	if got != want || n != 1 {
		t.Errorf("replaceSentences = %q, %d; want %q, 1", got, n, want)
	}
}

func TestGenerateKeepsUntouchedSentences(t *testing.T) {
	ai := &fakeAI{
		essay:   essay("A 4.2 rating on draw.io.", "“It is free.” Keep “this” quote."),
		replace: [][2]string{{"free", "easy"}},
	}
	res, err := testGenerator(ai).Generate(context.Background(), Input{Subject: "Gardening"})
	if err != nil {
		t.Fatal(err)
	}
	if want := "<p>A 4.2 rating on draw.io. “It is easy.” Keep “this” quote.</p>"; !strings.Contains(res.HTML, want) {
		t.Errorf("result = %.120q, want it to contain %q", res.HTML, want)
	}
}

func TestDropBadParagraphs(t *testing.T) {
	src := "What if a clone of you posted video every day? Picture your business showing up on YouTube " +
		"every single day, with videos you never had to film. On Wednesday I'm going live to show you how " +
		"to build one for your own brand. Save your seat here."
	good := "<p>A daily video habit is hard to keep. What if a clone of you posted video every day? It depends on the script.</p>"
	copied := "<p>Picture your business showing up on YouTube every single day, with videos you never had to film. " +
		"On Wednesday I'm going live to show you how to build one for your own brand.</p>"
	leaked := "<p>Writing without junk-filter triggers is a fun constraint.</p>"
	leaked2 := "<p>I am supposed to steer clear of long dashes.</p>"
	shortCopy := "<p>==> Save your seat here</p>"
	halfCopy := "<p>On Wednesday I'm going live to show you how to build one, honestly.</p>"
	shortOwn := "<p>Save the seat.</p>"

	got, n := dropBadParagraphs(good+copied+leaked+"<br />"+leaked2+shortCopy+halfCopy+shortOwn+good, src)
	if n != 5 || got != good+"<br />"+shortOwn+good {
		t.Errorf("dropBadParagraphs = %q, %d; want only the good paragraphs, 5 dropped", got, n)
	}
	if got, n := dropBadParagraphs(good, src); n != 0 || got != good {
		t.Errorf("dropBadParagraphs(good) = %q, %d", got, n)
	}
	// Text without paragraphs is checked as a whole.
	if got, n := dropBadParagraphs("I am supposed to avoid words.", src); n != 1 || got != "" {
		t.Errorf("dropBadParagraphs(no <p>) = %q, %d", got, n)
	}
}

func TestGenerateDropsCopiedParagraphs(t *testing.T) {
	body := "<p>Hey. I have been pruning my mailing list, not a dramatic purge, more like cleaning a closet " +
		"and finding three jackets. Hit reply and type TalkMap and I will send you the link myself.</p>"
	ai := &fakeAI{essay: "<p>Hey. I have been pruning my mailing list, not a dramatic purge, more like cleaning a " +
		"closet and finding three jackets. Hit reply and type TalkMap and I will send you the link myself.</p>" +
		essay("Lists are rooms.")}
	res, err := testGenerator(ai).Generate(context.Background(), Input{Subject: "TalkMap", Body: body})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(res.HTML, "pruning") || !strings.Contains(res.HTML, "Lists are rooms.") || res.Stats.Dropped != 1 {
		t.Errorf("stats = %+v, html = %.100q", res.Stats, res.HTML)
	}
	if !strings.Contains(ai.calls[0].Messages[0].Content, "NEVER copy, quote or retell the input email") {
		t.Error("the writer prompt lacks the rule against copying the email")
	}
}

func TestGenerateWritesAgainWhenEverythingIsDropped(t *testing.T) {
	// Every paragraph leaks the instructions, so nothing usable is left and the
	// essay is written again without thinking (and fails here, as the fake
	// writer always returns the same text).
	ai := &fakeAI{essay: "<p>I am supposed to steer clear of the word list. " + strings.Repeat("Soil words. ", 300) + "</p>"}
	if _, err := testGenerator(ai).Generate(context.Background(), Input{Subject: "Gardening"}); !errors.Is(err, errTooShort) {
		t.Errorf("err = %v, want errTooShort", err)
	}
	if len(ai.calls) != 2 || ai.calls[1].Reasoning != llm.ReasoningOff {
		t.Errorf("writer calls = %d, want a second one without thinking", len(ai.calls))
	}
}

// balanced reports whether every tag in s is closed in order.
func balanced(s string) bool {
	var stack []string
	for _, t := range tokenize(s) {
		if !t.tag {
			continue
		}
		m := reTagName.FindStringSubmatch(t.text)
		name := strings.ToLower(m[2])
		switch {
		case name == "br":
		case m[1] != "/":
			stack = append(stack, name)
		case len(stack) == 0 || stack[len(stack)-1] != name:
			return false
		default:
			stack = stack[:len(stack)-1]
		}
	}
	return len(stack) == 0
}

// sentences returns n words as sentences of ten words.
func sentences(n int) string {
	var b strings.Builder
	for i := 1; i <= n; i++ {
		b.WriteString("word")
		if i%10 == 0 {
			b.WriteString(".")
		}
		if i < n {
			b.WriteString(" ")
		}
	}
	return b.String()
}

func TestCapWords(t *testing.T) {
	p := func(n int) string { return "<p>" + sentences(n) + "</p>" }
	for _, c := range []struct {
		name, in string
		max      int
		want     string
		wantCut  int
	}{
		{"short enough", p(10) + p(10), 25, p(10) + p(10), 0},
		{"short enough, left as it is", "<p><b>Stray tags</i>", 25, "<p><b>Stray tags</i>", 0},
		{"cut at a paragraph", strings.Repeat(p(100), 10), 950, strings.Repeat(p(100), 9), 100},
		{"one oversized paragraph: cut at a sentence", p(6000), 3900, p(3900), 2100},
		{"short first paragraph, then a long one", p(10) + p(4000), 3900, p(10) + p(3890), 110},
		{"oversized sentence: cut at a word", "<p>" + strings.Repeat("word ", 5000) + "end.</p>", 3900,
			"<p>" + strings.TrimSpace(strings.Repeat("word ", 3900)) + "</p>", 1101},
		{"no paragraphs: cut at a sentence", "One two three. Four five six. Seven eight nine.", 6, "One two three. Four five six.", 3},
		{"closes tags left open by the cut", "<p>" + sentences(10) + " <strong><em>" + sentences(20) + "</em> more.</strong></p>", 20,
			"<p>" + sentences(10) + " <strong><em>" + sentences(10) + "</em></strong></p>", 11},
		{"drops stray and mis-nested closing tags", "<p>One</em> <b><i>two.</b> three.</i> " + sentences(30) + "</p>", 20,
			"<p>One <b><i>two.</i></b> three. " + sentences(17) + "</p>", 13},
		{"unclosed paragraphs", "<p>" + sentences(20) + "<p>" + sentences(20), 30, "<p>" + sentences(20) + "<p>" + sentences(10) + "</p></p>", 10},
		{"keeps entities escaped", "<p>Salt &amp; pepper. " + sentences(20) + "</p>", 13, "<p>Salt &amp; pepper. " + sentences(10) + "</p>", 10},
	} {
		got, cut := capWords(c.in, c.max)
		if got != c.want || cut != c.wantCut {
			t.Errorf("%s: got %.300q, %d cut; want %.300q, %d", c.name, got, cut, c.want, c.wantCut)
		}
		if n := countWords(got); n > c.max && c.wantCut > 0 {
			t.Errorf("%s: %d words, over the %d limit", c.name, n, c.max)
		}
		if c.wantCut > 0 && !balanced(got) {
			t.Errorf("%s: unbalanced HTML %.300q", c.name, got)
		}
	}
}

func defaultGenerator(ai llm.Chatter) *Generator {
	g := New(Config{SpamWords: []string{"free", "act now", "guarantee"}}, ai, log.New(io.Discard, "", 0))
	g.intn = func(int) int { return 0 }
	return g
}

func TestGenerateKeepsWholeTextWithinLimit(t *testing.T) {
	disc, err := defaultGenerator(nil).disclaimer()
	if err != nil {
		t.Fatal(err)
	}
	discWords := countWords(disc)
	budget := 3900 - discWords

	para := "<p>" + strings.Repeat("Plain words about gardens and soil. ", 100) + "</p>" // 600 words
	for _, c := range []struct {
		name, essay string
		words       int
	}{
		{"6,000 words", strings.Repeat(para, 10), 6000},
		{"3,900 words", strings.Repeat(para, 6) + "<p>" + sentences(300) + "</p>", 3900},
		{"one 6,000-word paragraph", "<p>" + sentences(6000) + "</p>", 6000},
		{"10 words, then 4,000", "<p>" + sentences(10) + "</p><p>" + sentences(4000) + "</p>", 4010},
	} {
		ai := &fakeAI{essay: c.essay}
		res, err := defaultGenerator(ai).Generate(context.Background(), Input{Subject: "Gardening"})
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if res.Stats.Words > 3900 || res.Stats.Words != countWords(res.HTML) {
			t.Errorf("%s: words = %d (counted %d), want at most 3900", c.name, res.Stats.Words, countWords(res.HTML))
		}
		if res.Stats.Words < 3900*keepPct/100 {
			t.Errorf("%s: words = %d, cut too much", c.name, res.Stats.Words)
		}
		if got := res.Stats.Words - discWords + res.Stats.Trimmed; got != c.words {
			t.Errorf("%s: kept %d + trimmed %d = %d, want the essay's %d words", c.name, res.Stats.Words-discWords, res.Stats.Trimmed, got, c.words)
		}
		if !strings.HasSuffix(res.HTML, "\n"+disc) {
			t.Errorf("%s: the disclaimer is not whole at the end", c.name)
		}
		if !balanced(res.HTML) {
			t.Errorf("%s: unbalanced HTML", c.name)
		}
		if sys := ai.calls[0].Messages[0].Content; !strings.Contains(sys, fmt.Sprintf("about 3000 words, and no more than %d", budget)) {
			t.Errorf("%s: the writer prompt does not ask for at most %d words: %.200q", c.name, budget, sys)
		}
	}
}

func TestGenerateCutsAgainAfterLongerRewrites(t *testing.T) {
	// The essay fits exactly, then each rewrite adds six words.
	g := testGenerator(nil)
	disc, _ := g.disclaimer()
	budget := 3900 - countWords(disc)
	spam := strings.Repeat("This seed is free for you today. ", 30) // 7 words each
	ai := &fakeAI{
		essay:   "<p>" + spam + "</p><p>" + sentences(budget-210) + "</p>",
		replace: [][2]string{{"free", "given away at no charge at all to"}},
	}
	g.ai = ai
	res, err := g.Generate(context.Background(), Input{Subject: "Gardening"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Stats.Rewritten != 30 {
		t.Errorf("rewritten = %d, want 30", res.Stats.Rewritten)
	}
	if res.Stats.Words > 3900 || res.Stats.Words != countWords(res.HTML) {
		t.Errorf("words = %d (counted %d), want at most 3900", res.Stats.Words, countWords(res.HTML))
	}
	if res.Stats.Trimmed < 180 {
		t.Errorf("trimmed = %d, want at least the 180 words the rewrites added", res.Stats.Trimmed)
	}
	if !strings.HasSuffix(res.HTML, "\n"+disc) || !balanced(res.HTML) {
		t.Errorf("the disclaimer is not whole at the end, or the HTML is unbalanced: %.200q", res.HTML[len(res.HTML)-200:])
	}
}

func TestGenerateRejectsOversizedDisclaimerRewrites(t *testing.T) {
	// With a 390-word limit, the original disclaimer leaves exactly 200 words.
	disc := "<p>" + strings.Repeat("term ", 189) + "free.</p>"
	for _, extra := range []int{10, 200, 240} {
		ai := &fakeAI{
			essay:   "<p>We act now. " + sentences(197) + "</p>",
			replace: [][2]string{{"free", strings.Repeat("new ", extra) + "text"}, {"act now", "move quickly"}},
		}
		g := testGenerator(ai)
		g.cfg.TargetWords, g.cfg.Disclaimer = 300, disc
		res, err := g.Generate(context.Background(), Input{Subject: "Gardening"})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasSuffix(res.HTML, "\n"+disc) || !strings.Contains(res.HTML, "We move quickly.") {
			t.Errorf("+%d words: expected the original disclaimer and the valid essay rewrite", extra)
		}
		if res.Stats.Words != 390 || countWords(res.HTML) != 390 || res.Stats.Trimmed != 0 ||
			res.Stats.Rewritten != 1 || res.Stats.Remaining != 1 || len(ai.calls) != 2 {
			t.Errorf("+%d words: stats = %+v, calls = %d", extra, res.Stats, len(ai.calls))
		}
	}
}

func TestGenerateRejectsShortEssayRewrite(t *testing.T) {
	ai := &fakeAI{
		essay:   "<p>We act now. " + sentences(197) + "</p>",
		replace: [][2]string{{"act now", "move"}, {"free", "available"}},
	}
	g := testGenerator(ai)
	g.cfg.Disclaimer = "<p>It is free.</p>"
	res, err := g.Generate(context.Background(), Input{Subject: "Gardening"})
	if err != nil {
		t.Fatal(err)
	}
	if res.HTML != ai.essay+"\n<p>It is available.</p>" || res.Stats.Rewritten != 1 ||
		res.Stats.Remaining != 1 || res.Stats.Words != 203 {
		t.Errorf("expected original essay and rewritten disclaimer, got %+v", res)
	}
}

func TestGenerateKeepsMinimumAfterSecondCut(t *testing.T) {
	ai := &fakeAI{
		essay:   "<p>" + sentences(190) + "</p><p>One free " + sentences(8) + "</p>",
		replace: [][2]string{{"free", "available at no charge"}},
	}
	g := testGenerator(ai)
	g.cfg.TargetWords = 300
	g.cfg.Disclaimer = "<p>" + sentences(190) + "</p>"
	res, err := g.Generate(context.Background(), Input{Subject: "Gardening"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Stats.Words != 390 || res.Stats.Trimmed != 3 || !balanced(res.HTML) {
		t.Errorf("expected 200 essay words plus 190 disclaimer words, got %+v", res.Stats)
	}
}

func TestGenerateNoRoomForEssay(t *testing.T) {
	// 130% of 300 words is 390, less than the default disclaimer alone.
	ai := &fakeAI{essay: "<p>" + sentences(300) + "</p>"}
	g := New(Config{TargetWords: 300}, ai, log.New(io.Discard, "", 0))
	_, err := g.Generate(context.Background(), Input{Subject: "Gardening"})
	if !errors.Is(err, ErrNoRoom) {
		t.Fatalf("err = %v, want ErrNoRoom", err)
	}
	if len(ai.calls) != 0 {
		t.Errorf("AI calls = %d, want none", len(ai.calls))
	}
}
