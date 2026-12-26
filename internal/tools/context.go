package tools

import (
	"context"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/kvit-s/kvit-coder/internal/inbox"
	"github.com/kvit-s/kvit-coder/internal/permissions"
	"github.com/kvit-s/kvit-coder/internal/report"
)

// ToolContext holds shared mutable state for all tools in a session.
// This replaces the global variables (globalReadTracker, globalPendingEdit, globalPendingWrite)
// and enables proper testing and concurrent session isolation.
type ToolContext struct {
	ReadTracker *FileReadTracker

	pendingEditMu sync.Mutex
	pendingEdit   *pendingEdit

	pendingWriteMu sync.Mutex
	pendingWrite   *pendingWrite

	// inbox is where a tool that waits for a person reads the answer. It is
	// the same inbox the loop drains between iterations, so there is one input
	// path rather than two contending for stdin.
	inboxMu sync.Mutex
	inbox   *inbox.Inbox

	// dismissedQuestions remembers questions the person ended the turn on
	// rather than answering, so the model cannot ask the same one again.
	dismissedMu       sync.Mutex
	dismissedQuestion map[string]bool

	// grantor holds what has been allowed for this command, this session, this
	// project and this machine, and can add to it.
	grantorMu sync.Mutex
	grantor   *permissions.Grantor

	// asker, when set, is where a permission question goes instead of the
	// terminal: the program driving this process, which answers with a
	// button (kvit-coder acp).
	askerMu sync.Mutex
	asker   func(PermissionRequest) PermissionAnswer

	// formAsker, when set, is where the Question tool puts its questions: the
	// program driving this process, which shows them as a form.
	formAskerMu sync.Mutex
	formAsker   FormAsker

	// onProcessStart, when set, is told the id of each background process
	// Shell.start starts.
	onProcessStartMu sync.Mutex
	onProcessStart   func(id string)

	// promptWait is how long this process has spent, in total, waiting for a
	// person to answer a prompt. The agent loop subtracts it from a tool's
	// elapsed time before deciding the tool timed out: a read that waited two
	// minutes for you to allow a path did not take two minutes.
	promptWaitMu sync.Mutex
	promptWait   time.Duration

	// interactive says whether someone is at the terminal and able to answer.
	// It is set once, by whatever started reading stdin, so a tool that waits
	// for a person and the reader that would feed it never disagree.
	interactiveMu sync.Mutex
	interactive   bool

	// sessionTmp is the session's tmp/ directory, where normalized image
	// copies are stored. Set once per turn by whatever opened the session;
	// empty when there is no session (a tool test, say), in which case
	// image tools fall back to the OS temp directory.
	sessionTmpMu sync.Mutex
	sessionTmp   string

	// reportMu guards everything about the turn's structured report: the one
	// that was accepted, how many were rejected first, whether this turn ran
	// a tool that is not read-only (which is what decides a report is owed
	// under report mode "mutating"), and whether one of those calls actually
	// changed something (which is what decides the report needs a check).
	reportMu       sync.Mutex
	acceptedReport *report.Report
	reportRepairs  int
	mutated        bool
	changed        bool
	// finished is the summary the model gave when it called Finish
	// (--until-done), and finishCalled whether it has.
	finished     string
	finishCalled bool

	// work counts the calls this context has made that wrote a file or ran a
	// shell command that does more than look (NoteWork). It is narrower than
	// changed, which every call to a tool that is not read-only sets,
	// Question and MCP tools included. The agent loop compares it with its
	// value when a question was last asked, to decide whether a turn owes a
	// question about what to do next (agent.AskNext).
	workMu sync.Mutex
	work   int
	// writes is how many of those wrote a file (RecordEditedPath).
	writes int

	// subagentChild marks a ToolContext that belongs to a Subagent child
	// loop. A nested prompt has no UI and would wedge the turn, so every
	// interactive path (ask_once/ask_always, /dev/tty, form asker,
	// permission asker) resolves to deny inside the child.
	subagentMu    sync.Mutex
	subagentChild bool
	// subagents is the turn's own pool of children (NewSubagentTool), nil when
	// the Subagent tools are off and in a child.
	subagents *SubagentTool

	// editedPaths are the absolute paths this context successfully mutated
	// this turn (every Edit/Write/DeleteLines application records here and
	// refreshes its own tracker entry). It is the handoff payload:
	// Subagent.Call passes the child's set to the parent's RequireReRead.
	editedMu    sync.Mutex
	editedPaths map[string]bool

	// stalePaths are absolute paths another loop edited since this context
	// last read them. Populated only by RequireReRead (a subagent child
	// handing edits back to its parent), cleared by Read. Edits to a
	// stale path fail closed even when read_before_edit_msgs is 0, so the
	// guarantee is structural under the default config.
	staleMu    sync.Mutex
	stalePaths map[string]bool
}

