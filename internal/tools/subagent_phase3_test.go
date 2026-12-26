package tools

// Phase-3 tests (spec/subagents.md 5.6, phased plan in 8.3): spawn/collect
// split, max_concurrent at spawn time, per-handle isolation and results.
// Each test asserts one thing; a gate stub holds children "running" until
// the test lets them finish, so no wall-clock parallelism is asserted.

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/kvit-s/kvit-coder/internal/config"
	"github.com/kvit-s/kvit-coder/internal/llm"
)

// gateStubRunner is a SubRunner whose children stay running until released,
// like a real child loop that has not answered yet. One release channel per
// description lets a test finish children independently; fail marks
// descriptions that error instead of answering.
type gateStubRunner struct {
	mu       sync.Mutex
	release  map[string]chan struct{}
	fail     map[string]bool
	started  []SubagentRunParams
	maxIters map[string]int
}

func newGateStubRunner() *gateStubRunner {
	return &gateStubRunner{
		release:  make(map[string]chan struct{}),
		fail:     make(map[string]bool),
		maxIters: make(map[string]int),
	}
}

func (g *gateStubRunner) gateFor(desc string) chan struct{} {
	g.mu.Lock()
	defer g.mu.Unlock()
	ch, ok := g.release[desc]
	if !ok {
		ch = make(chan struct{})
		g.release[desc] = ch
	}
	return ch
}

func (g *gateStubRunner) releaseDesc(desc string) {
	// The channel gateFor returns is the one a child waits on, whether the
	// child has reached it yet or not.
	ch := g.gateFor(desc)
	g.mu.Lock()
	defer g.mu.Unlock()
	select {
	case <-ch: // already closed
	default:
		close(ch)
	}
}

func (g *gateStubRunner) RunSubagent(_ context.Context, p SubagentRunParams) (SubagentRunResult, error) {
	_, res, err := g.StartSubagent(context.Background(), p)
	return res, err
}

func (g *gateStubRunner) StartSubagent(ctx context.Context, p SubagentRunParams) (*SubagentSession, SubagentRunResult, error) {
	g.mu.Lock()
	g.started = append(g.started, p)
	g.maxIters[p.Description] = p.MaxIters
	fail := g.fail[p.Description]
	g.mu.Unlock()
	if fail {
		return nil, SubagentRunResult{}, fmt.Errorf("boom %s", p.Description)
	}
	select {
	case <-g.gateFor(p.Description):
	case <-ctx.Done():
		return nil, SubagentRunResult{}, ctx.Err()
	}
	return NewSubagentSession(nil), SubagentRunResult{
		Text:             "result " + p.Description,
		Model:            "m",
		Iterations:       2,
		PromptTokens:     10,
		CompletionTokens: 20,
	}, nil
}

func (g *gateStubRunner) ContinueSubagent(_ context.Context, _ *SubagentSession, _ string) (SubagentRunResult, error) {
	return SubagentRunResult{Text: "", Model: "m"}, nil
}

// phase3Fixture wires a SubagentTool (with runner + registry) and its five
// collect tools, all sharing the one pool.
func phase3Fixture(t *testing.T, cfg *config.Config, runner SubRunner) (*SubagentTool, *Registry) {
	t.Helper()
	if cfg.Workspace.Root == "" {
		cfg.Workspace.Root = t.TempDir()
	}
	if cfg.Tools.SafetyConfirmations == nil {
		cfg.Tools.SafetyConfirmations = map[string]config.SafetyConfirmation{}
	}
	parentCtx := NewToolContext()
	tempMgr := NewTempFileManager(t.TempDir())
	parentReg := testParentRegistry(t, cfg, parentCtx, tempMgr)
	tool := NewSubagentTool(cfg, parentCtx, tempMgr)
	tool.SetRegistry(parentReg)
	tool.SetRunner(runner)
	reg := NewRegistry()
	reg.Enable(tool)
	reg.Enable(NewSubagentStartTool(tool))
	reg.Enable(NewSubagentStatusTool(tool))
	reg.Enable(NewSubagentOutputTool(tool))
	reg.Enable(NewSubagentWaitTool(tool))
	reg.Enable(NewSubagentKillTool(tool))
	return tool, reg
}

func startChild(t *testing.T, reg *Registry, desc, prompt string) string {
	t.Helper()
	tool := reg.Get("Subagent.start")
	res, err := tool.Call(context.Background(), mustJSON(map[string]any{
		"description": desc, "prompt": prompt,
	}))
	if err != nil {
		t.Fatalf("start %s: %v", desc, err)
	}
	m, ok := res.(map[string]any)
	if !ok {
		t.Fatalf("start result type %T", res)
	}
	handle, _ := m["handle"].(string)
	if handle == "" {
		t.Fatalf("start %s returned no handle: %v", desc, res)
	}
	if m["status"] != subagentRunning {
		t.Fatalf("start %s status %v, want running", desc, m["status"])
	}
	return handle
}

