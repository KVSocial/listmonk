// Package antipromo generates the hidden "anti-promo" text that can be added
// to campaign emails. It is a port of Mailvio's n8n "Gmail Anti-Promo"
// workflow:
//
//  1. Write: an AI model writes a long, plain essay on the email's topics,
//     told to avoid a list of spam trigger phrases.
//  2. Disclaimer: a "why you're receiving this" text, varied with spintax,
//     is added after it.
//  3. Scan: every sentence that still contains a listed phrase is flagged.
//  4. Rewrite: a cheaper model rewrites the flagged sentences in batches.
//     A rewrite is used only when it contains no listed phrase.
//  5. Apply: the clean rewrites replace the original sentences.
//
// The whole text, disclaimer included, is kept to 130% of TargetWords (see
// length.go): the essay is cut to what the disclaimer leaves.
//
// The result is simple HTML (<p>, <br />) that the campaign manager adds to
// each email inside a hidden <div> (see Inject).
package antipromo

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"log"
	"math/rand/v2"
	"strconv"
	"strings"
	"time"

	"github.com/knadh/listmonk/internal/llm"
)

var (
	//go:embed data/spamwords.txt
	spamWordsTxt string

	//go:embed data/disclaimer.txt
	disclaimerTxt string

	//go:embed data/writer_prompt.md
	writerPromptTxt string
)

// Defaults. The n8n workflow used openai/gpt-5-mini to write and
// openai/gpt-5-nano to rewrite; both steps now use a fixed DeepSeek version,
// so the model only changes when this setting does.
const (
	DefaultWriterModel   = "deepseek/deepseek-v4.1-flash-1017"
	DefaultRewriterModel = "deepseek/deepseek-v4.1-flash-1017"
	// DefaultTargetWords is lower than the n8n workflow's 5,000: a 2,600-word
	// text kept a promotional email out of Gmail's Promotions tab in a test
	// as well as 6,000-word ones did, and a shorter text has fewer sentences
	// to rewrite.
	DefaultTargetWords  = 3000
	DefaultMaxRewrites  = 250
	DefaultRewriteBatch = 25

	// maxSourceChars caps how much of the campaign text is sent to the writer.
	maxSourceChars = 20000

	// minWords is the shortest essay accepted from the writer.
	minWords = 200

	// writerMaxTokens caps a thinking writer's output, thinking included.
	// A 5,000-word essay with low thinking used 20,000 to 45,000 tokens; a
	// writer that gets lost in thinking (up to 131,000 tokens, then nothing)
	// is stopped sooner and the essay is written again without thinking.
	writerMaxTokens = 48000
)

const rewriterSystem = `You rewrite single marketing/email sentences. Replace only the blocked terms provided. ` +
	`Preserve meaning and tone. Do not add claims. Do not invent details. Never use em dashes. ` +
	`You must not use any term listed in the BLOCKLIST, in any form.

Reply with only a JSON object of this shape, with one item for every input sentence:
{"items": [{"id": <the sentence's id>, "text": "<the rewritten sentence>"}]}`

// DefaultSpamWords returns the built-in list of spam trigger phrases.
func DefaultSpamWords() []string {
	var out []string
	for _, l := range strings.Split(spamWordsTxt, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, l)
		}
	}
	return out
}

// DefaultDisclaimer returns the built-in spintax disclaimer.
func DefaultDisclaimer() string {
	return disclaimerTxt
}

// Config configures a Generator. Zero values take the defaults.
type Config struct {
	WriterModel   string
	RewriterModel string

	// TargetWords is about how many words the writer is asked for. The
	// whole text, disclaimer included, is kept to 130% of it.
	TargetWords int

	// MaxRewrites caps how many flagged sentences are rewritten, and
	// RewriteBatch how many are sent to the rewriter in one request.
	MaxRewrites  int
	RewriteBatch int

	// SpamWords are the phrases to avoid. Defaults to DefaultSpamWords().
	SpamWords []string

	// Disclaimer is spintax added after the essay. Defaults to
	// DefaultDisclaimer(). Set it to "-" to add none.
	Disclaimer string

	// WriterReasoning and RewriterReasoning set the models' thinking step:
	// "off", "on", an effort level ("low", "medium", "high"), or
	// ReasoningModel to leave it to the model.
	//
	// Tested with DeepSeek V4.1 Flash for the writer: without thinking it
	// stopped at 1,300 to 2,300 words. Fully on, it wrote 6,000+ words in 2 to
	// 4 minutes but sometimes spent its whole output on thinking and returned
	// nothing. "low" wrote 5,000+ words in about 1.5 minutes, so the writer
	// defaults to low. Rewriting is as good without thinking and four times
	// faster, so the rewriter defaults to off.
	WriterReasoning   string
	RewriterReasoning string
}