// NewToolContext creates a new ToolContext with initialized state.
func NewToolContext() *ToolContext {
	return &ToolContext{
		ReadTracker: &FileReadTracker{maxEntries: 10},
	}
}

// NewToolContextWithReadWindow creates a ToolContext whose read tracker
// keeps a window of n messages (trimmed at n*5 entries). Subagent children
// use max(10, MaxIters) so the floored read-before-edit window (section 1 of
// spec/subagents-phase2.md) can never be trimmed away inside budget.
func NewToolContextWithReadWindow(n int) *ToolContext {
	if n < 10 {
		n = 10
	}
	return &ToolContext{
		ReadTracker: &FileReadTracker{maxEntries: n},
	}
}

// AddPromptWait records time spent waiting for a person to answer.
func (tc *ToolContext) AddPromptWait(d time.Duration) {
	if tc == nil || d <= 0 {
		return
	}
	tc.promptWaitMu.Lock()
	defer tc.promptWaitMu.Unlock()
	tc.promptWait += d
}

// PromptWait is the total time spent waiting for a person so far.
func (tc *ToolContext) PromptWait() time.Duration {
	if tc == nil {
		return 0
	}
	tc.promptWaitMu.Lock()
	defer tc.promptWaitMu.Unlock()
	return tc.promptWait
}

// SetGrantor gives tools the permission grants that apply to this run.
func (tc *ToolContext) SetGrantor(g *permissions.Grantor) {
	tc.grantorMu.Lock()
	defer tc.grantorMu.Unlock()
	tc.grantor = g
}

// Grantor returns the permission grants that apply to this run, or nil.
func (tc *ToolContext) Grantor() *permissions.Grantor {
	if tc == nil {
		return nil
	}
	tc.grantorMu.Lock()
	defer tc.grantorMu.Unlock()
	return tc.grantor
}

// PermissionRequest is a question about one tool call, put to the program
// driving this process rather than to a person at a terminal.
type PermissionRequest struct {
	// Title says what is asked, in one line.
	Title string
	// Pattern is what an allowance covers, as a grant records it ("curl *").
	Pattern string
}

// PermissionAnswer is what the program answered.
type PermissionAnswer int

const (
	PermissionRefused PermissionAnswer = iota
	PermissionAllowOnce
	// PermissionAllowSession allows it for the rest of this session.
	PermissionAllowSession
)

// SetPermissionAsker sends permission questions to fn rather than to the
// terminal. Passing nil puts them back on the terminal.
func (tc *ToolContext) SetPermissionAsker(fn func(PermissionRequest) PermissionAnswer) {
	tc.askerMu.Lock()
	defer tc.askerMu.Unlock()
	tc.asker = fn
}

// PermissionAsker returns where permission questions go, or nil for the
// terminal.
func (tc *ToolContext) PermissionAsker() func(PermissionRequest) PermissionAnswer {
	if tc == nil {
		return nil
	}
	tc.askerMu.Lock()
	defer tc.askerMu.Unlock()
	return tc.asker
}

// FormQuestion is one question of a form.
type FormQuestion struct {
	Question string
	Header   string
	Options  []FormOption
	Multi    bool
}

// FormOption is one choice of a question.
type FormOption struct {
	Label       string
	Description string
}