func collectChild(t *testing.T, reg *Registry, handle string) *SubagentCallResult {
	t.Helper()
	// Wait first, the way a model should: release only unblocks the child,
	// and the background goroutine still needs a scheduling moment.
	if _, err := reg.Get("Subagent.wait").Call(context.Background(),
		mustJSON(map[string]any{"handle": handle, "timeout_s": 30})); err != nil {
		t.Fatalf("wait %s: %v", handle, err)
	}
	tool := reg.Get("Subagent.output")
	res, err := tool.Call(context.Background(), mustJSON(map[string]any{"handle": handle}))
	if err != nil {
		t.Fatalf("output %s: %v", handle, err)
	}
	out, ok := res.(*SubagentCallResult)
	if !ok {
		t.Fatalf("output type %T, want *SubagentCallResult", res)
	}
	return out
}

func TestSubagentStartReturnsHandleWhileRunning(t *testing.T) {
	cfg := &config.Config{}
	gate := newGateStubRunner()
	_, reg := phase3Fixture(t, cfg, gate)
	started := time.Now()
	h := startChild(t, reg, "slow task", "take your time")
	if elapsed := time.Since(started); elapsed > 5*time.Second {
		t.Errorf("spawn took %v; spawning must return before any LLM call", elapsed)
	}
	st, err := reg.Get("Subagent.status").Call(context.Background(), mustJSON(map[string]any{"handle": h}))
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	if m := st.(map[string]any); m["status"] != subagentRunning || m["done"] != false {
		t.Errorf("status %+v, want running/not-done", m)
	}
	gate.releaseDesc("slow task")
	out := collectChild(t, reg, h)
	if !strings.Contains(out.Result, "result slow task") {
		t.Errorf("result %q, want the child's summary", out.Result)
	}
}

func TestSubagentMaxConcurrentEnforcedAtSpawn(t *testing.T) {
	cfg := &config.Config{}
	cfg.Tools.Subagent.MaxConcurrent = 2
	gate := newGateStubRunner()
	_, reg := phase3Fixture(t, cfg, gate)
	a := startChild(t, reg, "task A", "work")
	b := startChild(t, reg, "task B", "work")

	_, err := reg.Get("Subagent.start").Call(context.Background(), mustJSON(map[string]any{
		"description": "task C", "prompt": "work",
	}))
	if err == nil {
		t.Fatal("third spawn with max_concurrent=2 succeeded, want fail-closed")
	}
	if !IsBacktrackable(err) {
		t.Errorf("cap error %v is not backtrackable (semantic)", err)
	}
	if !strings.Contains(err.Error(), "max_concurrent=2") {
		t.Errorf("cap error %q does not name the cap", err.Error())
	}

	// Killing one frees its permit; the next spawn succeeds.
	if _, err := reg.Get("Subagent.kill").Call(context.Background(), mustJSON(map[string]any{"handle": a})); err != nil {
		t.Fatalf("kill: %v", err)
	}
	c := startChild(t, reg, "task C", "work")

	gate.releaseDesc("task B")
	gate.releaseDesc("task C")
	_ = b
	out := collectChild(t, reg, c)
	if !strings.Contains(out.Result, "result task C") {
		t.Errorf("result %q", out.Result)
	}
}

func TestSubagentChildrenIsolated(t *testing.T) {
	cfg := &config.Config{}
	gate := newGateStubRunner()
	tool, reg := phase3Fixture(t, cfg, gate)
	_ = tool
	a := startChild(t, reg, "task A", "work")
	b := startChild(t, reg, "task B", "work")

	tool.poolMu.Lock()
	ha, hb := tool.handles[a], tool.handles[b]
	tool.poolMu.Unlock()
	if ha == nil || hb == nil {
		t.Fatal("handles not in pool")
	}
	if ha.prep.childCtx == hb.prep.childCtx {
		t.Error("two children share one ToolContext")
	}
	if ha.prep.childReg == hb.prep.childReg {
		t.Error("two children share one Registry")
	}
	for _, h := range []*subagentChild{ha, hb} {
		for _, absent := range []string{"Subagent", "Subagent.start", "Subagent.status",
			"Subagent.output", "Subagent.wait", "Subagent.kill", "Question", "Report"} {
			if h.prep.childReg.Get(absent) != nil {
				t.Errorf("child handle carries excluded tool %q (no nesting)", absent)
			}
		}
		if !h.prep.childCtx.IsSubagentChild() {
			t.Error("child context not marked")
		}
	}

	gate.releaseDesc("task A")
	gate.releaseDesc("task B")
	collectChild(t, reg, a)
	collectChild(t, reg, b)
}

