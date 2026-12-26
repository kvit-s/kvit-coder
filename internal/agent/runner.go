// Package agent provides the agent runner for executing LLM interactions.
package agent

import (
	"context"

	"errors"

	"fmt"

	"sync/atomic"

	"time"

	"github.com/kvit-s/kvit-coder/internal/config"
	"github.com/kvit-s/kvit-coder/internal/inbox"
	"github.com/kvit-s/kvit-coder/internal/llm"
	"github.com/kvit-s/kvit-coder/internal/procs"
	"github.com/kvit-s/kvit-coder/internal/stats"
	"github.com/kvit-s/kvit-coder/internal/tools"
	"github.com/kvit-s/kvit-coder/internal/ui"
)

// LLMClient is the slice of the LLM client the agent loop actually uses.
// Declaring it here rather than depending on *llm.Client lets a test drive the
// loop with a scripted sequence of responses. *llm.Client satisfies it as-is.
type LLMClient interface {
	Chat(context.Context, llm.ChatRequest) (*llm.ChatResponse, error)
	GetGenerationStats(context.Context, string) (*llm.GenerationStats, error)
}

// Runner executes the agent loop for LLM interactions
type Runner struct {
	cfg          *config.Config
	llmClient    LLMClient
	registry     *tools.Registry
	writer       *ui.Writer
	logger       *Logger
	toolCtx      *tools.ToolContext
	interrogator *Interrogator
	inbox        *inbox.Inbox
	procs        *procs.Registry
	persist      func([]llm.Message) error
	rollback     func(int) error
	toolStart    func(internalName string, tc llm.ToolCall)
	// usage is told the tokens used so far after each request, for a child
	// whose report wants them; see tools.SubagentReport.
	usage func(promptTokens, completionTokens int)
	// childOf is what a child was started for, nil for the turn's own loop.
	childOf *string
	// stop, for a child, is closed to ask it to end; see
	// tools.SubagentRunParams.
	stop <-chan struct{}
	// contextUsed is what ContextUsed returns.
	contextUsed atomic.Int64
	// compactor rewrites the context when it nears the model's window, and
	// notice records something that happened to the turn. Both are set by a
	// caller with a session; see SetCompactor and SetNotice.
	compactor Compactor
	notice    func(string) error
}

// RunnerOptions contains all dependencies for creating a Runner
type RunnerOptions struct {
	Cfg       *config.Config
	LLMClient LLMClient
	Registry  *tools.Registry
	Writer    *ui.Writer
	Logger    *Logger
	ToolCtx   *tools.ToolContext
	// Inbox is where anything that arrives mid-turn waits: a line typed at
	// the terminal, a file dropped by "kvit-coder steer", a background
	// process exiting. The loop drains it once per iteration. Optional.
	Inbox *inbox.Inbox
	// Procs owns the processes that outlive a turn. The loop asks it once per
	// iteration what has happened and puts the answer in the inbox. Optional.
	Procs *procs.Registry
	// Persist, when set, is handed each message as the loop produces it, so a
	// turn's work reaches the session as it happens: a crash costs one message
	// rather than the turn, and "tail -f" on the history has something to
	// follow while the turn is still running.
	Persist func([]llm.Message) error
	// Rollback, when set, is told that the last n persisted messages were
	// discarded, which is how backtracking appears in a file that is only ever
	// appended to.
	Rollback func(n int) error
}

// RunConfig contains per-run configuration options
type RunConfig struct {
	Messages  []llm.Message
	QuietMode bool
	// Compaction says where Messages stand in the session's conversation, so
	// the loop can compact them when they near the window. Nil turns
	// compaction off for the run, which is what a subagent, with no session to
	// record it in, gets.
	Compaction *CompactionStart
}

// RunResult contains the results of running the agent loop
type RunResult struct {
	Stats         *stats.AgentStats
	FinalMessages []llm.Message
	Cancelled     bool
	// TimedOut is set when the loop stopped because the context passed to Run
	// hit its deadline, as opposed to being cancelled by the user. Callers that
	// impose a time budget use it to report the
	// budget rather than the bare "context deadline exceeded".
	TimedOut bool
	// BudgetExhausted is set when the loop ran out of iterations
	// (agent.max_tool_iterations) while the model still wanted to keep going.
	// The run produced no final answer, and without this the caller could not
	// tell that apart from a model that simply finished.
	BudgetExhausted bool
	// Failure is what ended the turn without an answer: a model call that
	// could not be retried into working, or a response with nothing usable in
	// it. It has already been reported to the user by the time Run returns;
	// it is here so the caller can set the process's exit status from it.
	Failure error
	// PlanUsage is the subscription plan's limits as they stood after the
	// turn. Run leaves it empty; repl.RunTurn asks for it (Runner.PlanUsage)
	// when the endpoint has a plan to ask about.
	PlanUsage []llm.PlanWindow
	// TurnCost is what the turn's requests cost, nil when the endpoint does
	// not say. Run leaves it empty too; repl.RunTurn fills it in.
	TurnCost *llm.TurnCost
	// Ending is how the turn ended, and EndingDetail says more where there is
	// more to say ("no tool call after 3 nudges", the error that ended it).
	// A headless run prints both as its last line and sets its exit status
	// from Ending (docs/cli.md).
	Ending       Ending
	EndingDetail string
}