// FormReply is what the program answered. Action is "accept", "decline" or
// "cancel"; for an accepted form, Chosen holds each question's chosen labels
// and Typed its answer in the person's own words, in the questions' order.
type FormReply struct {
	Action string
	Chosen [][]string
	Typed  []string
}

// FormAsker puts questions to the program driving this process and waits for
// the answer, with no time limit of its own.
type FormAsker func(ctx context.Context, questions []FormQuestion) (FormReply, error)

// SetFormAsker sends the Question tool's questions to fn rather than to the
// terminal. Passing nil puts them back on the terminal.
func (tc *ToolContext) SetFormAsker(fn FormAsker) {
	tc.formAskerMu.Lock()
	defer tc.formAskerMu.Unlock()
	tc.formAsker = fn
}

// FormAsker returns where the Question tool's questions go, or nil for the
// terminal.
func (tc *ToolContext) FormAsker() FormAsker {
	if tc == nil {
		return nil
	}
	tc.formAskerMu.Lock()
	defer tc.formAskerMu.Unlock()
	return tc.formAsker
}

// SetOnProcessStart has fn told the id of each background process Shell.start
// starts, while the call that started it still runs. That may be a call to
// Batch or to a tool group, whose own result is not Shell.start's.
func (tc *ToolContext) SetOnProcessStart(fn func(id string)) {
	tc.onProcessStartMu.Lock()
	defer tc.onProcessStartMu.Unlock()
	tc.onProcessStart = fn
}

func (tc *ToolContext) noteProcessStart(id string) {
	if tc == nil {
		return
	}
	tc.onProcessStartMu.Lock()
	fn := tc.onProcessStart
	tc.onProcessStartMu.Unlock()
	if fn != nil {
		fn(id)
	}
}

// SetInteractive records whether someone is at the terminal to answer a tool
// that asks. It is set by whatever started reading stdin.
func (tc *ToolContext) SetInteractive(interactive bool) {
	tc.interactiveMu.Lock()
	defer tc.interactiveMu.Unlock()
	tc.interactive = interactive
}

// Interactive reports whether a tool that waits for a person can expect one.
func (tc *ToolContext) Interactive() bool {
	if tc == nil {
		return false
	}
	tc.interactiveMu.Lock()
	defer tc.interactiveMu.Unlock()
	return tc.interactive
}

// SetInbox gives tools access to the turn's inbox.
func (tc *ToolContext) SetInbox(box *inbox.Inbox) {
	tc.inboxMu.Lock()
	defer tc.inboxMu.Unlock()
	tc.inbox = box
}

// Inbox returns the turn's inbox, or nil when there is none.
func (tc *ToolContext) Inbox() *inbox.Inbox {
	if tc == nil {
		return nil
	}
	tc.inboxMu.Lock()
	defer tc.inboxMu.Unlock()
	return tc.inbox
}

// RecordDismissedQuestion notes that a question was put and not answered.
func (tc *ToolContext) RecordDismissedQuestion(question string) {
	if tc == nil {
		return
	}
	tc.dismissedMu.Lock()
	defer tc.dismissedMu.Unlock()
	if tc.dismissedQuestion == nil {
		tc.dismissedQuestion = map[string]bool{}
	}
	tc.dismissedQuestion[normalizeQuestion(question)] = true
}

// WasQuestionDismissed reports whether this exact question was already put and
// dismissed.
func (tc *ToolContext) WasQuestionDismissed(question string) bool {
	if tc == nil {
		return false
	}
	tc.dismissedMu.Lock()
	defer tc.dismissedMu.Unlock()
	return tc.dismissedQuestion[normalizeQuestion(question)]
}

func normalizeQuestion(q string) string {
	return strings.ToLower(strings.Join(strings.Fields(q), " "))
}

// SetPendingEdit stores a pending edit operation.
func (tc *ToolContext) SetPendingEdit(p *pendingEdit) {
	tc.pendingEditMu.Lock()
	defer tc.pendingEditMu.Unlock()
	tc.pendingEdit = p
}

