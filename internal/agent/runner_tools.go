package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/kvit-s/kvit-coder/internal/llm"
	"github.com/kvit-s/kvit-coder/internal/stats"
	"github.com/kvit-s/kvit-coder/internal/tools"
	"github.com/kvit-s/kvit-coder/internal/ui"
)

// singleToolResult holds the outcome of executing a single tool
type singleToolResult struct {
	shouldBacktrack     bool
	userMessageToInject string
	toolsCancelled      bool
}

// executeTools executes all tool calls from an assistant message.
// It handles validation, execution, error handling, and backtracking.
func (r *Runner) executeTools(
	ctx context.Context,
	toolCalls []llm.ToolCall,
	state *runState,
	rollbackPoint int,
	promptTokens, completionTokens int,
	requestCost float64,
	contextStr string,
) *toolExecutionResult {
	result := &toolExecutionResult{
		lastExecutedIdx: -1,
	}

	state.totalToolCalls += len(toolCalls)
	toolCalls = questionsLast(r.registry, toolCalls)

	// A question in this round follows the round's other calls, as
	// questionsLast orders them: the model sent them together.
	askedQuestion := false
	defer func() {
		if askedQuestion {
			r.noteQuestionAsked(state)
		}
	}()

	// Tell the Subagent tool how many iterations the parent has left, so
	// child_max = min(cfg max, parent remaining). Set once per round of
	// calls: Batch passes the same context through, so delegation through a
	// Batch sees the same budget.
	r.setSubagentBudget(state)
	for idx, tc := range toolCalls {
		// Check for context cancellation
		select {
		case <-ctx.Done():
			result.toolsCancelled = true
			result.lastExecutedIdx = idx - 1
			return result
		default:
		}

		// An empty Enter at the terminal asks for a pause at the next
		// steerable point, and the gap between two tools of one batch is
		// one: stop here while no output flows and take steering before
		// the next call. Steering typed at the prompt waits for the next
		// iteration's drain, so tool-call/result adjacency inside this
		// batch is untouched. The first call is covered by the boundary
		// check at the top of the loop.
		if idx > 0 && r.checkPause(ctx) {
			result.toolsCancelled = true
			result.lastExecutedIdx = idx - 1
			return result
		}

		toolResult := r.executeSingleTool(ctx, tc, state, rollbackPoint, promptTokens, completionTokens, requestCost, contextStr)
		// Write this tool's result before starting the next one, so a long
		// batch of calls is readable as it goes.
		if !toolResult.shouldBacktrack {
			r.flush(state)
		}

		if toolResult.shouldBacktrack {
			result.shouldBacktrack = true
			result.userMessageToInject = toolResult.userMessageToInject
			return result
		}

		if toolResult.toolsCancelled {
			// A command that was cut short may have changed files all the same.
			r.noteWork(r.registry.Get(r.registry.InternalName(tc.Function.Name)), tc.Function.Arguments)
			result.toolsCancelled = true
			result.lastExecutedIdx = idx
			return result
		}

		result.lastExecutedIdx = idx

		internalName := r.registry.InternalName(tc.Function.Name)
		// Report mode "mutating" asks for a report from a turn that ran a
		// tool that is not read-only, and a completed report needs a check
		// only when one of those calls changed something. Recording both here,
		// per call, is what tells a turn that edited a file apart from one
		// that only ran ls.
		tool := r.registry.Get(internalName)
		switch {
		case tools.Changes(tool, json.RawMessage(tc.Function.Arguments)):
			r.toolCtx.NoteChange()
		case tools.Mutates(tool):
			r.toolCtx.NoteMutatingTool()
		}
		// What decides whether the turn owes a question about what to do
		// next: commands that do more than look, and questions asked.
		r.noteWork(tool, tc.Function.Arguments)
		if r.asksQuestion(tc) {
			askedQuestion = true
		}
	}

	return result
}

