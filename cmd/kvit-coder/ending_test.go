package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/kvit-s/kvit-coder/internal/agent"
	"github.com/kvit-s/kvit-coder/internal/config"
	"github.com/kvit-s/kvit-coder/internal/update"
)

// These tests run the headless command itself, `kvit-coder -p`, against the
// stand-in endpoint the ACP tests use, and read what a caller reads: the exit
// status, the last line of stderr and stdout. The test binary runs main when
// KVIT_CODER_RUN_MAIN is set (TestMain), so no separate build is needed.

func TestMain(m *testing.M) {
	if os.Getenv("KVIT_CODER_RUN_MAIN") == "1" {
		// Tests of `kvit-coder update` point it at a stand-in for GitHub's
		// release pages, and give the build the version a test binary lacks.
		// These variables mean nothing to a real build.
		if base := os.Getenv("KVIT_CODER_TEST_RELEASES"); base != "" {
			update.UseReleaseServer(base)
		}
		if v := os.Getenv("KVIT_CODER_TEST_VERSION"); v != "" {
			version = v
		}
		// The arguments after "--" are the command's own.
		for i, a := range os.Args {
			if a == "--" {
				os.Args = append([]string{os.Args[0]}, os.Args[i+1:]...)
				break
			}
		}
		main()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// headlessRun is what a caller of one `kvit-coder -p` run sees.
type headlessRun struct {
	code           int
	stdout, stderr string
}

func (r headlessRun) lastLine() string {
	lines := strings.Split(strings.TrimRight(r.stderr, "\n"), "\n")
	return lines[len(lines)-1]
}

func runHeadless(t *testing.T, f *acpFixture, args ...string) headlessRun {
	t.Helper()
	cmd := exec.Command(os.Args[0], append([]string{"-test.run=^$", "--", "-config", f.config, "-log", ""}, args...)...)
	cmd.Dir = f.workspace
	cmd.Env = append(os.Environ(), "KVIT_CODER_RUN_MAIN=1", "HOME="+f.home, "KVIT_CODER_CONFIG=")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	run := headlessRun{stdout: stdout.String(), stderr: stderr.String()}
	var exitErr *exec.ExitError
	switch {
	case errors.As(err, &exitErr):
		run.code = exitErr.ExitCode()
	case err != nil:
		t.Fatalf("running kvit-coder: %v", err)
	}
	return run
}

func (e *scriptedEndpoint) requestCount() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.requests)
}

// lastUserText is the text of the last user message in the n-th request.
func (e *scriptedEndpoint) lastUserText(n int) string {
	e.mu.Lock()
	defer e.mu.Unlock()
	msgs, _ := e.requests[n]["messages"].([]any)
	for i := len(msgs) - 1; i >= 0; i-- {
		m, _ := msgs[i].(map[string]any)
		if m["role"] == "user" {
			text, _ := m["content"].(string)
			return text
		}
	}
	return ""
}

// The case the request was written for: the model first says what it will do
// next and stops, then writes the call out as text, then makes it. The turn
// goes on to the real call and finishes on the answer.
func TestHeadlessTurnGoesOnPastAnAnnouncementAndACallWrittenAsText(t *testing.T) {
	f := newACPFixture(t, "")
	f.write(t, "notes.txt", "the launch code is 1234\n")
	f.endpoint.script(
		textReply("The notes are in place — reading them next.⁶"),
		textReply("Reading them now.\n<function_calls>\n<invoke name=\"Read\">\n<parameter name=\"path\">notes.txt</parameter>\n</invoke>\n</function_calls>"),
		toolReply("call_read", "Read", map[string]any{"path": "notes.txt"}),
		textReply("The launch code is 1234."),
	)

	run := runHeadless(t, f, "-s", "goes-on", "-p", "What is the launch code in notes.txt?")

	if run.code != 0 {
		t.Fatalf("exit status %d, want 0\nstderr:\n%s", run.code, run.stderr)
	}
	if got := run.lastLine(); got != "ended: answer" {
		t.Errorf("last line %q, want %q", got, "ended: answer")
	}
	if !strings.Contains(run.stdout, "1234") {
		t.Errorf("stdout does not have the answer:\n%s", run.stdout)
	}
	if n := f.endpoint.requestCount(); n != 4 {
		t.Fatalf("%d requests, want 4", n)
	}
	if got := f.endpoint.lastUserText(1); !strings.Contains(got, "said what you will do next but made no tool call") {
		t.Errorf("the second request does not tell the model to go on: %q", got)
	}
	if got := f.endpoint.lastUserText(2); !strings.Contains(got, "wrote a tool call out as text") {
		t.Errorf("the third request does not say the call was text: %q", got)
	}
	// The real call ran: its result is in the request that got the answer.
	last := f.endpoint.lastRequest()
	data, _ := json.Marshal(last["messages"])
	if !strings.Contains(string(data), "launch code is 1234") {
		t.Error("the Read call's result is not in the last request")
	}
}