// ReasoningModel leaves the thinking step to the model's default.
const ReasoningModel = "model"

// Input is the campaign content the text is written about.
type Input struct {
	Subject string
	Body    string

	// Progress, if set, is called as each step starts and as rewrite
	// batches finish.
	Progress func(Progress)
}

// Progress steps.
const (
	StepWriting   = "writing"
	StepRewriting = "rewriting"
	StepRetrying  = "retrying"
)

// Progress describes where a generation is. Done and Total count flagged
// sentences in the rewriting and retrying steps.
type Progress struct {
	Step  string `json:"step"`
	Done  int    `json:"done"`
	Total int    `json:"total"`
}

func (in Input) progress(p Progress) {
	if in.Progress != nil {
		in.Progress(p)
	}
}

// Stats describe a generated text.
type Stats struct {
	Words         int    `json:"words"`
	Bytes         int    `json:"bytes"`
	Flagged       int    `json:"flagged"`
	Rewritten     int    `json:"rewritten"`
	Remaining     int    `json:"remaining"`
	RewriteErrors int    `json:"rewrite_errors"`
	WriterModel   string `json:"writer_model"`
	RewriterModel string `json:"rewriter_model"`
	DurationMS    int64  `json:"duration_ms"`

	// WriterNoThinking is set when the essay had to be written again
	// without thinking.
	WriterNoThinking bool `json:"writer_no_thinking,omitempty"`

	// Dropped counts the paragraphs removed from the essay because they
	// copied the campaign's email or mentioned the writing instructions.
	Dropped int `json:"dropped,omitempty"`

	// Trimmed counts the words cut from the end of the essay to keep the
	// whole text, disclaimer included, within 130% of the target.
	Trimmed int `json:"trimmed,omitempty"`
}

// Result is a generated text.
type Result struct {
	HTML  string
	Stats Stats
}

// Generator generates anti-promo text.
type Generator struct {
	cfg  Config
	ai   llm.Chatter
	scan *Scanner
	log  *log.Logger

	// intn picks spintax options. It is replaceable in tests.
	intn func(int) int
}

// New returns a Generator.
func New(cfg Config, ai llm.Chatter, lo *log.Logger) *Generator {
	if cfg.WriterModel == "" {
		cfg.WriterModel = DefaultWriterModel
	}
	if cfg.RewriterModel == "" {
		cfg.RewriterModel = DefaultRewriterModel
	}
	if cfg.TargetWords <= 0 {
		cfg.TargetWords = DefaultTargetWords
	}
	if cfg.MaxRewrites <= 0 {
		cfg.MaxRewrites = DefaultMaxRewrites
	}
	if cfg.RewriteBatch <= 0 {
		cfg.RewriteBatch = DefaultRewriteBatch
	}
	if len(cfg.SpamWords) == 0 {
		cfg.SpamWords = DefaultSpamWords()
	}
	if cfg.Disclaimer == "" {
		cfg.Disclaimer = DefaultDisclaimer()
	}
	if cfg.WriterReasoning == "" {
		cfg.WriterReasoning = llm.ReasoningLow
	}
	if cfg.RewriterReasoning == "" {
		cfg.RewriterReasoning = llm.ReasoningOff
	}
	if lo == nil {
		lo = log.New(log.Writer(), "antipromo: ", log.LstdFlags)
	}

	return &Generator{cfg: cfg, ai: ai, scan: NewScanner(cfg.SpamWords), log: lo, intn: rand.IntN}
}

