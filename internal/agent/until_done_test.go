package agent

import (
	"strings"
	"testing"

	"github.com/kvit-s/kvit-coder/internal/llm"
	"github.com/kvit-s/kvit-coder/internal/tools"
)

// The two replies that ended write-ups on the evening of 10 December 2026
// with kvit-coder 0.7.4, each taken for an answer at the time. The first is
// cut to its end and its paths changed; its shape is the model's planning
// with the shell command it meant to run written out as plain lines, ending
// on "Emit.". The second is as the model sent it.
const (
	planningWithCommandsReply = `Response: "Evening and late-night stretches need one frame to settle, then I'll write the deliverables." + call. Good – mentions next step, short. Emit. Actually, let me trim the command a bit to control output. Yes. Emit. Final command (assembled):

export PATH="/usr/bin:/bin:$PATH"
S="C:/Users/me/AppData/Local/report/jobs/job-1.scratch"
mkdir -p "$S" && echo scratch-ok
echo "---registry---"
grep -i -A3 "alpha:\|beta:" "/d/report-data/projects.yaml" | head -30
ls "/d/report-data/projects/" | head -60
head -c 2200 "/d/report-data/projects/hub/live.md"
sed -n '1962,2055p' "/d/report-data/reports/2026-12-08/derived/ocr.txt" | head -c 3000
./build/hub.exe day frames --day 2026-12-08 --ts 20:30 --name b7-evening 2>&1 | tail -3

Good. Emit with timeout 120. Wait: ` + "`ls ... | head -60`" + ` – head works now (PATH fixed). ✓. Emit. Done. I also realize I should double-check ` + "`projects.yaml`" + ` id format (grep pattern). Fine. Emit. This reasoning is getting long – emit now. (For the record: visible text short, then the call.) Proceed. Good. Emit.`

	foreignTailReply = "I’ve mapped the day’s shape — from day-job checks to evening builds — now reading the detailed evidence for each block. یه لحظه."
)

func TestClassifyReplyCatchesTheRepliesOfTenDecemberEvening(t *testing.T) {
	cases := []struct {
		name  string
		reply string
		want  replyKind
	}{
		{"planning with commands as plain lines", planningWithCommandsReply, replyToolCallAsText},
		{"words in another script after the last sentence", foreignTailReply, replyAnnounces},
		// Each reading on its own, so neither depends on the other.
		{"ends on Emit", "Both frames are in. Good. Emit.", replyAnnounces},
		{"emit now after a dash", "This reasoning is getting long – emit now.", replyAnnounces},
		{"emit with timeout", "The command is assembled. Emit with timeout 120.", replyAnnounces},
		{"next step then foreign words without a stop", "Now reading the detailed evidence for each block یه لحظه", replyAnnounces},
		// One line with nothing closing it still counts when it says "now"
		// or "next".
		{"progress note without a full stop", "Writing the sheet and receipt now", replyAnnounces},
		{"stop ending in stray digits", "Item 07 is amber — appending its line.43876", replyAnnounces},
		// Three stops of muse-spark-1.3 in the thirty-file runs of the same
		// evening, which the readings above missed.
		{"tells itself to include the call", "Line 1 written; reading the second file next. narrow? Actually need to state? " +
			"The system says say what doing when not obvious. But must make tool call every reply. So include tool call.\n\n" +
			"Proceed Read note-02.  \n", replyAnnounces},
		{"names the tool to include, foreign letters glued on", "Reading note-04.?!? Actually need to ensure tool call every reply. " +
			"So include Read. денежная? Just do it.они", replyAnnounces},
		{"long self-talk about sending the tool", "Line 11 green, appending. yönetimi? No, keep clean. Appending. " +
			"Line 11 done reading, now appending. This message plus tool together. Tool follows in same turn, so turn has tool. " +
			"Good. No forbidden text here. Proceed to tool. Actually need to end this user message now and send tool immediately " +
			"after, as second message in same turn. Doing that. End user here. Next is tool. Must be immediate, no pause. Go. " +
			"Done. Now tool. End. Stop writing user, send tool. Now.\nHmm, this user message is getting long, but still clean. " +
			"Good. Now send tool. Immediately. No pause. Tool: Edit line 11. Go. Sending now as second message in same turn. " +
			"Enough. Sending tool now. Stop user here.\nEnding user NOW. No more text. Submit. Then tool.\n" +
			"... Okay, submitting user now. After that, tool. If reminder comes, still send tool. Proceed.\nEnd.\n", replyAnnounces},
	}
	for _, c := range cases {
		got := classifyReply(c.reply, "stop", testToolNames)
		if got.kind != c.want {
			t.Errorf("%s: got %s (%q), want kind %d", c.name, got.describe(), got.evidence, c.want)
		}
	}
	if ev := commandsAsText(planningWithCommandsReply); !strings.Contains(ev, "9 shell commands") {
		t.Errorf("commands as text: %q, want 9 commands", ev)
	}
}

