package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/kvit-s/kvit-coder/internal/llm"
	"github.com/kvit-s/kvit-coder/internal/ui"
	"go.uber.org/zap"
)

// slowRequestNotice is how often to say how long a model request has been
// running. Long enough not to chatter during ordinary thinking, short enough
// that a stalled request is obvious well before the timeout.
const slowRequestNotice = 90 * time.Second

// callLLM makes an LLM API call with progress indicator and handles errors.
// It returns the response and metadata about what action to take next.
func (r *Runner) callLLM(ctx context.Context, state *runState) (*llmCallResult, error) {
	// Silent until the first mark: a fast turn prints only its step header.
	// The marker only resets the row; the row itself stays indented under
	// the last tool-call line (no bullet, which is reserved for Thinking
	// headers). Model marks are colons and tool marks are dots (see
	// ToolProgress), so a colon row under a tool line is this call
	// thinking, not the tool running.
	r.writer.ToolProgress("● ")

	startTime := time.Now()
	llmDone := make(chan bool)
	llmDotsEnded := make(chan struct{})
	llmDotCount := 0
	go func() {
		defer close(llmDotsEnded)
		ticker := time.NewTicker(1 * time.Second)
		defer ticker.Stop()
		// A row of colons says something is happening but not for how long, and
		// a request that stalls for half an hour looks like one that is
		// thinking hard. Say the elapsed time now and then so the difference
		// is visible without counting colons.
		notice := time.NewTicker(slowRequestNotice)
		defer notice.Stop()
		for {
			select {
			case <-ticker.C:
				r.writer.ToolProgress(":")
				llmDotCount++
			case <-notice.C:
				r.writer.Warn(fmt.Sprintf("still waiting for the model after %s",
					time.Since(startTime).Round(time.Second)))
			case <-llmDone:
				return
			}
		}
	}()

	resp, err := r.chatWithImages(ctx, state)

	close(llmDone)
	<-llmDotsEnded
	duration := time.Since(startTime)
	state.totalLLMTime += duration

	// Dots (if any) drew in place on the progress stream; the step header
	// clears that row itself, so no newline is needed here. (The old code
	// printed one to stdout, the final-answer stream.)

	result := &llmCallResult{
		response: resp,
		duration: duration,
	}

	if err != nil {
		return r.handleLLMError(ctx, err, state, result, llmDotCount)
	}

	return result, nil
}

// chatWithImages hydrates message attachments from disk and sends the
// request, refusing early with a clear error when the images alone would
// overflow the context window rather than failing mid-loop on a 400.
func (r *Runner) chatWithImages(ctx context.Context, state *runState) (*llm.ChatResponse, error) {
	state.messages = llm.HydrateImages(state.messages)

	if maxCtx := r.cfg.LLM.Context; maxCtx > 0 {
		if est := llm.ImageTokensForMessages(state.messages); est > 0 && state.totalTokens+est >= maxCtx {
			return nil, fmt.Errorf("images need ~%d tokens but only %d of %d context remain: start a new session or continue without images",
				est, maxCtx-state.totalTokens, maxCtx)
		}
	}

	return r.llmClient.Chat(ctx, llm.ChatRequest{
		Model:       r.cfg.LLM.Model,
		Messages:    state.messages,
		Tools:       r.registry.Specs(),
		ToolChoice:  "auto",
		Temperature: r.cfg.LLM.Temperature,
		MaxTokens:   r.cfg.LLM.MaxTokens,
		Stream:      false,
	})
}

