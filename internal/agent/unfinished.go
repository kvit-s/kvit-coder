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
	if ev := commandsAsText(text); ev != "" {
		return replyVerdict{replyToolCallAsText, ev}
	}
	if ev := repeatedSentence(text); ev != "" {
		return replyVerdict{replyRepeats, ev}
	}
	if ev := announcesNextStep(text, toolNames); ev != "" {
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

// untilDoneDescribe is describe for a --until-done turn, where a reply that
// reads as an answer is also one that did not call Finish.
func untilDoneDescribe(v replyVerdict) string {
	if v.kind == replyAnswer {
		return "reads as an answer"
	}
	return v.describe()
}

// untilDoneNudgeMessage is what the model is told after a reply with no tool
// call under --until-done. It says the same thing whatever the reply was,
// because the reply's wording does not decide anything in this mode; only a
// call written as text gets a sentence of its own, since the model meant to
// make it.
func untilDoneNudgeMessage(v replyVerdict) string {
	what := "Your last reply made no tool call, so nothing ran."
	switch v.kind {
	case replyToolCallAsText:
		what = "Your last reply wrote a tool call out as text (" + v.evidence + "). " +
			"Text is not run, so nothing happened. Make that call now as a real tool call."
	case replyCutOff:
		what = "Your last reply was cut off by the output limit before it made a tool call, so nothing ran."
	}
	return "<system-reminder>\n" + what +
		" This turn ends only when you call Finish; a reply without a tool call does not end it." +
		" If the task is not done, make the next tool call now." +
		" If it is done, call Finish with your summary.\n</system-reminder>"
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

// --- shell commands written as plain lines ------------------------------------

// commandsAsText returns a description of the shell commands a reply wrote out
// as plain lines, outside any code block, among its own planning, or "" when
// it did not. A reply of 8 December 2026 was 36 KB of the model's planning,
// with the twenty-odd lines of the Shell command it meant to run written out
// in the middle ("mkdir -p \"$S\"", "head -c 2200 …", "./build/hub.exe day
// frames …") and no call made. An answer that shows the person a command puts
// it in a code block; this needs two command lines outside one, and words of
// the model planning its next step, before it calls a reply anything but an
// answer.
func commandsAsText(text string) string {
	prose := fencedCode.ReplaceAllString(text, "\n")
	var commands []string
	var rest strings.Builder
	for _, line := range strings.Split(prose, "\n") {
		if isCommandLine(line) {
			commands = append(commands, strings.TrimSpace(line))
			continue
		}
		rest.WriteString(line)
		rest.WriteString("\n")
	}
	if len(commands) < 2 {
		return ""
	}
	others := normalizeSentence(rest.String())
	if !planningTalk.MatchString(others) {
		return ""
	}
	last := lastSentence(lastParagraph(rest.String()))
	if asksOrAddresses(last, normalizeSentence(last)) {
		return ""
	}
	return fmt.Sprintf("%d shell commands as plain lines, the first %q", len(commands), shortenRunes(commands[0], 50))
}

var (
	// shellCommandWords are the programs a command line starts with, in the
	// lower case a command has and the first word of a sentence does not.
	shellCommandWords = map[string]bool{
		"cd": true, "ls": true, "dir": true, "cat": true, "head": true, "tail": true, "sed": true,
		"awk": true, "grep": true, "rg": true, "find": true, "echo": true, "printf": true,
		"mkdir": true, "rm": true, "cp": true, "mv": true, "touch": true, "wc": true, "sort": true,
		"uniq": true, "cut": true, "tr": true, "xargs": true, "diff": true, "chmod": true,
		"tar": true, "unzip": true, "export": true, "set": true, "git": true, "go": true,
		"python": true, "python3": true, "py": true, "node": true, "npm": true, "npx": true,
		"pip": true, "curl": true, "wget": true, "jq": true, "pwsh": true, "powershell": true,
		"cmd": true, "make": true, "cargo": true, "type": true, "test": true,
	}
	// A cmdlet: Get-Content, Select-String.
	cmdletWord = regexp.MustCompile(`^(?:Get|Set|New|Remove|Select|Copy|Move|Test|Invoke|Start|Stop|Write|Out|Measure|Sort|ForEach|Where)-[A-Z][A-Za-z]+$`)
	// A program named by its path or held in a variable: ./build/hub.exe,
	// /c/Python313/python.exe, C:\tools\x.exe, $PY.
	programPath = regexp.MustCompile(`^(?:\.{1,2}[/\\]|~/|/[A-Za-z]|[A-Za-z]:[/\\]|\$\{?[A-Za-z_])`)
	// NAME=value, a shell assignment.
	shellAssignment = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=\S`)
	// What a command's arguments have and a sentence's words mostly do not.
	shellPunct = regexp.MustCompile(`(?:^|\s)--?[A-Za-z0-9]|[|<>$=/\\"'*]|&&`)
	// Words of a model planning its own next call, as its reasoning does when
	// it spills into the reply. "I'll" and "let me" are left out: an answer
	// that lists the commands it ran says them too ("so I'll leave it there").
	planningTalk = regexp.MustCompile(`\b(?:emit|emitting|proceed|hmm+|tool call|recipient|final command|i (?:also )?reali[sz]e)\b`)
)

// isCommandLine reports whether a line is a shell command on its own: it
// starts with a program or an assignment, and its arguments look like a
// command's.
func isCommandLine(line string) bool {
	line = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "$ "))
	fields := strings.Fields(line)
	if len(fields) == 0 {
		return false
	}
	first := fields[0]
	if shellAssignment.MatchString(first) {
		return true
	}
	if !shellCommandWords[first] && !cmdletWord.MatchString(first) && !programPath.MatchString(first) {
		return false
	}
	if len(fields) < 2 {
		return false
	}
	return shellPunct.MatchString(strings.Join(fields[1:], " "))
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

	// Strong signs, checked on the last sentence of a reply of any length, and
	// on every sentence of a short one.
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
	// "Emit.", "emit now", "Emit with timeout 120.": the model telling itself
	// to make the call, as a sentence or a clause of its own, which is how the
	// reply of 8 December 2026 ended. An answer uses "emit" with an object
	// ("the compiler emits a warning"), not as a sentence.
	emitTalk = regexp.MustCompile(`(?:^|[.!?;:—–]\s*|\s-\s+)emit(?:\s+(?:it|now|this|that|the (?:tool |shell )?(?:call|command)|with timeout \d+))*(?:[.!]|$)`)

	// Weak signs, enough only in a short reply, where every sentence is read
	// for them: a sentence that is a fragment led by a verb in -ing ("Working
	// through the remaining blocks"), one that says what the model is doing
	// ("I'm changing the Other box …"), or one that says the work is under way.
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
//
// A reply longer than shortReply is read by its last sentence only: in a
// report, a sentence about the next step before the last one is usually about
// work already done or work left to the person. A short reply is read sentence
// by sentence, because its step can come first and be followed by a sentence
// about something else. A turn of 11 December 2026 read code for a minute and
// ended, having changed nothing, on "I'm changing the Other box so typed text
// adds to your checked picks on multi-pick questions, and combining both when
// sending the answer. Single-pick questions keep the current either-or.", whose
// last sentence says what the change will leave alone; the same session later
// ended "Now I'll locate and run the window-level question tests." with a line
// "(Tool use suppressed — commentary only.)". A short reply is still an answer
// when its last sentence asks or is addressed to the person, when one of its
// sentences says the model will stop, or when it is shaped like a label.
func announcesNextStep(text string, toolNames []string) string {
	body, stray := trimStrayTail(text)
	body = trimForeignTail(body)
	if body == "" {
		return ""
	}
	paragraph := lastParagraph(body)
	last := lastSentence(paragraph)
	l := normalizeSentence(last)
	if l == "" {
		return ""
	}
	if asksOrAddresses(last, l) {
		return ""
	}
	if labelShaped(body, stray) {
		return ""
	}
	if ev := selfCallTalk(body, toolNames); ev != "" {
		return ev
	}
	if np := normalizeSentence(paragraph); callTalk.MatchString(np) {
		return shortenRunes(strings.TrimSpace(paragraph), 80)
	} else if loc := emitTalk.FindStringIndex(np); loc != nil {
		return quoteAround(np, loc[0], loc[1])
	}
	short := utf8.RuneCountInString(body) <= shortReply
	switch readStep(l, short, true) {
	case stepStops:
		return ""
	case stepAnnounced:
		return shortenRunes(last, 80)
	}
	if !short {
		return ""
	}
	if stray {
		return shortenRunes(last, 80)
	}
	return earlierStep(body)
}

// stepReading is what one sentence says about the model's next step.
type stepReading int

const (
	stepNone stepReading = iota
	// stepAnnounced: the sentence says what the model will do next.
	stepAnnounced
	// stepStops: the sentence says the model will stop, leave something as it
	// is, or wait for the person.
	stepStops
)

// readStep reads one sentence, already normalized, for a sign that it says
// what comes next. weak adds the signs that count only in a short reply.
// gerunds adds the two that rest on the sentence beginning with a verb in -ing
// ("Working through the remaining blocks", "Writing the sheet now").
func readStep(l string, weak, gerunds bool) stepReading {
	core := trailingPunct.ReplaceAllString(l, "")
	if nextStepEnds.MatchString(core) || waitAMoment.MatchString(l) {
		return stepAnnounced
	}
	// The step often follows a dash: "Collection looks complete — now pulling
	// the summaries." Each clause is read as if it began the sentence.
	clauses := clauseSplit.Split(l, -1)
	for _, c := range clauses {
		c = normalizeSentence(c)
		if willStop.MatchString(c) {
			return stepStops
		}
		if nextStepStarts.MatchString(c) || (gerunds && gerundNow.MatchString(c) && isGerundStart(c)) {
			return stepAnnounced
		}
		if m := soIWill.FindStringSubmatch(c); m != nil && !stopVerbs[m[1]] {
			return stepAnnounced
		}
	}
	if !weak {
		return stepNone
	}
	if underWay.MatchString(l) {
		return stepAnnounced
	}
	for _, c := range clauses {
		c = normalizeSentence(c)
		if imDoing.MatchString(c) || (gerunds && isGerundStart(c) && !finiteVerb.MatchString(c)) {
			return stepAnnounced
		}
	}
	return stepNone
}

// earlierStep returns the first sentence of a short reply that says what the
// model will do next, or "" when none does or one says it will stop. Code is
// left out, and so is a sentence that asks or is addressed to the person,
// which is not about the model's own next step. A reply in JSON is an answer
// to a program, whose strings quote other text, and is not read.
//
// The signs that rest on a sentence beginning with a verb in -ing are left out
// here. Before the last sentence such a sentence is usually a lead-in or a
// summary: over the 1,449 replies without a tool call in the sessions on the
// development machine on 11 December 2026, reading every sentence of a short
// reply flagged seven more, and the four of them that were answers ("Assuming
// no further work needed — leaving the fix as is. No follow-up: …", and JSON
// quoting "ruling R54" and "Pressing this records your answer") were flagged
// only by those signs.
func earlierStep(body string) string {
	if strings.HasPrefix(body, "{") || strings.HasPrefix(body, "[") {
		return ""
	}
	found := ""
	for _, s := range splitSentences(stripCode(body)) {
		n := normalizeSentence(s)
		if n == "" || asksOrAddresses(s, n) {
			continue
		}
		switch readStep(n, true, false) {
		case stepStops:
			return ""
		case stepAnnounced:
			if found == "" {
				found = s
			}
		}
	}
	return shortenRunes(found, 80)
}

// asksOrAddresses reports whether a sentence is a question or is addressed to
// the person. s is the sentence as written, n the same normalized.
func asksOrAddresses(s, n string) bool {
	return strings.HasSuffix(strings.TrimRight(s, ` )"'”’*_`), "?") || userFacing.MatchString(n)
}

// labelShaped reports whether a reply is one short line with nothing closing
// it and no sentence inside it: no full stop, no other closing punctuation, no
// stray mark, and no "now" or "next". That is a title, a commit subject or a label, which a program
// asked for and the model gave. Without this, a title such as "Prompting
// Consistency Investigation" read as a progress note led by a verb in -ing:
// on 10 December 2026 one such title request was told to go on three times,
// ran shell commands to satisfy the nudges, and ended unfinished. Every reply
// that stopped a job half-way, in the write-ups, the gathers and the trials of
// November and December 2026, ended in a full stop, a stray mark or call
// markup.
func labelShaped(body string, stray bool) bool {
	if stray || strings.Contains(body, "\n") || utf8.RuneCountInString(body) > 100 || sentenceStop.MatchString(body) {
		return false
	}
	end := strings.TrimRight(body, ` )]"'”’*_`)
	if end == "" {
		return false
	}
	r, _ := utf8.DecodeLastRuneInString(end)
	if strings.ContainsRune(".!?…:;,—–-", r) {
		return false
	}
	return !nowOrNext.MatchString(normalizeSentence(body))
}

var (
	nowOrNext = regexp.MustCompile(`\b(?:now|next)\b`)
	// A full stop, question or exclamation mark anywhere in the line, except
	// a dot between digits as in a version number: "Item 07 is amber —
	// appending its line.43876" (a stop of 10 December 2026) has one, and a
	// title does not.
	sentenceStop = regexp.MustCompile(`[!?…]|(?:^|[^0-9])\.|\.(?:$|[^0-9])`)
)

// selfCallTalk returns where a reply tells itself to make a call instead of
// making it, or "" when it does not. The model's reasoning, when it spills into
// a reply, drops the article: "So include tool call.", "So include Read.",
// "Proceed Read note-02.", "Now send tool.", "Sending tool now." Three replies
// of 10 December 2026 that the other readings missed were of this kind, two of
// them short and one 4 KB of it. An answer that talks about tool calls says "a
// tool call" or "the Read tool", which this does not match. One such sentence
// is enough in a short reply; a longer one needs three, so that a long answer
// quoting one does not count.
func selfCallTalk(body string, toolNames []string) string {
	text := normalizeSentence(stripCode(body))
	re := selfCallPattern(toolNames)
	need := 3
	if utf8.RuneCountInString(body) <= shortReply {
		need = 1
	}
	locs := re.FindAllStringIndex(text, -1)
	if len(locs) < need {
		return ""
	}
	return quoteAround(text, locs[0][0], locs[0][1])
}

// selfCallPattern matches a sentence or clause in which the model tells itself
// to send or include a tool call, or to go on to one of its tools by name.
func selfCallPattern(toolNames []string) *regexp.Regexp {
	names := make([]string, 0, len(toolNames))
	for _, n := range toolNames {
		names = append(names, regexp.QuoteMeta(strings.ToLower(n)))
	}
	named := ""
	if len(names) > 0 {
		alt := `(?:` + strings.Join(names, "|") + `)\b`
		named = `|proceed(?:\s+to)?\s+` + alt + `|(?:include|send)\s+` + alt
	}
	return regexp.MustCompile(`(?:^|[.!?;:—–]\s*|\b(?:so|now|then|just|i'll|i will|let me|let's)\s+)` +
		`(?:(?:include|send|sending|make|making|emit|issue|output|need|needs)\s+tool(?:\s+call|\s+message)?\b` +
		`|proceed(?:\s+to)?\s+tool\b` + named + `)`)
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

// scripts are the writing systems a reply's letters are counted in, to find
// the one it is written in.
var scripts = []*unicode.RangeTable{
	unicode.Latin, unicode.Cyrillic, unicode.Greek, unicode.Arabic, unicode.Hebrew,
	unicode.Han, unicode.Hangul, unicode.Hiragana, unicode.Katakana, unicode.Devanagari,
	unicode.Bengali, unicode.Thai, unicode.Armenian, unicode.Georgian, unicode.Tamil,
}

// mainScript is the writing system of at least three letters in five of the
// text's, or nil when there is no such script.
func mainScript(text string) *unicode.RangeTable {
	counts := make([]int, len(scripts))
	letters := 0
	for _, r := range text {
		if !unicode.IsLetter(r) {
			continue
		}
		letters++
		for i, sc := range scripts {
			if unicode.Is(sc, r) {
				counts[i]++
				break
			}
		}
	}
	for i, n := range counts {
		if letters > 0 && n*5 >= letters*3 {
			return scripts[i]
		}
	}
	return nil
}

// trimForeignTail drops words at the end of a reply written in another script
// than the reply, up to six of them, with what follows them. The reply of 9 December 2026 that stopped
// a write-up said what came next and then ended in two Persian words ("یه
// لحظه.", "one moment"), which became its last sentence and hid the one that
// said what came next. A word in the reply's own script, or one with no
// letters, stops it.
func trimForeignTail(text string) string {
	main := mainScript(text)
	if main == nil {
		return text
	}
	out := text
	for range 6 {
		// The last word is the last run of letters, so "it.они", where the
		// words of the other script follow a full stop with no space, gives
		// "они" (a reply of 10 December 2026 ended so).
		end := len(strings.TrimRightFunc(out, func(r rune) bool { return !unicode.IsLetter(r) }))
		start := end
		for start > 0 {
			r, size := utf8.DecodeLastRuneInString(out[:start])
			if !unicode.IsLetter(r) && !unicode.In(r, unicode.Mn, unicode.Mc) {
				break
			}
			start -= size
		}
		if start == end || !foreignWord(out[start:end], main) {
			break
		}
		out = out[:start]
	}
	if out == text {
		return text
	}
	return strings.TrimSpace(out)
}

// foreignWord reports whether a word has letters and none of them in script.
func foreignWord(word string, script *unicode.RangeTable) bool {
	hasLetter := false
	for _, r := range word {
		if !unicode.IsLetter(r) {
			continue
		}
		if unicode.Is(script, r) {
			return false
		}
		hasLetter = true
	}
	return hasLetter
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
