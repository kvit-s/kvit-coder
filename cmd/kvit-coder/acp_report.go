package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/kvit-s/kvit-coder/internal/agent"
	"github.com/kvit-s/kvit-coder/internal/llm"
	"github.com/kvit-s/kvit-coder/internal/procs"
	"github.com/kvit-s/kvit-coder/internal/tools"
)

// turnReporter tells the client what one prompt's loop does, as
// session/update notifications. The loop hands it each message right after
// the session has recorded it (repl.RunTurn's observer), and each tool call
// just before the call's checks run (Runner.SetToolStart):
//
//	assistant reasoning   agent_thought_chunk
//	assistant text        agent_message_chunk, with an id for the message
//	a tool call named     tool_call, status pending, with its kind, the file
//	                      it names and its arguments
//	the call starting     tool_call_update, status in_progress
//	its result            tool_call_update, completed or failed, with the
//	                      result and, for a call that changed a file, a diff
//	the plan changing     plan, every step with its status
//	a title for the session  session_info_update
//	the turn's end        usage_update: the context in use, its size, the
//	                      session's cost so far, and what this turn cost
//	a question for the    usage_update with what the turn has cost so far,
//	person                just before the question, and again if that changes
//	                      while it waits
//
// session/load replays a session's history through the same function, so
// the client draws a reopened session the way it drew it live.
//
// A client that declares clientCapabilities._meta.kvit.subagentWork is also
// told what each subagent does (subagentReporter).
type turnReporter struct {
	a         *acpAgent
	s         *acpSession
	ctx       context.Context
	workspace string
	registry  *tools.Registry
	toolCtx   *tools.ToolContext
	// procs is the session's background process registry.
	procs *procs.Registry
	// woken is set for a pass a background process woke. Its prompt has been
	// answered, so a client may take the end of the last process as the end of
	// the turn, and close this program: ends are reported after the pass.
	woken bool
	// costs has what the turn's requests have cost, those of its subagents
	// included. contextUsed and contextSize are the context in use so far and
	// the model's window.
	costs       *llm.CostMeter
	contextUsed func() int
	contextSize int
	// asksQuestion reports whether a call puts a question to the person.
	asksQuestion func(llm.ToolCall) bool
	// costMu keeps the turn's costs in order as they are sent: a subagent's
	// request can end while the turn waits on a question. open counts the
	// questions waiting, sent is the last cost sent, and questionCalls ends
	// the question of a call when the call does.
	costMu        sync.Mutex
	open          int
	sent          string
	questionCalls map[string]func()
	// title returns the session's title, which the turn sets before the
	// loop's first call.
	title func() string

	calls   map[string]*reportedCall
	current string // the tool call running now
	// started is the background processes started by calls whose results have
	// not come yet, by the call's id.
	started map[string][]string
	// parent is the id of the call that started the subagent this reports,
	// "" for the turn's own loop.
	parent string
}

// reportedCall is a tool call the client has been told about.
type reportedCall struct {
	name      string
	kind      string
	locations []map[string]any
	// path is the file an editing call changes, and before its content when
	// the call started; nil when the file did not exist.
	path     string
	before   *string
	snapshot bool
}

// A tool result is clipped to this many bytes before it is sent; the model
// had the whole of it, and the session keeps it.
const reportedResultLimit = 20000

// A file larger than this is not sent as a diff.
const diffFileLimit = 1 << 20

func (r *turnReporter) update(u map[string]any) {
	if r.a.conn == nil {
		return
	}
	if r.parent != "" {
		u["_meta"] = map[string]any{"kvit": map[string]any{"parentToolCallId": r.parent}}
	}
	_ = r.a.conn.Notify("session/update", map[string]any{"sessionId": r.s.id, "update": u})
}

