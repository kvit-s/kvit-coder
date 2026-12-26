// Package repl provides the exec mode runner for the agent.
package repl

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/kvit-s/kvit-coder/internal/agent"
	"github.com/kvit-s/kvit-coder/internal/config"
	"github.com/kvit-s/kvit-coder/internal/llm"
	"github.com/kvit-s/kvit-coder/internal/procs"
	"github.com/kvit-s/kvit-coder/internal/session"
	"github.com/kvit-s/kvit-coder/internal/ui"
)

// RunExec runs one turn: load the session's conversation, put the prompt to
// the model, and append what the turn produces to the session's history.
//
// History is appended to rather than rewritten, and written as the turn goes
// rather than at the end of it: the prompt up front, then the model's turn and
// each tool result as each happens. So a crash costs one message rather than a
// turn, and "tail -f" on history.jsonl follows a turn while it runs. When the
// loop backtracks over messages that are already written, the discard is
// recorded as its own line, which keeps the file append-only and leaves the
// abandoned attempt visible.
// RunExec returns how the turn ended and why, which the caller prints as the
// run's last line and turns into the process's exit status (docs/cli.md, "How
// a turn ended"). A turn whose model call failed, or whose model stopped
// before the work was done, used to exit 0 like one that finished, which left
// a wrapper or a CI job unable to tell them apart.
func RunExec(ctx context.Context, runner *agent.Runner, writer *ui.Writer, cfg *config.Config, systemPrompt string, promptText string, quietMode bool, sess *session.Session, projectInstructions *ProjectInstructions, imagePaths []string) (agent.Ending, string) {
	result, err := RunTurn(ctx, runner, writer, cfg, systemPrompt, promptText, quietMode, sess, projectInstructions, namedPromptImages(promptText, imagePaths), nil)
	if err != nil {
		detail := ui.SingleLine(err.Error(), 200)
		if result != nil && result.EndingDetail != "" {
			detail = result.EndingDetail
		}
		return agent.EndFailed, detail
	}
	return result.Ending, result.EndingDetail
}