// GetPendingEdit returns the current pending edit without clearing it.
func (tc *ToolContext) GetPendingEdit() *pendingEdit {
	tc.pendingEditMu.Lock()
	defer tc.pendingEditMu.Unlock()
	return tc.pendingEdit
}

// GetAndClearPendingEdit returns and clears the pending edit.
func (tc *ToolContext) GetAndClearPendingEdit() *pendingEdit {
	tc.pendingEditMu.Lock()
	defer tc.pendingEditMu.Unlock()
	p := tc.pendingEdit
	tc.pendingEdit = nil
	return p
}

// ClearPendingEdit clears any pending edit.
func (tc *ToolContext) ClearPendingEdit() {
	tc.pendingEditMu.Lock()
	defer tc.pendingEditMu.Unlock()
	tc.pendingEdit = nil
}

// HasPendingEdit returns true if there's a pending edit.
func (tc *ToolContext) HasPendingEdit() bool {
	tc.pendingEditMu.Lock()
	defer tc.pendingEditMu.Unlock()
	return tc.pendingEdit != nil
}

// GetPendingEditPath returns the path of the pending edit, or empty if none.
func (tc *ToolContext) GetPendingEditPath() string {
	tc.pendingEditMu.Lock()
	defer tc.pendingEditMu.Unlock()
	if tc.pendingEdit == nil {
		return ""
	}
	return tc.pendingEdit.path
}

// GetPendingEditDiff returns the diff of the pending edit, or empty if none.
func (tc *ToolContext) GetPendingEditDiff() string {
	tc.pendingEditMu.Lock()
	defer tc.pendingEditMu.Unlock()
	if tc.pendingEdit == nil {
		return ""
	}
	return tc.pendingEdit.diff
}

// ClearPendingEditIfPath clears pending edit only if it matches the given path.
func (tc *ToolContext) ClearPendingEditIfPath(path string) {
	tc.pendingEditMu.Lock()
	defer tc.pendingEditMu.Unlock()
	if tc.pendingEdit != nil && tc.pendingEdit.path == path {
		tc.pendingEdit = nil
	}
}

// SetPendingWrite stores a pending write operation.
func (tc *ToolContext) SetPendingWrite(p *pendingWrite) {
	tc.pendingWriteMu.Lock()
	defer tc.pendingWriteMu.Unlock()
	tc.pendingWrite = p
}

// GetAndClearPendingWrite returns and clears the pending write.
func (tc *ToolContext) GetAndClearPendingWrite() *pendingWrite {
	tc.pendingWriteMu.Lock()
	defer tc.pendingWriteMu.Unlock()
	p := tc.pendingWrite
	tc.pendingWrite = nil
	return p
}

// GetPendingWritePath returns the path of the pending write, or empty if none.
// HasPendingWrite reports whether this process is holding a staged overwrite.
func (tc *ToolContext) HasPendingWrite() bool {
	return tc.GetPendingWritePath() != ""
}

func (tc *ToolContext) GetPendingWritePath() string {
	tc.pendingWriteMu.Lock()
	defer tc.pendingWriteMu.Unlock()
	if tc.pendingWrite == nil {
		return ""
	}
	return tc.pendingWrite.path
}

// SetSessionTmp records the session's tmp/ directory for this turn.
func (tc *ToolContext) SetSessionTmp(dir string) {
	if tc == nil {
		return
	}
	tc.sessionTmpMu.Lock()
	defer tc.sessionTmpMu.Unlock()
	tc.sessionTmp = dir
}

// SessionTmp returns the session's tmp/ directory, or "" when there is none.
func (tc *ToolContext) SessionTmp() string {
	if tc == nil {
		return ""
	}
	tc.sessionTmpMu.Lock()
	defer tc.sessionTmpMu.Unlock()
	return tc.sessionTmp
}

// AcceptReport records the report that ends this turn. The loop reads it after
// each round of tool calls: an accepted report is what stops the turn, in place
// of the model choosing to stop.
func (tc *ToolContext) AcceptReport(r *report.Report) {
	if tc == nil {
		return
	}
	tc.reportMu.Lock()
	defer tc.reportMu.Unlock()
	tc.acceptedReport = r
}