// NewRunner creates a new agent runner
func NewRunner(opts RunnerOptions) *Runner {
	runID := fmt.Sprintf("run-%s", time.Now().UTC().Format("20060102-150405"))
	r := &Runner{
		cfg:       opts.Cfg,
		llmClient: opts.LLMClient,
		registry:  opts.Registry,
		writer:    opts.Writer,
		logger:    opts.Logger,
		toolCtx:   opts.ToolCtx,
		inbox:     opts.Inbox,
		procs:     opts.Procs,
		persist:   opts.Persist,
		rollback:  opts.Rollback,
	}
	// nil when diagnostics are disabled; all call sites are nil-safe.
	r.interrogator = NewInterrogator(opts.Cfg, opts.LLMClient, opts.Writer, opts.Logger, runID)
	return r
}

// Writer returns the UI writer for output configuration.
func (r *Runner) Writer() *ui.Writer {
	return r.writer
}

// backtrackResult contains the result of handleToolError
type backtrackResult struct {
	shouldBacktrack   bool
	injectUserMessage bool
	userMessage       string
	toolName          string
	reason            string
}

// runState holds mutable state for a single Run execution
type runState struct {
	messages                    []llm.Message
	loopDetector                *LoopDetector
	backtracker                 *BacktrackTracker
	lastToolName                string
	lastToolArgs                string
	consecutiveDuplicates       int
	consecutiveProviderFailures int
	contextOverflowRetries      int
	differentApproachAttempts   int
	emptyReasoningRetries       int
	requestStartTime            time.Time
	totalLLMTime                time.Duration
	totalToolTime               time.Duration
	totalToolCalls              int
	totalTokens                 int
	// failure is what ended this turn without an answer, recorded where it
	// happened so the loop can report it once the loop is over.
	failure error
	// heldImages are the picture messages the current reply's tools brought
	// back, waiting for the reply's last tool result (releaseHeldImages).
	heldImages []llm.Message
	// persistedUpTo is how much of messages has already reached the session.
	// Everything after it is what the current iteration has produced.
	persistedUpTo int
	// responsesSeen and reasoningSeen answer the question "merge_thinking is on,
	// so where is the thinking?". Not every model returns readable reasoning,
	// and one that does not leaves the setting looking broken.
	responsesSeen  int
	reasoningSeen  bool
	thinkingWarned bool
	// contextWarned stops the "running out of context" warning repeating every
	// iteration once it has been said.
	contextWarned bool
	// lastRequestCost is what the endpoint charged for the most recent answer,
	// or 0 when llm.generation_stats is off. Backtracking records it against
	// the history it discards.
	lastRequestCost float64
	agentStats      *stats.AgentStats
	normalizer      *llm.ResponseNormalizer

	// reportNudges counts how many times this turn has been told it owes a
	// structured report, so a model that will not produce one ends with prose
	// instead of being asked until the iteration budget runs out.
	reportNudges int

	// unfinishedNudges counts the replies in a row that stopped without a
	// tool call before the work was done, each answered by telling the model
	// to go on. A reply with a tool call sets it back to zero.
	unfinishedNudges int
	// unfinished is the reply the turn ended on when it was one of those and
	// the nudges had run out; nil when the turn ended on an answer.
	unfinished *replyVerdict

	// askNextAskedAt is ToolContext.WorkDone when a question was last put to
	// the person, or when the turn began; work recorded past it is not yet
	// followed by a question. askNextReminders counts the reminders to ask
	// sent since then (asknext.go).
	askNextAskedAt   int
	askNextReminders int

	// Anomaly interrogation state (Improvement 2), per-task.
	interrogationCount int
	seenInterrogations map[string]bool

	// comp is where the conversation stands for compaction, nil when the run
	// has none.
	comp *compactionState
}

