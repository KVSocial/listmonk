package antipromo

import (
	"errors"
	"regexp"
	"strings"
)

// reSpinGroup matches an innermost {a|b|c} group.
var reSpinGroup = regexp.MustCompile(`\{([^{}]*)\}`)

// Spin expands spintax such as "{Hi|Hello} {there|friend}" by picking one
// option of every group at random, innermost groups first, so groups can be
// nested. A backslash escapes {, }, | and \. intn(n) must return a number in
// [0, n). It is a port of the n8n workflow's spintax parser.
func Spin(text string, intn func(int) int) (string, error) {
	if !balancedBraces(text) {
		return "", errors.New("unbalanced spintax braces")
	}

	// Hide escaped characters so the group pattern does not see them.
	out := hideEscapes(text)

	for i := 0; reSpinGroup.MatchString(out); i++ {
		if i > 1000 {
			return "", errors.New("spintax expansion exceeded the iteration limit")
		}
		out = reSpinGroup.ReplaceAllStringFunc(out, func(m string) string {
			opts := strings.Split(m[1:len(m)-1], "|")
			return opts[intn(len(opts))]
		})
	}

	return showEscapes(out), nil
}

// Private-use runes stand in for escaped characters while spinning.
const (
	escOpen  = ''
	escClose = ''
	escPipe  = ''
	escSlash = ''
)

func hideEscapes(s string) string {
	var b strings.Builder
	esc := false
	for _, r := range s {
		if esc {
			switch r {
			case '{':
				r = escOpen
			case '}':
				r = escClose
			case '|':
				r = escPipe
			case '\\':
				r = escSlash
			default:
				// Not an escape: keep the backslash.
				b.WriteByte('\\')
			}
			b.WriteRune(r)
			esc = false
			continue
		}
		if r == '\\' {
			esc = true
			continue
		}
		b.WriteRune(r)
	}
	if esc {
		b.WriteByte('\\')
	}
	return b.String()
}

func showEscapes(s string) string {
	return strings.NewReplacer(string(escOpen), "{", string(escClose), "}",
		string(escPipe), "|", string(escSlash), `\`).Replace(s)
}

func balancedBraces(s string) bool {
	bal, esc := 0, false
	for _, r := range s {
		if esc {
			esc = false
			continue
		}
		switch r {
		case '\\':
			esc = true
		case '{':
			bal++
		case '}':
			bal--
			if bal < 0 {
				return false
			}
		}
	}
	return bal == 0
}
