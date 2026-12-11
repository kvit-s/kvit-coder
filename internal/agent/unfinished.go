package agent

import (
	"fmt"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// A reply with no tool call ends the turn. Most such replies are the answer,
// but a model can also stop half-way: it says what it will do next and makes no
// call, writes the call out as text, repeats one sentence until the output runs
// out, or is cut off by the output limit. Ending the turn on any of those
// leaves the work undone while the caller is told the turn finished. This file
// tells those replies from an answer, says what to tell the model instead, and
// names how the turn ended (docs/cli.md, "How a turn ended").

// Ending says how a turn ended, in the words the caller is given: the last line
// of a headless run ("ended: answer"), the "ended" field of --json, and the
// process's exit status.
type Ending string

const (
	// EndAnswer: the model replied without a tool call, and the reply reads as
	// its answer.
	EndAnswer Ending = "answer"
	// EndReport: the model submitted a structured report (--structured).
	EndReport Ending = "report"
	// EndUnfinished: the model kept replying without a tool call (saying what
	// it would do next, repeating itself, or being cut off) after being told to
	// go on as many times as agent.unfinished_nudges allows.
	EndUnfinished Ending = "unfinished"
	// EndToolCallAsText: as EndUnfinished, where the last reply held a tool
	// call written out as text, which nothing runs.
	EndToolCallAsText Ending = "tool-call-as-text"
	// EndBudget: agent.max_tool_iterations ran out while the model was still
	// making tool calls.
	EndBudget Ending = "budget"
	// EndCancelled: the person or the caller stopped the turn.
	EndCancelled Ending = "cancelled"
	// EndTimedOut: the run's own time budget expired (benchmarks).
	EndTimedOut Ending = "timed-out"
	// EndFailed: a model call failed, or the endpoint sent nothing usable.
	EndFailed Ending = "failed"
)

// Unfinished reports whether the turn stopped before the model said it was
// done, so going on in the same session is what the caller should do next.
func (e Ending) Unfinished() bool {
	return e == EndUnfinished || e == EndToolCallAsText || e == EndBudget
}

// replyKind is what a reply with no tool call amounts to.
type replyKind int

const (
	replyAnswer replyKind = iota
	// replyAnnounces says what the model will do next, or talks about making
	// a call, and makes none.
	replyAnnounces
	// replyToolCallAsText holds a tool call written as text: function-call
	// markup, a chat-template header, or a JSON call naming one of our tools.
	replyToolCallAsText
	// replyRepeats repeats one sentence over and over.
	replyRepeats
	// replyCutOff was stopped by the output limit, or the endpoint reported it
	// incomplete.
	replyCutOff
)

// replyVerdict is a reply's kind and the part of it that decided the kind,
// short enough to quote in a warning.
type replyVerdict struct {
	kind     replyKind
	evidence string
}

// describe is the verdict in a few words, for the warning line and the ending's
// detail.
func (v replyVerdict) describe() string {
	switch v.kind {
	case replyAnnounces:
		return "says what it will do next"
	case replyToolCallAsText:
		return "tool call written as text"
	case replyRepeats:
		return "repeats itself"
	case replyCutOff:
		return "cut off"
	}
	return "answer"
}

// classifyReply decides whether a reply with no tool call is the model's
// answer. finishReason is the normalized one ("stop", "length", "incomplete").
// toolNames are the names the model may call tools by, for recognising a call
// written as JSON.
//
// It errs towards calling a reply an answer: a reply it gets wrong the other
// way costs a nudge, and the model can answer the nudge with its answer again,
// whereas a reply it misses ends the turn with the work undone.
func classifyReply(content, finishReason string, toolNames []string) replyVerdict {
	if finishReason == "length" || finishReason == "incomplete" {
		return replyVerdict{replyCutOff, "finish reason " + finishReason}
	}
	text := strings.TrimSpace(content)
	if text == "" {
		return replyVerdict{kind: replyAnswer}
	}
	if ev := toolCallMarkup(stripCode(text), toolNames); ev != "" {
		return replyVerdict{replyToolCallAsText, ev}
	}
	if ev := repeatedSentence(text); ev != "" {
		return replyVerdict{replyRepeats, ev}
	}
	if ev := announcesNextStep(text); ev != "" {
		return replyVerdict{replyAnnounces, ev}
	}
	return replyVerdict{kind: replyAnswer}
}

// nudgeMessage is what the model is told after a reply that stopped without
// finishing. It goes in as a user message, in the <system-reminder> form the
// system prompt says is kvit-coder's own.
func nudgeMessage(v replyVerdict) string {
	var what string
	switch v.kind {
	case replyToolCallAsText:
		what = "Your last reply wrote a tool call out as text (" + v.evidence + "). " +
			"Text is not run, so nothing happened. Make that call now as a real tool call."
	case replyRepeats:
		what = "Your last reply repeated the same sentence and made no tool call, so nothing ran."
	case replyCutOff:
		what = "Your last reply was cut off by the output limit before it made a tool call, so nothing ran."
	default:
		what = "Your last reply said what you will do next but made no tool call, so nothing ran. " +
			"A reply without a tool call ends your turn."
	}
	return "<system-reminder>\n" + what +
		" If the task is not finished, go on: make the next tool call now." +
		" If it is finished, reply with your final answer.\n</system-reminder>"
}

// --- tool calls written as text ----------------------------------------------

// toolCallMarkupPatterns are the shapes a tool call takes when a model writes
// it into its text instead of making it: the call syntax of the chat templates
// models are trained on. One model on one endpoint wrote all of the first four
// in December 2026, the first with a made-up namespace (<atem:function_calls>).
var toolCallMarkupPatterns = []*regexp.Regexp{
	regexp.MustCompile(`</?(?:[A-Za-z_][\w-]*:)?function_calls\s*>`),
	regexp.MustCompile(`<(?:[A-Za-z_][\w-]*:)?invoke\s+name\s*=`),
	// OpenAI's harmony format: the recipient header, and its special tokens.
	regexp.MustCompile(`\bto=(?:functions|default|tools|multi_tool_use)\.[A-Za-z_]`),
	regexp.MustCompile(`<\|(?:call|channel|constrain|start|message|return|python_tag)\|>`),
	// Hermes and Qwen, Mistral, DeepSeek, Kimi.
	regexp.MustCompile(`</?tool_call\s*>`),
	regexp.MustCompile(`\[TOOL_CALLS\]`),
	regexp.MustCompile(`<[|｜]tool[▁_ ]calls?[▁_ ]begin[|｜]>`),
	regexp.MustCompile(`<\|tool_calls?_section_begin\|>`),
}

// toolCallMarkup returns the first piece of text that is a tool call written
// out, or "" when there is none. text has had its code removed: a reply that
// quotes markup in a code block is talking about it, not making a call.
func toolCallMarkup(text string, toolNames []string) string {
	for _, re := range toolCallMarkupPatterns {
		if loc := re.FindStringIndex(text); loc != nil {
			return quoteAround(text, loc[0], loc[1])
		}
	}
	if re := jsonCallPattern(toolNames); re != nil {
		if loc := re.FindStringIndex(text); loc != nil {
			return quoteAround(text, loc[0], loc[1])
		}
	}
	// The weak profile's old check: the reply starts with a tool's name and
	// its arguments, as in Read{"path": ...}.
	for _, name := range toolNames {
		if strings.HasPrefix(text, name+"{") || strings.HasPrefix(text, name+" {") {
			return quoteAround(text, 0, len(name)+1)
		}
	}
	return ""
}

// jsonCallPattern matches {"name": "<one of ours>", "arguments": ...}, the
// shape of a call in the chat-completions format, written as text.
func jsonCallPattern(toolNames []string) *regexp.Regexp {
	if len(toolNames) == 0 {
		return nil
	}
	quoted := make([]string, len(toolNames))
	for i, n := range toolNames {
		quoted[i] = regexp.QuoteMeta(n)
	}
	return regexp.MustCompile(`"name"\s*:\s*"(?:` + strings.Join(quoted, "|") +
		`)"\s*,\s*"(?:arguments|parameters|args|input)"\s*:`)
}

var (
	fencedCode = regexp.MustCompile("(?s)```.*?(?:```|$)")
	inlineCode = regexp.MustCompile("`[^`\n]*`")
)

// stripCode removes fenced and inline code from a reply.
func stripCode(text string) string {
	text = fencedCode.ReplaceAllString(text, " ")
	return inlineCode.ReplaceAllString(text, " ")
}

// quoteAround is the text around [start, end), on one line and at most about
// sixty characters, for quoting in a warning or a nudge.
func quoteAround(text string, start, end int) string {
	from := max(0, start-10)
	to := min(len(text), end+30)
	for from > 0 && !utf8.RuneStart(text[from]) {
		from--
	}
	for to < len(text) && !utf8.RuneStart(text[to]) {
		to++
	}
	return strings.Join(strings.Fields(text[from:to]), " ")
}

// --- repetition ---------------------------------------------------------------

// repeatedSentence returns the sentence a reply repeats most, with its count,
// when sentences of twenty characters or more that each appear at least five
// times make up a fifth of the reply. That is a model that has fallen into a
// loop, often cycling through a few sentences in turn, not one answering: a
// list that repeats a phrase in a few items stays under both bounds.
func repeatedSentence(text string) string {
	counts := map[string]int{}
	var order []string
	for _, s := range splitSentences(text) {
		key := strings.ToLower(strings.Join(strings.Fields(s), " "))
		if utf8.RuneCountInString(key) < 20 {
			continue
		}
		if counts[key] == 0 {
			order = append(order, key)
		}
		counts[key]++
	}
	best, bestN, covered := "", 0, 0
	for _, key := range order {
		n := counts[key]
		if n < 5 {
			continue
		}
		covered += n * len(key)
		if n > bestN {
			best, bestN = key, n
		}
	}
	if bestN == 0 || covered*5 < len(text) {
		return ""
	}
	return fmt.Sprintf("%q %d times", shortenRunes(best, 50), bestN)
}

// --- saying what comes next ---------------------------------------------------

// shortReply is the length under which a reply is a progress note rather than
// an answer that happens to end on a forward-looking sentence. The short
// replies that stopped write-ups in December 2026 were 49 to 86 characters;
// the answers that ended the 26 that finished were 1,053 to 3,004.
const shortReply = 400

var (
	// userFacing marks a last sentence addressed to the person: a question,
	// an offer, or what they can do. Those end a turn on purpose.
	userFacing = regexp.MustCompile(`\b(?:let me know|if you(?:'d| would)? (?:like|want|prefer|need)|would you like|do you want|want me to|shall i|should i|your call|up to you|say the word|you can|you could|you may|you might|you'll|you will|you should|you need)\b`)

	// Strong signs, checked on the last sentence of a reply of any length.
	nextStepStarts = regexp.MustCompile(`^(?:(?:now|next|then)\b[,:]?\s*(?:[a-z]+ing\b|i'll\b|i will\b|i'm\b|i am\b|i (?:still )?(?:need|have) to\b|i must\b|let me\b|let's\b|on to\b|onto\b|to\b)|i still need to\b|let me\b|let's\b|let us\b|i'll\b|i will\b|i'm going to\b|i am going to\b|i'm about to\b|i am about to\b|i'm now\b|i am now\b|going to\b|about to\b|time to\b|still\s+[a-z]+ing\b|continuing\b|proceeding\b|moving on\b|on to\b|onto\b|turning to\b|starting (?:on|with)\b)`)
	nextStepEnds   = regexp.MustCompile(`\b(?:next|shortly|in a moment|momentarily|in a minute)$`)
	waitAMoment    = regexp.MustCompile(`\b(?:give me a (?:moment|minute|second|sec)|one moment|stand by|bear with me|hang on)\b`)
	gerundNow      = regexp.MustCompile(`^[a-z]+ing\b.*\b(?:now|next)\b`)
	// Saying it will stop rather than go on is an answer.
	willStop = regexp.MustCompile(`^i(?:'ll| will) (?:leave|stop|pause|hold)\b|^i(?:'ll| will) wait for (?:you|your)\b|^(?:stopping|giving up|halting|pausing|signing off|ending (?:here|the turn|now))\b`)
	// "..., so I'll stage copies inside it": the step after a comma.
	soIWill = regexp.MustCompile(`\b(?:so|and|then|now) (?:i(?:'ll| will| need to| have to| must)|let me)\s+([a-z]+)`)
	// Talking about making the call instead of making it, which a model does
	// when its reasoning spills into its answer ("Now output ONLY the tool
	// call."). Checked on the whole last paragraph.
	callTalk = regexp.MustCompile(`\b(?:now|i'll|i will|let me|must|need to|should|time to)\s+(?:only\s+)?(?:output|emit|make|issue|send|produce|write)\b[^.\n]{0,40}\b(?:tool|function) call`)

	// Weak signs, enough only in a short reply: a sentence that is a fragment
	// led by a verb in -ing ("Working through the remaining blocks"), or says
	// the work is under way.
	gerundStart   = regexp.MustCompile(`^([a-z]+ing)\b`)
	imDoing       = regexp.MustCompile(`^i(?:'m| am)\s+(?:now\s+|still\s+)?[a-z]+ing\b`)
	underWay      = regexp.MustCompile(`\b(?:nearly|almost) (?:finished|done|there)\b|\bin progress\b|\bstill working\b`)
	finiteVerb    = regexp.MustCompile(`\b(?:is|are|was|were|has|have|had|does|did|shows|showed|passes|passed|works|worked|fails|failed|returns|returned|fixes|fixed|means|meant|gives|gave|found|finds|made|makes|took|takes|broke|breaks|confirms|confirmed|stays|remains)\b`)
	notGerunds    = map[string]bool{"nothing": true, "something": true, "everything": true, "anything": true, "during": true, "string": true, "strings": true, "thing": true, "things": true, "morning": true, "evening": true, "warning": true, "ceiling": true, "spring": true, "bring": true, "king": true, "ring": true, "sibling": true, "heading": true}
	sentenceLead  = regexp.MustCompile(`^[\s#>*_\-–—•·"'“‘(\[]+|^\d+[.)]\s+`)
	trailingPunct = regexp.MustCompile(`[\s.!…:;,)\]"'”’*_]+$`)
)

// announcesNextStep returns the sentence in which a reply says what it will do
// next, or "" when the reply reads as an answer. A stray superscript digit at
// the very end (two replies in December 2026 ended in "⁶") counts as a sign in
// a short reply: it is what is left when a call the model began is lost.
func announcesNextStep(text string) string {
	body, stray := trimStrayTail(text)
	if body == "" {
		return ""
	}
	paragraph := lastParagraph(body)
	last := lastSentence(paragraph)
	l := normalizeSentence(last)
	if l == "" {
		return ""
	}
	if strings.HasSuffix(strings.TrimRight(last, ` )"'”’*_`), "?") || userFacing.MatchString(l) {
		return ""
	}
	if callTalk.MatchString(normalizeSentence(paragraph)) {
		return shortenRunes(strings.TrimSpace(paragraph), 80)
	}
	// The step often follows a dash: "Collection looks complete — now pulling
	// the summaries." Each clause is read as if it began the sentence.
	clauses := clauseSplit.Split(l, -1)
	core := trailingPunct.ReplaceAllString(l, "")
	if nextStepEnds.MatchString(core) || waitAMoment.MatchString(l) {
		return shortenRunes(last, 80)
	}
	for _, c := range clauses {
		c = normalizeSentence(c)
		if willStop.MatchString(c) {
			return ""
		}
		if nextStepStarts.MatchString(c) || (gerundNow.MatchString(c) && isGerundStart(c)) {
			return shortenRunes(last, 80)
		}
		if m := soIWill.FindStringSubmatch(c); m != nil && !stopVerbs[m[1]] {
			return shortenRunes(last, 80)
		}
	}
	if utf8.RuneCountInString(body) > shortReply {
		return ""
	}
	if stray || underWay.MatchString(l) {
		return shortenRunes(last, 80)
	}
	for _, c := range clauses {
		c = normalizeSentence(c)
		if imDoing.MatchString(c) || (isGerundStart(c) && !finiteVerb.MatchString(c)) {
			return shortenRunes(last, 80)
		}
	}
	return ""
}

// stopVerbs follow "so I'll" in a sentence that ends the turn on purpose.
var stopVerbs = map[string]bool{"leave": true, "stop": true, "pause": true, "hold": true}

// clauseSplit separates the clauses of a sentence at a dash, a semicolon or a
// colon.
var clauseSplit = regexp.MustCompile(`\s+[—–-]+\s+|;\s+|:\s+`)

func isGerundStart(l string) bool {
	m := gerundStart.FindStringSubmatch(l)
	return m != nil && len(m[1]) >= 5 && !notGerunds[m[1]]
}

// trimStrayTail drops what can trail a reply after its last sentence: emoji
// and other symbols, superscript digits, the replacement character, zero-width
// marks, and spaces between them. Left in place, an emoji after "Reading the
// next file." (a reply in a trial of 10 December 2026) became the last
// sentence and hid the one before it. It reports whether it dropped a
// superscript digit, a replacement character or a zero-width mark, which no
// answer ends with; an emoji alone is not a sign, since "All set 🎉" is an
// answer.
func trimStrayTail(text string) (string, bool) {
	stray := false
	trimmed := strings.TrimRightFunc(text, func(r rune) bool {
		switch {
		case r >= '\u2070' && r <= '\u2079', r == '\u00b9', r == '\u00b2', r == '\u00b3',
			r == '\ufffd', r == '\u200b', r == '\u200c', r == '\u200d', r == '\ufeff':
			stray = true
			return true
		case unicode.IsSpace(r), r == '\ufe0f',
			unicode.In(r, unicode.So, unicode.Sk, unicode.Co, unicode.Cf):
			return true
		}
		return false
	})
	return strings.TrimSpace(trimmed), stray
}

// lastParagraph is the text after the last blank line, or the last line when
// the reply has no blank lines but several lines.
func lastParagraph(text string) string {
	text = strings.TrimSpace(text)
	if i := strings.LastIndex(text, "\n\n"); i >= 0 {
		text = strings.TrimSpace(text[i:])
	}
	if i := strings.LastIndex(text, "\n"); i >= 0 {
		text = strings.TrimSpace(text[i:])
	}
	return text
}

// lastSentence is the last sentence of a paragraph.
func lastSentence(paragraph string) string {
	sentences := splitSentences(paragraph)
	for i := len(sentences) - 1; i >= 0; i-- {
		if s := strings.TrimSpace(sentences[i]); s != "" {
			return s
		}
	}
	return ""
}

// splitSentences splits text at line breaks and after ".", "!", "?" or "…"
// followed by a space.
func splitSentences(text string) []string {
	var out []string
	for _, line := range strings.Split(text, "\n") {
		start := 0
		for i := 0; i < len(line); i++ {
			c := line[i]
			end := i + 1
			if c == 0xE2 && strings.HasPrefix(line[i:], "…") {
				end = i + len("…")
			} else if c != '.' && c != '!' && c != '?' {
				continue
			}
			if end < len(line) && line[end] == ' ' {
				out = append(out, line[start:end])
				start = end + 1
				i = end
			}
		}
		if rest := strings.TrimSpace(line[start:]); rest != "" {
			out = append(out, rest)
		}
	}
	return out
}

// normalizeSentence lowercases a sentence, makes its apostrophes straight and
// drops the markdown and punctuation that can lead it.
func normalizeSentence(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.NewReplacer("’", "'", "‘", "'", "**", "", "__", "").Replace(s)
	for {
		next := sentenceLead.ReplaceAllString(s, "")
		if next == s {
			break
		}
		s = next
	}
	return strings.Join(strings.Fields(s), " ")
}

func shortenRunes(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n]) + "…"
}
