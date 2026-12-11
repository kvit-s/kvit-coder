package agent

import (
	"strings"
	"testing"

	"github.com/kvit-s/kvit-coder/internal/llm"
)

var testToolNames = []string{"Read", "Shell", "Write", "Edit", "Batch", "Glob", "Search"}

// The replies that ended a daily-report job's turns early in December 2026, as the
// model sent them (long ones cut to the part that matters), each of which
// must not be taken for an answer.
func TestClassifyReplyCatchesTheRepliesThatEndedWriteUpsEarly(t *testing.T) {
	loop := strings.Repeat("Plans are still missing two outcomes, so this may take a few minutes. "+
		"I’ll keep this quiet until the report is written. If you need me sooner, just say my name. "+
		"To use this skill, just ask. No response needed — continuing. ", 40)
	cases := []struct {
		name  string
		reply string
		want  replyKind
	}{
		{"next step with stray superscript", "The day's outline is mapped — digging into the time breakdowns and work threads next.⁶", replyAnnounces},
		{"progress fragment with stray superscript", "Working through the remaining blocks — nearly finished with the evidence pass.⁶", replyAnnounces},
		{"now writing", "Scaffold validated. Now writing the report prose.", replyAnnounces},
		{"long narrative ending on the next step", "Found some ambiguous stretches — pulling a couple of frames to pin down what they were. " +
			"Both frames are in. The midday interval is a personal ChatGPT thread, and the evening interval is the owner " +
			"reading in the client with no new turns — no new blocks needed. Now I'll compose the block plan and encode it. " +
			"Let me verify the tool runs from here first. The tools run. Writing the rules file to the data folder now " +
			"(my own scratch notes stay in the jobs scratch folder).", replyAnnounces},
		{"reasoning about emitting the call", "Proceed. Final answer later after writing deliverables.\n\n" +
			"Now output ONLY the tool call. No leading/trailing text. Ensure exact recipient \"default.Shell\". Here.", replyAnnounces},
		{"repetition loop", "Evidence extraction done. Now reading the condensed summaries to write the report. " + loop, replyRepeats},
		{"namespaced function-call markup", "Pulling task and milestone lists.ermekar to=default.Shell묘<atem:function_calls>\n" +
			"<atem:invoke name=\"default.Shell\">\n<atem:parameter name=\"command\">ls</atem:parameter>\n</atem:invoke>\n</atem:function_calls>", replyToolCallAsText},
		{"markup only at the end", "Writing it now.\n{\"rules\": []}</atem:parameter>\n</atem:invoke>\n</atem:function_calls>", replyToolCallAsText},
		{"harmony recipient", "Checking the lists. to=functions.Shell json {\"command\":\"ls\"}", replyToolCallAsText},
		{"json call naming a tool", `{"name": "Read", "arguments": {"path": "a.txt"}}`, replyToolCallAsText},
		{"name and arguments", `Read{"path": "a.txt"}`, replyToolCallAsText},
		// From a trial on 10 December: a progress note with an emoji after it.
		{"progress note with a trailing emoji", "Reading the next file. 🌐", replyAnnounces},
		{"self-talk about the call format", "Ten done — keeping the same steady pace. Hồng. Actually continue.\n\n" +
			"Proceed read 11. The valid recipients include \"user\" and \"commentary\" and \"default.*\". " +
			"Need recipient header. Let's continue with to=default.Read next.", replyToolCallAsText},
		// A Kvit Works turn of 11 December 2026 that changed nothing: in a
		// short reply the step can be in a sentence before the last.
		{"short reply with the step in its first sentence", "I'm changing the Other box so typed text adds to your checked picks " +
			"on multi-pick questions, and combining both when sending the answer. Single-pick questions keep the current either-or.", replyAnnounces},
		{"short reply with the step before a closing line", "The fast conversation tests pass. Now I'll locate and run the " +
			"window-level question tests.️\n(Tool use suppressed — commentary only.)", replyAnnounces},
		{"short reply with the step before a lead-in", "Now implementing. First, the new `ui/clientlog` package:", replyAnnounces},
	}
	for _, c := range cases {
		if got := classifyReply(c.reply, "stop", testToolNames); got.kind != c.want {
			t.Errorf("%s: got %s (%q), want kind %d", c.name, got.describe(), got.evidence, c.want)
		}
	}
}