// Generate writes, cleans and returns the hidden text for a campaign.
func (g *Generator) Generate(ctx context.Context, in Input) (Result, error) {
	start := time.Now()
	st := Stats{WriterModel: g.cfg.WriterModel, RewriterModel: g.cfg.RewriterModel}

	// The disclaimer is expanded first: the essay gets the part of the word
	// limit that it leaves.
	disc, err := g.disclaimer()
	if err != nil {
		return Result{}, err
	}
	budget := g.maxWords() - countWords(disc)
	if budget < minWords {
		return Result{}, fmt.Errorf("%w: it has %d words, which leaves %d of the %d-word limit (130%% of target_words) for the essay and at least %d are needed; raise target_words or shorten the disclaimer",
			ErrNoRoom, countWords(disc), budget, g.maxWords(), minWords)
	}

	// 1. Write the essay.
	in.progress(Progress{Step: StepWriting})
	essay, err := g.write(ctx, in, budget, &st)
	if err != nil {
		return Result{}, err
	}

	// 2. Add the disclaimer. Its tokens are kept apart from the essay's so a
	// longer rewrite can be cut from the essay only.
	tokens := tokenize(essay)
	nEssay := len(tokens)
	if disc != "" {
		tokens = append(append(tokens, token{text: "\n"}), tokenize(disc)...)
	}

	// 3. Flag sentences that contain spam phrases.
	flagged := g.flag(tokens)
	st.Flagged = len(flagged)
	if len(flagged) > g.cfg.MaxRewrites {
		flagged = flagged[:g.cfg.MaxRewrites]
	}

	// 4. Rewrite them, and 5. apply the clean rewrites.
	if len(flagged) > 0 {
		st.RewriteErrors = g.rewrite(ctx, flagged, in.progress)
		if err := ctx.Err(); err != nil {
			return Result{}, err
		}

		// flag visits tokens in order. Accept each section independently so
		// an unusable rewrite doesn't discard good edits in the other one.
		split := 0
		for split < len(flagged) && flagged[split].Token < nEssay {
			split++
		}
		if n := apply(tokens, flagged[split:]); n > 0 {
			candidate := join(tokens[nEssay+1:])
			if room := g.maxWords() - countWords(candidate); room >= minWords {
				disc, budget = candidate, room
				st.Rewritten += n
			}
		}
		if n := apply(tokens, flagged[:split]); n > 0 {
			if candidate := join(tokens[:nEssay]); countWords(candidate) >= minWords {
				essay = candidate
				st.Rewritten += n
			}
		}

		// Either section can grow. Keep the disclaimer intact.
		var cut int
		essay, cut = capWords(essay, budget)
		st.Trimmed += cut
		if cut > 0 {
			g.log.Printf("cut %d more words from the anti-promo essay after rewrites", cut)
		}
	}
	if n := countWords(essay); n < minWords {
		return Result{}, fmt.Errorf("%w: %d words after rewriting", errTooShort, n)
	}
	text := essay
	if disc != "" {
		text += "\n" + disc
	}

	st.Remaining = len(g.flag(tokenize(text)))
	st.Words = countWords(text)
	if st.Words > g.maxWords() {
		return Result{}, fmt.Errorf("anti-promo text exceeds the %d-word limit after rewriting (%d words)", g.maxWords(), st.Words)
	}
	st.Bytes = len(text)
	st.DurationMS = time.Since(start).Milliseconds()

	return Result{HTML: text, Stats: st}, nil
}

// disclaimer returns the disclaimer, expanded and as clean HTML, or "" when
// there is none.
func (g *Generator) disclaimer() (string, error) {
	d := strings.TrimSpace(g.cfg.Disclaimer)
	if d == "-" || d == "" {
		return "", nil
	}
	spun, err := Spin(d, g.intn)
	if err != nil {
		return "", fmt.Errorf("error expanding the disclaimer: %w", err)
	}
	return sanitize(spun), nil
}

