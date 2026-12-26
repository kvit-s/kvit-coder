package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/kvit-s/kvit-coder/internal/config"
)

// FinishTool is how a turn run with --until-done ends. In that mode a reply
// with no tool call never ends the turn, whatever it says: kvit-coder tells
// the model to go on, and only this call stops the loop. It exists for jobs
// whose result is files, where a program started kvit-coder and nobody reads
// the answer, so the one thing that matters is that the turn does not end
// before the model says the work is done (docs/cli.md, "Ending only on
// Finish").
//
// The summary is the turn's answer: it is printed where an answer is printed,
// and it reaches the session as the call's arguments.
type FinishTool struct {
	cfg     *config.Config
	toolCtx *ToolContext
}

// NewFinishTool builds the tool. The summary lives on the tool context,
// because the agent loop is what reads it.
func NewFinishTool(cfg *config.Config, toolCtx *ToolContext) *FinishTool {
	return &FinishTool{cfg: cfg, toolCtx: toolCtx}
}

func (t *FinishTool) Name() string { return "Finish" }

func (t *FinishTool) Description() string {
	return "End your turn. Call it once, when the task is done, or when it cannot be done " +
		"and you have found out why. It is the only way this turn ends: a reply without a " +
		"tool call does not end it. Call it alone, after every other call has returned."
}

func (t *FinishTool) JSONSchema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"summary": map[string]any{
				"type": "string",
				"description": "Your final answer: what you did, where the results are, and anything " +
					"left undone and why. Plain text or Markdown.",
			},
		},
		"required": []string{"summary"},
	}
}

func (t *FinishTool) PromptCategory() string     { return "report" }
func (t *FinishTool) PromptOrder() int           { return 20 }
func (t *FinishTool) PromptTemplateName() string { return "" }

// ParallelSafe is true because the call changes nothing outside the
// conversation, so a turn that only read and then finished is not counted as
// one that changed something.
func (t *FinishTool) ParallelSafe() bool { return true }

func (t *FinishTool) Check(ctx context.Context, args json.RawMessage) error { return nil }

// Call records the summary. An empty summary is refused with the reason, as a
// runtime error the model reads and can answer, rather than accepted: the
// summary is what the caller prints as the turn's answer.
func (t *FinishTool) Call(ctx context.Context, args json.RawMessage) (any, error) {
	var in struct {
		Summary string `json:"summary"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return nil, RuntimeErrorf("The arguments are not valid JSON for Finish: %v. "+
			"Call Finish with {\"summary\": \"...\"}.", err)
	}
	summary := strings.TrimSpace(in.Summary)
	if summary == "" {
		return nil, RuntimeErrorf("Finish needs a summary: say what you did and where the results are, " +
			"then call it again.")
	}
	if held := t.toolCtx.Subagents().BeforeEnd(); held != "" {
		return nil, RuntimeErrorf("Not finished yet. %s Then call Finish again.", held)
	}
	t.toolCtx.Finish(summary)
	return map[string]any{
		"finished": true,
		"note":     "The turn ends here.",
	}, nil
}

// ShortPromptSection says when to call it and what happens to replies that do
// not, which the schema cannot.
func (t *FinishTool) ShortPromptSection() string {
	return fmt.Sprintf(`### Finish

This turn ends only when you call Finish. A reply without a tool call does not
end it: kvit-coder answers it by telling you to go on, and after %s such replies in a row
the turn is recorded as stopped before the work was done.

- Until the task is done, make at least one tool call in every reply. Saying
  what you will do next, or writing a command or a call out as text, runs
  nothing.
- When the task is done, call Finish once, on its own, with a summary of what
  you did and where the results are. That summary is your answer; nothing
  after it is read.
- When the task cannot be done, find out why, then call Finish and say so in
  the summary.`, nudgeCount(t.cfg))
}

// PromptSection is the same text under both profiles: there is nothing in it
// a weaker model would need an example for.
func (t *FinishTool) PromptSection() string { return t.ShortPromptSection() }

// nudgeCount is agent.unfinished_nudges plus the reply that used the last one,
// in words: three nudges means the fourth reply in a row without a call ends
// the turn.
func nudgeCount(cfg *config.Config) string {
	limit := config.DefaultUnfinishedNudges
	if cfg != nil {
		limit = cfg.Agent.UnfinishedNudgeLimit()
	}
	return fmt.Sprint(limit + 1)
}