func TestSubagentSiblingFailureIsolated(t *testing.T) {
	// The phase-3 stress case at small N: several scripted children, one
	// failure, every sibling result intact.
	cfg := &config.Config{}
	gate := newGateStubRunner()
	gate.mu.Lock()
	gate.fail["task C"] = true
	gate.mu.Unlock()
	_, reg := phase3Fixture(t, cfg, gate)
	handles := map[string]string{}
	for _, desc := range []string{"task A", "task B", "task C", "task D", "task E"} {
		handles[desc] = startChild(t, reg, desc, "work")
	}
	for _, desc := range []string{"task A", "task B", "task D", "task E"} {
		gate.releaseDesc(desc)
	}
	for _, desc := range []string{"task A", "task B", "task D", "task E"} {
		out := collectChild(t, reg, handles[desc])
		if !strings.Contains(out.Result, "result "+desc) {
			t.Errorf("%s result %q, want intact sibling summary", desc, out.Result)
		}
		if out.ChildStats() == nil || out.ChildStats().TotalPromptTokens != 10 {
			t.Errorf("%s stats %+v, want folded child ledger on collect", desc, out.ChildStats())
		}
	}
	// Nothing holds task C back, but its goroutine may not have run yet.
	_, err := reg.Get("Subagent.output").Call(context.Background(),
		mustJSON(map[string]any{"handle": handles["task C"], "wait": true, "timeout_s": 30}))
	if err == nil {
		t.Fatal("failed child collected without error")
	}
	if IsBacktrackable(err) {
		t.Errorf("child failure %v is semantic; a failed run is a runtime error", err)
	}
	if !strings.Contains(err.Error(), "boom task C") {
		t.Errorf("child failure %q lost its cause", err.Error())
	}
}

func TestSubagentBudgetsSnapshottedAtSpawn(t *testing.T) {
	// Over-admission is bounded by max_concurrent, not by partitioning:
	// each child snapshots the parent's remaining iterations at spawn.
	cfg := &config.Config{}
	gate := newGateStubRunner()
	tool, reg := phase3Fixture(t, cfg, gate)
	tool.SetParentRemaining(7)
	a := startChild(t, reg, "task A", "work")
	tool.SetParentRemaining(2)
	b := startChild(t, reg, "task B", "work")
	// Spawns return before their goroutines record params; poll.
	deadline := time.Now().Add(10 * time.Second)
	var ga, gb int
	for {
		gate.mu.Lock()
		ga, gb = gate.maxIters["task A"], gate.maxIters["task B"]
		n := len(gate.maxIters)
		gate.mu.Unlock()
		if n == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("only %d children recorded their budgets", n)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if ga != 7 || gb != 2 {
		t.Errorf("spawned budgets A=%d B=%d, want snapshots 7 and 2", ga, gb)
	}
	gate.releaseDesc("task A")
	gate.releaseDesc("task B")
	collectChild(t, reg, a)
	collectChild(t, reg, b)
}

func TestSubagentKillIsolatesSiblings(t *testing.T) {
	cfg := &config.Config{}
	gate := newGateStubRunner()
	_, reg := phase3Fixture(t, cfg, gate)
	a := startChild(t, reg, "task A", "work")
	b := startChild(t, reg, "task B", "work")

	killRes, err := reg.Get("Subagent.kill").Call(context.Background(), mustJSON(map[string]any{"handle": a}))
	if err != nil {
		t.Fatalf("kill: %v", err)
	}
	if m := killRes.(map[string]any); m["status"] != subagentKilled {
		t.Errorf("kill status %+v, want killed", m)
	}
	// The sibling is untouched and still running.
	st, err := reg.Get("Subagent.status").Call(context.Background(), mustJSON(map[string]any{"handle": b}))
	if err != nil {
		t.Fatalf("sibling status: %v", err)
	}
	if m := st.(map[string]any); m["status"] != subagentRunning {
		t.Errorf("sibling status %+v, want still running", m)
	}

	// Killing a finished handle is a no-op reporting its state.
	gate.releaseDesc("task B")
	collectChild(t, reg, b)
	again, err := reg.Get("Subagent.kill").Call(context.Background(), mustJSON(map[string]any{"handle": b}))
	if err != nil {
		t.Fatalf("second kill: %v", err)
	}
	if m := again.(map[string]any); m["status"] != subagentDone {
		t.Errorf("kill of finished handle %+v, want done", m)
	}

	// The killed handle collects a labeled partial result, not an error.
	out, err := reg.Get("Subagent.output").Call(context.Background(), mustJSON(map[string]any{"handle": a}))
	if err != nil {
		t.Fatalf("output after kill: %v (want labeled partial, not error)", err)
	}
	got := out.(*SubagentCallResult)
	if !got.Killed || !strings.Contains(got.Result, "[killed:") {
		t.Errorf("killed result %+v lacks the killed flag/label", got)
	}
}

// At the turn's end the children still running are ended: each is asked to stop
// and has the grace to do so, and is then cancelled. One that had finished is
// left as it is, and none counts against the next turn's limit.
func TestSubagentStopChildren(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cfg := &config.Config{}
		gate := newGateStubRunner()
		tool, reg := phase3Fixture(t, cfg, gate)
		done := startChild(t, reg, "task done", "work")
		gate.releaseDesc("task done")
		collectChild(t, reg, done)
		startChild(t, reg, "task B", "work")
		time.Sleep(time.Second)
		startChild(t, reg, "task A", "work")
		synctest.Wait()

		// Task B stops when asked; the stub does not heed the asking, so task A
		// is only ended by being cancelled.
		go func() {
			for _, p := range gate.started {
				if p.Description == "task B" {
					<-p.Stop
					gate.releaseDesc("task B")
				}
			}
		}()
		began := time.Now()
		stopped := tool.StopChildren(20 * time.Second)
		if got := fmt.Sprint(stopped); got != "[task B task A]" {
			t.Errorf("stopped %s, want task B and task A in the order they began", got)
		}
		if took := time.Since(began); took != 20*time.Second {
			t.Errorf("it took %v, want the 20s of grace", took)
		}
		tool.poolMu.Lock()
		running := tool.running
		tool.poolMu.Unlock()
		if running != 0 {
			t.Errorf("%d children still count as running", running)
		}
		if again := tool.StopChildren(time.Hour); again != nil {
			t.Errorf("a second call stopped %v", again)
		}
	})
}