// write asks the writer model for an essay of at most budget words and
// returns it as clean HTML.
func (g *Generator) write(ctx context.Context, in Input, budget int, st *Stats) (string, error) {
	src := strings.TrimSpace(in.Subject + "\n\n" + toText(in.Body))
	if src == "" {
		return "", errors.New("the campaign has no subject or content to write about")
	}
	if r := []rune(src); len(r) > maxSourceChars {
		src = string(r[:maxSourceChars])
	}

	sys := strings.NewReplacer(
		"{{WORDS}}", strconv.Itoa(min(g.cfg.TargetWords, budget)),
		"{{MAX_WORDS}}", strconv.Itoa(budget),
		"{{SPAM_WORDS}}", strings.Join(g.scan.Phrases(), "\n"),
	).Replace(writerPromptTxt)

	req := llm.Request{
		Model: g.cfg.WriterModel,
		Messages: []llm.Message{
			{Role: "system", Content: sys},
			{Role: "user", Content: src},
		},
		Reasoning: reasoningFlag(g.cfg.WriterReasoning),
	}
	if req.Reasoning != llm.ReasoningOff {
		req.MaxTokens = writerMaxTokens
	}

	text, err := g.writeOnce(ctx, req, src, budget, st)

	// A thinking model sometimes thinks until its output runs out and writes
	// nothing. Writing again without thinking is fast and reliable, though
	// shorter.
	if err != nil && req.Reasoning != llm.ReasoningOff && ctx.Err() == nil &&
		(errors.Is(err, llm.ErrEmptyReply) || errors.Is(err, errTooShort)) {
		g.log.Printf("the writer returned no usable text (%v); writing it again without thinking", err)
		req.Reasoning, req.MaxTokens = llm.ReasoningOff, 0
		text, err = g.writeOnce(ctx, req, src, budget, st)
		if err == nil {
			st.WriterNoThinking = true
		}
	}
	return text, err
}

var errTooShort = errors.New("the writer's text is too short")

// writeOnce asks the writer for the essay once, drops the paragraphs that
// copy the campaign's email (src) or talk about the instructions, and cuts an
// essay longer than budget words.
func (g *Generator) writeOnce(ctx context.Context, req llm.Request, src string, budget int, st *Stats) (string, error) {
	out, err := g.ai.Chat(ctx, req)
	if err != nil {
		return "", fmt.Errorf("error writing the text: %w", err)
	}

	text, dropped := dropBadParagraphs(sanitize(out), src)
	st.Dropped = dropped
	if dropped > 0 {
		g.log.Printf("dropped %d paragraphs of the anti-promo text that copied the email or mentioned the instructions", dropped)
	}
	if n := countWords(text); n < minWords {
		return "", fmt.Errorf("%w: %d words", errTooShort, n)
	}

	text, st.Trimmed = capWords(text, budget)
	if st.Trimmed > 0 {
		g.log.Printf("cut %d words from the end of the anti-promo essay, which was longer than %d words", st.Trimmed, budget)
	}
	// The cut keeps at least keepPct percent of the budget, so this only
	// fails when the budget itself is too small.
	if n := countWords(text); n < minWords {
		return "", fmt.Errorf("%w: %d words after cutting it to length", errTooShort, n)
	}
	return text, nil
}

// flagged is a sentence with spam phrases, and later its clean rewrite.
type flagged struct {
	ID       int
	Token    int
	Sentence int
	Text     string
	Matches  []string
	Rewrite  string
}

// flag returns the sentences in text tokens that contain spam phrases.
func (g *Generator) flag(tokens []token) []flagged {
	var out []flagged
	for ti, t := range tokens {
		if t.tag {
			continue
		}
		for si, s := range splitSentences(html.UnescapeString(t.text)) {
			if m := g.scan.Matches(s); len(m) > 0 {
				out = append(out, flagged{ID: len(out), Token: ti, Sentence: si, Text: s, Matches: m})
			}
		}
	}
	return out
}

// rewrite asks the rewriter model for clean versions of the flagged
// sentences, in batches, then once more for those still not clean. It sets
// Rewrite on each sentence with a clean rewrite and returns the number of
// failed requests. Failed requests are logged and skipped, so one bad batch
// does not discard the whole text.
func (g *Generator) rewrite(ctx context.Context, items []flagged, progress func(Progress)) int {
	errs := 0
	for pass := 0; pass < 2; pass++ {
		var todo []*flagged
		for i := range items {
			if items[i].Rewrite == "" {
				todo = append(todo, &items[i])
			}
		}
		if len(todo) == 0 {
			break
		}

		step := StepRewriting
		if pass > 0 {
			step = StepRetrying
		}
		progress(Progress{Step: step, Total: len(todo)})

		for i := 0; i < len(todo); i += g.cfg.RewriteBatch {
			if ctx.Err() != nil {
				return errs
			}
			batch := todo[i:min(i+g.cfg.RewriteBatch, len(todo))]
			if err := g.rewriteBatch(ctx, batch, pass > 0); err != nil {
				g.log.Printf("error rewriting %d sentences: %v", len(batch), err)
				errs++
			}
			progress(Progress{Step: step, Done: i + len(batch), Total: len(todo)})
		}
	}
	return errs
}