// RunTurn is RunExec for a caller that reports the turn somewhere else as
// well: observe, when set, is handed each batch of messages right after the
// session has recorded it, which is while the turn runs. It returns the loop's
// result, or the error that stopped the loop.
func RunTurn(ctx context.Context, runner *agent.Runner, writer *ui.Writer, cfg *config.Config, systemPrompt string, promptText string, quietMode bool, sess *session.Session, projectInstructions *ProjectInstructions, images []PromptImage, observe func([]llm.Message)) (*agent.RunResult, error) {
	// What the turn costs is counted where it is shown, from its first request
	// on. A caller that reports it itself has a meter of its own in ctx.
	if llm.CostMeterFrom(ctx) == nil && (!quietMode || writer.IsJSONMode()) {
		ctx = llm.ContextWithCostMeter(ctx, llm.NewCostMeter())
	}

	messages := []llm.Message{
		{Role: llm.RoleSystem, Content: systemPrompt},
	}

	sessionName := ""
	isNewSession := true
	// Where the loaded messages stand for compaction; nil when the turn has no
	// session or the history cannot be compacted (see below).
	var start *agent.CompactionStart
	var timeline *session.Timeline
	if sess != nil {
		sessionName = sess.Name()
		// A turn that stopped between recording its tool calls and their
		// results is answered for first, so the history this turn loads,
		// compacts and sends is one the endpoint accepts.
		answerStoppedCalls(sess, writer)
		// The context rather than the whole history: a compaction recorded in
		// it replaces older parts with shorter ones (docs/compaction.md).
		loaded, tl, err := sess.LoadContext()
		loadFailed := err != nil
		if loadFailed {
			writer.Error(fmt.Sprintf("cannot load session: %v", err))
			loaded, tl = &session.Context{}, &session.Timeline{}
		}
		timeline = tl
		// The system prompt is regenerated each turn (tools and config may have
		// changed), so any system message in the record is dropped. Only a
		// session from before session directories has one, and dropping it
		// shifts the positions compaction counts by, so such a session is not
		// compacted, and neither is one whose history could not be read.
		compactable := !loadFailed
		for _, msg := range loaded.Messages {
			if msg.Role != llm.RoleSystem {
				messages = append(messages, msg)
			} else {
				compactable = false
			}
		}
		if compactable {
			start = &agent.CompactionStart{TailIndex: 1 + loaded.TailIndex, TailStart: loaded.TailStart}
		}
		if stopped := tl.SubagentsStopped(); stopped != "" {
			runner.TellOfStoppedSubagents(stopped)
		}
		previous := tl.Messages
		// A mid-session model switch must not replay one model's opaque
		// Responses state to another: encrypted thinking blocks and item ids
		// belong to the model that produced them, and at best waste tokens,
		// at worst fail the request. The readable text stays.
		// (File-loaded history currently carries neither — both fields are
		// json:"-" — so this is a guard rather than a live path.)
		if lastModel, lerr := sess.LastSettingsModel(); lerr == nil && lastModel != "" &&
			config.WireID(lastModel) != cfg.LLM.Model {
			stripReplayState(messages)
		}
		isNewSession = len(previous) == 0
		// The UI already announced the session and echoed the prompt, so a
		// child it spawned stays quiet about both rather than printing them
		// a second time.
		if !quietMode && !session.FromUI() {
			if isNewSession {
				fmt.Fprintf(os.Stderr, "Starting new session: %s\n\n", sessionName)
			} else if title := strings.TrimSpace(sess.Meta().Title); title != "" {
				fmt.Fprintf(os.Stderr, "Continuing session: %s — %s (%d messages)\n\n", sessionName, title, len(previous))
			} else {
				fmt.Fprintf(os.Stderr, "Continuing session: %s (%d messages)\n\n", sessionName, len(previous))
			}

		}
	}

	// A turn whose context has reached the tier 1 point is compacted before
	// anything of it is written, so the record lands between the turns.
	wake := isWakeTurn(promptText)
	if start != nil {
		messages = compactAtTurnStart(ctx, runner, writer, cfg, messages, timeline, start, promptText, wake, projectInstructions, quietMode)
	}

	// Display the prompt (unless in quiet mode, or spawned by the UI which
	// already echoed what was typed). A wake turn carries no prompt: the
	// inbox is what it is for.
	if !wake && !quietMode && !session.FromUI() {
		colorStart := "\033[97;100m"
		colorEnd := "\033[0m"
		inputLines := strings.Split(promptText, "\n")
		for _, line := range inputLines {
			fmt.Fprintf(os.Stderr, "%s%s%s\n", colorStart, line, colorEnd)
		}
		fmt.Fprintln(os.Stderr)
	}

	// Add user message — unless this is a wake turn, where the pending
	// inbox is the prompt and an empty message would only pollute history.
	// Staged images still ride along: a wake fired with an empty composer
	// but pre-staged :image attachments must not drop them.
	var userMsg llm.Message
	haveUserMsg := false
	if !wake || len(images) > 0 {
		userMsg = llm.Message{
			Role:    llm.RoleUser,
			Content: promptWithProjectInstructions(promptText, projectInstructions),
		}
		userMsg.Images = preparePromptImages(images, cfg, sess, writer, quietMode)
		messages = append(messages, userMsg)
		haveUserMsg = true
	}

	if sess != nil {
		meta := sess.Meta()
		meta.Workspace = cfg.Workspace.Root
		// The resolved selection, effort included, so reopening the session
		// lands on the model that produced it and the transcript says what
		// did.
		meta.Model = cfg.ModelDisplay()
		if meta.FirstPrompt == "" && haveUserMsg {
			meta.FirstPrompt = promptText
		}
		// The title is set once, on the first titled turn: a 3-6 word
		// summary from the summarizer model, or the prompt's first words
		// when none is configured or its call fails. It lands in the same
		// SaveMeta below, so a crashed first turn still leaves a titled
		// session behind.
		if title := EnsureSessionTitle(ctx, cfg, sess, promptText, haveUserMsg, writer); title != "" {
			writer.Debug(fmt.Sprintf("Session title: %s", title))
		}

		if err := sess.SaveMeta(); err != nil {
			writer.Debug(fmt.Sprintf("Failed to write session metadata: %v", err))
		}

		// The settings line is where the turn begins in the history, so
		// losing it would merge this turn into the last one: said as loudly
		// as a lost prompt.
		if err := sess.Settings(cfg.ModelDisplay(), cfg.LLM.MergeThinking, runner.ToolNames()); err != nil {
			writer.Error(fmt.Sprintf("cannot record the turn's settings: %v", err))
		}

		if haveUserMsg {
			if err := sess.AppendMessages(stripProjectInstructions([]llm.Message{userMsg}, projectInstructions)); err != nil {
				writer.Error(fmt.Sprintf("cannot record prompt: %v", err))
			}
		}
	}

	// Record each message as the loop produces it, and record a discarded
	// attempt as a discard rather than by rewriting what was already written.
	if sess != nil {
		runner.SetPersist(
			func(batch []llm.Message) error {
				if err := sess.AppendMessages(stripProjectInstructions(batch, projectInstructions)); err != nil {
					return err
				}
				if observe != nil {
					observe(batch)
				}
				return nil
			},
			sess.Rollback,
		)
		runner.SetNotice(sess.Notice)
		defer runner.SetPersist(nil, nil)
		defer runner.SetNotice(nil)
	}

	// Run agent loop
	result, err := runner.Run(ctx, agent.RunConfig{
		Messages:   messages,
		QuietMode:  quietMode,
		Compaction: start,
	})

	// Subagents in the background die with the turn too: nothing could collect
	// one afterwards, and it would go on spending until its time limit.
	if stopped := runner.StopSubagents(ctx, result.Stats); len(stopped) > 0 {
		text := session.NoticeSubagentsStopped + ": " + strings.Join(stopped, "; ")
		writer.Warn(text)
		if sess != nil {
			_ = sess.Notice(text)
		}
	}

	result.TurnCost = llm.CostMeterFrom(ctx).Final()

	// Ephemeral background processes die with the turn, so an abandoned
	// session leaves nothing behind; persistent ones survive for the next
	// turn and are reported below. Cleanup runs even when the loop errored,
	// otherwise the error path would be the leak.
	var turnKilled []string
	var turnPersistent []procs.Info
	if sess != nil {
		turnKilled, turnPersistent = endTurnProcs(sess)
	}

	if err != nil {
		writer.Error(fmt.Sprintf("agent error: %v", err))
		reportPersistent(writer, sess, turnPersistent, quietMode)
		return result, err
	}

	// The plan's limits are asked for after the turn, so they include what it
	// used, and only where something shows them. A cancelled turn used some
	// too, so the request does not end with ctx; it has its own timeout.
	if !quietMode && !writer.IsJSONMode() {
		plan, planErr := runner.PlanUsage(context.WithoutCancel(ctx))
		if planErr != nil {
			writer.Debug(fmt.Sprintf("cannot read the plan's usage: %v", planErr))
		}
		result.PlanUsage = plan
	}

	// The loop has already written its messages; what is left is why it stopped.
	if sess != nil {
		// The session's cost so far, summed over its turns, so a caller that
		// starts one process per turn can still report the whole.
		if cost := result.Stats.TotalCost; cost > 0 {
			sess.Meta().Cost += cost
			if err := sess.SaveMeta(); err != nil {
				writer.Debug(fmt.Sprintf("Failed to write session metadata: %v", err))
			}
		}
		if result.BudgetExhausted {
			_ = sess.Notice(session.NoticeBudgetExhausted)
		}
		if result.Cancelled {
			_ = sess.Notice(session.NoticeCancelled)
		}
		if result.TimedOut {
			_ = sess.Notice(session.NoticeTimedOut)
		}
		// A turn the model stopped before the work was done is recorded as
		// one, so compaction and a reader of the history do not take its
		// last reply for an answer.
		if result.Ending == agent.EndUnfinished || result.Ending == agent.EndToolCallAsText {
			_ = sess.Notice(session.NoticeUnfinished + ": " + result.EndingDetail)
		}
	}

	// In JSON mode the stats ride along in the JSON document on stdout.
	// Otherwise the turn ends with the report itself: the divider printed
	// before it already carries the timing, so no stats block follows.
	if writer.IsJSONMode() {
		writer.WriteJSONOutput(&ui.JSONStats{
			Session:          sessionName,
			PromptTokens:     result.Stats.TotalPromptTokens,
			CompletionTokens: result.Stats.TotalCompletionTokens,
			TotalTokens:      result.Stats.TotalPromptTokens + result.Stats.TotalCompletionTokens,
			CacheReadTokens:  result.Stats.TotalCacheReadTokens,
			TotalCost:        result.Stats.TotalCost,
			CacheDiscount:    result.Stats.CacheDiscount,
			TurnCost:         ui.JSONTurnCostOf(result.TurnCost),
			ContextUsed:      result.Stats.MaxContextUsed,
			ContextWindow:    cfg.LLM.Context,
			DurationMs:       result.Stats.TotalAgentTime.Milliseconds(),
			Steps:            result.Stats.Steps,
			Ended:            string(result.Ending),
			EndedDetail:      result.EndingDetail,
		})
	}
	// Print session info (skip in JSON mode - it's included in the JSON output)
	if !writer.IsJSONMode() && sessionName != "" {
		if quietMode {
			// In quiet mode, print minimal session info to stderr
			if isNewSession {
				fmt.Fprintf(os.Stderr, "[new] %s\n", sessionName)
			} else {
				fmt.Fprintf(os.Stderr, "[continued] %s\n", sessionName)
			}
		} else {
			fmt.Fprintln(os.Stderr)
			fmt.Fprintln(os.Stderr, strings.Repeat("─", 50))
			sessionLabel := sessionName
			if sess != nil {
				if title := strings.TrimSpace(sess.Meta().Title); title != "" {
					sessionLabel += " — " + title
				}
			}
			fmt.Fprintf(os.Stderr, "Session: %s%s\n", sessionLabel, backgroundSuffix(sess))
			// The window is the selected model's, so the share is the same
			// number the per-step status lines were counting toward.
			if used := result.Stats.MaxContextUsed; used > 0 {
				fmt.Fprintf(os.Stderr, "Context: %s\n", ui.FormatContextUsed(used, cfg.LLM.Context))
			}
			if cost := ui.FormatTurnCost(result.TurnCost); cost != "" {
				fmt.Fprintf(os.Stderr, "Cost: %s\n", cost)
			}
			if plan := ui.FormatPlanUsage(result.PlanUsage, time.Now()); plan != "" {
				fmt.Fprintf(os.Stderr, "Plan: %s\n", plan)
			}
		}
	}
	reportPersistent(writer, sess, turnPersistent, quietMode)
	if len(turnKilled) > 0 {
		writer.Debug(fmt.Sprintf("Stopped %d ephemeral background process(es) at turn end: %s", len(turnKilled), strings.Join(turnKilled, ", ")))
	}
	// A turn the loop could not finish has already said why on screen. It is
	// in the result rather than reprinted, so the caller can exit non-zero.
	return result, nil
}