// AcceptedReport returns the report this turn submitted, or nil.
func (tc *ToolContext) AcceptedReport() *report.Report {
	if tc == nil {
		return nil
	}
	tc.reportMu.Lock()
	defer tc.reportMu.Unlock()
	return tc.acceptedReport
}

// Subagents is the pool of the turn's subagents, nil for none. Its methods for
// the turn's end may be called on nil.
func (tc *ToolContext) Subagents() *SubagentTool {
	if tc == nil {
		return nil
	}
	return tc.subagents
}

// Finish records that the model called Finish, with its summary of the work.
// Under --until-done that call, and nothing else, ends the turn; the loop reads
// it after each round of tool calls, as it reads an accepted report.
func (tc *ToolContext) Finish(summary string) {
	if tc == nil {
		return
	}
	tc.reportMu.Lock()
	defer tc.reportMu.Unlock()
	tc.finished = summary
	tc.finishCalled = true
}

// Finished returns the summary the model gave Finish this turn, and whether it
// called Finish at all.
func (tc *ToolContext) Finished() (string, bool) {
	if tc == nil {
		return "", false
	}
	tc.reportMu.Lock()
	defer tc.reportMu.Unlock()
	return tc.finished, tc.finishCalled
}

// RecordReportRepair counts one rejected report and returns how many this turn
// has had. Past the configured budget the model is told to stop repairing, so a
// model that cannot satisfy the schema ends its turn rather than spending it
// resubmitting.
func (tc *ToolContext) RecordReportRepair() int {
	if tc == nil {
		return 0
	}
	tc.reportMu.Lock()
	defer tc.reportMu.Unlock()
	tc.reportRepairs++
	return tc.reportRepairs
}

// ReportRepairs is how many reports this turn has had rejected.
func (tc *ToolContext) ReportRepairs() int {
	if tc == nil {
		return 0
	}
	tc.reportMu.Lock()
	defer tc.reportMu.Unlock()
	return tc.reportRepairs
}

// NoteMutatingTool records that this turn ran a tool that changes something
// outside the conversation. Report mode "mutating" asks for a report only from
// a turn that did.
func (tc *ToolContext) NoteMutatingTool() {
	if tc == nil {
		return
	}
	tc.reportMu.Lock()
	defer tc.reportMu.Unlock()
	tc.mutated = true
}

// MutatedThisTurn reports whether any tool that changes something has run.
func (tc *ToolContext) MutatedThisTurn() bool {
	if tc == nil {
		return false
	}
	tc.reportMu.Lock()
	defer tc.reportMu.Unlock()
	return tc.mutated
}

// NoteChange records that a call this turn changed something, as opposed to
// running a tool that could have and only read this time, such as Shell
// running ls. It implies NoteMutatingTool.
func (tc *ToolContext) NoteChange() {
	if tc == nil {
		return
	}
	tc.reportMu.Lock()
	defer tc.reportMu.Unlock()
	tc.mutated = true
	tc.changed = true
}

// ChangedThisTurn reports whether any call this turn changed something. It is
// what decides a completed report has to say how the work was checked.
func (tc *ToolContext) ChangedThisTurn() bool {
	if tc == nil {
		return false
	}
	tc.reportMu.Lock()
	defer tc.reportMu.Unlock()
	return tc.changed
}

// SetSubagentChild marks this context as belonging to a Subagent child loop.
// A child has no UI: every interactive path resolves to deny.
func (tc *ToolContext) SetSubagentChild(child bool) {
	if tc == nil {
		return
	}
	tc.subagentMu.Lock()
	defer tc.subagentMu.Unlock()
	tc.subagentChild = child
}

// IsSubagentChild reports whether this context belongs to a Subagent child.
func (tc *ToolContext) IsSubagentChild() bool {
	if tc == nil {
		return false
	}
	tc.subagentMu.Lock()
	defer tc.subagentMu.Unlock()
	return tc.subagentChild
}