type rewriteItem struct {
	ID       int      `json:"id"`
	Sentence string   `json:"sentence"`
	Blocked  []string `json:"blocked"`
}

type rewriteReply struct {
	Items []struct {
		ID   int    `json:"id"`
		Text string `json:"text"`
	} `json:"items"`
}

func (g *Generator) rewriteBatch(ctx context.Context, batch []*flagged, retry bool) error {
	in := make([]rewriteItem, len(batch))
	byID := make(map[int]*flagged, len(batch))
	for i, f := range batch {
		in[i] = rewriteItem{ID: f.ID, Sentence: f.Text, Blocked: f.Matches}
		byID[f.ID] = f
	}
	b, err := json.Marshal(in)
	if err != nil {
		return err
	}

	user := "BLOCKLIST (all terms you must avoid using in your rewrites):\n" +
		strings.Join(g.scan.Phrases(), ", ") + "\n\n"
	if retry {
		user += "These sentences were rewritten once already but still used blocked terms. " +
			"Rewrite them again, more freely, and check every word against the BLOCKLIST.\n\n"
	}
	user += "Rewrite each sentence so it conveys the same meaning without any term from the BLOCKLIST. " +
		"Keep the length similar. \"blocked\" lists the blocked terms found in each sentence.\n\n" +
		"Sentences:\n" + string(b)

	out, err := g.ai.Chat(ctx, llm.Request{
		Model: g.cfg.RewriterModel,
		Messages: []llm.Message{
			{Role: "system", Content: rewriterSystem},
			{Role: "user", Content: user},
		},
		JSON:      true,
		Reasoning: reasoningFlag(g.cfg.RewriterReasoning),
	})
	if err != nil {
		return err
	}

	var reply rewriteReply
	if err := json.Unmarshal([]byte(stripFence(out)), &reply); err != nil {
		return fmt.Errorf("error parsing the rewriter's reply: %w", err)
	}

	for _, r := range reply.Items {
		f, ok := byID[r.ID]
		if !ok {
			continue
		}
		text := strings.TrimSpace(strings.Trim(strings.TrimSpace(r.Text), `"`))
		if text == "" {
			continue
		}
		// Use the rewrite only when it is clean. Otherwise keep the latest
		// matches so a retry names them.
		if m := g.scan.Matches(text); len(m) > 0 {
			f.Matches = m
			continue
		}
		f.Rewrite = text
	}
	return nil
}

// apply puts the clean rewrites into the tokens and returns how many it used.
func apply(tokens []token, items []flagged) int {
	byToken := map[int]map[int]string{}
	for _, f := range items {
		if f.Rewrite == "" {
			continue
		}
		if byToken[f.Token] == nil {
			byToken[f.Token] = map[int]string{}
		}
		byToken[f.Token][f.Sentence] = f.Rewrite
	}

	// Only the rewritten sentences change. The rest of the text, its spacing
	// and punctuation included, stays as it was.
	applied := 0
	for ti, repl := range byToken {
		text, n := replaceSentences(html.UnescapeString(tokens[ti].text), repl)
		tokens[ti].text = html.EscapeString(text)
		applied += n
	}
	return applied
}

func stripFence(s string) string {
	s = strings.TrimSpace(s)
	if m := reCodeFence.FindStringSubmatch(s); m != nil {
		return m[1]
	}
	return s
}

// reasoningFlag turns a reasoning setting into the value sent with an AI
// request. An unknown setting means off.
func reasoningFlag(setting string) string {
	switch setting {
	case ReasoningModel:
		return ""
	case llm.ReasoningOn, llm.ReasoningLow, llm.ReasoningMedium, llm.ReasoningHigh:
		return setting
	}
	return llm.ReasoningOff
}