// Answers end the turn. These are the shapes an answer takes: the write-ups'
// own endings, a coding agent's summary, a question for the person, an offer,
// and a short reply that says it is stopping.
func TestClassifyReplyLeavesAnswersAlone(t *testing.T) {
	answers := []string{
		"Done — the daily work report for **2026-12-07** is written. All deliverables are in `D:\\data\\reports\\2026-12-07\\`, " +
			"nothing was written in `C:\\apps\\report`.\n\n**Checks:** `stage6-check` **PASS**; `stats-record` appended 6 rows.",
		"The daily work report for **2026-12-05** is written. All deliverables are in place, and nothing was written in the install folder.",
		"Renamed `orderHelper` to `sortByDue` and updated its four callers.\n\n- `go test ./...` passes\n- `go vet` is clean",
		"The bug was an off-by-one in `splitSentences`: it dropped the last sentence when the line ended in a period. Fixed, and the test covers it.",
		"Should I also update the Windows installer, or leave that for the release?",
		"I found two ways to do this. Let me know which you prefer.",
		"Next, you could run the benchmark to compare the two profiles.",
		"All set 🎉",
		"Done — all 30 lines are in summary.md, and 9 shipments were blue. ✅",
		"giving up",
		"stopping",
		"I'll leave the config as it is until you decide.",
		"Running `go test ./...` shows all 14 tests pass.",
		"Nothing in the log matches this file.",
		"Here is the function you asked about:\n\n```go\n// <function_calls> is how the model writes a call\nfunc f() {}\n```",
		"The parser now accepts `<invoke name=...>` blocks quoted in inline code.",
		"",
		// Short replies, read sentence by sentence: what was done, then what
		// is left to the person; a step followed by saying it will stop; and
		// a step in a code block.
		"Typing in Other now keeps checked picks. You can try it after the next update.",
		"I'm checking with you first. I'll wait for your answer before changing the installer.",
		"Fixed the off-by-one. Run it with:\n\n```\n# now running the tests\ngo test ./...\n```\n\nAll 14 pass.",
		// A sentence before the last that begins with a verb in -ing is a
		// lead-in or a summary, not a step; the first two are answers of
		// November 2026 that reading it as one would have flagged.
		"Typing in Other now keeps checked picks. Single-pick questions are unchanged.",
		"Assuming no further work needed — leaving the fix as is. No follow-up: fix verified and no next step selected.",
		"Assuming we stop here with the fix in place for your review; nothing further started. " +
			"No follow-up: you declined to pick a next step, so I'm leaving the tree as-is.",
		// JSON for a program, quoting other text in a sentence before the last.
		`{"item": "U1", "quote": "Now I'll save it. It runs later.", "problem": "says what it will do"}`,
	}
	for _, a := range answers {
		if got := classifyReply(a, "stop", testToolNames); got.kind != replyAnswer {
			t.Errorf("%q: got %s (%q), want answer", shortenRunes(a, 60), got.describe(), got.evidence)
		}
	}
}

func TestClassifyReplyCutOff(t *testing.T) {
	for _, reason := range []string{"length", "incomplete"} {
		if got := classifyReply("The report covers", reason, nil); got.kind != replyCutOff {
			t.Errorf("finish reason %s: got %s", reason, got.describe())
		}
	}
}

// The nudge count is for replies in a row: a model that makes a real call in
// between starts again from zero, so a long job that stalls now and then is
// not ended by stalls far apart.
func TestUnfinishedNudgesCountRepliesInARow(t *testing.T) {
	echo := &scriptedTool{name: "echo"}
	client := newFakeClient(
		answer("Checking the notes next."),
		answer("Checking the notes next."),
		calls(toolCall("c1", "echo", map[string]string{"arg": "a"})),
		answer("Reading the results next."),
		answer("Reading the results next."),
		answer("Reading the results next."),
		answer("All done: the notes say 1234."),
	)
	runner, _ := newTestRunner(t, testConfig(), client, echo)

	res, err := runner.Run(t.Context(), RunConfig{Messages: []llm.Message{{Role: llm.RoleUser, Content: "go"}}})
	if err != nil {
		t.Fatal(err)
	}
	if res.Ending != EndAnswer {
		t.Fatalf("ending %s (%s), want answer", res.Ending, res.EndingDetail)
	}
	if n := client.callCount(); n != 7 {
		t.Errorf("%d model calls, want 7", n)
	}
	nudges := 0
	for _, m := range res.FinalMessages {
		if m.Role == llm.RoleUser && strings.Contains(m.Content, "made no tool call") {
			nudges++
		}
	}
	if nudges != 5 {
		t.Errorf("%d nudges in the history, want 5", nudges)
	}
}

// With agent.unfinished_nudges at 0 the turn ends on the first such reply,
// and the ending still says it stopped early.
func TestUnfinishedNudgesOff(t *testing.T) {
	cfg := testConfig()
	zero := 0
	cfg.Agent.UnfinishedNudges = &zero
	client := newFakeClient(answer("Now writing the report prose."))
	runner, _ := newTestRunner(t, cfg, client)

	res, err := runner.Run(t.Context(), RunConfig{Messages: []llm.Message{{Role: llm.RoleUser, Content: "go"}}})
	if err != nil {
		t.Fatal(err)
	}
	if res.Ending != EndUnfinished || !strings.Contains(res.EndingDetail, "unfinished_nudges is 0") {
		t.Errorf("ending %s (%s), want unfinished with nudges off", res.Ending, res.EndingDetail)
	}
	if n := client.callCount(); n != 1 {
		t.Errorf("%d model calls, want 1", n)
	}
}

// A failed call ends the turn as failed, with the error as the detail.
func TestEndingOfAFailedCall(t *testing.T) {
	client := newFakeClient(scriptStep{err: errTest("endpoint is down")})
	runner, _ := newTestRunner(t, testConfig(), client)
	res, _ := runner.Run(t.Context(), RunConfig{Messages: []llm.Message{{Role: llm.RoleUser, Content: "go"}}})
	if res.Ending != EndFailed || !strings.Contains(res.EndingDetail, "endpoint is down") {
		t.Errorf("ending %s (%s), want failed with the error", res.Ending, res.EndingDetail)
	}
}

type errTest string

func (e errTest) Error() string { return string(e) }