// What a stopped child had changed is said the way the model names files, up to
// ten of them, and commands are mentioned because what they changed is not
// known. Killing one hands its changes to the parent, whether or not its result
// is read, once: a file read again since may be edited.
func TestSubagentStoppedSaysWhatItChanged(t *testing.T) {
	cfg := &config.Config{}
	gate := newGateStubRunner()
	tool, reg := phase3Fixture(t, cfg, gate)
	root := cfg.Workspace.Root
	in := func(names ...string) (paths []string) {
		for _, name := range names {
			paths = append(paths, filepath.Join(root, name))
		}
		return paths
	}
	var many []string
	for i := range 12 {
		many = append(many, fmt.Sprintf("f%02d", i))
	}
	outside := filepath.Join(t.TempDir(), "other.go")
	for _, tc := range []struct {
		name     string
		wrote    []string
		commands int
		want     string
	}{
		{name: "nothing"},
		{"one file twice", append(in("a/b.go"), in("a/b.go")...), 0, "it had changed a/b.go"},
		{"files", append(in("b.go", "a.go"), outside), 0, "a.go, b.go and "},
		{"many files", in(many...), 0, "it had changed f00, f01, f02, f03, f04, f05, f06, f07, f08, f09 and 2 more files"},
		{"a command", nil, 1, "it had run commands that may have changed files"},
		{"both", in("a.go"), 2, "it had changed a.go, and run commands that may have changed others"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, how := range []string{"killed", "at the turn's end"} {
				tool.toolCtx = NewToolContext()
				desc := tc.name + " " + how
				handle := startChild(t, reg, desc, "work")
				child := tool.children()[len(tool.children())-1].prep.childCtx
				for _, path := range tc.wrote {
					child.RecordEditedPath(path)
				}
				for range tc.commands {
					child.NoteWork()
				}
				said := ""
				if how == "killed" {
					out, err := reg.Get("Subagent.kill").Call(context.Background(), mustJSON(map[string]any{"handle": handle}))
					if err != nil {
						t.Fatal(err)
					}
					said, _ = out.(map[string]any)["changed"].(string)
				} else {
					said = strings.Join(tool.StopChildren(0), "; ")
				}
				if tc.want == "" {
					if want := map[string]string{"killed": "", "at the turn's end": desc}[how]; said != want {
						t.Errorf("%s: it said %q, want %q", how, said, want)
					}
				} else if !strings.Contains(said, tc.want) {
					t.Errorf("%s: it said %q, want %q in it", how, said, tc.want)
				}
				if how != "killed" {
					continue
				}
				if got := tool.toolCtx.WorkDone() > 0; got != (tc.want != "") {
					t.Errorf("the parent's turn counts the child's work: %v", got)
				}
				for _, path := range tc.wrote {
					if !tool.toolCtx.IsStalePath(path) {
						t.Errorf("the parent may edit %s without reading it again", path)
					}
				}
				for _, path := range tc.wrote {
					tool.toolCtx.ClearStalePath(path)
				}
				result := collectChild(t, reg, handle).Result
				if !strings.Contains(result, tc.want) || !strings.HasPrefix(result, "[killed: ") {
					t.Errorf("its result is %q, want %q in it", result, tc.want)
				}
				for _, path := range tc.wrote {
					if tool.toolCtx.IsStalePath(path) {
						t.Errorf("%s has to be read a second time", path)
					}
				}
			}
		})
	}
}

// A child that ran out of time or iterations was stopped too, waited for or not.
// One that finished says for itself what it did.
func TestSubagentAtALimitSaysWhatItChanged(t *testing.T) {
	for want, end := range map[string]SubagentRunResult{
		"[timed_out: ":        {Text: "so far", TimedOut: true},
		"[budget_exhausted: ": {Text: "so far", BudgetExhausted: true},
		"so far":              {Text: "so far"},
	} {
		cfg := &config.Config{}
		tool, reg := phase3Fixture(t, cfg, nil)
		tool.SetRunner(&stubSubRunner{fn: func(p SubagentRunParams) (SubagentRunResult, error) {
			p.ToolCtx.RecordEditedPath(filepath.Join(cfg.Workspace.Root, "a.go"))
			return end, nil
		}})
		waited, err := tool.Call(context.Background(), mustJSON(map[string]any{"description": "edit", "prompt": "work"}))
		if err != nil {
			t.Fatal(err)
		}
		for how, result := range map[string]string{
			"waited for":        waited.(*SubagentCallResult).Result,
			"in the background": collectChild(t, reg, startChild(t, reg, "edit", "work")).Result,
		} {
			said := strings.Contains(result, "\n[before it was stopped, it had changed a.go; that work may be half done]\nso far")
			if !strings.HasPrefix(result, want) || said != (want != "so far") {
				t.Errorf("%s, the result is %q", how, result)
			}
		}
	}
}

