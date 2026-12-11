package session

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/kvit-s/kvit-coder/internal/filelock"
	"github.com/kvit-s/kvit-coder/internal/llm"
)

// A session is a directory, not a file:
//
//	~/.kvit-coder/sessions/<name>/
//
//	    history.jsonl   append-only, one timestamped event per line
//
//	    meta.json       when it was created and last touched, which workspace
//	                    and model, and the first prompt
//
//	    proc/           pidfiles and logs for background processes
//
//	    inbox/          files dropped here reach the model next iteration
//
//	    tmp/            tool output too large to put in a message
//
//	    pastes/         long pastes from the composer, which the model reads;
//	                    made on the first one
//
// Everything with a life longer than one turn lives here. That is what lets a
// turn run in its own process without losing the temp
// files whose paths the model was told, or anything else the next turn needs.
const (
	historyFile = "history.jsonl"
	metaFile    = "meta.json"
	lockFile    = ".lock"

	// ProcSubdir and friends are exported so callers can build the
	// paths they hand to other components.
	ProcSubdir   = "proc"
	InboxSubdir  = "inbox"
	TmpSubdir    = "tmp"
	PastesSubdir = "pastes"
)

// Kind names what a history line records.
type Kind string

const (
	// KindMessage is one message of the conversation as the API sees it.
	KindMessage Kind = "message"
	// KindToolResult is a message that is a tool's result, with which tool
	// produced it and how long it took.
	KindToolResult Kind = "tool_result"
	// KindNotice is something that happened to the turn rather than in the
	// conversation: the iteration budget running out, an interrupt, a
	// background process exiting.
	KindNotice Kind = "notice"
	// KindSettings records the model and options a turn ran with, so a
	// transcript read later says what produced it.
	KindSettings Kind = "settings"
	// KindRollback records that the loop discarded the last few messages,
	// which is how backtracking appears in a file that is only ever appended
	// to. Load applies it; the discarded attempt stays in the file, where it
	// says what the model tried and why it was taken back.
	KindRollback Kind = "rollback"
	// KindCompaction records that the context sent to the model was rewritten
	// to fit its window: where the messages kept word for word begin, and the
	// text that stands in for what came before. Load ignores it, so every
	// reader of the full conversation still sees all of it; LoadContext
	// applies it. See docs/compaction.md.
	KindCompaction Kind = "compaction"
)

// The notices a turn that ended without an answer leaves behind. Compaction
// reads them back to tell such a turn from one that answered, so they are
// written down once here.
const (
	NoticeBudgetExhausted = "iteration budget reached without a final answer"
	NoticeCancelled       = "cancelled by user"
	NoticeTimedOut        = "time budget for this run expired"
	// NoticeUnfinished begins the notice of a turn whose model stopped making
	// tool calls before the work was done; what follows it says how.
	NoticeUnfinished = "ended before the work was done"
)

// Event is one line of history.jsonl. One JSON object per line keeps the file
// greppable and appendable without reading what is already there.
type Event struct {
	TS   time.Time `json:"ts"`
	Kind Kind      `json:"kind"`

	// Message is set on KindMessage and KindToolResult. Load returns these,
	// in order, as the conversation to send to the model, so the API history
	// is derived from the record rather than stored separately.
	Message *llm.Message `json:"message,omitempty"`

	// Tool and MS accompany KindToolResult.
	Tool string `json:"tool,omitempty"`
	MS   int64  `json:"ms,omitempty"`

	// Text accompanies KindNotice.
	Text string `json:"text,omitempty"`

	// Model, MergeThinking and Tools accompany KindSettings. Tools is what was
	// registered for the turn, which is the only record of what the model was
	// offered: the configuration that produced it can change between one
	// session and the next, so counting calls against today's config answers
	// a question about today rather than about the session being read.
	Model         string   `json:"model,omitempty"`
	MergeThinking *bool    `json:"merge_thinking,omitempty"`
	Tools         []string `json:"tools,omitempty"`

	// Dropped accompanies KindRollback: how many messages at the end of the
	// history so far are no longer part of the conversation.
	Dropped int `json:"dropped,omitempty"`

	// PromptTokens accompanies an assistant message: the server's count of
	// the prompt that produced it.
	PromptTokens int `json:"prompt_tokens,omitempty"`

	// The rest accompany KindCompaction (and Model, above, names the model
	// that wrote its text). Positions count conversation messages the way
	// Load returns them.
	//
	// From is where the turn in progress began: the turn being compacted,
	// together with any turns just before it that ended without an answer.
	// Cut is where the messages kept word for word begin. Compacted is the
	// model's version of the messages from From to Cut, empty when there were
	// none or the model failed to write it. OlderSummary, when set, stands in
	// for every turn that begins before OlderUpTo.
	From         int    `json:"from,omitempty"`
	Cut          int    `json:"cut,omitempty"`
	Compacted    string `json:"compacted,omitempty"`
	OlderSummary string `json:"older_summary,omitempty"`
	OlderUpTo    int    `json:"older_up_to,omitempty"`
	TokensBefore int    `json:"tokens_before,omitempty"`
	TokensAfter  int    `json:"tokens_after,omitempty"`
}