// subagentReporter tells the client what one subagent does, which the
// protocol has no words for. Its messages and calls are reported as the turn's
// are, each update with the call that started it in its _meta:
//
//	"_meta":{"kvit":{"parentToolCallId":"call_01…"}}
//
// and where it stands, when it starts, after each request and when it ends, in
// an update of its own:
//
//	{"sessionUpdate":"kvit_subagent_update","toolCallId":"call_01…",
//	 "state":"running","tokens":1200,"elapsedMs":3400}
//
// where state is running, completed, failed or stopped, and the last one has
// "report" too, cut as a call's result is. Its child is not recorded in the
// session, so session/load has none of this to replay.
type subagentReporter struct {
	*turnReporter
	// top is the turn's reporter, for the updates that are not the subagent's
	// own work.
	top     *turnReporter
	started time.Time
	// tokens is the most recent count: Usage comes from the child's goroutine,
	// and Ended from whichever ends it.
	tokens atomic.Int64
}

func (r *turnReporter) subagentReport(callID, _ string) tools.SubagentReport {
	c := &subagentReporter{top: r, started: time.Now(), turnReporter: &turnReporter{
		a:         r.a,
		s:         r.s,
		ctx:       r.ctx,
		workspace: r.workspace,
		registry:  r.registry,
		toolCtx:   r.toolCtx,
		calls:     map[string]*reportedCall{},
		parent:    callID,
	}}
	c.standing("running", "")
	return c
}

// standing tells the client where the subagent stands.
func (c *subagentReporter) standing(state, report string) {
	u := map[string]any{
		"sessionUpdate": "kvit_subagent_update",
		"toolCallId":    c.parent,
		"state":         state,
		"tokens":        c.tokens.Load(),
		"elapsedMs":     time.Since(c.started).Milliseconds(),
	}
	if report != "" {
		if len(report) > reportedResultLimit {
			report = report[:reportedResultLimit] + "\n[… cut here; the model had the whole result]"
		}
		u["report"] = report
	}
	c.top.update(u)
}

// Messages tells the client what the child's loop has produced.
func (c *subagentReporter) Messages(batch []llm.Message) error {
	c.observe(batch)
	return nil
}

// ToolStart tells the client a call of the child's is starting.
func (c *subagentReporter) ToolStart(name string, tc llm.ToolCall) { c.toolStart(name, tc) }

// Usage tells the client the tokens the child has used so far.
func (c *subagentReporter) Usage(promptTokens, completionTokens int) {
	c.tokens.Store(int64(promptTokens + completionTokens))
	c.standing("running", "")
}

// Ended tells the client how the child ended, and what it reported.
func (c *subagentReporter) Ended(state string, result tools.SubagentRunResult) {
	if tokens := result.PromptTokens + result.CompletionTokens; tokens > 0 {
		c.tokens.Store(int64(tokens))
	}
	report := result.Text
	if result.Changed != "" {
		report = strings.TrimSpace("Before it was stopped, " + result.Changed + ".\n\n" + report)
	}
	c.standing(state, report)
}

func textContent(text string) map[string]any {
	return map[string]any{"type": "text", "text": text}
}

// observe is handed each batch of messages the loop records.
func (r *turnReporter) observe(batch []llm.Message) {
	if r.title != nil {
		r.sendTitle(r.title())
	}
	for _, m := range batch {
		r.message(m, false)
	}
	if !r.woken {
		r.reportTasks(nil)
	}
}

// replay sends a session's history, for session/load.
func (r *turnReporter) replay(messages []llm.Message) {
	for _, m := range messages {
		r.message(m, true)
	}
}

func (r *turnReporter) message(m llm.Message, replay bool) {
	switch m.Role {
	case llm.RoleUser:
		// A live turn's prompt came from the client; a follower message
		// carrying a tool's pictures is not the person's, and neither is a
		// reminder.
		if replay && strings.TrimSpace(m.Content) != "" && !strings.HasPrefix(m.Content, "[Attachment from ") &&
			!agent.IsReminder(m.Content) {
			r.update(map[string]any{"sessionUpdate": "user_message_chunk", "content": textContent(m.Content)})
		}
	case llm.RoleAssistant:
		if strings.TrimSpace(m.ReasoningContent) != "" {
			r.update(map[string]any{"sessionUpdate": "agent_thought_chunk", "content": textContent(m.ReasoningContent)})
		}
		if strings.TrimSpace(m.Content) != "" {
			r.update(map[string]any{
				"sessionUpdate": "agent_message_chunk",
				"content":       textContent(m.Content),
				"messageId":     newID(),
			})
		}
		for _, tc := range m.ToolCalls {
			r.announce(tc)
		}
	case llm.RoleTool:
		r.finish(m, replay)
	}
}