// llmCallResult holds the outcome of an LLM call
type llmCallResult struct {
	response       *llm.ChatResponse
	duration       time.Duration
	shouldContinue bool // retry needed
	shouldBreak    bool // fatal error, exit loop
	cancelled      bool
	timedOut       bool // the run context hit its deadline
}

// toolExecutionResult holds the outcome of executing all tools
type toolExecutionResult struct {
	shouldBacktrack     bool
	userMessageToInject string
	toolsCancelled      bool
	lastExecutedIdx     int
}

// blanketToolTimeout bounds a tool that does not manage its own deadline.
// Time spent waiting for a person to answer a prompt is subtracted before this
// is applied, so a slow answer is not reported as a slow tool.
const blanketToolTimeout = 15 * time.Second

// Constants for loop and retry limits
const (
	maxConsecutiveDuplicates     = 3
	maxProviderFailures          = 2
	maxContextOverflowRetries    = 2
	maxDifferentApproachAttempts = 3
	maxEmptyReasoningRetries     = 3
)

// initRunState initializes all mutable state for a single Run execution
func (r *Runner) initRunState(rcfg RunConfig) *runState {
	return &runState{
		messages:      rcfg.Messages,
		persistedUpTo: len(rcfg.Messages),
		loopDetector:  NewLoopDetector(),
		backtracker: NewBacktrackTracker(BacktrackConfig{
			Enabled:           r.cfg.Backtrack.Enabled,
			MaxRetries:        r.cfg.Backtrack.MaxRetries,
			InjectUserMessage: r.cfg.Backtrack.InjectUserMessage,
		}),
		requestStartTime: time.Now(),
		agentStats:       &stats.AgentStats{},
		// The extractor scrapes tool calls out of prose, for models that
		// describe a call instead of making one. A model that emits proper
		// tool calls does not need it, and scraping its prose can turn a
		// sentence about a command into a command.
		normalizer: llm.NewResponseNormalizer(r.toolCallExtractor(), r.cfg.LLM.MergeThinking),
		comp:       newCompactionState(rcfg.Compaction, len(rcfg.Messages)),
		// Work a context recorded before this run, as one kept across the
		// REPL's turns has, belongs to turns that are over.
		askNextAskedAt: r.toolCtx.WorkDone(),
	}
}

