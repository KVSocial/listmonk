package antipromo

import (
	"bytes"
	"html"
	"regexp"
	"strings"
)

var (
	reTag       = regexp.MustCompile(`<[^>]+>`)
	reTagName   = regexp.MustCompile(`^<\s*(/?)\s*([a-zA-Z0-9]+)`)
	reSentence  = regexp.MustCompile(`[^.!?…]+[.!?…]*|"[^"]+"|“[^”]+”|‘[^’]+’`)
	reSpaces    = regexp.MustCompile(`\s+`)
	reTplExpr   = regexp.MustCompile(`\{\{.*?\}\}`)
	reHiddenEls = regexp.MustCompile(`(?is)<(style|script|head|title)\b.*?</(style|script|head|title)\s*>`)
	reBodyClose = regexp.MustCompile(`(?i)</body\s*>`)
	reCodeFence = regexp.MustCompile("(?s)^```[a-zA-Z]*\\s*(.*?)\\s*```$")
)

// token is a piece of HTML: either a whole tag or the text between tags.
type token struct {
	tag  bool
	text string
}

// tokenize splits HTML into tags and the text between them.
func tokenize(s string) []token {
	var out []token
	last := 0
	for _, loc := range reTag.FindAllStringIndex(s, -1) {
		if loc[0] > last {
			out = append(out, token{text: s[last:loc[0]]})
		}
		out = append(out, token{tag: true, text: s[loc[0]:loc[1]]})
		last = loc[1]
	}
	if last < len(s) {
		out = append(out, token{text: s[last:]})
	}
	return out
}

func join(tokens []token) string {
	var b strings.Builder
	for _, t := range tokens {
		b.WriteString(t.text)
	}
	return b.String()
}

// splitSentences splits text into sentences, keeping the end punctuation
// with each sentence, the same way as the n8n workflow.
func splitSentences(text string) []string {
	n := strings.TrimSpace(reSpaces.ReplaceAllString(text, " "))
	if n == "" {
		return nil
	}
	parts := reSentence.FindAllString(n, -1)
	if len(parts) == 0 {
		return []string{n}
	}

	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// allowedTags are the only tags kept in generated text.
var allowedTags = map[string]bool{"p": true, "br": true, "strong": true, "b": true, "em": true, "i": true}

// sanitize keeps generated HTML to simple formatting: <p>, <br />, <strong>,
// <b>, <em> and <i> without attributes. Other tags are dropped (their text is
// kept) and text is re-escaped, so the model can never add links, images,
// styles or scripts.
func sanitize(s string) string {
	s = strings.TrimSpace(s)
	if m := reCodeFence.FindStringSubmatch(s); m != nil {
		s = m[1]
	}

	var b strings.Builder
	for _, t := range tokenize(s) {
		if !t.tag {
			b.WriteString(html.EscapeString(html.UnescapeString(t.text)))
			continue
		}

		m := reTagName.FindStringSubmatch(t.text)
		if m == nil {
			continue
		}
		name := strings.ToLower(m[2])
		if !allowedTags[name] {
			continue
		}
		switch {
		case name == "br":
			b.WriteString("<br />")
		case m[1] == "/":
			b.WriteString("</" + name + ">")
		default:
			b.WriteString("<" + name + ">")
		}
	}
	return strings.TrimSpace(b.String())
}

// toText turns a campaign body into plain text for the model: styles,
// scripts and template expressions are removed, tags become spaces and
// entities are decoded.
func toText(body string) string {
	s := reHiddenEls.ReplaceAllString(body, " ")
	s = reTplExpr.ReplaceAllString(s, " ")
	s = reTag.ReplaceAllString(s, " ")
	s = html.UnescapeString(s)
	return strings.TrimSpace(reSpaces.ReplaceAllString(s, " "))
}

// countWords counts the words in HTML text.
func countWords(s string) int {
	return len(strings.Fields(toText(s)))
}

// HiddenStyle hides the text in every common email client, as Mailvio did.
const HiddenStyle = "display:none; max-height:0px; overflow:hidden; font-size:0px; line-height:0px; " +
	"color:transparent; opacity:0; visibility:hidden; mso-hide:all;"

// Inject adds the hidden text to a rendered HTML email, just before </body>,
// or at the end when there is no </body>. The body is returned unchanged
// when the text is empty.
func Inject(body []byte, text string) []byte {
	if strings.TrimSpace(text) == "" {
		return body
	}

	block := []byte("\n<div class=\"kvs-ap\" style=\"" + HiddenStyle + "\" aria-hidden=\"true\">\n" + text + "\n</div>\n")

	// Insert before the last </body>.
	locs := reBodyClose.FindAllIndex(body, -1)
	if len(locs) == 0 {
		return append(append(make([]byte, 0, len(body)+len(block)), body...), block...)
	}
	at := locs[len(locs)-1][0]

	var out bytes.Buffer
	out.Grow(len(body) + len(block))
	out.Write(body[:at])
	out.Write(block)
	out.Write(body[at:])
	return out.Bytes()
}