// answerStoppedCalls records a result for each tool call the session's last
// turn made and never answered, because its process stopped before the tool
// ran or finished (Session.AnswerStoppedCalls), and says so. Without them the
// endpoint refuses the history: "No tool output found for function call".
func answerStoppedCalls(sess *session.Session, writer *ui.Writer) {
	results, err := sess.AnswerStoppedCalls()
	if err != nil {
		writer.Error(fmt.Sprintf("cannot record the last turn's unanswered tool calls as not run: %v", err))
		return
	}
	switch n := len(results); {
	case n == 1:
		writer.Warn(fmt.Sprintf("the last turn stopped before its %s call had a result; recorded it as not run", results[0].Name))
	case n > 1:
		writer.Warn(fmt.Sprintf("the last turn stopped before %d tool calls had results; recorded them as not run", n))
	}
}

// isWakeTurn reports whether this turn carries no user prompt: the pending
// inbox is the prompt. The UI fires such turns when the inbox waits while no
// turn runs (or `kvit-coder --wake` by hand); RunExec then skips the user
// message so history holds no empty prompt.
func isWakeTurn(promptText string) bool {
	return strings.TrimSpace(promptText) == ""
}

// endTurnProcs stops the turn's ephemeral processes and returns what was
// stopped plus the persistent processes still running. Ephemeral die here so
// abandoned sessions leak nothing; persistent survive for the next turn.
func endTurnProcs(sess *session.Session) (killed []string, persistent []procs.Info) {
	reg, err := procs.New(sess.ProcDir())
	if err != nil {
		return nil, nil
	}
	killed = reg.KillEphemeral()
	for _, info := range reg.List() {
		if info.Running() && info.Persistent {
			persistent = append(persistent, info)
		}
	}
	return killed, persistent
}