// A model that keeps replying with text is told to go on three times, and the
// run then ends with exit status 3 and a last line saying why.
func TestHeadlessTurnThatNeverCallsEndsUnfinished(t *testing.T) {
	f := newACPFixture(t, "")
	for range 4 {
		f.endpoint.script(textReply("Working through the remaining blocks — nearly finished with the evidence pass."))
	}

	run := runHeadless(t, f, "-s", "unfinished", "-p", "Write the report.")

	if run.code != exitUnfinished {
		t.Fatalf("exit status %d, want %d\nstderr:\n%s", run.code, exitUnfinished, run.stderr)
	}
	want := "ended: unfinished (no tool call after 3 nudges: says what it will do next)"
	if got := run.lastLine(); got != want {
		t.Errorf("last line %q, want %q", got, want)
	}
	if n := f.endpoint.requestCount(); n != 4 {
		t.Errorf("%d requests, want 4: the first reply and one after each of 3 nudges", n)
	}
	// The session says so too, for the next turn's reader and for compaction.
	history, err := os.ReadFile(filepath.Join(f.home, ".kvit-coder", "sessions", "unfinished", "history.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(history), `"text":"ended before the work was done: no tool call after 3 nudges`) {
		t.Errorf("the history has no notice of the unfinished ending:\n%s", history)
	}
}

// When the last reply holds a call written as text, the ending says so, and
// --json carries it in its document instead of a line.
func TestHeadlessJSONSaysTheTurnEndedOnACallWrittenAsText(t *testing.T) {
	f := newACPFixture(t, "agent:\n  unfinished_nudges: 1\n")
	for range 2 {
		f.endpoint.script(textReply("Pulling the lists. to=default.Shell <atem:function_calls>"))
	}

	run := runHeadless(t, f, "-s", "as-text", "--json", "-p", "List the tasks.")

	if run.code != exitUnfinished {
		t.Fatalf("exit status %d, want %d\nstderr:\n%s", run.code, exitUnfinished, run.stderr)
	}
	if strings.Contains(run.stderr, "ended:") {
		t.Errorf("--json printed the ending line on stderr:\n%s", run.stderr)
	}
	var doc struct {
		Stats struct {
			Ended       string `json:"ended"`
			EndedDetail string `json:"ended_detail"`
		} `json:"stats"`
	}
	if err := json.Unmarshal([]byte(run.stdout), &doc); err != nil {
		t.Fatalf("stdout is not one JSON document: %v\n%s", err, run.stdout)
	}
	if doc.Stats.Ended != "tool-call-as-text" || doc.Stats.EndedDetail != "no tool call after 1 nudges: tool call written as text" {
		t.Errorf("ended %q (%q)", doc.Stats.Ended, doc.Stats.EndedDetail)
	}
}

func TestExitCodeForEachEnding(t *testing.T) {
	for ending, want := range map[agent.Ending]int{
		agent.EndAnswer:         0,
		agent.EndReport:         0,
		agent.EndCancelled:      0,
		agent.EndTimedOut:       0,
		agent.EndFailed:         1,
		agent.EndUnfinished:     3,
		agent.EndToolCallAsText: 3,
		agent.EndBudget:         3,
	} {
		if got := exitCodeFor(ending); got != want {
			t.Errorf("exitCodeFor(%s) = %d, want %d", ending, got, want)
		}
	}
}

func TestEndingLine(t *testing.T) {
	if got := endingLine(agent.EndAnswer, ""); got != "ended: answer" {
		t.Errorf("got %q", got)
	}
	if got := endingLine(agent.EndBudget, "50 iterations"); got != "ended: budget (50 iterations)" {
		t.Errorf("got %q", got)
	}
	// Under kvit-coder-ui only a turn that stopped early says so; --json never
	// prints the line.
	if showEndingLine(agent.EndAnswer, false, true) || !showEndingLine(agent.EndUnfinished, false, true) {
		t.Error("under the front end only an unfinished turn should print the line")
	}
	if showEndingLine(agent.EndUnfinished, true, false) {
		t.Error("--json should not print the line")
	}
}

func TestProjectInstructionsFlags(t *testing.T) {
	dir := t.TempDir()
	other := filepath.Join(dir, "WRITE-UP.md")
	if err := os.WriteFile(other, []byte("write-up rules\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg := &config.Config{}
	if err := applyProjectInstructionsFlags(cfg, "", true, dir); err != nil {
		t.Fatal(err)
	}
	if cfg.Agent.ProjectInstructions.IsEnabled() {
		t.Error("--no-project-instructions left them on")
	}

	cfg = &config.Config{}
	off := false
	cfg.Agent.ProjectInstructions.Enabled = &off
	if err := applyProjectInstructionsFlags(cfg, "WRITE-UP.md", false, dir); err != nil {
		t.Fatal(err)
	}
	if !cfg.Agent.ProjectInstructions.IsEnabled() || cfg.Agent.ProjectInstructions.Path != other {
		t.Errorf("--project-instructions gave enabled=%v path=%q", cfg.Agent.ProjectInstructions.IsEnabled(), cfg.Agent.ProjectInstructions.Path)
	}

	if err := applyProjectInstructionsFlags(&config.Config{}, "MISSING.md", false, dir); err == nil {
		t.Error("a named file that does not exist was accepted")
	}
	if err := applyProjectInstructionsFlags(&config.Config{}, "WRITE-UP.md", true, dir); err == nil {
		t.Error("both flags together were accepted")
	}
}

// A run started where CLAUDE.md is large can leave it out, or read another
// file, without touching the config: the first request carries what was asked.
func TestHeadlessRunChoosesItsProjectInstructions(t *testing.T) {
	f := newACPFixture(t, "")
	f.write(t, "CLAUDE.md", "developer instructions\n")
	f.write(t, "WRITE-UP.md", "write-up rules\n")

	for _, c := range []struct {
		args       []string
		want, deny string
	}{
		{nil, "developer instructions", "write-up rules"},
		{[]string{"--no-project-instructions"}, "", "developer instructions"},
		{[]string{"--project-instructions", "WRITE-UP.md"}, "write-up rules", "developer instructions"},
	} {
		f.endpoint.script(textReply("Done."))
		before := f.endpoint.requestCount()
		run := runHeadless(t, f, append(c.args, "-p", "Say done.")...)
		if run.code != 0 {
			t.Fatalf("%v: exit status %d\n%s", c.args, run.code, run.stderr)
		}
		first := f.endpoint.lastUserText(before)
		if c.want != "" && !strings.Contains(first, c.want) {
			t.Errorf("%v: the prompt does not have %q: %q", c.args, c.want, first)
		}
		if strings.Contains(first, c.deny) {
			t.Errorf("%v: the prompt has %q: %q", c.args, c.deny, first)
		}
	}
}

// A headless run in a project with only an AGENTS.md follows that file, and
// --no-project-instructions leaves it out like any other.
func TestHeadlessRunReadsAgentsMD(t *testing.T) {
	f := newACPFixture(t, "")
	f.write(t, "AGENTS.md", "shared agent instructions\n")

	for _, c := range []struct {
		args []string
		want bool
	}{
		{nil, true},
		{[]string{"--no-project-instructions"}, false},
	} {
		f.endpoint.script(textReply("Done."))
		before := f.endpoint.requestCount()
		run := runHeadless(t, f, append(c.args, "-p", "Say done.")...)
		if run.code != 0 {
			t.Fatalf("%v: exit status %d\n%s", c.args, run.code, run.stderr)
		}
		first := f.endpoint.lastUserText(before)
		if got := strings.Contains(first, "shared agent instructions"); got != c.want {
			t.Errorf("%v: AGENTS.md in the prompt = %v, want %v: %q", c.args, got, c.want, first)
		}
	}
}

// A headless run sends the file its CLAUDE.md points to, and says which one it
// left out, under --yolo as well.
func TestHeadlessRunFollowsInstructionReferences(t *testing.T) {
	f := newACPFixture(t, "")
	f.write(t, "CLAUDE.md", "@AGENTS.md\n@../outside.md\n")
	f.write(t, "AGENTS.md", "shared agent instructions\n")
	f.write(t, "../outside.md", "private text\n")

	f.endpoint.script(textReply("Done."))
	run := runHeadless(t, f, "--yolo", "-p", "Say done.")
	if run.code != 0 {
		t.Fatalf("exit status %d\n%s", run.code, run.stderr)
	}
	first := f.endpoint.lastUserText(0)
	if !strings.Contains(first, "shared agent instructions") || !strings.HasSuffix(first, "Say done.") {
		t.Errorf("the prompt does not have AGENTS.md before the request: %q", first)
	}
	if strings.Contains(first, "private text") {
		t.Errorf("the prompt has a file from outside the project: %q", first)
	}
	if !strings.Contains(run.stderr, "@../outside.md in CLAUDE.md was not loaded") {
		t.Errorf("nothing said the file was left out:\n%s", run.stderr)
	}
}

// systemText is the system message of the n-th request.
func (e *scriptedEndpoint) systemText(n int) string {
	e.mu.Lock()
	defer e.mu.Unlock()
	msgs, _ := e.requests[n]["messages"].([]any)
	for _, raw := range msgs {
		m, _ := raw.(map[string]any)
		if m["role"] == "system" {
			text, _ := m["content"].(string)
			return text
		}
	}
	return ""
}

// The replies that ended write-ups on 10 December 2026, as the stand-in model
// sends them under --until-done: words after the last sentence in another
// script, the model's planning with commands as plain lines, then a reply that
// reads as a finished answer. None ends the turn; Finish does, with exit
// status 0, and its summary is the answer on stdout.
func TestHeadlessUntilDoneEndsOnlyOnFinish(t *testing.T) {
	f := newACPFixture(t, "")
	f.write(t, "notes.txt", "the launch code is 1234\n")
	f.endpoint.script(
		textReply("I’ve mapped the day’s shape — from day-job checks to evening builds — now reading the detailed evidence for each block. یه لحظه."),
		textReply("Final command (assembled):\n\nexport PATH=\"/usr/bin:$PATH\"\nhead -c 2200 \"notes.txt\"\n\nGood. Emit."),
		toolReply("call_read", "Read", map[string]any{"path": "notes.txt"}),
		textReply("The launch code is 1234."),
		toolReply("call_finish", "Finish", map[string]any{"summary": "The launch code in notes.txt is 1234."}),
	)

	run := runHeadless(t, f, "-s", "until-done", "--until-done", "-p", "What is the launch code in notes.txt?")

	if run.code != 0 {
		t.Fatalf("exit status %d, want 0\nstderr:\n%s", run.code, run.stderr)
	}
	if got, want := run.lastLine(), "ended: report (Finish)"; got != want {
		t.Errorf("last line %q, want %q", got, want)
	}
	if !strings.Contains(run.stdout, "The launch code in notes.txt is 1234.") {
		t.Errorf("stdout does not have Finish's summary:\n%s", run.stdout)
	}
	if n := f.endpoint.requestCount(); n != 5 {
		t.Fatalf("%d requests, want 5\nstderr:\n%s", n, run.stderr)
	}
	for _, n := range []int{1, 2, 4} {
		if got := f.endpoint.lastUserText(n); !strings.Contains(got, "This turn ends only when you call Finish") {
			t.Errorf("request %d does not tell the model to go on or call Finish: %q", n, got)
		}
	}
	if got := f.endpoint.lastUserText(2); !strings.Contains(got, "wrote a tool call out as text") {
		t.Errorf("the third request does not say the commands were text: %q", got)
	}
	// What the model is told at the start: Finish among the tools, and the
	// rule in the system prompt.
	first := f.endpoint.requests[0]
	if names := requestedToolNames(first); !slices.Contains(names, "Finish") {
		t.Errorf("Finish is not among the tools: %v", names)
	}
	sys := f.endpoint.systemText(0)
	if !strings.Contains(sys, "Your turn ends only when you call Finish") ||
		strings.Contains(sys, "A reply with no tool call ends your turn") {
		t.Errorf("the system prompt does not say the turn ends on Finish")
	}
	if !strings.Contains(sys, "### Finish") || !strings.Contains(sys, "after 4 such replies in a row") {
		t.Errorf("the system prompt has no Finish section")
	}
}

// Without Finish the run ends unfinished, with exit status 3, even when every
// reply reads as an answer; the session records the ending.
func TestHeadlessUntilDoneWithoutFinishExitsThree(t *testing.T) {
	f := newACPFixture(t, "")
	for range 4 {
		f.endpoint.script(textReply("Done — the report is written to reports/2026-12-08/report.md."))
	}

	run := runHeadless(t, f, "-s", "no-finish", "--until-done", "-p", "Write the report.")

	if run.code != exitUnfinished {
		t.Fatalf("exit status %d, want %d\nstderr:\n%s", run.code, exitUnfinished, run.stderr)
	}
	if got, want := run.lastLine(), "ended: unfinished (no Finish call after 3 nudges: reads as an answer)"; got != want {
		t.Errorf("last line %q, want %q", got, want)
	}
	if n := f.endpoint.requestCount(); n != 4 {
		t.Errorf("%d requests, want 4", n)
	}
	history, err := os.ReadFile(filepath.Join(f.home, ".kvit-coder", "sessions", "no-finish", "history.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(history), `ended before the work was done: no Finish call after 3 nudges`) {
		t.Errorf("the history has no notice of the unfinished ending")
	}
}

// Without --until-done there is no Finish tool and the system prompt keeps its
// usual rule, so a caller that does not ask gets the run it had.
func TestHeadlessWithoutUntilDoneHasNoFinish(t *testing.T) {
	f := newACPFixture(t, "")
	f.endpoint.script(textReply("Done."))

	run := runHeadless(t, f, "-p", "Say done.")

	if run.code != 0 {
		t.Fatalf("exit status %d\n%s", run.code, run.stderr)
	}
	if names := requestedToolNames(f.endpoint.requests[0]); slices.Contains(names, "Finish") {
		t.Errorf("Finish is among the tools without --until-done: %v", names)
	}
}

func TestHeadlessUntilDoneRefusesStructured(t *testing.T) {
	f := newACPFixture(t, "")
	run := runHeadless(t, f, "--until-done", "--structured", "-p", "Say done.")
	if run.code != 2 || !strings.Contains(run.stderr, "--until-done cannot be used with --structured") {
		t.Errorf("exit status %d, stderr:\n%s", run.code, run.stderr)
	}
	if n := f.endpoint.requestCount(); n != 0 {
		t.Errorf("%d requests, want none", n)
	}
}