// handleLLMError processes errors from LLM calls and determines retry strategy
func (r *Runner) handleLLMError(ctx context.Context, err error, state *runState, result *llmCallResult, llmDotCount int) (*llmCallResult, error) {
	// Check if it was a cancellation
	if ctx.Err() == context.Canceled {
		r.writer.Info("llm call cancelled, back to prompt")

		// If the last message is a tool result, add a dummy assistant message
		if len(state.messages) > 0 && state.messages[len(state.messages)-1].Role == llm.RoleTool {
			state.messages = append(state.messages, llm.Message{
				Role:    llm.RoleAssistant,
				Content: "[Operation cancelled by user]",
			})
		}

		state.agentStats.TotalAgentTime = time.Since(state.requestStartTime)
		state.agentStats.TotalLLMTime = state.totalLLMTime
		state.agentStats.TotalToolTime = state.totalToolTime
		result.cancelled = true
		result.shouldBreak = true
		return result, nil
	}

	// A deadline on the run context is the caller's own time budget expiring,
	// not a fault of the model endpoint.
	// The bare error text is "context deadline exceeded", which reads like a
	// network failure, so say where it came from and how long the call had run.
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		elapsed := time.Since(state.requestStartTime)
		r.writer.Error(fmt.Sprintf(
			"run time budget expired after %s (llm call %s)",
			elapsed.Round(time.Second), result.duration.Round(time.Second)))
		r.logger.Error("run time budget expired during LLM call", err)

		state.agentStats.TotalAgentTime = elapsed
		state.agentStats.TotalLLMTime = state.totalLLMTime
		state.agentStats.TotalToolTime = state.totalToolTime
		result.timedOut = true
		result.shouldBreak = true
		return result, nil
	}

	errStr := err.Error()

	// The log says what the endpoint refused: its status, its message and the
	// shape of the messages sent, without their content. Nothing else records
	// the request, and the terminal shows only the message.
	var refused *llm.StatusError
	if errors.As(err, &refused) {
		r.logger.RequestRefused(refused.Code, llm.ProviderMessage(refused.Body), refused.Sent)
	}

	// A request the endpoint refused as longer than the window is compacted
	// and sent again, once per refusal.
	if r.compactAfterOverflow(ctx, err, state) {
		result.shouldContinue = true
		return result, nil
	}

	// A history whose tool calls and results do not pair up is refused again
	// however often it is sent, and the retries below would each append a
	// "[System: Server error occurred...]" message to the session for nothing.
	if llm.IsUnpairedToolCall(err) {
		r.writer.Error(fmt.Sprintf("the endpoint refused the history, not retried: %s", ui.SingleLine(errStr, 160)))
		r.logger.Error("history refused: unpaired tool call", err)
		state.failure = fmt.Errorf("history refused: a tool call and its result do not pair up: %w", err)
		state.agentStats.TotalAgentTime = time.Since(state.requestStartTime)
		state.agentStats.TotalLLMTime = state.totalLLMTime
		state.agentStats.TotalToolTime = state.totalToolTime
		result.shouldBreak = true
		return result, nil
	}

	// A request with pictures in it that is refused goes again without them,
	// and the model is told which it has not seen. Moving them is not left to
	// try: the client already sends every picture after the last tool result
	// of its reply (llm.AttachmentsAfterResults), so a refusal now is about
	// the pictures themselves, as from a model that reads none, and the
	// retries below, which keep them, would each be refused alike.
	if strings.Contains(errStr, "API error 400") {
		if n := leaveOutImages(state.messages, providerText(err)); n > 0 {
			r.writer.Warn(fmt.Sprintf("request with %d %s refused (%s); sending it again without %s, and telling the model",
				n, pluralWord(n, "picture", "pictures"), refusalStatus(err), pluralWord(n, "it", "them")))
			r.logger.Info("request sent again without its pictures", zap.Int("images", n))
			result.shouldContinue = true
			return result, nil
		}
	}

	// Handle 400 errors (likely context overflow)
	if strings.Contains(errStr, "API error 400") && state.contextOverflowRetries < maxContextOverflowRetries {
		state.contextOverflowRetries++
		r.writer.Warn(fmt.Sprintf("server error, retrying (%d/%d)",
			state.contextOverflowRetries, maxContextOverflowRetries))

		// Replace all recent tool result messages with server error
		for _, j := range trailingResults(state.messages) {
			state.messages[j].Content = "[Server error processing tool output. The command ran successfully but the output cannot be processed by the server. You can try running the same command again or try a different approach.]"
		}

		result.shouldContinue = true
		return result, nil
	}

	// Check if this is a 400 error but we've exhausted retries
	if strings.Contains(errStr, "API error 400") && state.contextOverflowRetries >= maxContextOverflowRetries {
		state.differentApproachAttempts++

		// Check if we've exhausted "different approach" attempts
		if state.differentApproachAttempts >= maxDifferentApproachAttempts {
			r.writer.Error(fmt.Sprintf("server error persists, giving up after %d attempts: %s",
				maxDifferentApproachAttempts, ui.SingleLine(errStr, 120)))
			state.agentStats.TotalAgentTime = time.Since(state.requestStartTime)
			state.agentStats.TotalLLMTime = state.totalLLMTime
			state.agentStats.TotalToolTime = state.totalToolTime
			result.shouldBreak = true
			return result, fmt.Errorf("persistent server error: %s", errStr)
		}

		r.writer.Warn(fmt.Sprintf("server error persists, trying different approach (%d/%d)",
			state.differentApproachAttempts, maxDifferentApproachAttempts))

		for _, j := range trailingResults(state.messages) {
			state.messages[j].Content = "[Server error: Unable to process tool output after multiple retries.]"
		}

		// Add user message to prompt retry (required by some providers like Mistral
		// that expect the last message to be from user or tool role)
		state.messages = append(state.messages, llm.Message{
			Role:    llm.RoleUser,
			Content: "[System: Server error occurred. Please try a different approach.]",
		})

		state.contextOverflowRetries = 0
		result.shouldContinue = true
		return result, nil
	}

	r.writer.Error(fmt.Sprintf("llm call failed: %s", ui.SingleLine(err.Error(), 160)))
	r.logger.Error("LLM call failed", err)
	state.failure = err

	state.agentStats.TotalAgentTime = time.Since(state.requestStartTime)
	state.agentStats.TotalLLMTime = state.totalLLMTime
	state.agentStats.TotalToolTime = state.totalToolTime
	result.shouldBreak = true
	return result, nil
}

