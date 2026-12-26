package agent

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/kvit-s/kvit-coder/internal/config"
	"github.com/kvit-s/kvit-coder/internal/llm"
	"github.com/kvit-s/kvit-coder/internal/permissions"
	"github.com/kvit-s/kvit-coder/internal/tools"
)

// shellTool stands in for Shell: it runs nothing, and says which commands
// only read the way the real one does.
type shellTool struct{ scriptedTool }

func (s *shellTool) ReadOnlyCall(args json.RawMessage) bool {
	var p struct {
		Command string `json:"command"`
	}
	return json.Unmarshal(args, &p) == nil && permissions.ReadOnly(p.Command)
}

// askNextRun runs a turn with agent.AskNext as given, with a Write that
// records the file it writes as the real tools do, a Shell, a Read, Question,
// and the client's ask_user.
func askNextRun(t *testing.T, on bool, steps ...scriptStep) (*RunResult, *fakeClient) {
	t.Helper()
	cfg := testConfig()
	cfg.Agent.AskNext = on
	client := newFakeClient(steps...)
	write := &scriptedTool{name: "Write"}
	runner, _ := newTestRunner(t, cfg, client,
		write,
		&shellTool{scriptedTool{name: "Shell"}},
		&scriptedTool{name: "Read"},
		&scriptedTool{name: "Question"},
		&scriptedTool{name: "mcp.kvit-works.ask_user"},
	)
	write.call = func(context.Context, json.RawMessage) (any, error) {
		runner.toolCtx.RecordEditedPath("/tmp/written.txt")
		return map[string]any{"ok": true}, nil
	}
	res, err := runner.Run(t.Context(), RunConfig{Messages: []llm.Message{{Role: llm.RoleUser, Content: "go"}}})
	if err != nil {
		t.Fatal(err)
	}
	return res, client
}

func reminders(msgs []llm.Message) int {
	n := 0
	for _, m := range msgs {
		if m.Role == llm.RoleUser && m.Content == askNextReminder {
			n++
		}
	}
	return n
}

func lastAssistant(msgs []llm.Message) llm.Message {
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == llm.RoleAssistant {
			return msgs[i]
		}
	}
	return llm.Message{}
}

func writeCall(id string) scriptStep {
	return calls(toolCall(id, "Write", map[string]string{"arg": "x"}))
}

func questionCall(id, name string) scriptStep {
	return calls(toolCall(id, name, map[string]string{"arg": "What next?"}))
}

// A turn that edits a file and replies in prose is sent one reminder, and the
// reply stays as it was sent; the turn goes on to the question.
func TestAskNextRemindsATurnThatEditedAFile(t *testing.T) {
	report := "Wrote the file; the tests pass."
	res, client := askNextRun(t, true,
		writeCall("w1"),
		answer(report),
		questionCall("q1", "Question"),
		answer("Stopping here, as you chose."),
	)
	if n := reminders(res.FinalMessages); n != 1 {
		t.Errorf("%d reminders, want 1", n)
	}
	if n := client.callCount(); n != 4 {
		t.Errorf("%d model calls, want 4", n)
	}
	if res.Ending != EndAnswer {
		t.Errorf("ending %s (%s), want answer", res.Ending, res.EndingDetail)
	}
	var sawReport bool
	for i, m := range res.FinalMessages {
		if m.Role == llm.RoleAssistant && m.Content == report {
			sawReport = true
			if i+1 >= len(res.FinalMessages) || res.FinalMessages[i+1].Content != askNextReminder {
				t.Error("the report is not followed by the reminder")
			}
		}
	}
	if !sawReport {
		t.Error("the report is not in the conversation as it was sent")
	}
}

// A turn that only reads, by Read or by a command that only looks, ends on
// its prose reply.
func TestAskNextLeavesATurnThatOnlyRead(t *testing.T) {
	res, client := askNextRun(t, true,
		calls(toolCall("r1", "Read", map[string]string{"arg": "main.go"})),
		calls(toolCall("s1", "Shell", map[string]string{"command": "git status && ls -la | grep go"})),
		calls(toolCall("s2", "Shell", map[string]string{"command": "find . -name '*.go'"})),
		answer("main.go holds the entry point."),
	)
	if n := reminders(res.FinalMessages); n != 0 {
		t.Errorf("%d reminders, want none", n)
	}
	if n := client.callCount(); n != 4 {
		t.Errorf("%d model calls, want 4", n)
	}
}

