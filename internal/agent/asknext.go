package agent

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/kvit-s/kvit-coder/internal/llm"
	"github.com/kvit-s/kvit-coder/internal/mcp"
	"github.com/kvit-s/kvit-coder/internal/tools"
	"go.uber.org/zap"
)

// A client that shows a question as buttons (Kvit Works, over ACP) tells the
// agent to end a turn that did work by asking the person what to do next, with
// two to four next steps and one that stops, so the person answers with a
// button instead of typing "what's next". The same instructions tell the agent
// to send its report as a message of its own, with no tool call, and to expect
// to be sent back for the question. A reply with no tool call ends a kvit-coder
// turn, so without the check in this file an agent that follows those
// instructions ends its turn on the report and never asks.
//
// With agent.AskNext on (the client sends _meta.kvit.askNext), a reply that
// the unfinished-reply check takes as an answer is followed by a reminder to
// ask when all three hold: since the turn began, or since the last question
// in it, the agent wrote a file or ran a shell command that does more than
// look (tools.ToolContext.WorkDone); no question was asked after that work;
// and the reply has no line beginning "No follow-up". The reply stays in the
// conversation as it was sent, since the client shows it as the report.

// askNextReminderLimit is how many reminders a turn may be sent in a row with
// no question asked between them. After that the turn ends on the reply, as
// it would with the switch off.
const askNextReminderLimit = 2

// askNextReminder is what the model is told when it ends a turn that did work
// without asking what to do next. The wording is the client's (Kvit Works,
// docs/proposals/kvit-coder-ask-next-brief.md there).
const askNextReminder = "<system-reminder>\n" +
	"Your turn changed files or ran commands and ended without asking what to do next. " +
	"Ask now, with your tool for asking questions: two to four next steps and one that stops there. " +
	"Do not repeat your report. " +
	"If nothing could follow, end with a last line `No follow-up: <why>.` instead.\n" +
	"</system-reminder>"

// askNextMark is the part of askNextReminder that names it, which
// IsAskNextReminder looks for so a session written with older wording is
// still recognised.
const askNextMark = "ended without asking what to do next"

// IsAskNextReminder reports whether a user message in a session's history is
// the reminder to ask what to do next. It is kvit-coder's, not the person's,
// so a client replaying the session leaves it out.
func IsAskNextReminder(content string) bool {
	content = strings.TrimSpace(content)
	return strings.HasPrefix(content, "<system-reminder>") && strings.Contains(content, askNextMark)
}

// clientQuestionTool is the client's own question tool: ask_user on the MCP
// server Kvit Works names kvit-works in mcpServers.
var clientQuestionTool = mcp.NamespacedName("kvit-works", "ask_user")

// isQuestionTool reports whether a tool, by its registered name, asks the
// person a question.
func isQuestionTool(name string) bool {
	return name == "Question" || name == clientQuestionTool
}

// asksQuestion reports whether a call asks the person a question: Question,
// the client's ask_user, or a Batch holding either.
func (r *Runner) asksQuestion(tc llm.ToolCall) bool {
	if r.registry == nil {
		return false
	}
	name := r.registry.InternalName(tc.Function.Name)
	if isQuestionTool(name) {
		return true
	}
	if name != "Batch" {
		return false
	}
	var batch struct {
		Calls []struct {
			Tool string `json:"tool"`
		} `json:"calls"`
	}
	if json.Unmarshal([]byte(tc.Function.Arguments), &batch) != nil {
		return false
	}
	for _, c := range batch.Calls {
		if isQuestionTool(r.registry.InternalName(c.Tool)) {
			return true
		}
	}
	return false
}

// noFollowUpLine matches a line that begins "No follow-up", in any case,
// possibly after a quote mark, a list marker or bold markup: the line with
// which a reply says nothing could follow the turn.
var noFollowUpLine = regexp.MustCompile(`(?im)^[ \t]*(?:>[ \t]*)*(?:(?:[-*+•]|\d+[.)])[ \t]+)?(?:\*\*|__|\*|_)?[ \t]*no[ \t]*[-‐‑–—]?[ \t]*follow[ \t]*[-‐‑–—]?[ \t]*up\b`)

// saysNoFollowUp reports whether a reply has a line beginning "No follow-up".
func saysNoFollowUp(content string) bool {
	return noFollowUpLine.MatchString(content)
}

// noteQuestionAsked records that a question was put to the person: the work
// done so far is followed by one, and the reminders count again from zero,
// since a turn can hold several reports, one after each answer.
func (r *Runner) noteQuestionAsked(state *runState) {
	state.askNextAskedAt = r.toolCtx.WorkDone()
	state.askNextReminders = 0
}

// remindToAskNext decides whether a reply that ends the turn owes a question
// about what to do next, and if it does, while reminders remain, adds the
// reminder to the conversation and reports true, so the loop sends it again
// within the same turn.
func (r *Runner) remindToAskNext(msg *llm.Message, state *runState) bool {
	// A reply the unfinished-reply check did not take as an answer ends the
	// turn as unfinished once its nudges are used up; asking for a question
	// then would hide that.
	if !r.cfg.Agent.AskNext || state.unfinished != nil {
		return false
	}
	if r.toolCtx.WorkDone() <= state.askNextAskedAt {
		return false
	}
	if saysNoFollowUp(msg.Content) {
		return false
	}
	if state.askNextReminders >= askNextReminderLimit {
		r.logger.Info("turn ended without asking what to do next",
			zap.Int("reminders", state.askNextReminders))
		r.writer.Warn(fmt.Sprintf("no question about what to do next after %d reminders; ending the turn", askNextReminderLimit))
		return false
	}
	state.askNextReminders++
	r.logger.Info("reply ended a turn that did work without asking what to do next",
		zap.Int("reminder", state.askNextReminders),
		zap.Int("work", r.toolCtx.WorkDone()-state.askNextAskedAt))
	r.writer.Warn(fmt.Sprintf("turn changed files or ran commands and asked nothing; telling the model to ask what to do next (%d/%d)",
		state.askNextReminders, askNextReminderLimit))
	state.messages = append(state.messages, llm.Message{
		Role:    llm.RoleUser,
		Content: askNextReminder,
	})
	return true
}

// noteWork records a call that ran a shell command that does more than look.
// File writes are recorded by the tools themselves (ToolContext.RecordEditedPath).
func (r *Runner) noteWork(tool tools.Tool, args string) {
	if tools.ChangingCommand(tool, json.RawMessage(args)) {
		r.toolCtx.NoteWork()
	}
}