// processLLMResponse validates and processes the LLM response.
// It handles provider errors with retries, normalizes responses, and updates stats.
// Returns the assistant message and whether processing should continue to next iteration.
func (r *Runner) processLLMResponse(ctx context.Context, resp *llm.ChatResponse, state *runState, duration time.Duration) (*llm.Message, bool) {
	// Extract assistant message
	if len(resp.Choices) == 0 {
		r.writer.Error("no response from model")
		state.failure = errors.New("no response from model")
		state.agentStats.TotalAgentTime = time.Since(state.requestStartTime)
		state.agentStats.TotalLLMTime = state.totalLLMTime
		state.agentStats.TotalToolTime = state.totalToolTime
		return nil, false
	}

	// Check for upstream provider error
	if resp.Choices[0].Error != nil {
		retryResult := r.handleProviderError(ctx, resp, state)
		if retryResult == nil {
			if state.failure == nil {
				state.failure = fmt.Errorf("provider error: %s", resp.Choices[0].Error.Message)
			}
			return nil, false
		}
		resp = retryResult
	}

	state.consecutiveProviderFailures = 0

	assistantMsg := resp.Choices[0].Message

	// Note whether the model gave us anything readable to merge, before the
	// normalizer folds it away.
	state.responsesSeen++
	if assistantMsg.ReasoningContent != "" {
		state.reasoningSeen = true
	}

	// Apply response normalization middleware
	toolCallsExtracted := state.normalizer.NormalizeResponse(&assistantMsg)
	if toolCallsExtracted {
		resp.Choices[0].FinishReason = "tool_calls"
	}

	// Prevent consecutive assistant messages
	state.messages, _ = llm.PreventConsecutiveAssistant(state.messages)

	// Get token counts
	promptTokens := resp.Usage.PromptTokens
	completionTokens := resp.Usage.CompletionTokens
	state.totalTokens = promptTokens + completionTokens

	state.agentStats.TotalPromptTokens += promptTokens
	state.agentStats.TotalCompletionTokens += completionTokens
	if r.usage != nil {
		r.usage(state.agentStats.TotalPromptTokens, state.agentStats.TotalCompletionTokens)
	}
	if state.totalTokens > state.agentStats.MaxContextUsed {
		state.agentStats.MaxContextUsed = state.totalTokens
		r.contextUsed.Store(int64(state.totalTokens))
	}
	r.checkContextBudget(promptTokens, state)
	r.checkThinkingArrives(state)

	// Ask the endpoint for cost and native token counts. This is OpenRouter's
	// /generation endpoint and 404s elsewhere, so it is opt-in; it is also the
	// only place that learns the cost of this request, which backtracking
	// accounting reads back through state.lastRequestCost.
	state.lastRequestCost = 0
	if resp.ID != "" && r.cfg.LLM.GenerationStats {
		genStats, err := r.llmClient.GetGenerationStats(context.Background(), resp.ID)
		if err == nil {
			if genStats.Data.NativeTokensPrompt > 0 {
				promptTokens = genStats.Data.NativeTokensPrompt
				completionTokens = genStats.Data.NativeTokensCompletion
				state.totalTokens = promptTokens + completionTokens
			}
			state.lastRequestCost = genStats.Data.TotalCost
			state.agentStats.TotalCacheReadTokens += genStats.Data.NativeTokensCached
			state.agentStats.TotalCost += genStats.Data.TotalCost
			state.agentStats.CacheDiscount += genStats.Data.CacheDiscount
			state.agentStats.TotalPromptMS += genStats.Data.Latency
			state.agentStats.TotalGenerationMS += genStats.Data.GenerationTime
		}
	}
	state.agentStats.Steps++

	// The session keeps the server's count on the message's history line, and
	// compaction measures the turn's growth from it.
	assistantMsg.PromptTokens = promptTokens
	r.recordPromptSize(promptTokens, state)

	r.logger.LLMCall(r.cfg.LLM.Model, promptTokens, completionTokens, duration, resp.Choices[0].FinishReason, resp.Skipped)
	r.logReasoningBlocks(&assistantMsg, promptTokens)

	return &assistantMsg, true
}