// What the new readings must leave alone: commands shown to the person, in a
// code block or as plain lines without the model's planning around them; a
// reply in another script throughout; a word from another language inside the
// last sentence; and "emit" used as a verb with an object.
func TestClassifyReplyLeavesTheseAnswersAlone(t *testing.T) {
	answers := []string{
		"Both pass:\n\ngo test ./...\ngo vet ./...",
		"I ran:\n\ngo test ./...\ngo vet ./...\n\nBoth pass, so I'll leave it there.",
		"Run these to check it:\n\n```\nexport PATH=\"/usr/bin:$PATH\"\nhead -c 200 notes.txt\n```",
		"Готово: отчёт за 8 декабря записан в reports/2026-12-08/report.md.",
		"The Russian for hello is Привет.",
		"The compiler now emits a warning for unused imports.",
		"The report for 2026-12-08 is written; the summary line is “一切顺利”.",
		// Answers about tool calls, as a person working on kvit-coder gets.
		"Make a tool call in every reply until the task is done; the system prompt says so.",
		"The nudge tells the model to make a tool call, so the turn goes on.",
		"After the nudge the model sends the tool call it meant to make, and the run finishes.",
		"So include the Read tool in the allowlist, and the subagent can open the file.",
		"The Finish tool is registered only under --until-done.",
		// Titles and commit subjects a program asked for: one line, nothing
		// closing it.
		"Prompting Consistency Investigation",
		"Pushing code to GitHub",
		"Fixing large vertical gaps in reports",
		"Continuing the Migration to Go Modules",
		"Releasing v0.7.6 for Windows",
	}
	for _, a := range answers {
		if got := classifyReply(a, "stop", testToolNames); got.kind != replyAnswer {
			t.Errorf("%q: got %s (%q), want answer", shortenRunes(a, 60), got.describe(), got.evidence)
		}
	}
}

func TestTrimForeignTail(t *testing.T) {
	for in, want := range map[string]string{
		foreignTailReply:      "I’ve mapped the day’s shape — from day-job checks to evening builds — now reading the detailed evidence for each block.",
		"All done.":           "All done.",
		"یه لحظه.":            "یه لحظه.",
		"Writing it now. 123": "Writing it now. 123",
		"So include Read. денежная? Just do it.они": "So include Read. денежная? Just do it.",
	} {
		if got := trimForeignTail(in); got != want {
			t.Errorf("trimForeignTail(%q) = %q, want %q", in, got, want)
		}
	}
}

// newUntilDoneRunner is a runner in --until-done mode with Finish registered
// on its own tool context, as tools.SetupTools registers it.
func newUntilDoneRunner(t *testing.T, client LLMClient, extra ...tools.Tool) *Runner {
	t.Helper()
	cfg := testConfig()
	cfg.Agent.UntilDone = true
	runner, _ := newTestRunner(t, cfg, client, extra...)
	runner.registry.Enable(tools.NewFinishTool(cfg, runner.toolCtx))
	return runner
}