// absClean normalizes a path the way the read tracker does, so edited,
// stale and tracker entries compare equal for the same file.
func absClean(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		return p
	}
	return filepath.Clean(abs)
}

// RecordEditedPath notes that this context successfully mutated absPath
// (already absolute from the caller). It refreshes this context's own
// tracker entry to the post-write stat — so a second edit in the same loop
// is not flagged by its own first edit — and appends to this context's
// edited set, the handoff payload RequireReRead consumes.
func (tc *ToolContext) RecordEditedPath(absPath string) {
	if tc == nil {
		return
	}
	abs := absClean(absPath)
	if tc.ReadTracker != nil {
		tc.ReadTracker.RecordRead(abs, tc.ReadTracker.CurrentMessageID())
	}
	tc.editedMu.Lock()
	if tc.editedPaths == nil {
		tc.editedPaths = map[string]bool{}
	}
	tc.editedPaths[abs] = true
	tc.editedMu.Unlock()
	tc.workMu.Lock()
	defer tc.workMu.Unlock()
	tc.work++
	tc.writes++
}

// NoteWork records one call that wrote a file or ran a shell command that
// does more than look. Every successful file write records one through
// RecordEditedPath; the agent loop and Batch record the commands
// (ChangingCommand), and Subagent records one for a child that did either.
func (tc *ToolContext) NoteWork() {
	if tc == nil {
		return
	}
	tc.workMu.Lock()
	defer tc.workMu.Unlock()
	tc.work++
}

// WorkDone is how many calls NoteWork has recorded in this context.
func (tc *ToolContext) WorkDone() int {
	if tc == nil {
		return 0
	}
	tc.workMu.Lock()
	defer tc.workMu.Unlock()
	return tc.work
}

// RanChangingCommand reports whether any of that work was a command, which can
// change files that EditedPaths does not have.
func (tc *ToolContext) RanChangingCommand() bool {
	if tc == nil {
		return false
	}
	tc.workMu.Lock()
	defer tc.workMu.Unlock()
	return tc.work > tc.writes
}

// EditedPaths returns the absolute paths this context mutated, sorted for
// deterministic results. It is what Subagent.Call hands to the parent.
func (tc *ToolContext) EditedPaths() []string {
	if tc == nil {
		return nil
	}
	tc.editedMu.Lock()
	defer tc.editedMu.Unlock()
	out := make([]string, 0, len(tc.editedPaths))
	for p := range tc.editedPaths {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

// RequireReRead marks paths as requiring a fresh Read before this context
// may edit them. Only Subagent.Call adds to it, with files a child edited
// this turn — so the stale set never contains anything else, and no global
// parent behavior changes.
func (tc *ToolContext) RequireReRead(paths []string) {
	if tc == nil || len(paths) == 0 {
		return
	}
	tc.staleMu.Lock()
	defer tc.staleMu.Unlock()
	if tc.stalePaths == nil {
		tc.stalePaths = map[string]bool{}
	}
	for _, p := range paths {
		tc.stalePaths[absClean(p)] = true
	}
}

// IsStalePath reports whether the path needs a fresh Read before editing.
func (tc *ToolContext) IsStalePath(path string) bool {
	if tc == nil {
		return false
	}
	tc.staleMu.Lock()
	defer tc.staleMu.Unlock()
	return tc.stalePaths[absClean(path)]
}

// ClearStalePath clears the re-read requirement, called by Read on success.
func (tc *ToolContext) ClearStalePath(path string) {
	if tc == nil {
		return
	}
	tc.staleMu.Lock()
	defer tc.staleMu.Unlock()
	delete(tc.stalePaths, absClean(path))
}

// callIDKey holds the id of the tool call a tool is running for.
type callIDKey struct{}

// WithCallID is ctx for a tool running for the call of an id.
func WithCallID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, callIDKey{}, id)
}

// CallIDFrom is the id of the call a tool is running for, "" when it was not
// told, as one a test calls directly is not.
func CallIDFrom(ctx context.Context) string {
	id, _ := ctx.Value(callIDKey{}).(string)
	return id
}