// executeSingleTool executes a single tool call with validation and error handling
func (r *Runner) executeSingleTool(
	ctx context.Context,
	tc llm.ToolCall,
	state *runState,
	rollbackPoint int,
	promptTokens, completionTokens int,
	requestCost float64,
	contextStr string,
) *singleToolResult {
	// The step header already showed the context share; the per-tool status
	// repetition is gone.
	_ = contextStr
	result := &singleToolResult{}

	tool := r.registry.Get(tc.Function.Name)
	if tool == nil {
		unknownErr := tools.SemanticErrorf("Unknown tool '%s'. Available tools can be found in the system prompt.", tc.Function.Name)
		btResult := r.handleToolError(ctx, unknownErr, tc, state, rollbackPoint, promptTokens, completionTokens, requestCost)
		if btResult.shouldBacktrack {
			result.shouldBacktrack = true
			if btResult.injectUserMessage {
				result.userMessageToInject = btResult.userMessage
			}
			return result
		}
		r.writer.Error(fmt.Sprintf("Unknown tool: %s", tc.Function.Name))
		state.messages = append(state.messages, llm.Message{
			Role:       llm.RoleTool,
			Name:       tc.Function.Name,
			ToolCallID: tc.ID,
			Content:    tools.FormatError(unknownErr),
		})
		return result
	}
	internalName := tool.Name()
	internalTC := tc
	internalTC.Function.Name = internalName

	// Analyze pending edit state from message history. The scan walks the
	// whole conversation, and its answer only matters while this process
	// holds a staged edit or write: with none, CheckPendingEditBlockWithState
	// lets every tool through whatever the history says. The strong profile
	// never stages one, so there the scan is skipped on every call.
	var pendingState tools.PendingEditState
	if r.toolCtx == nil || r.toolCtx.HasPendingEdit() || r.toolCtx.HasPendingWrite() {
		var roles, contents, toolNames []string
		for _, msg := range state.messages {
			roles = append(roles, string(msg.Role))
			contents = append(contents, msg.Content)
			toolNames = append(toolNames, r.registry.InternalName(msg.Name))
		}
		pendingState = tools.AnalyzePendingEditState(roles, contents, toolNames)
	}

	if blockErr := tools.CheckPendingEditBlockWithState(internalName, pendingState, r.cfg, r.toolCtx); blockErr != nil {
		// Anomaly: the model keeps issuing non-confirm/cancel calls while an edit is
		// pending. Interrogate once the model has ignored the pending state repeatedly.
		if r.interrogator.Enabled() && pendingState.BlockCountSincePending >= r.cfg.Diagnostics.GetInterrogateIdenticalThreshold() {
			r.interrogator.Interrogate(ctx, Episode{
				Trigger:       TriggerPendingBlocked,
				Key:           "pending_blocked:" + pendingState.PendingPath,
				TriggerCount:  pendingState.BlockCountSincePending,
				OffendingTool: internalName,
				OffendingArgs: tc.Function.Arguments,
				PendingDiff:   r.toolCtx.GetPendingEditDiff(),
			}, state)
		}

		btResult := r.handleToolError(ctx, blockErr, internalTC, state, rollbackPoint, promptTokens, completionTokens, requestCost)
		if btResult.shouldBacktrack {
			result.shouldBacktrack = true
			if btResult.injectUserMessage {
				result.userMessageToInject = btResult.userMessage
			}
			return result
		}

		state.messages = append(state.messages, llm.Message{
			Role:       llm.RoleTool,
			Name:       tc.Function.Name,
			ToolCallID: tc.ID,
			Content:    tools.FormatError(blockErr),
		})
		r.writer.Error(ui.ShortenBlockMessage(blockErr.Error()))
		return result
	}

	// Normalize tool arguments for Check
	checkArgs := json.RawMessage(tc.Function.Arguments)
	var err error
	if checkArgs, err = tools.NormalizeToolCallArguments(tool, checkArgs); err != nil {
		r.writer.Warn(fmt.Sprintf("cannot normalize args for check: %v", err))
		checkArgs = json.RawMessage(tc.Function.Arguments)
	}

	if r.toolStart != nil {
		r.toolStart(internalName, tc)
	}

	// Run safety checks
	if err := tool.Check(ctx, checkArgs); err != nil {
		checkErr := tools.WrapAsSemantic(err)
		btResult := r.handleToolError(ctx, checkErr, internalTC, state, rollbackPoint, promptTokens, completionTokens, requestCost)
		if btResult.shouldBacktrack {
			result.shouldBacktrack = true
			if btResult.injectUserMessage {
				result.userMessageToInject = btResult.userMessage
			}
			return result
		}

		errContent := tools.FormatError(err)
		state.messages = append(state.messages, llm.Message{
			Role:       llm.RoleTool,
			Name:       tc.Function.Name,
			ToolCallID: tc.ID,
			Content:    errContent,
		})
		var errText string
		var errMap map[string]any
		if json.Unmarshal([]byte(errContent), &errMap) == nil {
			if errType, ok := errMap["error"].(string); ok {
				errText = errType
			}
		}
		if errText == "" {
			errText = err.Error()
		}
		r.writer.Error(ui.SingleLine(errText, 200))
		state.loopDetector.Record(internalName, tc.Function.Arguments, errContent, true)
		return result
	}

	// Check for immediate duplicate call. The kill switch that ends the turn
	// after three identical calls is for a model that loops; on one that does
	// not, it turns a legitimate repeat — polling the same status twice — into
	// a stopped turn.
	if !r.cfg.Agent.IsStrong() && internalName == state.lastToolName && tc.Function.Arguments == state.lastToolArgs {
		state.consecutiveDuplicates++

		if state.consecutiveDuplicates >= maxConsecutiveDuplicates {
			// Last-chance capture: interrogate before the fatal cancel so even
			// terminal loops are explained in the side-channel log.
			if r.interrogator.Enabled() {
				r.interrogator.Interrogate(ctx, Episode{
					Trigger:       TriggerFatal,
					Key:           fmt.Sprintf("fatal:%s:%s", internalName, tc.Function.Arguments),
					TriggerCount:  state.consecutiveDuplicates,
					OffendingTool: internalName,
					OffendingArgs: tc.Function.Arguments,
					PriorResult:   lastToolResult(state.messages),
				}, state)
			}

			r.writer.Error(fmt.Sprintf("stopping: %s called %d times with identical args (loop)",
				internalName, state.consecutiveDuplicates))

			state.agentStats.TotalAgentTime = time.Since(state.requestStartTime)
			state.agentStats.TotalLLMTime = state.totalLLMTime
			state.agentStats.TotalToolTime = state.totalToolTime
			// This is a fatal error - we need to signal breaking out of the main loop
			// For now, treat as cancelled
			result.toolsCancelled = true
			return result
		}

		// Anomaly: consecutive identical calls before the fatal threshold.
		if r.interrogator.Enabled() && state.consecutiveDuplicates >= r.cfg.Diagnostics.GetInterrogateIdenticalThreshold() {
			r.interrogator.Interrogate(ctx, Episode{
				Trigger:       TriggerDuplicateCall,
				Key:           fmt.Sprintf("duplicate_call:%s:%s", internalName, tc.Function.Arguments),
				TriggerCount:  state.consecutiveDuplicates,
				OffendingTool: internalName,
				OffendingArgs: tc.Function.Arguments,
				PriorResult:   lastToolResult(state.messages),
			}, state)
		}

		dupErr := tools.SemanticErrorf("DUPLICATE CALL ERROR: You just made this exact same call with identical arguments. The result will be the same. You MUST try a different approach or different arguments. Repeated duplicate calls will cause the session to terminate.")
		btResult := r.handleToolError(ctx, dupErr, internalTC, state, rollbackPoint, promptTokens, completionTokens, requestCost)
		if btResult.shouldBacktrack {
			result.shouldBacktrack = true
			if btResult.injectUserMessage {
				result.userMessageToInject = btResult.userMessage
			}
			return result
		}
		errContent := tools.FormatError(dupErr)
		state.messages = append(state.messages, llm.Message{
			Role:       llm.RoleTool,
			Name:       tc.Function.Name,
			ToolCallID: tc.ID,
			Content:    errContent,
		})
		r.writer.Error("duplicate call")
		state.loopDetector.Record(internalName, tc.Function.Arguments, errContent, true)
		return result
	}

	// Reset duplicate counter on different call
	state.consecutiveDuplicates = 0

	// Display tool call: the step header already showed the context share.
	r.displayToolCall(internalName, tc)

	// Execute tool with timing
	content, toolImages, toolErr, toolDuration, cancelled := r.executeToolWithTimeout(ctx, tool, internalName, tc, state)

	if cancelled {
		result.toolsCancelled = true
		state.messages = append(state.messages, llm.Message{
			Role:       llm.RoleTool,
			Name:       tc.Function.Name,
			ToolCallID: tc.ID,
			Content:    content,
		})
		return result
	}

	// Handle tool error (backtrackable)
	if toolErr != nil && tools.IsBacktrackable(toolErr) {
		btResult := r.handleToolError(ctx, toolErr, internalTC, state, rollbackPoint, promptTokens, completionTokens, requestCost)
		if btResult.shouldBacktrack {
			result.shouldBacktrack = true
			if btResult.injectUserMessage {
				result.userMessageToInject = btResult.userMessage
			}
			return result
		}
	}

	// Record result
	if toolErr != nil {
		content = fmt.Sprintf("Error: %v", toolErr)
		r.writer.Error(fmt.Sprintf("Tool error: %s", toolErr))
		r.logger.ToolExecuted(internalName, toolDuration, false, toolErr)
		// An error carries no pixels.
		toolImages = nil
	}

	state.messages = append(state.messages, llm.Message{
		Role:       llm.RoleTool,
		Name:       tc.Function.Name,
		ToolCallID: tc.ID,
		Content:    content,
	})

	// Attachments ride on a follower user message, never on the tool message:
	// the Responses backend has no multimodal tool output, and keeping tool
	// results text means the loop detector, interrogation and backtracking
	// all keep working on strings. The message waits until every call of
	// this reply has its result (releaseHeldImages): an endpoint refuses a
	// user message between the results of one reply.
	if len(toolImages) > 0 {
		state.heldImages = append(state.heldImages, toolImageMessage(internalName, toolImages))
	}

	isError := toolErr != nil || strings.HasPrefix(content, "Error:") || strings.Contains(content, "\"success\": false")
	state.loopDetector.Record(internalName, tc.Function.Arguments, content, isError)

	state.lastToolName = internalName
	state.lastToolArgs = tc.Function.Arguments

	return result
}