// A command that does more than look is work, as an edit is.
func TestAskNextRemindsATurnThatRanACommand(t *testing.T) {
	for _, command := range []string{"go test ./...", "find . -name '*.tmp' -delete", "ls > listing.txt", "git commit -m x"} {
		res, _ := askNextRun(t, true,
			calls(toolCall("s1", "Shell", map[string]string{"command": command})),
			answer("Done."),
			answer("No follow-up: it was one command."),
		)
		if n := reminders(res.FinalMessages); n != 1 {
			t.Errorf("%q: %d reminders, want 1", command, n)
		}
	}
}

// A reply with a line beginning "No follow-up" ends the turn with no reminder.
func TestAskNextAcceptsNoFollowUp(t *testing.T) {
	res, client := askNextRun(t, true,
		writeCall("w1"),
		answer("Fixed the typo in the README.\n\n**No follow-up:** the request was this one change."),
	)
	if n := reminders(res.FinalMessages); n != 0 {
		t.Errorf("%d reminders, want none", n)
	}
	if n := client.callCount(); n != 2 {
		t.Errorf("%d model calls, want 2", n)
	}
}

// A model that ignores two reminders ends the turn after the second, on its
// reply, as the turn would have ended without the switch.
func TestAskNextGivesUpAfterTwoReminders(t *testing.T) {
	res, client := askNextRun(t, true,
		writeCall("w1"),
		answer("Done."),
		answer("Done, as I said."),
		answer("Still done."),
		answer("(never sent)"),
	)
	if n := reminders(res.FinalMessages); n != 2 {
		t.Errorf("%d reminders, want 2", n)
	}
	if n := client.callCount(); n != 4 {
		t.Errorf("%d model calls, want 4", n)
	}
	if res.Ending != EndAnswer {
		t.Errorf("ending %s (%s), want answer", res.Ending, res.EndingDetail)
	}
	if got := lastAssistant(res.FinalMessages).Content; got != "Still done." {
		t.Errorf("the turn ended on %q", got)
	}
}

// A question answered mid-turn, followed by more work and a prose reply, gets
// a reminder again, and the count of reminders starts again after a question:
// here the model ignores two, asks, works again, and is reminded a third time.
func TestAskNextRemindsAgainAfterAnsweredQuestion(t *testing.T) {
	res, client := askNextRun(t, true,
		writeCall("w1"),
		answer("First change made."),
		answer("First change made, really."),
		questionCall("q1", "Question"),
		writeCall("w2"),
		answer("Second change made."),
		questionCall("q2", "Question"),
		answer("Stopping."),
	)
	if n := reminders(res.FinalMessages); n != 3 {
		t.Errorf("%d reminders, want 3", n)
	}
	if n := client.callCount(); n != 8 {
		t.Errorf("%d model calls, want 8", n)
	}
}

// A question asked after the work, before the prose reply, is what the turn
// owed: no reminder. The client's ask_user counts as Question does, and so
// does a question inside a Batch.
func TestAskNextCountsEveryQuestionTool(t *testing.T) {
	for _, name := range []string{"Question", "mcp.kvit-works.ask_user"} {
		res, _ := askNextRun(t, true,
			writeCall("w1"),
			questionCall("q1", name),
			answer("Done; you chose to stop."),
		)
		if n := reminders(res.FinalMessages); n != 0 {
			t.Errorf("%s: %d reminders, want none", name, n)
		}
	}
	// A question in the same round as the work follows it.
	res, _ := askNextRun(t, true,
		calls(toolCall("q1", "Question", map[string]string{"arg": "What next?"}),
			toolCall("w1", "Write", map[string]string{"arg": "x"})),
		answer("Done."),
	)
	if n := reminders(res.FinalMessages); n != 0 {
		t.Errorf("question and work in one round: %d reminders, want none", n)
	}
}