// A child that was stopped, at the turn's end or at its time limit, is not asked
// for what it still owes, and its result does not say that it was.
func TestStoppedSubagentGetsNoFollowUp(t *testing.T) {
	schema := map[string]any{"type": "object"}
	for _, tc := range []struct {
		name   string
		schema any
		want   string
	}{
		{"summary", nil, "[summary_missing: the child was stopped before it had written one]"},
		{"schema", schema, "[schema_unsatisfied: the child was stopped before a valid structured_output call; what follows is the partial summary]\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				cfg := &config.Config{}
				tool, reg := phase3Fixture(t, cfg, nil)
				limit := secondsToDuration(cfg.Tools.Subagent.ResolvedTimeoutS())
				stub := &stubSubRunner{startFn: func(p SubagentRunParams) (*SubagentSession, SubagentRunResult, error) {
					select {
					case <-p.Stop:
						return NewSubagentSession(nil), SubagentRunResult{}, nil
					case <-time.After(limit + time.Second):
						return NewSubagentSession(nil), SubagentRunResult{TimedOut: true}, nil
					}
				}}
				tool.SetRunner(stub)
				args := map[string]any{"description": "edit", "prompt": "work"}
				if tc.schema != nil {
					args["output_schema"] = tc.schema
				}
				waited, err := tool.Call(context.Background(), mustJSON(args))
				if err != nil {
					t.Fatal(err)
				}
				if got := waited.(*SubagentCallResult).Result; !strings.HasPrefix(got, "[timed_out: ") || !strings.HasSuffix(got, "\n"+tc.want) {
					t.Errorf("at its limit the result is %q, want %q at its end", got, tc.want)
				}
				spy := &reportSpy{}
				tool.SetReporter(func(string, string) SubagentReport { return spy })
				if _, err := reg.Get("Subagent.start").Call(WithCallID(context.Background(), "call_1"), mustJSON(args)); err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				tool.StopChildren(time.Second)
				if spy.result.Text != tc.want || fmt.Sprint(spy.endedStates()) != "[stopped]" {
					t.Errorf("at the turn's end it is reported %v with %q, want stopped with %q", spy.endedStates(), spy.result.Text, tc.want)
				}
				if stub.continues != 0 {
					t.Errorf("%d follow-ups were sent", stub.continues)
				}
			})
		})
	}
}