// attachmentPrefix begins the text of every message toolImageMessage makes,
// which is how a later step tells such a message from one a person wrote.
const attachmentPrefix = "[Attachment from "

// toolImageMessage carries a tool's image attachments to the model as a user
// message after the reply's tool results, with one summary line per image so
// the transcript reads without the pixels.
func toolImageMessage(toolName string, images []llm.ImagePart) llm.Message {
	lines := make([]string, 0, len(images))
	for _, img := range images {
		lines = append(lines, img.Summary())
	}
	return llm.Message{
		Role:    llm.RoleUser,
		Content: fmt.Sprintf("%s%s: the following image(s). Refer to them by file name.]\n%s", attachmentPrefix, toolName, strings.Join(lines, "\n")),
		Images:  images,
	}
}

// releaseHeldImages appends the picture messages this reply's tools brought
// back, in the order of the calls, after every tool result of the reply, and
// writes them to the session. opencode.ai's Responses endpoint refuses a
// request with a user message between the results of one reply once two or
// more results follow it, and chat completions refuses any message there.
// They are written now, as they are, because a refused request can take the
// pictures off them in memory (leaveOutImages) before the next write.
func (r *Runner) releaseHeldImages(state *runState) {
	if len(state.heldImages) == 0 {
		return
	}
	state.messages = append(state.messages, state.heldImages...)
	state.heldImages = nil
	r.flush(state)
}