// Run executes the agent loop for a single user input.
// It returns the updated messages and stats after completion.
func (r *Runner) Run(ctx context.Context, rcfg RunConfig) (*RunResult, error) {
	state := r.initRunState(rcfg)
	r.contextUsed.Store(0)

	// Whatever is left unwritten when the loop ends goes to the session, on
	// every path out of Run including an early error return.
	defer r.flush(state)

	result := &RunResult{
		Stats:     state.agentStats,
		Cancelled: false,
	}

	maxIters := r.cfg.Agent.MaxIterations
	if maxIters == 0 {
		maxIters = 10
	}

	// The loop leaving without ever breaking out means the model still wanted
	// another iteration when the budget ran out. Every exit path below clears
	// this; the one that does not is the cap.
	budgetExhausted := true

	for i := 0; i < maxIters; i++ {
		r.logger.AgentIteration(i, 0)

		if r.stopping() {
			budgetExhausted = false
			result.Cancelled = true
			result.FinalMessages = state.messages
			break
		}

		// Ask the background processes what has happened; whatever they say
		// goes into the inbox, so an exit reaches the model the same way a
		// typed line does.
		//
		// An empty Enter at the terminal asks for a pause first: stop here,
		// at the boundary, and take steering before the next model call,
		// while no output flows. The current call always finishes first.
		if r.checkPause(ctx) {
			budgetExhausted = false
			result.Cancelled = true
			result.FinalMessages = state.messages
			break
		}
		r.pollProcesses()

		// Anything that arrived since the last iteration goes in before the
		// rollback point, so backtracking cannot discard it.
		r.drainInbox(state)

		// A request that would leave too little of the window free is
		// compacted before it is sent, and past the tier 0 point the turn
		// stops merging thinking (docs/compaction.md). Before the rollback
		// point, so a backtrack never reaches behind a rewrite.
		r.checkCompaction(ctx, state)

		// Save current history length for potential rollback (backtrack mode)
		rollbackPoint := len(state.messages)

		// Increment message ID for read-before-edit tracking
		r.toolCtx.ReadTracker.NextMessage()

		// Create cancellable context for this iteration
		iterCtx, iterCancel := context.WithCancel(ctx)

		// Call LLM
		llmResult, err := r.callLLM(iterCtx, state)
		if err != nil {
			iterCancel()
			// This path returns before result.BudgetExhausted is set from the
			// local, so it stays false: a failed call is not a used-up budget.
			result.FinalMessages = state.messages
			result.Ending, result.EndingDetail = EndFailed, endingError(err)
			return result, err
		}

		if llmResult.shouldBreak {
			iterCancel()
			budgetExhausted = false
			result.Cancelled = llmResult.cancelled
			result.TimedOut = llmResult.timedOut
			result.Failure = state.failure
			result.FinalMessages = state.messages
			break
		}

		if llmResult.shouldContinue {
			iterCancel()
			continue
		}

		// Process LLM response
		assistantMsg, ok := r.processLLMResponse(iterCtx, llmResult.response, state, llmResult.duration)
		if !ok {
			iterCancel()
			// Provider error with retry needed - continue to next iteration
			if state.consecutiveProviderFailures > 0 && state.consecutiveProviderFailures < maxProviderFailures {
				continue
			}
			budgetExhausted = false
			result.Failure = state.failure
			result.FinalMessages = state.messages
			break
		}

		state.messages = append(state.messages, *assistantMsg)
		// The model's turn goes to the session now rather than at the end of
		// the iteration, so a crash costs this one message and a reader
		// following the file sees it immediately.
		r.flush(state)

		// Token counts and request cost for backtracking. The cost comes from
		// the generation-stats call processLLMResponse already made; asking a
		// second time doubled the HTTP requests per iteration for a number the
		// loop already had.
		promptTokens := llmResult.response.Usage.PromptTokens
		completionTokens := llmResult.response.Usage.CompletionTokens
		requestCost := state.lastRequestCost

		// No tool calls = final answer
		if len(assistantMsg.ToolCalls) == 0 {
			shouldContinue := r.handleFinalAnswer(llmResult.response, assistantMsg, state, rollbackPoint, rcfg, 0)
			iterCancel()
			if shouldContinue {
				continue
			}
			budgetExhausted = false
			result.FinalMessages = state.messages
			break
		}

		// Reset retry counter on successful response with tool calls
		state.emptyReasoningRetries = 0
		state.unfinishedNudges = 0
		state.unfinished = nil

		r.logger.AgentIteration(i, len(assistantMsg.ToolCalls))

		// One bullet-led step line per turn: the status plus the message, or the
		// status alone when the turn carries only tool calls. Reasoning is
		// already merged into Content by the normalizer, so a single call
		// covers both. The status carries the blue ★N count for ephemeral
		// processes and the red ★N! count for persistent ones; it is
		// display-only, so the prompt cache is untouched.
		ephemeral, persistent := r.runningProcsCounts()
		contextStr := ui.FormatContextStrWithProcs2(state.totalTokens, r.cfg.LLM.Context, ephemeral, persistent)
		r.writer.Thinking(contextStr, assistantMsg.Content)

		// Execute tool calls. The reply was waited for even if the turn that
		// started this subagent ended meanwhile; its calls are not run.
		r.cancelWhenStopped(iterCtx, iterCancel)
		toolResult := r.executeTools(iterCtx, assistantMsg.ToolCalls, state, rollbackPoint, promptTokens, completionTokens, requestCost, contextStr)

		// Handle post-iteration processing
		shouldBreak := r.handlePostIteration(iterCtx, assistantMsg, state, rollbackPoint, toolResult, rcfg)

		iterCancel()

		if toolResult.toolsCancelled {
			// Distinguish the caller's time budget expiring from a user
			// pressing ctrl-c: both stop the loop here, but only one is a
			// fault worth reporting against the run.
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				result.TimedOut = true
			} else {
				result.Cancelled = true
			}
			budgetExhausted = false
			result.FinalMessages = state.messages
			break
		}

		if shouldBreak {
			budgetExhausted = false
			result.FinalMessages = state.messages
			break
		}

		// An accepted report ends the turn. The model has said everything it
		// had to say, in a form the front end can act on, so prose after it
		// would only be a second ending.
		if rep := r.toolCtx.AcceptedReport(); rep != nil {
			r.finishOnReport(rep, state)
			budgetExhausted = false
			result.FinalMessages = state.messages
			break
		}

		// Under --until-done, Finish is what ends the turn.
		if summary, ok := r.toolCtx.Finished(); ok {
			r.finishOnFinish(summary, state)
			budgetExhausted = false
			result.FinalMessages = state.messages
			break
		}
	}

	// Running out of iterations used to end the turn silently, with the model
	// mid-task and no answer printed. Say so, in the history as well as on the
	// terminal, so the next turn has the fact and the caller can act on it.
	result.BudgetExhausted = budgetExhausted
	if budgetExhausted {
		notice := fmt.Sprintf("iteration budget exhausted after %d iterations, no final answer", maxIters)
		r.writer.Warn(notice)
		state.messages = append(state.messages, llm.Message{
			Role:    llm.RoleAssistant,
			Content: "[" + notice + "]",
		})
	}

	result.Ending, result.EndingDetail = r.ending(result, state, maxIters)

	// Collect backtrack stats
	discardedStats := state.backtracker.GetDiscardedStats()
	state.agentStats.DiscardedPromptTokens = discardedStats.TotalPromptTokens
	state.agentStats.DiscardedCompletionTokens = discardedStats.TotalCompletionTokens
	state.agentStats.DiscardedCost = discardedStats.TotalCost
	state.agentStats.BacktrackCount = discardedStats.DiscardCount

	result.FinalMessages = state.messages
	return result, nil
}