func (r *turnReporter) internalName(name string) string {
	if r.registry != nil {
		return r.registry.InternalName(name)
	}
	return name
}

// toolKind is the protocol's kind for a tool: Read and ReadImage read,
// Search searches, the calls that write a file edit, Shell and the
// background process tools execute, Web.fetch and Web.search fetch, and
// every other tool is other. Names are compared with dots and underscores
// alike, since a replayed history has the names the model used.
func toolKind(name string) string {
	n := strings.ReplaceAll(name, "_", ".")
	switch {
	case n == "Read" || n == "ReadImage":
		return "read"
	case n == "Search":
		return "search"
	case n == "Edit" || n == "Write" || n == "Edit.confirm" || n == "Write.confirm" ||
		n == "DeleteLines":
		return "edit"
	case n == "Shell" || strings.HasPrefix(n, "Shell."):
		return "execute"
	case n == "Web.fetch" || n == "Web.search":
		return "fetch"
	}
	return "other"
}

func toolTitle(name string, args map[string]any) string {
	for _, key := range []string{"command", "path", "pattern", "query", "url"} {
		if v, ok := args[key].(string); ok && strings.TrimSpace(v) != "" {
			v = strings.Join(strings.Fields(v), " ")
			if len(v) > 100 {
				v = v[:97] + "..."
			}
			return name + ": " + v
		}
	}
	return name
}

// pathOf is the file a call names, absolute. A confirmation names none: its
// file is the one its pending edit or write holds.
func (r *turnReporter) pathOf(name string, args map[string]any) string {
	var path string
	switch strings.ReplaceAll(name, "_", ".") {
	case "Edit.confirm":
		path = r.toolCtx.GetPendingEditPath()
	case "Write.confirm":
		path = r.toolCtx.GetPendingWritePath()
	default:
		for _, key := range []string{"path", "file_path", "file"} {
			if v, ok := args[key].(string); ok && v != "" {
				path = v
				break
			}
		}
	}
	if path == "" {
		return ""
	}
	if !filepath.IsAbs(path) && r.workspace != "" {
		path = filepath.Join(r.workspace, path)
	}
	return filepath.Clean(path)
}

func (r *turnReporter) announce(tc llm.ToolCall) *reportedCall {
	name := r.internalName(tc.Function.Name)
	var rawInput any = tc.Function.Arguments
	args := map[string]any{}
	if json.Unmarshal([]byte(tc.Function.Arguments), &args) == nil {
		rawInput = args
	}
	call := &reportedCall{name: name, kind: toolKind(name)}
	if path := r.pathOf(name, args); path != "" {
		call.path = path
		call.locations = []map[string]any{{"path": path}}
	}
	r.calls[tc.ID] = call
	u := map[string]any{
		"sessionUpdate": "tool_call",
		"toolCallId":    tc.ID,
		"title":         toolTitle(name, args),
		"kind":          call.kind,
		"status":        "pending",
		"rawInput":      rawInput,
	}
	if call.locations != nil {
		u["locations"] = call.locations
	}
	r.update(u)
	return call
}