// Meta is meta.json: what this session is. Parent and SucceededBy are for a
// future feature that forks a session into a new one; nothing writes them
// yet, and Open already follows SucceededBy so that adding it later needs no
// change here. Compaction does not use them: it rewrites the context inside
// the same session (docs/compaction.md).
type Meta struct {
	Name        string    `json:"name"`
	Created     time.Time `json:"created"`
	Updated     time.Time `json:"updated"`
	Workspace   string    `json:"workspace,omitempty"`
	Model       string    `json:"model,omitempty"`
	FirstPrompt string    `json:"first_prompt,omitempty"`
	// Title is the session's display title: a 3-6 word summary of the
	// first prompt from the summarizer model, or the prompt's first
	// words when no summarizer is configured or its call fails. Set once
	// at the start of a session (see internal/repl/title.go) and left
	// alone afterwards; Name stays the YYYY-MM-DD-random6 directory label.
	Title string `json:"title,omitempty"`
	// Cost is what the session's turns have cost so far, summed, as the
	// endpoint reports it (llm.generation_stats); zero when it reports none.
	Cost        float64 `json:"cost,omitempty"`
	Summary     string  `json:"summary,omitempty"`
	Parent      string  `json:"parent,omitempty"`
	SucceededBy string  `json:"succeeded_by,omitempty"`
}

// Session is one open session directory.
type Session struct {
	name string
	dir  string

	mu   sync.Mutex
	meta Meta
}

// Open opens or creates the named session under the default sessions
// directory, migrating a session left over from when a session was a single
// flat file, and following succeeded_by to the session that succeeded this
// one.
func Open(name string) (*Session, error) {
	m, err := NewManager()
	if err != nil {
		return nil, err
	}
	return m.Open(name)
}

// Open opens or creates the named session under this manager's directory.
func (m *Manager) Open(name string) (*Session, error) {
	if name == "" {
		return nil, fmt.Errorf("session name cannot be empty")
	}

	// Follow succeeded_by so a name that was succeeded still resolves to the
	// session that replaced it. The bound stops a chain that loops.
	seen := map[string]bool{}
	for range 16 {
		if seen[name] {
			return nil, fmt.Errorf("session %q: succeeded_by chain loops", name)
		}
		seen[name] = true

		if err := m.migrateFlatFile(name); err != nil {
			return nil, err
		}
		s, err := OpenDir(filepath.Join(m.baseDir, name))
		if err != nil {
			return nil, err
		}
		if s.meta.SucceededBy == "" {
			return s, nil
		}
		name = s.meta.SucceededBy
	}
	return nil, fmt.Errorf("session %q: succeeded_by chain is too long", name)
}

// OpenDir opens or creates a session at an explicit directory. The benchmark
// harnesses use it to give a run an ephemeral session under its own working
// directory, so the same code path serves them and a named session alike.
func OpenDir(dir string) (*Session, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, fmt.Errorf("failed to resolve session directory: %w", err)
	}
	for _, sub := range []string{"", ProcSubdir, InboxSubdir, TmpSubdir} {
		if err := os.MkdirAll(filepath.Join(abs, sub), 0755); err != nil {
			return nil, fmt.Errorf("failed to create session directory: %w", err)
		}
	}

	s := &Session{name: filepath.Base(abs), dir: abs}
	if err := s.loadMeta(); err != nil {
		return nil, err
	}
	return s, nil
}

// Name is the session's name, which is its directory's name.
func (s *Session) Name() string { return s.name }

// Dir is the session directory.
func (s *Session) Dir() string { return s.dir }

// ProcDir holds pidfiles and logs for processes that outlive a turn.
func (s *Session) ProcDir() string { return filepath.Join(s.dir, ProcSubdir) }

// InboxDir is where a steering message dropped as a file is picked up.
func (s *Session) InboxDir() string { return filepath.Join(s.dir, InboxSubdir) }

// TmpDir holds tool output too large to put in a message. It outlives the turn
// because the model is told these paths and may read them on a later turn.
func (s *Session) TmpDir() string { return filepath.Join(s.dir, TmpSubdir) }

// PastesDir holds long pastes the model was told to read. Unlike tmp/, which
// drops files older than a day at the start of every turn, nothing here is
// removed while the session exists, so a paste can still be read when the
// session is picked up again later.
func (s *Session) PastesDir() string { return filepath.Join(s.dir, PastesSubdir) }