// isAttachment reports whether m is a picture message toolImageMessage made.
func isAttachment(m llm.Message) bool {
	return m.Role == llm.RoleUser && strings.HasPrefix(m.Content, attachmentPrefix)
}

// displayTimeout extracts a timeout in seconds from raw tool args, accepting
// the same loose forms the tools do (120, 120.0, "120", "120s").
func displayTimeout(args map[string]any) (int, bool) {
	raw, ok := args["timeout"]
	if !ok || raw == nil {
		return 0, false
	}
	switch v := raw.(type) {
	case float64:
		if v > 0 {
			return int(v), true
		}
	case string:
		// Mirror the tool-side parsing without importing its internals:
		// trim spaces and a trailing seconds suffix, then parse.
		s := strings.TrimSpace(v)
		if s == "" {
			return 0, false
		}
		lower := strings.ToLower(s)
		for _, suffix := range []string{"seconds", "second", "secs", "sec", "s"} {
			if strings.HasSuffix(lower, suffix) && len(lower) > len(suffix) {
				s = strings.TrimSpace(s[:len(s)-len(suffix)])
				break
			}
		}
		var n float64
		if _, err := fmt.Sscanf(s, "%g", &n); err == nil && n > 0 {
			return int(n), true
		}
	}
	return 0, false
}