// reportPersistent lists the persistent processes that survived the turn and
// tells the user how to stop them, on stderr and in the session history so
// the next turn sees it too. Quiet keeps the history note but skips stderr;
// JSON mode skips both (the JSON document owns stdout and stderr stays clean
// for it).
func reportPersistent(writer *ui.Writer, sess *session.Session, persistent []procs.Info, quietMode bool) {
	if len(persistent) == 0 || sess == nil {
		return
	}
	var names []string
	for _, info := range persistent {
		label := info.ID
		if info.Name != "" {
			label = fmt.Sprintf("%s (%s)", info.ID, info.Name)
		} else if info.Command != "" {
			cmd := strings.TrimSpace(info.Command)
			if len(cmd) > 60 {
				cmd = cmd[:57] + "..."
			}
			label = fmt.Sprintf("%s (%s)", info.ID, cmd)
		}
		names = append(names, label)
	}
	sessionName := sess.Name()
	notice := fmt.Sprintf("persistent background processes still running: %s — stop with Shell.kill, or kvit-coder --kill-background %s (all sessions: --kill-background all)",
		strings.Join(names, ", "), sessionName)
	_ = sess.Notice(notice)
	if writer.IsJSONMode() || quietMode {
		return
	}
	fmt.Fprintf(os.Stderr, "Background (persistent, red): %s still running.\n", strings.Join(names, ", "))
	fmt.Fprintf(os.Stderr, "Stop with Shell.kill, or: kvit-coder --kill-background %s  (all sessions: --kill-background all)\n", sessionName)
}