// toolStart is told about a call just before its checks and its run.
func (r *turnReporter) toolStart(_ string, tc llm.ToolCall) {
	r.current = tc.ID
	call := r.calls[tc.ID]
	if call == nil {
		call = r.announce(tc)
	}
	if call.kind == "edit" && call.path != "" {
		call.before, call.snapshot = readForDiff(call.path)
	}
	// The client's own question tool runs in the client, so nothing passes
	// through here when its question is put (askForm, requestPermission).
	if r.asksQuestion != nil && r.asksQuestion(tc) {
		if r.questionCalls == nil {
			r.questionCalls = map[string]func(){}
		}
		r.questionCalls[tc.ID] = r.questionOpens()
	}
	r.update(map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": tc.ID, "status": "in_progress"})
}

// readForDiff reads a file for a diff. ok is false when it cannot be
// compared: too large, or unreadable for a reason other than not existing.
func readForDiff(path string) (content *string, ok bool) {
	info, err := os.Stat(path)
	if os.IsNotExist(err) {
		return nil, true
	}
	if err != nil || info.IsDir() || info.Size() > diffFileLimit {
		return nil, false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, false
	}
	text := string(data)
	return &text, true
}

func failedResult(content string) bool {
	return strings.HasPrefix(content, "Error") || strings.HasPrefix(content, "[interrupted")
}

func (r *turnReporter) finish(m llm.Message, replay bool) {
	status := "completed"
	if failedResult(m.Content) {
		status = "failed"
	}
	text := m.Content
	if len(text) > reportedResultLimit {
		text = text[:reportedResultLimit] + "\n[… cut here; the model had the whole result]"
	}
	content := []any{map[string]any{"type": "content", "content": textContent(text)}}
	if call := r.calls[m.ToolCallID]; call != nil && call.snapshot && !replay {
		if after, ok := readForDiff(call.path); ok && !sameContent(call.before, after) {
			diff := map[string]any{"type": "diff", "path": call.path, "newText": ""}
			if call.before != nil {
				diff["oldText"] = *call.before
			} else {
				diff["oldText"] = nil
			}
			if after != nil {
				diff["newText"] = *after
			}
			content = append(content, diff)
		}
	}
	if r.current == m.ToolCallID {
		r.current = ""
	}
	if closes := r.questionCalls[m.ToolCallID]; closes != nil {
		closes()
		delete(r.questionCalls, m.ToolCallID)
	}
	r.update(map[string]any{
		"sessionUpdate": "tool_call_update",
		"toolCallId":    m.ToolCallID,
		"status":        status,
		"content":       content,
	})
	for _, id := range r.started[m.ToolCallID] {
		r.announceTask(m.ToolCallID, id)
	}
	delete(r.started, m.ToolCallID)
}

// processStarted is told of each process Shell.start starts, while the call
// that started it runs. The client is told once that call's result has been
// sent (finish). The call may be a Batch, or a tool group with Shell.start in
// it. A command Observe.add repeats is not among them: it ends only when it is
// killed, and a client that waits for its tasks would never end the turn.
func (r *turnReporter) processStarted(id string) {
	if r.started == nil {
		r.started = map[string][]string{}
	}
	r.started[r.current] = append(r.started[r.current], id)
}

// announceTask tells the client about a process Shell.start started, with
// the JetBrains extension the Claude and Codex adapters speak: its id in the
// registry, its name, that it can be stopped, the call that started it, and
// the file its output goes to.
func (r *turnReporter) announceTask(toolCallID, id string) {
	info, err := r.procs.Status(id)
	if err != nil {
		return
	}
	name := info.Name
	if name == "" {
		name = info.Command
	}
	r.s.mu.Lock()
	r.s.tasks[id] = info.Persistent
	r.s.mu.Unlock()
	r.update(map[string]any{
		"sessionUpdate": "async_task_spawned",
		"asyncTaskId":   id,
		"name":          name,
		"type":          "shell",
		"canStop":       true,
		"toolCallId":    toolCallID,
		"outputFile":    r.procs.LogPath(id),
	})
}

// reportTasks tells the client which announced processes have ended, and
// how: completed for an exit status of zero, failed for any other or for a
// process that vanished, stopped for one kvit-coder killed.
//
// A process that ended by itself is left out until the model has been told,
// except for those in also. A client that waits for its tasks would otherwise
// take the turn as over, and nothing watches a process once its end is
// reported, so the model would never hear of it.
func (r *turnReporter) reportTasks(also map[string]bool) {
	if r.procs == nil {
		return
	}
	r.s.mu.Lock()
	ids := make([]string, 0, len(r.s.tasks))
	for id := range r.s.tasks {
		ids = append(ids, id)
	}
	r.s.mu.Unlock()
	for _, id := range ids {
		info, err := r.procs.Status(id)
		if err == nil && (info.Running() || info.State != procs.StateKilled && !info.ExitReported && !also[id]) {
			continue
		}
		state := "failed"
		switch {
		case err != nil:
		case info.State == procs.StateKilled:
			state = "stopped"
		case info.State == procs.StateExited && info.ExitCode == 0:
			state = "completed"
		}
		r.s.mu.Lock()
		delete(r.s.tasks, id)
		r.s.mu.Unlock()
		r.update(map[string]any{"sessionUpdate": "async_task_state_update", "asyncTaskId": id, "state": state})
	}
}

func sameContent(a, b *string) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func (r *turnReporter) sendTitle(title string) {
	if title == "" {
		return
	}
	r.s.mu.Lock()
	sent := r.s.title == title
	r.s.title = title
	r.s.mu.Unlock()
	if !sent {
		r.update(map[string]any{"sessionUpdate": "session_info_update", "title": title})
	}
}

func (r *turnReporter) sendUsage(used int, cost float64, plan []llm.PlanWindow) {
	r.costMu.Lock()
	defer r.costMu.Unlock()
	r.update(usageUpdate(r.contextSize, used, cost, plan, r.costs.Final()))
}

// questionOpens tells the client what the turn has cost so far, just before a
// question is put to the person, and keeps it told until the question closes.
// A client may end the turn there, as Kvit Works does, and the last cost it was
// sent is then the turn's: a subagent running meanwhile can still add to it.
func (r *turnReporter) questionOpens() (closes func()) {
	r.costMu.Lock()
	r.open++
	r.costMu.Unlock()
	r.costChanged()
	return sync.OnceFunc(func() {
		r.costMu.Lock()
		r.open--
		r.costMu.Unlock()
	})
}

// costChanged is told of each request that begins or ends (CostMeter.Watch).
func (r *turnReporter) costChanged() {
	r.costMu.Lock()
	defer r.costMu.Unlock()
	if r.open > 0 {
		r.sendTurnCost(r.costs.Snapshot())
	}
}

// sendTurnCost sends what the turn cost, when the endpoint says what a request
// costs and it is not what was sent last. The session's cost is left out,
// since this turn's part of it is added only when the turn ends. The caller
// holds costMu.
func (r *turnReporter) sendTurnCost(turn *llm.TurnCost) {
	if turn == nil {
		return
	}
	data, err := json.Marshal(turn)
	if err != nil || string(data) == r.sent {
		return
	}
	r.sent = string(data)
	r.update(usageUpdate(r.contextSize, r.contextUsed(), 0, nil, turn))
}

// sendFailedTurnCost is what a turn that failed cost up to there, which was
// paid for all the same.
func (r *turnReporter) sendFailedTurnCost() {
	r.costMu.Lock()
	defer r.costMu.Unlock()
	r.sendTurnCost(r.costs.Final())
}

// usageUpdate is the usage_update for the context in use, its size, the
// session's cost, the subscription plan's limits and what the turn cost. ACP
// has no field for the last two, so they go in the update's _meta, which a
// client that does not know them ignores:
//
//	"_meta":{"kvit":{"planUsage":[{"window":"five_hour","utilization":0.42,
//	         "resetsAt":"2026-10-13T08:08:22Z","status":"allowed",
//	         "at":"2026-10-13T05:12:07.318Z"},…],
//	         "turnCost":{"apiUsd":1.25,"chargedUsd":0,"billingSource":"go",
//	         "allowance":0.12}}}
//
// at is when the limits were read, left out when that is not known. turnCost
// (llm.TurnCost) is about this turn alone and replaces any the turn sent
// before; what it leaves out is not known, so an empty one takes an earlier
// one back. An endpoint that does not say what a request costs has none.
func usageUpdate(size, used int, cost float64, plan []llm.PlanWindow, turn *llm.TurnCost) map[string]any {
	u := map[string]any{"sessionUpdate": "usage_update", "used": used, "size": size}
	if cost > 0 {
		u["cost"] = map[string]any{"amount": cost, "currency": "USD"}
	}
	kvit := map[string]any{}
	if len(plan) > 0 {
		kvit["planUsage"] = plan
	}
	if turn != nil {
		kvit["turnCost"] = turn
	}
	if len(kvit) > 0 {
		u["_meta"] = map[string]any{"kvit": kvit}
	}
	return u
}