// displayToolCall formats and displays a tool call to the user.
// The step header already showed the context share, so only the call itself
// is printed here, indented and gray.
//
// It runs between recording the model's call and running the tool, so a panic
// here used to end the process with the call written and its result never
// produced. Printing is not worth a turn: a fault in it is logged, the line is
// left out, and the tool runs.
func (r *Runner) displayToolCall(internalName string, tc llm.ToolCall) {
	defer func() {
		if p := recover(); p != nil {
			r.logger.Error("printing a tool call failed", fmt.Errorf("%s: %v", internalName, p))
			r.writer.Warn(fmt.Sprintf("could not print the %s call (%v); running it", internalName, p))
		}
	}()
	var args map[string]any
	_ = json.Unmarshal([]byte(tc.Function.Arguments), &args)

	if internalName == "Shell" {
		cmdStr, _ := args["command"].(string)
		// Shell now accepts working_dir/timeout like Shell.advanced: show
		// them when present so the operator sees what actually runs.
		wdStr, _ := args["working_dir"].(string)
		argsDisplay := cmdStr
		if wdStr != "" {
			argsDisplay = ui.FormatShellDisplay(cmdStr, wdStr, r.cfg.Workspace.Root)
		}
		if timeout, ok := displayTimeout(args); ok && timeout != 30 {
			argsDisplay += fmt.Sprintf(", timeout=%ds", timeout)
		}
		r.writer.ToolCall("Shell", argsDisplay, "")
		return
	}
	if internalName == "Shell.advanced" {
		cmdStr, _ := args["command"].(string)
		wdStr, _ := args["working_dir"].(string)
		argsDisplay := ui.FormatShellDisplay(cmdStr, wdStr, r.cfg.Workspace.Root)
		if timeout, ok := displayTimeout(args); ok && timeout != 30 {
			argsDisplay += fmt.Sprintf(", timeout=%ds", timeout)
		}
		r.writer.ToolCall("Shell.advanced", argsDisplay, "")
		return
	}
	argsDisplay := ui.FormatToolArgs(args)
	r.writer.ToolCall(internalName, argsDisplay, "")
}