// HistoryPath is the append-only transcript.
func (s *Session) HistoryPath() string { return filepath.Join(s.dir, historyFile) }

// Meta returns the session's metadata. The pointer is the session's own, so a
// caller can set fields and then call SaveMeta.
func (s *Session) Meta() *Meta {
	s.mu.Lock()
	defer s.mu.Unlock()
	return &s.meta
}

func (s *Session) loadMeta() error {
	path := filepath.Join(s.dir, metaFile)
	data, err := os.ReadFile(path)
	if err != nil {
		if !os.IsNotExist(err) {
			return fmt.Errorf("failed to read %s: %w", metaFile, err)
		}
		now := time.Now().UTC()
		s.meta = Meta{Name: s.name, Created: now, Updated: now}
		return s.SaveMeta()
	}
	if err := json.Unmarshal(data, &s.meta); err != nil {
		// A corrupt meta.json must not cost you the history next to it.
		now := time.Now().UTC()
		s.meta = Meta{Name: s.name, Created: now, Updated: now}
		return nil
	}
	if s.meta.Name == "" {
		s.meta.Name = s.name
	}
	return nil
}

// SaveMeta writes meta.json.
func (s *Session) SaveMeta() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.saveMetaLocked()
}

func (s *Session) saveMetaLocked() error {
	s.meta.Updated = time.Now().UTC()
	data, err := json.MarshalIndent(&s.meta, "", "  ")
	if err != nil {
		return fmt.Errorf("failed to marshal %s: %w", metaFile, err)
	}
	return os.WriteFile(filepath.Join(s.dir, metaFile), append(data, '\n'), 0644)
}

// Append writes one event to history.jsonl. The file is opened in append mode
// for each call, so a second process writing to the same session interleaves
// whole lines rather than overwriting.
func (s *Session) Append(ev Event) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.appendLocked(ev)
}

func (s *Session) appendLocked(ev Event) error {
	if ev.TS.IsZero() {
		ev.TS = time.Now().UTC()
	}
	if ev.Kind == "" {
		ev.Kind = KindMessage
	}
	line, err := json.Marshal(ev)
	if err != nil {
		return fmt.Errorf("failed to marshal session event: %w", err)
	}

	f, err := os.OpenFile(s.HistoryPath(), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
	if err != nil {
		return fmt.Errorf("failed to open session history: %w", err)
	}
	defer f.Close()
	if _, err := f.Write(append(line, '\n')); err != nil {
		return fmt.Errorf("failed to write session event: %w", err)
	}
	return nil
}

// AppendMessages records a run of conversation messages, one event each. A
// message that is a tool result is recorded as such, so the transcript says
// which tool produced it.
func (s *Session) AppendMessages(messages []llm.Message) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	now := time.Now().UTC()
	for i := range messages {
		msg := messages[i]
		ev := Event{TS: now, Kind: KindMessage, Message: &msg, PromptTokens: msg.PromptTokens}
		if msg.Role == llm.RoleTool {
			ev.Kind = KindToolResult
			ev.Tool = msg.Name
		}
		if err := s.appendLocked(ev); err != nil {
			return err
		}
	}
	if len(messages) > 0 {
		return s.saveMetaLocked()
	}
	return nil
}

// AnswerStoppedCalls records a result for each tool call at the end of the
// conversation that has none, and returns what it recorded.
//
// A turn records the model's tool calls before it runs them and each result
// after, so a turn whose process stopped in between leaves its last calls
// unanswered, and the endpoint refuses every later request in the session
// until they are. The result says the tool did not run, or did not finish,
// because kvit-coder stopped (llm.StoppedCallNote), and it is appended where
// the missing result would have been: straight after the calls, before the
// next turn's settings line, so it belongs to the turn that stopped.
//
// It is called while the session is locked for a turn, so the calls cannot
// belong to a turn that is still running.
func (s *Session) AnswerStoppedCalls() ([]llm.Message, error) {
	tl, err := s.Timeline()
	if err != nil {
		return nil, err
	}
	results := llm.LastCallsUnanswered(tl.Messages)
	if len(results) == 0 {
		return nil, nil
	}
	if err := s.AppendMessages(results); err != nil {
		return nil, err
	}
	return results, nil
}

// Rollback records that the loop discarded the last n messages. The messages
// stay in the file — it is append-only — and Load skips them.
func (s *Session) Rollback(n int) error {
	if n <= 0 {
		return nil
	}
	return s.Append(Event{Kind: KindRollback, Dropped: n})
}

// Notice records something that happened to the turn rather than in the
// conversation.
func (s *Session) Notice(text string) error {
	return s.Append(Event{Kind: KindNotice, Text: text})
}