// A model about to end its turn is told of the children it has not heard from:
// of running ones twice in a row, and again once it has done something about
// one, and of a finished one it did not read once. Collected and killed children
// are not mentioned.
func TestSubagentBeforeEnd(t *testing.T) {
	cfg := &config.Config{}
	gate := newGateStubRunner()
	gate.fail["task F"] = true
	tool, reg := phase3Fixture(t, cfg, gate)
	lines := func() string {
		var out []string
		for _, line := range strings.Split(tool.toolCtx.Subagents().BeforeEnd(), "\n") {
			if rest, ok := strings.CutPrefix(line, "- "); ok {
				out = append(out, rest)
			}
		}
		return strings.Join(out, "; ")
	}
	expect := func(when, want string) {
		t.Helper()
		if got := lines(); got != want {
			t.Errorf("%s the model is told %q, want %q", when, got, want)
		}
	}
	call := func(name, handle string) {
		t.Helper()
		if _, err := reg.Get(name).Call(context.Background(), mustJSON(map[string]any{"handle": handle})); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	expect("with no children", "")

	a := startChild(t, reg, "task A", "work")
	expect("with one running", "sub1 (task A): still running")
	expect("a second time", "sub1 (task A): still running")
	expect("a third time", "")
	call("Subagent.status", a)
	expect("after asking after it", "sub1 (task A): still running")
	b := startChild(t, reg, "task B", "work")
	expect("with another", "sub1 (task A): still running; sub2 (task B): still running")
	call("Subagent.kill", b)
	expect("with that one killed", "sub1 (task A): still running")

	gate.releaseDesc("task A")
	call("Subagent.wait", a)
	expect("with it finished", "sub1 (task A): finished, its result not read")
	expect("the next time", "")
	f := startChild(t, reg, "task F", "work")
	call("Subagent.wait", f)
	expect("with one that failed", "sub1 (task A): finished, its result not read; sub3 (task F): failed, its error not read")
	collectChild(t, reg, a)
	expect("with the first read", "")

	if got := NewToolContext().Subagents().BeforeEnd(); got != "" {
		t.Errorf("a turn with no Subagent tool is told %q", got)
	}
}

// Report and Finish end a turn as a reply does, so they are refused with the
// same words, and taken once the subagent has been read. The refusal is not one
// of the report's failed attempts.
func TestReportAndFinishWaitForSubagents(t *testing.T) {
	for name, args := range map[string]string{
		"Finish": `{"summary":"Done."}`,
		"Report": validReportArgs,
	} {
		t.Run(name, func(t *testing.T) {
			cfg := &config.Config{}
			gate := newGateStubRunner()
			pool, reg := phase3Fixture(t, cfg, gate)
			var tool Tool = NewFinishTool(cfg, pool.toolCtx)
			if name == "Report" {
				tool = NewReportTool(cfg, pool.toolCtx)
			}
			ended := func() bool {
				_, finished := pool.toolCtx.Finished()
				return finished || pool.toolCtx.AcceptedReport() != nil
			}
			handle := startChild(t, reg, "task A", "work")
			_, err := tool.Call(context.Background(), json.RawMessage(args))
			if err == nil || !strings.Contains(err.Error(), "sub1 (task A): still running") || !strings.HasSuffix(err.Error(), "Then call "+name+" again.") {
				t.Errorf("with a subagent running it answered %v", err)
			}
			if ended() || pool.toolCtx.ReportRepairs() != 0 {
				t.Errorf("the turn ended: %v, failed attempts: %d", ended(), pool.toolCtx.ReportRepairs())
			}
			gate.releaseDesc("task A")
			collectChild(t, reg, handle)
			if _, err := tool.Call(context.Background(), json.RawMessage(args)); err != nil || !ended() {
				t.Errorf("once the subagent was read it answered %v", err)
			}
		})
	}
}

// What a child used is counted once: with its result when it is collected, and
// otherwise at the turn's end.
func TestSubagentUseIsCountedOnce(t *testing.T) {
	cfg := &config.Config{}
	gate := newGateStubRunner()
	tool, reg := phase3Fixture(t, cfg, gate)
	read := startChild(t, reg, "read", "work")
	unread := startChild(t, reg, "unread", "work")
	gate.releaseDesc("read")
	gate.releaseDesc("unread")
	if got := collectChild(t, reg, read).ChildStats(); got == nil || got.TotalPromptTokens != 10 {
		t.Errorf("the first result has %+v", got)
	}
	again := collectChild(t, reg, read)
	if got := again.ChildStats(); got != nil {
		t.Errorf("the second result has %+v to add again", got)
	}
	if again.Result != "result read" {
		t.Errorf("the second result is %q", again.Result)
	}
	if _, err := reg.Get("Subagent.wait").Call(context.Background(), mustJSON(map[string]any{"handle": unread})); err != nil {
		t.Fatal(err)
	}
	tool.StopChildren(0)
	if got := tool.UncollectedStats(); got.TotalPromptTokens != 10 || got.TotalCompletionTokens != 20 || got.Steps != 2 {
		t.Errorf("the turn's end counted %+v, want the unread child's 10 and 20 tokens", got)
	}
	if got := tool.UncollectedStats(); got.TotalPromptTokens != 0 {
		t.Errorf("a second look counted %+v", got)
	}
}

func TestSubagentOutputBeforeDone(t *testing.T) {
	cfg := &config.Config{}
	gate := newGateStubRunner()
	_, reg := phase3Fixture(t, cfg, gate)
	h := startChild(t, reg, "slow task", "work")

	_, err := reg.Get("Subagent.output").Call(context.Background(), mustJSON(map[string]any{"handle": h}))
	if err == nil {
		t.Fatal("output while running succeeded without wait, want fail-closed")
	}
	if !IsBacktrackable(err) {
		t.Errorf("still-running error %v is not backtrackable (semantic)", err)
	}

	// wait:true with a short timeout also fails closed, like Observe.wait's
	// max_wait — but as an error, since output owes a result shape.
	_, err = reg.Get("Subagent.output").Call(context.Background(),
		mustJSON(map[string]any{"handle": h, "wait": true, "timeout_s": 1}))
	if err == nil {
		t.Fatal("output wait timed out without error")
	}

	// Subagent.wait itself reports running on timeout rather than erroring.
	w, err := reg.Get("Subagent.wait").Call(context.Background(),
		mustJSON(map[string]any{"handle": h, "timeout_s": 1}))
	if err != nil {
		t.Fatalf("wait: %v", err)
	}
	if m := w.(map[string]any); m["done"] != false || m["status"] != subagentRunning {
		t.Errorf("wait timeout %+v, want running/not-done", m)
	}

	// wait:true with room collects once the child finishes.
	go func() {
		time.Sleep(100 * time.Millisecond)
		gate.releaseDesc("slow task")
	}()
	res, err := reg.Get("Subagent.output").Call(context.Background(),
		mustJSON(map[string]any{"handle": h, "wait": true, "timeout_s": 30}))
	if err != nil {
		t.Fatalf("output with wait: %v", err)
	}
	if out := res.(*SubagentCallResult); !strings.Contains(out.Result, "result slow task") {
		t.Errorf("result %q", out.Result)
	}
}

// A wait that names no time lasts 300 seconds however long the subagent itself
// may run, and says so when the subagent goes on after it.
func TestSubagentWaitWithoutATimeSaysHowLongItLasted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cfg := &config.Config{}
		cfg.Tools.Subagent.TimeoutS = 86400
		gate := newGateStubRunner()
		_, reg := phase3Fixture(t, cfg, gate)
		h := startChild(t, reg, "slow task", "work")

		start := time.Now()
		_, err := reg.Get("Subagent.output").Call(t.Context(), mustJSON(map[string]any{"handle": h, "wait": true}))
		if err == nil || !strings.Contains(err.Error(), "still running after 300s") {
			t.Errorf("output: %v, want still running after 300s", err)
		}
		w, err := reg.Get("Subagent.wait").Call(t.Context(), mustJSON(map[string]any{"handle": h}))
		if err != nil {
			t.Fatal(err)
		}
		if m := w.(map[string]any); m["done"] != false || m["timeout_s"] != 300 {
			t.Errorf("wait: %+v, want not done after 300s", m)
		}
		if waited := time.Since(start); waited != 600*time.Second {
			t.Errorf("the two waits took %s, want 10m", waited)
		}
		gate.releaseDesc("slow task")
		synctest.Wait()
	})
}