// handleProviderError handles upstream provider errors with retry logic
func (r *Runner) handleProviderError(ctx context.Context, resp *llm.ChatResponse, state *runState) *llm.ChatResponse {
	choiceErr := resp.Choices[0].Error
	r.writer.Warn(fmt.Sprintf("provider error %d, retrying: %s", choiceErr.Code, ui.SingleLine(choiceErr.Message, 120)))

	retryStart := time.Now()
	retryResp, retryErr := r.llmClient.Chat(ctx, llm.ChatRequest{
		Model:       r.cfg.LLM.Model,
		Messages:    state.messages,
		Tools:       r.registry.Specs(),
		ToolChoice:  "auto",
		Temperature: r.cfg.LLM.Temperature,
		MaxTokens:   r.cfg.LLM.MaxTokens,
		Stream:      false,
	})
	state.totalLLMTime += time.Since(retryStart)

	if retryErr != nil || len(retryResp.Choices) == 0 || retryResp.Choices[0].Error != nil {
		state.consecutiveProviderFailures++

		if state.consecutiveProviderFailures >= maxProviderFailures {
			r.writer.Error(fmt.Sprintf("provider failed %d times, stopping", state.consecutiveProviderFailures))
			state.agentStats.TotalAgentTime = time.Since(state.requestStartTime)
			state.agentStats.TotalLLMTime = state.totalLLMTime
			state.agentStats.TotalToolTime = state.totalToolTime
			return nil
		}

		// Add messages to guide LLM to retry
		assistantContent := "[Response failed due to server error]"
		if resp.Choices[0].Message.Content != "" {
			assistantContent = resp.Choices[0].Message.Content
		}
		state.messages = append(state.messages, llm.Message{
			Role:    llm.RoleAssistant,
			Content: assistantContent,
		})
		state.messages = append(state.messages, llm.Message{
			Role:    llm.RoleUser,
			Content: "[System: Your previous response caused a server error. Please try again.]",
		})

		return nil
	}

	r.writer.Info("retry succeeded")
	return retryResp
}

// contextWarnFraction is how full the window has to be before it is worth
// saying so. Below this there is nothing useful to do about it.
const contextWarnFraction = 0.8