func countNudges(msgs []llm.Message) int {
	n := 0
	for _, m := range msgs {
		if m.Role == llm.RoleUser && strings.Contains(m.Content, "ends only when you call Finish") {
			n++
		}
	}
	return n
}

// Under --until-done the turn goes on past both of the evening's replies, past
// a reply that reads as a finished answer, and ends on Finish with its
// summary.
func TestUntilDoneGoesOnUntilFinish(t *testing.T) {
	echo := &scriptedTool{name: "echo"}
	client := newFakeClient(
		answer(foreignTailReply),
		answer(planningWithCommandsReply),
		calls(toolCall("c1", "echo", map[string]string{"arg": "a"})),
		answer("All done: the notes say 1234."),
		calls(toolCall("c2", "Finish", map[string]string{"summary": "The notes say 1234."})),
	)
	runner := newUntilDoneRunner(t, client, echo)

	res, err := runner.Run(t.Context(), RunConfig{Messages: []llm.Message{{Role: llm.RoleUser, Content: "go"}}})
	if err != nil {
		t.Fatal(err)
	}
	if res.Ending != EndReport || res.EndingDetail != "Finish" {
		t.Fatalf("ending %s (%s), want report (Finish)", res.Ending, res.EndingDetail)
	}
	if n := client.callCount(); n != 5 {
		t.Errorf("%d model calls, want 5", n)
	}
	if n := countNudges(res.FinalMessages); n != 3 {
		t.Errorf("%d nudges in the history, want 3", n)
	}
	// The call written out as plain lines is told to be made.
	found := false
	for _, m := range res.FinalMessages {
		if m.Role == llm.RoleUser && strings.Contains(m.Content, "wrote a tool call out as text (9 shell commands") {
			found = true
		}
	}
	if !found {
		t.Error("no nudge says the commands were written as text")
	}
}

// A model that never calls Finish ends unfinished once the nudges are used up,
// even when every reply reads as a finished answer.
func TestUntilDoneEndsUnfinishedWithoutFinish(t *testing.T) {
	client := newFakeClient(
		answer("Done — the report is written."),
		answer("Done — the report is written."),
		answer("Done — the report is written."),
		answer("Done — the report is written."),
	)
	runner := newUntilDoneRunner(t, client)

	res, err := runner.Run(t.Context(), RunConfig{Messages: []llm.Message{{Role: llm.RoleUser, Content: "go"}}})
	if err != nil {
		t.Fatal(err)
	}
	if res.Ending != EndUnfinished || res.EndingDetail != "no Finish call after 3 nudges: reads as an answer" {
		t.Errorf("ending %s (%s), want unfinished after 3 nudges", res.Ending, res.EndingDetail)
	}
	if !res.Ending.Unfinished() {
		t.Error("the ending does not count as unfinished")
	}
	if n := client.callCount(); n != 4 {
		t.Errorf("%d model calls, want 4", n)
	}
}

// A Finish with no summary is refused, and the turn goes on to the next call.
func TestUntilDoneRefusesAnEmptySummary(t *testing.T) {
	client := newFakeClient(
		calls(toolCall("c1", "Finish", map[string]string{"summary": "  "})),
		calls(toolCall("c2", "Finish", map[string]string{"summary": "Written to report.md."})),
	)
	runner := newUntilDoneRunner(t, client)

	res, err := runner.Run(t.Context(), RunConfig{Messages: []llm.Message{{Role: llm.RoleUser, Content: "go"}}})
	if err != nil {
		t.Fatal(err)
	}
	if res.Ending != EndReport {
		t.Fatalf("ending %s (%s), want report", res.Ending, res.EndingDetail)
	}
	if n := client.callCount(); n != 2 {
		t.Errorf("%d model calls, want 2", n)
	}
	if summary, _ := runner.toolCtx.Finished(); summary != "Written to report.md." {
		t.Errorf("summary %q", summary)
	}
}