// ContextUsed is the most tokens a request of this run and its reply have
// filled so far, which is Stats.MaxContextUsed once the run is over. It may be
// called while the loop runs.
func (r *Runner) ContextUsed() int { return int(r.contextUsed.Load()) }

// ToolNames is what this run offered the model, for the record a session keeps
// of the settings a turn ran with.
func (r *Runner) ToolNames() []string {
	if r.registry == nil {
		return nil
	}
	return r.registry.ListTools()
}

// toolCallExtractor returns the registry when tool calls should be scraped out
// of the model's prose, and nil when they should not. Under the strong profile
// the model is expected to emit proper tool calls, and reading its prose for
// something that looks like one risks acting on a sentence about a command.
func (r *Runner) toolCallExtractor() llm.ToolCallExtractor {
	if r.cfg.Agent.IsStrong() {
		return nil
	}
	return r.registry
}

// flush hands the session everything produced since the last call. It is
// called at each iteration boundary and once more when the loop ends, so a
// long turn is readable while it runs and survives being killed.
func (r *Runner) flush(state *runState) {
	if r.persist == nil {
		return
	}
	// Backtracking can leave the history shorter than it was, so never slice
	// past the end.
	if state.persistedUpTo > len(state.messages) {
		state.persistedUpTo = len(state.messages)
	}
	pending := state.messages[state.persistedUpTo:]
	if len(pending) == 0 {
		return
	}
	// Copy: the loop keeps appending to this backing array, and the session
	// writes asynchronously enough that a shared slice would be a race.
	batch := append([]llm.Message(nil), pending...)
	if err := r.persist(batch); err != nil {
		r.writer.Error(fmt.Sprintf("cannot record messages: %v", err))
		return
	}
	state.persistedUpTo = len(state.messages)
}

// PlanUsage asks the model's endpoint how much of its subscription plan's
// limits have been used (llm.Client.PlanUsage); nil when the client has no
// plan to ask about, as a test's stand-in client has not.
func (r *Runner) PlanUsage(ctx context.Context) ([]llm.PlanWindow, error) {
	planned, ok := r.llmClient.(interface {
		PlanUsage(context.Context) ([]llm.PlanWindow, error)
	})
	if !ok {
		return nil, nil
	}
	return planned.PlanUsage(ctx)
}

// SetPersist installs the hooks that record what the loop produces and what it
// takes back. Passing nil for both turns recording off.
func (r *Runner) SetPersist(persist func([]llm.Message) error, rollback func(int) error) {
	r.persist = persist
	r.rollback = rollback
}

// SetToolStart installs a function told about each tool call just before its
// checks and its run, after the model's message naming it has been handed to
// the persist hook. A question a tool asks while it runs belongs to that
// call. Passing nil removes it.
func (r *Runner) SetToolStart(fn func(internalName string, tc llm.ToolCall)) {
	r.toolStart = fn
}

// discard tells the session that messages written a moment ago are no longer
// part of the conversation, because the loop backtracked over them.
func (r *Runner) discard(state *runState, to int) {
	if r.persist == nil || state.persistedUpTo <= to {
		state.persistedUpTo = min(state.persistedUpTo, to)
		return
	}
	dropped := state.persistedUpTo - to
	state.persistedUpTo = to
	if r.rollback == nil {
		return
	}
	if err := r.rollback(dropped); err != nil {
		r.writer.Error(fmt.Sprintf("cannot record discarded attempt: %v", err))
	}
}