// Settings records what this turn ran with, so a transcript read weeks later
// says which model, options and tools produced it.
func (s *Session) Settings(model string, mergeThinking bool, tools []string) error {
	return s.Append(Event{
		Kind:          KindSettings,
		Model:         model,
		MergeThinking: &mergeThinking,
		Tools:         tools,
	})
}

// LastSettingsModel returns the model the most recent turn recorded in its
// settings event ("model:effort" once model selection exists, a bare wire id
// before it), or "" when no turn has recorded one yet. A turn that switches
// models compares this against its own to decide whether the tail of the
// history was produced by a different model.
func (s *Session) LastSettingsModel() (string, error) {
	f, err := os.Open(s.HistoryPath())
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", fmt.Errorf("failed to open session history: %w", err)
	}
	defer f.Close()

	last := ""
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 10*1024*1024)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		// Only two fields are wanted. Decoding into this rather than Event
		// still rejects a malformed line, but leaves message text unread
		// instead of copying every message of a long session.
		var ev struct {
			Kind  Kind   `json:"kind"`
			Model string `json:"model"`
		}
		if err := json.Unmarshal(line, &ev); err != nil {
			return "", fmt.Errorf("failed to parse session event: %w", err)
		}
		if ev.Kind == KindSettings && ev.Model != "" {
			last = ev.Model
		}
	}
	if err := scanner.Err(); err != nil {
		return "", fmt.Errorf("failed to read session history: %w", err)
	}
	return last, nil
}

// Load returns the conversation, in order, as the messages to send to the
// model. Lines that carry no message — notices and settings — are skipped, so
// the API history is derived from the record rather than kept beside it.
func (s *Session) Load() ([]llm.Message, error) {
	return readHistory(s.HistoryPath())
}

func readHistory(path string) ([]llm.Message, error) {
	tl, err := readTimeline(path)
	if err != nil {
		return nil, err
	}
	return tl.Messages, nil
}

// AcquireLock takes an exclusive lock on this session, so two processes do not
// append to one history at once. The returned function releases it.
func (s *Session) AcquireLock() (func(), error) {
	return acquireLockAt(filepath.Join(s.dir, lockFile), s.name)
}

func acquireLockAt(lockPath, name string) (func(), error) {
	if err := os.MkdirAll(filepath.Dir(lockPath), 0755); err != nil {
		return nil, fmt.Errorf("failed to create session directory: %w", err)
	}
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0644)
	if err != nil {
		return nil, fmt.Errorf("failed to create lock file: %w", err)
	}
	if err := filelock.Lock(f); err != nil {
		f.Close()
		return nil, fmt.Errorf("session %q is already in use by another process", name)
	}
	_ = f.Truncate(0)
	_, _ = f.Seek(0, 0)
	fmt.Fprintf(f, "%d\n", os.Getpid())

	return func() {
		_ = filelock.Unlock(f)
		f.Close()
		os.Remove(lockPath)
	}, nil
}

// migrateFlatFile converts a session written when a session was one flat file
// into a session directory: each line becomes a message event stamped with the
// file's modification time, and the old file is renamed rather than deleted.
func (m *Manager) migrateFlatFile(name string) error {
	flat := filepath.Join(m.baseDir, name+".jsonl")
	fi, err := os.Stat(flat)
	if err != nil || !fi.Mode().IsRegular() {
		return nil
	}
	dir := filepath.Join(m.baseDir, name)
	if _, err := os.Stat(filepath.Join(dir, historyFile)); err == nil {
		// Already migrated; the flat file is a leftover.
		return nil
	}

	messages, err := readHistory(flat)
	if err != nil {
		return fmt.Errorf("failed to read session %q for migration: %w", name, err)
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		return fmt.Errorf("failed to create session directory for migration: %w", err)
	}

	var buf strings.Builder
	ts := fi.ModTime().UTC()
	for i := range messages {
		msg := messages[i]
		ev := Event{TS: ts, Kind: KindMessage, Message: &msg}
		if msg.Role == llm.RoleTool {
			ev.Kind = KindToolResult
			ev.Tool = msg.Name
		}
		line, err := json.Marshal(ev)
		if err != nil {
			return fmt.Errorf("failed to marshal migrated event: %w", err)
		}
		buf.Write(line)
		buf.WriteByte('\n')
	}
	if err := os.WriteFile(filepath.Join(dir, historyFile), []byte(buf.String()), 0644); err != nil {
		return fmt.Errorf("failed to write migrated history: %w", err)
	}
	if err := os.Rename(flat, flat+".migrated"); err != nil {
		return fmt.Errorf("failed to rename migrated session file: %w", err)
	}
	return nil
}