// Without the switch nothing changes: a turn that edited a file ends on its
// prose reply.
func TestAskNextOff(t *testing.T) {
	res, client := askNextRun(t, false,
		writeCall("w1"),
		answer("Wrote it."),
	)
	if n := reminders(res.FinalMessages); n != 0 {
		t.Errorf("%d reminders, want none", n)
	}
	if n := client.callCount(); n != 2 {
		t.Errorf("%d model calls, want 2", n)
	}
}

// A reply the unfinished-reply check does not take as an answer is answered
// by that check, and when its nudges are used up the turn ends unfinished
// rather than being asked for a question.
func TestAskNextLeavesUnfinishedRepliesToTheirCheck(t *testing.T) {
	cfg := testConfig()
	cfg.Agent.AskNext = true
	zero := 0
	cfg.Agent.UnfinishedNudges = &zero
	client := newFakeClient(
		calls(toolCall("s1", "Shell", map[string]string{"command": "go build ./..."})),
		answer("Now running the tests."),
	)
	runner, _ := newTestRunner(t, cfg, client, &shellTool{scriptedTool{name: "Shell"}})
	res, err := runner.Run(t.Context(), RunConfig{Messages: []llm.Message{{Role: llm.RoleUser, Content: "go"}}})
	if err != nil {
		t.Fatal(err)
	}
	if res.Ending != EndUnfinished {
		t.Errorf("ending %s, want unfinished", res.Ending)
	}
	if n := reminders(res.FinalMessages); n != 0 {
		t.Errorf("%d reminders, want none", n)
	}
}

func TestSaysNoFollowUp(t *testing.T) {
	yes := []string{
		"No follow-up: the task was one change.",
		"Report.\n\nNo follow-up: nothing else was asked.",
		"Report.\n**No follow-up:** done.",
		"Report.\n- No follow-up: done.",
		"Report.\n  * **no Follow-Up**: done.",
		"Report.\n1. No follow up: done.",
		"Report.\n> No followup: done.",
		"Report.\nNO FOLLOW-UP.",
	}
	for _, s := range yes {
		if !saysNoFollowUp(s) {
			t.Errorf("%q: not taken as saying no follow-up", s)
		}
	}
	no := []string{
		"Report. There is no follow-up needed.",
		"Done.\nThe next step has no follow-up yet.",
		"Done.\nNo followers were harmed.",
		"",
	}
	for _, s := range no {
		if saysNoFollowUp(s) {
			t.Errorf("%q: taken as saying no follow-up", s)
		}
	}
}

// A subagent child answers its parent, so its config never has the switch.
func TestAskNextOffForSubagentChildren(t *testing.T) {
	cfg := &config.Config{}
	cfg.Agent.AskNext = true
	if tools.FloorChildConfig(cfg, 5).Agent.AskNext {
		t.Error("a subagent child's config asks for a closing question")
	}
	if !cfg.Agent.AskNext {
		t.Error("making the child's config changed the parent's")
	}
}

// The reminder is the client's wording, in kvit-coder's own voice.
func TestAskNextReminderWording(t *testing.T) {
	for _, want := range []string{"<system-reminder>", "two to four next steps and one that stops there", "No follow-up: <why>.", "Do not repeat your report."} {
		if !strings.Contains(askNextReminder, want) {
			t.Errorf("the reminder lacks %q", want)
		}
	}
}

// What kvit-coder says for itself is recognised, whatever it is about, and a
// person's message that mentions it is not.
func TestIsReminder(t *testing.T) {
	for _, own := range []string{
		askNextReminder,
		"\n" + askNextReminder + "\n",
		nudgeMessage(replyVerdict{kind: replyAnnounces}),
		nudgeMessage(replyVerdict{kind: replyCutOff}),
	} {
		if !IsReminder(own) {
			t.Errorf("%q is not recognised", own)
		}
	}
	for _, other := range []string{
		"",
		"Why was it ended without asking what to do next?",
		"What does this mean? <system-reminder>\nIt ended.\n</system-reminder>",
		"<system-reminder>\nIt ended.\n</system-reminder>\nWhat does this mean?",
	} {
		if IsReminder(other) {
			t.Errorf("%q is taken for a reminder", other)
		}
	}
}