func TestSubagentBatchSpawnsOverlap(t *testing.T) {
	// No Batch carve-out in any phase: three cheap sequential spawns in one
	// Batch still yield three overlapping children.
	cfg := &config.Config{}
	cfg.Tools.Batch.Enabled = true
	gate := newGateStubRunner()
	_, reg := phase3Fixture(t, cfg, gate)
	batch := NewBatchTool(cfg)
	batch.SetRegistry(reg)
	batch.SetToolContext(NewToolContext())

	out, err := batch.Call(context.Background(), mustJSON(map[string]any{
		"calls": []any{
			map[string]any{"tool": "Subagent.start", "args": map[string]any{"description": "task A", "prompt": "work"}},
			map[string]any{"tool": "Subagent.start", "args": map[string]any{"description": "task B", "prompt": "work"}},
			map[string]any{"tool": "Subagent.start", "args": map[string]any{"description": "task C", "prompt": "work"}},
		},
	}))
	if err != nil {
		t.Fatalf("Batch: %v", err)
	}
	m := out.(map[string]any)
	results := m["results"].([]BatchResult)
	if len(results) != 3 {
		t.Fatalf("batch results %+v", results)
	}
	handles := make([]string, 0, 3)
	for i, r := range results {
		if !r.OK {
			t.Fatalf("spawn %d failed: %s", i, r.Error)
		}
		rm, ok := r.Result.(map[string]any)
		if !ok {
			t.Fatalf("spawn %d result type %T", i, r.Result)
		}
		h, _ := rm["handle"].(string)
		if h == "" {
			t.Fatalf("spawn %d has no handle: %v", i, r.Result)
		}
		handles = append(handles, h)
	}
	// Order preserved, and all three overlap: none finished yet. The
	// spawns return before their goroutines are scheduled, so poll.
	deadline := time.Now().Add(10 * time.Second)
	for {
		gate.mu.Lock()
		started := len(gate.started)
		gate.mu.Unlock()
		if started == 3 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("started %d children, want 3 overlapping", started)
		}
		time.Sleep(10 * time.Millisecond)
	}
	for _, h := range handles {
		st, err := reg.Get("Subagent.status").Call(context.Background(), mustJSON(map[string]any{"handle": h}))
		if err != nil {
			t.Fatal(err)
		}
		if m := st.(map[string]any); m["status"] != subagentRunning {
			t.Errorf("handle %s status %+v, want running (overlap)", h, m)
		}
	}
	for _, desc := range []string{"task A", "task B", "task C"} {
		gate.releaseDesc(desc)
	}
	for _, h := range handles {
		collectChild(t, reg, h)
	}
}

func TestSubagentChangeReportingOnCollect(t *testing.T) {
	// Spawn marks nothing; the first collect fires NoteChange and the
	// staleness handoff exactly once.
	cfg := &config.Config{}
	gate := &changeStubRunner{gateStubRunner: newGateStubRunner()}
	tool, reg := phase3Fixture(t, cfg, gate)
	parentCtx := tool.toolCtx
	h := startChild(t, reg, "edit task", "change a file")
	if parentCtx.ChangedThisTurn() {
		t.Fatal("spawn flipped parent ChangedThisTurn; reporting belongs to collect")
	}
	if len(parentCtx.EditedPaths()) != 0 {
		t.Fatal("spawn populated the parent stale set; handoff belongs to collect")
	}
	gate.releaseDesc("edit task")
	first := collectChild(t, reg, h)
	if !parentCtx.ChangedThisTurn() {
		t.Error("collect did not flip parent ChangedThisTurn")
	}
	if !parentCtx.IsStalePath("/edited.txt") {
		t.Error("collect did not hand the edited path to the parent stale set")
	}
	// Repeats return the cached result without re-firing.
	second := collectChild(t, reg, h)
	if first.Result != second.Result {
		t.Error("second collect differs; collect must be idempotent")
	}
}