// executeToolWithTimeout executes a tool with appropriate timeout and progress display
func (r *Runner) executeToolWithTimeout(
	ctx context.Context,
	tool tools.Tool,
	internalName string,
	tc llm.ToolCall,
	state *runState,
) (content string, images []llm.ImagePart, toolErr error, duration time.Duration, cancelled bool) {
	toolStart := time.Now()
	progressDone := make(chan bool)
	progressEnded := make(chan struct{})
	dotCount := 0
	// Tool marks are dots; the model thinking between tools ticks colons
	// (see callLLM), so a dot row under a call line is this tool running.
	go func() {
		defer close(progressEnded)
		ticker := time.NewTicker(1 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				r.writer.ToolProgress(".")
				dotCount++
			case <-progressDone:
				return
			}
		}
	}()

	// Apply the blanket 15s timeout to most tools. Shell manages its own
	// timeout, and SelfTimeout tools (e.g. MCP tools, whose calls routinely
	// exceed 15s) apply their own per-call deadline inside Call.
	selfTimeout := false
	if st, ok := tool.(tools.SelfTimeoutTool); ok {
		selfTimeout = st.SelfTimeout()
	}
	toolCtx := ctx
	var toolCancel context.CancelFunc
	applied15s := false
	if internalName != "Shell" && internalName != "Shell.advanced" && !selfTimeout {
		toolCtx, toolCancel = context.WithTimeout(ctx, blanketToolTimeout)
		defer toolCancel()
		applied15s = true
	}

	// Normalize tool arguments
	normalizedArgs := json.RawMessage(tc.Function.Arguments)
	var err error
	if normalizedArgs, err = tools.NormalizeToolCallArguments(tool, normalizedArgs); err != nil {
		r.writer.Warn(fmt.Sprintf("cannot normalize args: %v", err))
		normalizedArgs = json.RawMessage(tc.Function.Arguments)
	}

	// Time spent waiting for a person to answer a prompt is not the tool
	// being slow, so it does not count towards the timeout.
	promptWaitBefore := r.toolCtx.PromptWait()
	toolResult, toolErr := tool.Call(tools.WithCallID(toolCtx, tc.ID), normalizedArgs)
	waitedOnPerson := r.toolCtx.PromptWait() - promptWaitBefore

	if applied15s && toolCtx.Err() == context.DeadlineExceeded &&
		time.Since(toolStart)-waitedOnPerson >= blanketToolTimeout {
		toolErr = fmt.Errorf("tool execution timed out after %s", blanketToolTimeout)
	}
	duration = time.Since(toolStart)
	close(progressDone)
	<-progressEnded
	state.totalToolTime += duration

	// Check if context was cancelled
	select {
	case <-ctx.Done():
		cancelled = true
		// The turn was cancelled while this tool was running. Record whatever
		// it produced, but say that it was cut short: without the marker the
		// next turn reads a partial result as a complete one and trusts it.
		switch {
		case toolErr != nil:
			content = fmt.Sprintf("Error: %v", toolErr)
		case toolResult != nil:
			resultJSON, _ := json.MarshalIndent(toolResult, "", "  ")
			content = string(resultJSON)
		default:
			content = "(nothing)"
		}
		content = fmt.Sprintf(
			"[interrupted: the turn was cancelled while %s was running. What follows is everything it produced.]\n%s",
			internalName, content)
		r.logger.ToolExecuted(internalName, duration, false, ctx.Err())
		return
	default:
	}

	// Format successful result. Only the call line shows; the size summary
	// ("34 lines, 5.2k chars") stays silent by design. A slow tool keeps its
	// duration so waiting has an explanation.
	if toolErr == nil {
		resultJSON, _ := json.MarshalIndent(toolResult, "", "  ")
		content = string(resultJSON)
		// Attachments travel beside the summary, never inside it: the
		// summary marshals metadata only (pixels are json:"-").
		images = toolImagesFromResult(toolResult)
		// A Subagent child's tokens/cost are attributed, not lost: fold
		// them into the parent totals, including delegation through a
		// Batch (per-call results, same contract Batch already gives).
		r.foldSubagentStats(state, toolResult)

		{
			var durationStr string
			if dotCount > 0 {
				durationStr = fmt.Sprintf("...%.0fs", duration.Seconds())
			}

			// Summary empty: ToolResult prints the duration (if any) and
			// nothing else.
			r.writer.ToolResult("", durationStr)
			r.writer.VerboseOutput(content)
			r.logger.ToolExecuted(internalName, duration, true, nil)
		}
	}

	return
}

