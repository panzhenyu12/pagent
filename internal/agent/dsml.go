package agent

import (
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/panzhenyu12/pagent/internal/provider"
)

const (
	// dsmlSep matches one or more pipe-like separators (with optional whitespace),
	// covering single ("|", "｜") and doubled ("| |", "||", "｜ ｜") gateway decodings.
	dsmlSep = `(?:\s*[|｜‖¦])+\s*`
)

var (
	// dsmlBlockRe matches DeepSeek raw tool-call markup leaked as plain text when a
	// gateway ignores tool_choice=none, including single or doubled half/full-width
	// pipe variants ("<|DSML|...>", "<| | DSML | | calls>...", "<｜DSML｜...>").
	dsmlBlockRe = regexp.MustCompile(`(?is)<` + dsmlSep + `dsml` + dsmlSep + `[^>]*>.*?</` + dsmlSep + `dsml` + dsmlSep + `(?:function_)?calls\s*>`)
	// dsmlOpenTailRe strips an unclosed DSML section starting from its first opening tag.
	dsmlOpenTailRe = regexp.MustCompile(`(?is)<\s*/?` + dsmlSep + `dsml` + dsmlSep + `[\s\S]*$`)
	// deepseekToolBlockRe covers DeepSeek v3 legacy raw tool_calls markers.
	deepseekToolBlockRe    = regexp.MustCompile(`(?is)<` + dsmlSep + `tool[▁_]calls[▁_]begin` + dsmlSep + `>.*?(?:<` + dsmlSep + `tool[▁_]calls[▁_]end` + dsmlSep + `>|$)`)
	dsmlStartTagRe         = regexp.MustCompile(`(?i)^<\s*/?` + dsmlSep + `(?:dsml` + dsmlSep + `|tool[▁_]calls[▁_]begin` + dsmlSep + `)`)
	dsmlPrefixCandidateMax = 40
)

// stripDSMLMarkup removes DeepSeek DSML / raw tool-call markup from text while
// preserving any legitimate prose outside those blocks.
func stripDSMLMarkup(text string) (cleaned string, stripped bool) {
	if text == "" {
		return "", false
	}
	out := dsmlBlockRe.ReplaceAllString(text, "")
	out = deepseekToolBlockRe.ReplaceAllString(out, "")
	out = dsmlOpenTailRe.ReplaceAllString(out, "")
	if out == text {
		return text, false
	}
	return strings.TrimSpace(out), true
}

// dsmlDeltaFilter intercepts streaming DeltaText chunks during finishWithoutTools
// so leaked "< | DSML | ...>" / "<｜DSML｜...>" markup never flashes to the UI,
// while letting normal prose (including "<" comparisons or HTML tags) stream live.
type dsmlDeltaFilter struct {
	next        func(provider.StreamDelta)
	pending     string
	suppressing bool
}

func newDSMLDeltaFilter(next func(provider.StreamDelta)) *dsmlDeltaFilter {
	return &dsmlDeltaFilter{next: next}
}

func (f *dsmlDeltaFilter) OnDelta(d provider.StreamDelta) {
	if f == nil || f.next == nil {
		return
	}
	if d.Kind != provider.DeltaText {
		f.next(d)
		return
	}
	if f.suppressing || d.Text == "" {
		return
	}

	f.pending += d.Text
	for len(f.pending) > 0 {
		lt := strings.IndexByte(f.pending, '<')
		if lt < 0 {
			f.emitText(f.pending)
			f.pending = ""
			return
		}
		if lt > 0 {
			f.emitText(f.pending[:lt])
			f.pending = f.pending[lt:]
		}
		if dsmlStartTagRe.MatchString(f.pending) {
			f.suppressing = true
			f.pending = ""
			return
		}
		if couldBeDSMLStartPrefix(f.pending) {
			return
		}
		// Definitely not a DSML tag; release '<' and continue scanning the remainder.
		f.emitText(f.pending[:1])
		f.pending = f.pending[1:]
	}
}

func (f *dsmlDeltaFilter) Flush() {
	if f == nil || f.next == nil {
		return
	}
	if !f.suppressing && f.pending != "" {
		f.emitText(f.pending)
	}
	f.pending = ""
}

func (f *dsmlDeltaFilter) emitText(s string) {
	if s != "" && f.next != nil {
		f.next(provider.StreamDelta{Kind: provider.DeltaText, Text: s})
	}
}

func isDSMLPipeRune(r rune) bool {
	return r == '|' || r == '｜' || r == '‖' || r == '¦'
}

// couldBeDSMLStartPrefix returns true if s (which starts with '<') could still
// become a DSML or DeepSeek raw tool-call opening tag as more characters arrive.
func couldBeDSMLStartPrefix(s string) bool {
	if len(s) == 0 || s[0] != '<' || len(s) > dsmlPrefixCandidateMax {
		return false
	}
	// Strip '<', optional spaces, optional '/', optional spaces.
	rest := strings.TrimLeft(s[1:], " \t")
	if rest == "" {
		return true
	}
	if rest[0] == '/' {
		rest = strings.TrimLeft(rest[1:], " \t")
		if rest == "" {
			return true
		}
	}
	// Consume one or more pipe-like separators with optional spaces between them
	// (e.g. "|", "｜", "| |", "||").
	pipes := 0
	for len(rest) > 0 {
		r, size := utf8.DecodeRuneInString(rest)
		if isDSMLPipeRune(r) {
			pipes++
			rest = strings.TrimLeft(rest[size:], " \t")
			continue
		}
		break
	}
	if pipes == 0 {
		return false
	}
	if rest == "" {
		return true
	}
	lower := strings.ToLower(rest)
	for _, target := range []string{"dsml", "tool▁calls▁begin", "tool_calls_begin"} {
		if strings.HasPrefix(target, lower) {
			return true
		}
		if strings.HasPrefix(lower, target) {
			after := strings.TrimLeft(rest[len(target):], " \t")
			if after == "" {
				return true
			}
			nr, _ := utf8.DecodeRuneInString(after)
			return isDSMLPipeRune(nr)
		}
	}
	return false
}