// changeStubRunner mutates through the child's own context, the way a
// general child that edited would.
type changeStubRunner struct {
	*gateStubRunner
}

func (g *changeStubRunner) StartSubagent(ctx context.Context, p SubagentRunParams) (*SubagentSession, SubagentRunResult, error) {
	select {
	case <-g.gateFor(p.Description):
	case <-ctx.Done():
		return nil, SubagentRunResult{}, ctx.Err()
	}
	p.ToolCtx.NoteChange()
	p.ToolCtx.RecordEditedPath(p.ToolCtx.SessionTmp() + "/edited.txt")
	return NewSubagentSession(nil), SubagentRunResult{Text: "edited", Model: "m", Iterations: 1}, nil
}

func TestSubagentUnknownHandle(t *testing.T) {
	cfg := &config.Config{}
	_, reg := phase3Fixture(t, cfg, newGateStubRunner())
	for tool, args := range map[string]map[string]any{
		"Subagent.status": {"handle": "sub99"},
		"Subagent.output": {"handle": "sub99"},
		"Subagent.wait":   {"handle": "sub99", "timeout_s": 1},
		"Subagent.kill":   {"handle": "sub99"},
	} {
		_, err := reg.Get(tool).Call(context.Background(), mustJSON(args))
		if err == nil {
			t.Errorf("%s with unknown handle succeeded, want semantic error", tool)
		} else if !IsBacktrackable(err) {
			t.Errorf("%s unknown-handle error %v is not backtrackable", tool, err)
		}
	}
	for tool := range map[string]bool{
		"Subagent.status": true, "Subagent.output": true,
		"Subagent.wait": true, "Subagent.kill": true,
	} {
		if err := reg.Get(tool).Check(context.Background(), mustJSON(map[string]any{})); err == nil {
			t.Errorf("%s Check without handle passed", tool)
		}
	}
}

var _ = json.Marshal

// reportSpy is a SubagentReport that keeps how its child ended.
type reportSpy struct {
	mu     sync.Mutex
	call   string
	ended  []string
	result SubagentRunResult
}

func (s *reportSpy) Messages([]llm.Message) error   { return nil }
func (s *reportSpy) ToolStart(string, llm.ToolCall) {}
func (s *reportSpy) Usage(int, int)                 {}
func (s *reportSpy) Ended(state string, r SubagentRunResult) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ended = append(s.ended, state)
	s.result = r
}

func (s *reportSpy) endedStates() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.ended...)
}

// A child's report is named by the call that started the child and told how
// it ended, however that was; a call the client does not know of has none.
func TestSubagentReportIsToldHowAChildEnded(t *testing.T) {
	cfg := &config.Config{}
	gate := newGateStubRunner()
	gate.fail["task C"] = true
	tool, reg := phase3Fixture(t, cfg, gate)
	reports := map[string]*reportSpy{}
	var mu sync.Mutex
	tool.SetReporter(func(callID, description string) SubagentReport {
		mu.Lock()
		defer mu.Unlock()
		spy := &reportSpy{call: callID}
		reports[description] = spy
		return spy
	})
	start := func(callID, description string) string {
		t.Helper()
		res, err := reg.Get("Subagent.start").Call(WithCallID(context.Background(), callID), mustJSON(map[string]any{
			"description": description, "prompt": "work",
		}))
		if err != nil {
			t.Fatalf("start %s: %v", description, err)
		}
		return res.(map[string]any)["handle"].(string)
	}
	ended := func(description string) []string {
		t.Helper()
		mu.Lock()
		spy := reports[description]
		mu.Unlock()
		if spy == nil {
			t.Fatalf("%s has no report", description)
		}
		deadline := time.Now().Add(5 * time.Second)
		for len(spy.endedStates()) == 0 && time.Now().Before(deadline) {
			time.Sleep(5 * time.Millisecond)
		}
		return spy.endedStates()
	}

	start("call_a", "task A")
	gate.releaseDesc("task A")
	if got := ended("task A"); len(got) != 1 || got[0] != SubagentEndCompleted {
		t.Errorf("a finished child's report was told %v", got)
	}
	if reports["task A"].call != "call_a" || reports["task A"].result.Text != "result task A" {
		t.Errorf("its report: %+v", reports["task A"])
	}

	b := start("call_b", "task B")
	if _, err := reg.Get("Subagent.kill").Call(context.Background(), mustJSON(map[string]any{"handle": b})); err != nil {
		t.Fatalf("kill: %v", err)
	}
	if got := ended("task B"); len(got) != 1 || got[0] != SubagentEndStopped {
		t.Errorf("a killed child's report was told %v", got)
	}

	start("call_c", "task C")
	if got := ended("task C"); len(got) != 1 || got[0] != SubagentEndFailed {
		t.Errorf("a failed child's report was told %v", got)
	}

	// Through Batch, or called directly, no client knows the call.
	startChild(t, reg, "task D", "work")
	gate.releaseDesc("task D")
	mu.Lock()
	_, reported := reports["task D"]
	mu.Unlock()
	if reported {
		t.Error("a child with no known call has a report")
	}
}