// setSubagentBudget tells the Subagent tool how many iterations the parent
// has left. The child loop caps itself at min(cfg max, parent remaining).
func (r *Runner) setSubagentBudget(state *runState) {
	if r.registry == nil {
		return
	}
	tool := r.registry.Get("Subagent")
	if tool == nil {
		return
	}
	setter, ok := tool.(tools.ParentBudgetSetter)
	if !ok {
		return
	}
	maxIters := r.cfg.Agent.MaxIterations
	if maxIters == 0 {
		maxIters = 10
	}
	remaining := maxIters - state.agentStats.Steps
	if remaining < 0 {
		remaining = 0
	}
	setter.SetParentRemaining(remaining)
}

// addChildStats adds what a child used to the turn's totals.
func addChildStats(total, child *stats.AgentStats) {
	total.TotalPromptTokens += child.TotalPromptTokens
	total.TotalCompletionTokens += child.TotalCompletionTokens
	total.TotalCost += child.TotalCost
	total.Steps += child.Steps
}

// foldSubagentStats folds a child's ledger into the parent totals on return.
// It handles both a direct Subagent result and Subagents nested in a Batch.
func (r *Runner) foldSubagentStats(state *runState, toolResult any) {
	if state == nil || state.agentStats == nil || toolResult == nil {
		return
	}
	foldOne := func(v any) {
		carrier, ok := v.(tools.StatsCarrier)
		if !ok {
			return
		}
		child := carrier.ChildStats()
		if child == nil {
			return
		}
		addChildStats(state.agentStats, child)
	}
	foldOne(toolResult)
	// Delegation through a Batch: per-handle results, one child's failure
	// never cancels its siblings.
	if m, ok := toolResult.(map[string]any); ok {
		if results, ok := m["results"].([]tools.BatchResult); ok {
			for _, br := range results {
				foldOne(br.Result)
			}
		}
	}
}

// toolImagesFromResult collects image attachments from a tool result: either
// directly from an image-bearing tool, or per call from a Batch output, so
// the model can tell which call read which image.
func toolImagesFromResult(toolResult any) []llm.ImagePart {
	if carrier, ok := toolResult.(tools.ImageCarrier); ok {
		return carrier.ToolImages()
	}
	if m, ok := toolResult.(map[string]any); ok {
		if results, ok := m["results"].([]tools.BatchResult); ok {
			var out []llm.ImagePart
			for _, r := range results {
				out = append(out, r.Images...)
			}
			return out
		}
	}
	return nil
}

// questionsLast moves any Question call to the end of the batch, keeping the
// order of everything else. Asking blocks the turn, so a batch of
// "Shell.start the build" plus "Question" should start the build and then ask
// while it runs; question-first is the only arrangement in which asking holds
// up work that could have been going on meanwhile.
func questionsLast(registry *tools.Registry, calls []llm.ToolCall) []llm.ToolCall {
	var questions []llm.ToolCall
	for _, tc := range calls {
		if registry.InternalName(tc.Function.Name) == "Question" {
			questions = append(questions, tc)
		}
	}
	if len(questions) == 0 || len(questions) == len(calls) {
		return calls
	}

	ordered := make([]llm.ToolCall, 0, len(calls))
	for _, tc := range calls {
		if registry.InternalName(tc.Function.Name) != "Question" {
			ordered = append(ordered, tc)
		}
	}
	return append(ordered, questions...)
}