// checkContextBudget compares what the last request actually cost against the
// window the model has, and says so once when it is running out. Until now
// llm.context was only a number in a display string: nothing compared anything
// to it, so the first sign of trouble was a 400 from the endpoint.
func (r *Runner) checkContextBudget(promptTokens int, state *runState) {
	limit := r.cfg.LLM.Context
	if limit <= 0 || promptTokens <= 0 || state.contextWarned {
		return
	}
	// With compaction on, its own notices say when the window fills.
	if r.compactionActive(state) {
		return
	}
	if float64(promptTokens) < contextWarnFraction*float64(limit) {
		return
	}
	state.contextWarned = true
	r.writer.Warn(fmt.Sprintf(
		"context %d/%d tokens (%.0f%%), finish up; new session starts clean",
		promptTokens, limit, 100*float64(promptTokens)/float64(limit)))
}

// thinkingSilenceLimit is how many answers to wait for before concluding that
// this model is not going to send readable reasoning.
const thinkingSilenceLimit = 3

// checkThinkingArrives says so, once, when merge_thinking is on but the model
// never sends anything to merge.
//
// A reasoning model returns its thinking as encrypted blocks, which kvit-coder
// can replay but nobody can read, plus an optional summary — and the summary is
// the only readable part. Whether one is sent is the provider's choice: on the
// endpoint this was written against, summaries arrive on most turns that answer
// directly and on few that call a tool, which is nearly every turn of an agent.
// Without this notice the setting simply appears to do nothing.
func (r *Runner) checkThinkingArrives(state *runState) {
	// The normalizer's flag rather than the configuration's: past the tier 0
	// point the turn stops merging on purpose, and the thinking it drops is
	// not missing.
	if !state.normalizer.MergeThinking() || state.reasoningSeen || state.thinkingWarned {
		return
	}
	if state.responsesSeen < thinkingSilenceLimit {
		return
	}
	state.thinkingWarned = true
	r.writer.Warn(fmt.Sprintf(
		"merge_thinking on but no readable reasoning in %d answers (encrypted thinking, summaries only)",
		state.responsesSeen))
}

// trailingResults is the positions of the tool results that end the
// conversation, counting from the last, with the messages kvit-coder puts after
// them passed over: a reply's pictures (releaseHeldImages) and what a background
// process has said since (drainInbox).
func trailingResults(msgs []llm.Message) []int {
	j := len(msgs) - 1
	for j >= 0 && (isAttachment(msgs[j]) || msgs[j].Role == llm.RoleUser && IsReminder(msgs[j].Content)) {
		j--
	}
	var out []int
	for ; j >= 0 && msgs[j].Role == llm.RoleTool; j-- {
		out = append(out, j)
	}
	return out
}

// leaveOutImages takes every picture off msgs, in place, and adds to each
// message that had one a line telling the model it was not sent and why. It
// returns how many pictures it took off. The session file keeps them, so a
// later turn sends them again and, if they are refused again, leaves them out
// again.
func leaveOutImages(msgs []llm.Message, reason string) int {
	n := 0
	for i := range msgs {
		k := len(msgs[i].Images)
		if k == 0 {
			continue
		}
		n += k
		msgs[i].Images = nil
		msgs[i].Content += fmt.Sprintf("\n[Not sent: the endpoint refused the request with %s in it (%s), so it was sent again without %s. You have not seen %s.]",
			pluralWord(k, "this picture", "these pictures"), ui.SingleLine(reason, 200),
			pluralWord(k, "it", "them"), pluralWord(k, "it", "them"))
	}
	return n
}

// providerText is the endpoint's own message in a refusal, or the error's
// text when it is not one.
func providerText(err error) string {
	var refused *llm.StatusError
	if errors.As(err, &refused) {
		return fmt.Sprintf("API error %d: %s", refused.Code, llm.ProviderMessage(refused.Body))
	}
	return err.Error()
}

// refusalStatus is "API error <code>" for a refusal, without the endpoint's
// message, which the lines after it and the log already give.
func refusalStatus(err error) string {
	var refused *llm.StatusError
	if errors.As(err, &refused) {
		return fmt.Sprintf("API error %d", refused.Code)
	}
	return "API error 400"
}

func pluralWord(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}