// stripReplayState drops the model-specific replay state from loaded
// messages: encrypted thinking blocks and Responses item ids. The readable
// text (Content, merged thinking) stays.
func stripReplayState(messages []llm.Message) {
	for i := range messages {
		messages[i].ReasoningBlocks = nil
		messages[i].ToolCallItemIDs = nil
	}
}

// backgroundSuffix reports the running background processes as blue " ★N"
// for ephemeral and red " ★N!" for persistent, or "" when none. It reads the
// session's proc registry the same way the next turn will, so the footing
// never claims a process the next turn cannot see. Any error (no session, no
// registry) means no suffix rather than a wrong one. After the turn-end
// cleanup ephemeral should already be gone, so the footing normally shows
// only the red survivors — but a failed stop still shows blue, honestly.
func backgroundSuffix(sess *session.Session) string {
	if sess == nil {
		return ""
	}
	reg, err := procs.New(sess.ProcDir())
	if err != nil {
		return ""
	}
	ephemeral, persistent := reg.RunningCounts()
	var parts []string
	if ephemeral > 0 {
		parts = append(parts, fmt.Sprintf("★%d", ephemeral))
	}
	if persistent > 0 {
		parts = append(parts, fmt.Sprintf("★%d!", persistent))
	}
	if len(parts) == 0 {
		return ""
	}
	return " " + strings.Join(parts, " ")
}
