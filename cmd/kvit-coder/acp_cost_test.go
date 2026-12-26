package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kvit-s/kvit-coder/internal/inbox"
	"github.com/kvit-s/kvit-coder/internal/llm"
)

// These tests check what a turn cost, as the client is told it in
// usage_update's _meta.kvit.turnCost. The stand-in endpoint answers with the
// usage OpenCode documents.

// costing adds OpenCode's account of a request to a reply. The amounts are
// powers of two, so their sums are exact.
func costing(reply map[string]any, source string, list, charged, allowance float64) map[string]any {
	opencode := map[string]any{"billing_source": source, "list_cost": list}
	if allowance > 0 {
		opencode["allowance"] = allowance
	}
	usage := reply["usage"].(map[string]any)
	usage["cost"], usage["opencode"] = charged, opencode
	return reply
}

func onGo(reply map[string]any, list float64) map[string]any {
	return costing(reply, "go", list, 0, list/2)
}

// turnCosts is the turnCost of every usage_update so far that has one, each as
// JSON.
func (c *acpClient) turnCosts() []string {
	var out []string
	for _, u := range c.updatesOf("usage_update") {
		meta, _ := u["_meta"].(map[string]any)
		kvit, _ := meta["kvit"].(map[string]any)
		if cost, ok := kvit["turnCost"]; ok {
			data, _ := json.Marshal(cost)
			out = append(out, string(data))
		}
	}
	return out
}

func (c *acpClient) lastTurnCost() string {
	costs := c.turnCosts()
	if len(costs) == 0 {
		return "none"
	}
	return costs[len(costs)-1]
}

func goCost(api float64) string {
	return fmt.Sprintf(`{"allowance":%g,"apiUsd":%g,"billingSource":"go","chargedUsd":0}`, api/2, api)
}

// startCostTurn starts an agent on f with a client that shows forms.
func startCostTurn(t *testing.T, f *acpFixture) (*acpClient, string) {
	t.Helper()
	c := startACP(t, f.config)
	c.call("initialize", map[string]any{
		"protocolVersion": 1,
		"clientCapabilities": map[string]any{
			"elicitation": map[string]any{"form": map[string]any{}},
			"_meta":       map[string]any{"kvit": map[string]any{"subagentWork": true}},
		},
	})
	id, _ := c.call("session/new", map[string]any{"cwd": f.workspace, "mcpServers": []any{}})["sessionId"].(string)
	return c, id
}

// The turn's cost so far goes out before a question and before a permission
// request, since a client may end the turn there, and the whole of it at the
// turn's end. The next turn starts from nothing.
func TestACPTurnCostBeforeQuestionsAndAtTheEnd(t *testing.T) {
	f := newACPFixture(t, "")
	c, id := startCostTurn(t, f)
	var atForm, atPermission string
	var used any
	c.form = func(map[string]any) map[string]any {
		atForm = c.lastTurnCost()
		updates := c.updatesOf("usage_update")
		used = updates[len(updates)-1]["used"]
		return map[string]any{"action": "accept", "content": map[string]any{"q01": "yes"}}
	}
	c.permission = func(map[string]any) string {
		atPermission = c.lastTurnCost()
		return "reject_once"
	}
	f.endpoint.script(
		onGo(toolReply("call_ask", "Question", map[string]any{"questions": []any{map[string]any{"question": "Proceed?"}}}), 0.5),
		onGo(toolReply("call_curl", "Shell", map[string]any{"command": "curl http://127.0.0.1:9/"}), 0.25),
		onGo(textReply("Done."), 1),
	)
	c.call("session/prompt", textPrompt(id, "Fetch the page."))
	if want := goCost(0.5); atForm != want {
		t.Errorf("when the question was asked the turn cost %s, want %s", atForm, want)
	}
	if used != float64(110) {
		t.Errorf("the update before the question has %v tokens in use, want 110", used)
	}
	if want := goCost(0.75); atPermission != want {
		t.Errorf("when permission was asked the turn cost %s, want %s", atPermission, want)
	}
	if got, want := c.lastTurnCost(), goCost(1.75); got != want {
		t.Errorf("at its end the turn cost %s, want %s", got, want)
	}
	if n := len(c.turnCosts()); n != 3 {
		t.Errorf("the cost was sent %d times, want 3", n)
	}

	f.endpoint.script(onGo(textReply("Again."), 0.125))
	c.call("session/prompt", textPrompt(id, "Again."))
	if got, want := c.lastTurnCost(), goCost(0.125); got != want {
		t.Errorf("the second turn cost %s, want %s", got, want)
	}
}

// Kvit Works asks its questions with a tool of its own, ask_user on the MCP
// server it names kvit-works, of which kvit-coder sees only the call. The cost
// goes out before that call starts too, alone or in a Batch.
func TestACPTurnCostBeforeTheClientsQuestionTool(t *testing.T) {
	asked := make(chan struct{}, 10)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var call struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		_ = json.NewDecoder(req.Body).Decode(&call)
		var result any = map[string]any{}
		switch call.Method {
		case "initialize":
			result = map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{"tools": map[string]any{}},
				"serverInfo": map[string]any{"name": "kvit-works", "version": "1"}}
		case "tools/list":
			result = map[string]any{"tools": []any{map[string]any{"name": "ask_user", "description": "Ask.",
				"inputSchema": map[string]any{"type": "object", "properties": map[string]any{}}}}}
		case "tools/call":
			asked <- struct{}{}
			result = map[string]any{"content": []any{map[string]any{"type": "text", "text": "Stop here"}}}
		}
		if len(call.ID) == 0 {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": call.ID, "result": result})
	}))
	defer server.Close()

	f := newACPFixture(t, "  batch:\n    enabled: true\nmcp:\n  confirm: trust\n")
	c := startACP(t, f.config)
	c.call("initialize", map[string]any{"protocolVersion": 1})
	id, _ := c.call("session/new", map[string]any{"cwd": f.workspace, "mcpServers": []any{
		map[string]any{"type": "http", "name": "kvit-works", "url": server.URL, "headers": []any{}}}})["sessionId"].(string)

	const tool = "mcp.kvit-works.ask_user"
	f.endpoint.script(
		onGo(toolReply("call_ask", tool, map[string]any{}), 0.5),
		onGo(toolReply("call_batch", "Batch", map[string]any{"calls": []any{map[string]any{"tool": tool, "args": map[string]any{}}}}), 0.25),
		onGo(textReply("Done."), 1),
	)
	c.call("session/prompt", textPrompt(id, "Ask."))
	if len(asked) != 2 {
		t.Fatalf("the client's tool was called %d times, want 2; log:\n%s", len(asked), c.log.String())
	}
	// The last cost sent before each call was said to be running.
	before, last := map[string]string{}, "none"
	seen := &acpClient{t: t}
	for _, u := range c.updates {
		seen.updates = append(seen.updates, u)
		last = seen.lastTurnCost()
		if u["sessionUpdate"] == "tool_call_update" && u["status"] == "in_progress" {
			before[u["toolCallId"].(string)] = last
		}
	}
	if before["call_ask"] != goCost(0.5) || before["call_batch"] != goCost(0.75) || last != goCost(1.75) {
		t.Errorf("the costs before the questions were %v and at the end %s, want %s, %s and %s",
			before, last, goCost(0.5), goCost(0.75), goCost(1.75))
	}
}

// While a question waits, a subagent in the background goes on. The client,
// which may end the turn there, is told as its requests begin and end, so the
// last cost it has is never short of one.
func TestACPTurnCostWhileAQuestionWaits(t *testing.T) {
	f := newACPFixture(t, "")
	c, id := startCostTurn(t, f)
	f.endpoint.childReplies = []map[string]any{
		onGo(toolReply("call_slow", "Shell", map[string]any{"command": slowCommand}), 4),
		onGo(textReply("Looked, and it is all there."), 8),
	}
	c.form = func(map[string]any) map[string]any {
		// Answered once the subagent's last request has been.
		for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
			f.endpoint.mu.Lock()
			left := len(f.endpoint.childReplies)
			f.endpoint.mu.Unlock()
			if left == 0 {
				break
			}
		}
		time.Sleep(300 * time.Millisecond)
		return map[string]any{"action": "accept", "content": map[string]any{"q01": "yes"}}
	}
	f.endpoint.script(
		onGo(toolReply("call_start", "Subagent.start", map[string]any{
			"description": "look", "prompt": "Look.", "subagent_type": "general"}), 0.25),
		onGo(toolReply("call_ask", "Question", map[string]any{"questions": []any{map[string]any{"question": "Proceed?"}}}), 0.25),
		onGo(toolReply("call_output", "Subagent.output", map[string]any{"handle": "sub1", "wait": true}), 0.25),
		onGo(textReply("Done."), 0.25),
	)
	c.call("session/prompt", textPrompt(id, "Look, and ask."))
	costs := c.turnCosts()
	if n := len(costs); n < 3 || costs[n-3] != `{}` || costs[n-2] != goCost(12.5) || costs[n-1] != goCost(13) {
		t.Errorf("the turn's costs were %v, want them to end with {}, %s and %s", costs, goCost(12.5), goCost(13))
	}
}

// A subagent's requests are in the turn's cost once each, however the subagent
// was started, and what one says of its own work has no cost.
func TestACPTurnCostCountsSubagentsOnce(t *testing.T) {
	call := map[string]any{"description": "look", "prompt": "Look."}
	for name, calls := range map[string][]map[string]any{
		"waited for": {toolReply("call_sub", "Subagent", call)},
		"in the background": {
			toolReply("call_start", "Subagent.start", call),
			toolReply("call_output", "Subagent.output", map[string]any{"handle": "sub1", "wait": true}),
			toolReply("call_again", "Subagent.output", map[string]any{"handle": "sub1"}),
		},
		"in a batch": {toolReply("call_batch", "Batch", map[string]any{"calls": []any{
			map[string]any{"tool": "Subagent", "args": call},
			map[string]any{"tool": "Subagent", "args": call},
		}})},
	} {
		t.Run(name, func(t *testing.T) {
			f := newACPFixture(t, "  batch:\n    enabled: true\n")
			c, id := startCostTurn(t, f)
			want := 0.0
			for _, reply := range calls {
				f.endpoint.script(onGo(reply, 0.25))
				want += 0.25
			}
			f.endpoint.script(onGo(textReply("Done."), 0.25))
			want += 0.25
			children := 1
			if name == "in a batch" {
				children = 2
			}
			for range children {
				f.endpoint.childReplies = append(f.endpoint.childReplies, onGo(textReply("Looked, and it is all there."), 8))
				want += 8
			}
			c.call("session/prompt", textPrompt(id, "Look."))
			if left := len(f.endpoint.childReplies); left != 0 {
				t.Fatalf("%d of the subagents' replies were not asked for", left)
			}
			if got := c.lastTurnCost(); got != goCost(want) {
				t.Errorf("the turn cost %s, want %s", got, goCost(want))
			}
			for _, u := range c.updatesOf("usage_update") {
				if strings.Contains(fmt.Sprint(u["_meta"]), "parentToolCallId") {
					t.Errorf("a cost was sent as a subagent's own: %v", u)
				}
			}
		})
	}
}

// startChild is a reply that starts a subagent in the background.
func startChild() map[string]any {
	return toolReply("call_start", "Subagent.start", map[string]any{
		"description": "look around", "prompt": "Look.", "subagent_type": "general"})
}

// afterChild is the updates from the subagent's end on: how it ended, and the
// turn's cost.
func (c *acpClient) afterChild() []string {
	var out []string
	for _, u := range c.updates {
		if u["sessionUpdate"] == "kvit_subagent_update" && u["state"] != "running" {
			out = append(out, fmt.Sprint(u["state"]))
		} else if u["sessionUpdate"] == "usage_update" && len(out) > 0 {
			out = append(out, c.lastTurnCost())
		}
	}
	return out
}

// A subagent nobody waits for, whatever the model is told, is stopped at the
// turn's end, and what it spent is in the turn's cost and tokens: the command it
// runs is ended at once, the request it waits on is waited for, and no call in
// the answer is run.
func TestACPSubagentLeftRunningIsStoppedWithTheTurn(t *testing.T) {
	for _, during := range []string{"a command", "a request"} {
		t.Run(during, func(t *testing.T) {
			f := newACPFixture(t, "")
			c, id := startCostTurn(t, f)
			asked, over := make(chan struct{}), make(chan struct{})
			write := onGo(toolReply("call_write", "Shell", map[string]any{"command": "touch written-by-the-subagent"}), 4)
			command := onGo(toolReply("call_sleep", "Shell", map[string]any{"command": "touch started; sleep 60"}), 4)
			// The model is told twice of the subagent, and ends its turn.
			f.endpoint.script(onGo(startChild(), 0.25), onGo(textReply("Started."), 0.25), onGo(textReply("Started."), 0.25))
			if during == "a request" {
				f.endpoint.childReplies = []map[string]any{after(func() {
					close(asked)
					<-over
					time.Sleep(300 * time.Millisecond)
				}, write)}
				f.endpoint.script(after(func() { <-asked; close(over) }, onGo(textReply("Started."), 0.25)))
			} else {
				f.endpoint.childReplies = []map[string]any{command}
				f.endpoint.script(after(func() {
					for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
						if _, err := os.Stat(filepath.Join(f.workspace, "started")); err == nil {
							return
						}
					}
					t.Error("the subagent's command did not start")
				}, onGo(textReply("Started."), 0.25)))
			}
			began := time.Now()
			result := c.call("session/prompt", textPrompt(id, "Start it."))
			if usage := result["usage"].(map[string]any); usage["inputTokens"] != float64(500) {
				t.Errorf("the turn used %v input tokens, want 100 for each of its 4 requests and the subagent's", usage["inputTokens"])
			}
			if took := time.Since(began); took > 15*time.Second {
				t.Errorf("the turn took %v", took)
			}
			if got, want := fmt.Sprint(c.afterChild()), fmt.Sprint([]string{"stopped", goCost(5)}); got != want {
				t.Errorf("the turn ended with %s, want %s", got, want)
			}
			if _, err := os.Stat(filepath.Join(f.workspace, "written-by-the-subagent")); err == nil {
				t.Error("the subagent ran a call after the turn's end")
			}
			if got := f.endpoint.requestCount(); got != 5 {
				t.Errorf("%d requests were made, want 5", got)
			}
		})
	}
}

// A model that ends its turn while a subagent works is told which, waits for it,
// and answers with what it found. The reminder is not the person's, so a client
// replaying the session is not shown it.
func TestACPModelIsRemindedOfARunningSubagent(t *testing.T) {
	f := newACPFixture(t, "")
	c, id := startCostTurn(t, f)
	reminded := make(chan struct{})
	f.endpoint.childReplies = []map[string]any{after(func() { <-reminded }, onGo(textReply("Looked, and it is all there."), 4))}
	f.endpoint.script(
		onGo(startChild(), 0.25),
		onGo(textReply("I will report when it is done."), 0.25),
		after(func() { close(reminded) }, onGo(toolReply("call_output", "Subagent.output", map[string]any{"handle": "sub1", "wait": true}), 0.25)),
		onGo(textReply("It is all there."), 0.25),
	)
	c.call("session/prompt", textPrompt(id, "Look around."))
	if got, want := fmt.Sprint(c.afterChild()), fmt.Sprint([]string{"completed", goCost(5)}); got != want {
		t.Errorf("the turn ended with %s, want %s", got, want)
	}
	told := f.endpoint.lastUserText(f.endpoint.requestCount() - 1)
	if !strings.HasPrefix(told, "<system-reminder>\n") || !strings.Contains(told, "- sub1 (look around): still running\n") {
		t.Errorf("the model was told %q", told)
	}

	again := startACP(t, f.config)
	again.call("initialize", map[string]any{"protocolVersion": 1})
	again.call("session/load", map[string]any{"sessionId": id, "cwd": f.workspace, "mcpServers": []any{}})
	if said := again.updatesOf("user_message_chunk"); len(said) != 1 {
		t.Errorf("the reopened session shows %d messages of the person's, want 1: %v", len(said), said)
	}
}

// The subagent's request is not waited for when the person stopped the turn, or
// when the endpoint gives no prices to keep.
func TestACPSubagentLeftRunningDoesNotHoldUpTheTurn(t *testing.T) {
	for _, why := range []string{"cancelled", "no prices"} {
		t.Run(why, func(t *testing.T) {
			f := newACPFixture(t, "")
			c, id := startCostTurn(t, f)
			asked, release := make(chan struct{}), make(chan struct{})
			t.Cleanup(func() { close(release) })
			f.endpoint.childReplies = []map[string]any{after(func() { close(asked); <-release }, textReply("Late."))}
			start, last, want := startChild(), textReply("Started."), "none"
			if why == "cancelled" {
				start, last, want = onGo(start, 0.25), onGo(last, 0.25), "{}"
			}
			f.endpoint.script(start, after(func() {
				<-asked
				if why == "cancelled" {
					c.agent.session(id).cancelPrompt()
				}
			}, last))
			began := time.Now()
			c.call("session/prompt", textPrompt(id, "Start it."))
			if took := time.Since(began); took > 10*time.Second {
				t.Errorf("the turn took %v", took)
			}
			if got := fmt.Sprint(c.afterChild()); got != fmt.Sprint([]string{"stopped", want}) {
				t.Errorf("the turn ended with %s, want stopped and %s", got, want)
			}
		})
	}
}

// A subagent stopped before it had finished may leave files half edited, so
// whoever learns that it was stopped is told what it had changed: the client in
// the subagent's report, the session's record when the turn's end stopped it, and
// the model in the result of its call, or once in the next turn when the turn's
// end left it no result. The command it was running counts, though it did not
// finish. It is not said to have ignored a request for its summary.
func TestACPStoppedSubagentsChangesAreNamed(t *testing.T) {
	const changed = "it had changed docs/plan.md, and run commands that may have changed others"
	general := map[string]any{"description": "look around", "prompt": "Look.", "subagent_type": "general"}
	for _, by := range []string{"the turn's end", "Subagent.kill", "the person"} {
		t.Run(by, func(t *testing.T) {
			f := newACPFixture(t, "")
			c, id := startCostTurn(t, f)
			underWay := func() {
				for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
					if _, err := os.Stat(filepath.Join(f.workspace, "started")); err == nil {
						return
					}
				}
				t.Error("the subagent's command did not start")
			}
			f.endpoint.childReplies = []map[string]any{
				toolReply("call_write", "Write", map[string]any{"path": "docs/plan.md", "text": "half\n"}),
				toolReply("call_sleep", "Shell", map[string]any{"command": "touch started; sleep 60"}),
			}
			record := func() string {
				data, err := os.ReadFile(filepath.Join(f.home, ".kvit-coder", "sessions", id, "history.jsonl"))
				if err != nil {
					t.Fatal(err)
				}
				return string(data)
			}
			switch by {
			case "the turn's end":
				f.endpoint.script(startChild(), textReply("Started."), textReply("Started."), after(underWay, textReply("Started.")))
				c.call("session/prompt", textPrompt(id, "Start it."))
				if want := "stopped when the turn ended: look around (" + changed + ")"; !strings.Contains(record(), want) {
					t.Errorf("the session does not record %q:\n%s", want, record())
				}
				for _, text := range []string{"Go on.", "And then?"} {
					f.endpoint.script(textReply("Done."))
					c.call("session/prompt", textPrompt(id, text))
				}
				var said []string
				for _, m := range f.endpoint.lastRequest()["messages"].([]any) {
					if m := m.(map[string]any); m["role"] == "user" {
						said = append(said, fmt.Sprint(m["content"]))
					}
				}
				told := "<system-reminder>\nWhen your last turn ended, these subagents were still at work and were stopped: look around (" + changed + "). "
				if n := len(said); n < 3 || said[n-3] != "Go on." || !strings.HasPrefix(said[n-2], told) || said[n-1] != "And then?" {
					t.Errorf("the model was told %q", said)
				}
				again := startACP(t, f.config)
				again.call("initialize", map[string]any{"protocolVersion": 1})
				again.call("session/load", map[string]any{"sessionId": id, "cwd": f.workspace, "mcpServers": []any{}})
				if shown := again.updatesOf("user_message_chunk"); len(shown) != 3 {
					t.Errorf("the reopened session shows %d messages of the person's, want 3: %v", len(shown), shown)
				}
			case "Subagent.kill":
				f.endpoint.script(startChild(),
					after(underWay, toolReply("call_kill", "Subagent.kill", map[string]any{"handle": "sub1"})),
					toolReply("call_output", "Subagent.output", map[string]any{"handle": "sub1"}),
					textReply("Stopped it."))
				c.call("session/prompt", textPrompt(id, "Start it."))
				for _, call := range []string{"call_kill", "call_output"} {
					told := ""
					for _, u := range c.updatesOf("tool_call_update") {
						if u["toolCallId"] == call {
							told = fmt.Sprint(u["content"])
						}
					}
					if !strings.Contains(told, "before it was stopped, "+changed) {
						t.Errorf("the model was told by %s: %s", call, told)
					}
				}
			case "the person":
				f.endpoint.script(toolReply("call_sub", "Subagent", general))
				prompt := c.start("session/prompt", textPrompt(id, "Do it."))
				underWay()
				c.agent.session(id).cancelPrompt()
				c.wait(prompt)
				if want := "before it was stopped, " + changed; !strings.Contains(record(), want) {
					t.Errorf("the session does not record %q:\n%s", want, record())
				}
			}
			standing := c.updatesOf("kvit_subagent_update")
			last := standing[len(standing)-1]
			if want := "Before it was stopped, " + changed + ".\n\n[summary_missing: the child was stopped before it had written one]"; last["report"] != want || last["state"] != "stopped" {
				t.Errorf("the client was told %v, want stopped and %q", last, want)
			}
			if strings.Contains(record(), "follow-ups") {
				t.Errorf("the session has it that the subagent was asked for a summary:\n%s", record())
			}
		})
	}
}

// The request that writes a session's title and the one that compacts a full
// context are the turn's too. A title written by a model on the person's own
// network has no price and leaves the rest as it is.
func TestACPTurnCostCountsTitleAndCompaction(t *testing.T) {
	models := func(f *acpFixture, titles string) string {
		return fmt.Sprintf(`
default_model: main
models:
  - id: main
    model: test-model
    base_url: %s
    api_key: none
    context: 16000
  - id: titles
    model: title-model
    base_url: %s
    api_key: none
    summarizer: true
`, f.endpoint.server.URL, titles)
	}
	for _, tc := range []struct {
		name  string
		title func(*acpFixture) (base string)
		want  float64
	}{
		{"title from the same provider", func(f *acpFixture) string {
			f.endpoint.script(onGo(textReply("Read the notes"), 4))
			return f.endpoint.server.URL
		}, 4 + 1.75},
		{"title from a local model", func(f *acpFixture) string {
			local := newScriptedEndpoint(f.endpoint.t)
			local.script(textReply("Read the notes"))
			return local.server.URL
		}, 1.75},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newACPFixture(t, "")
			f.write(t, "notes.txt", strings.Repeat("a line of the notes\n", 400))
			config, err := os.ReadFile(f.config)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(f.config, append(config, models(f, tc.title(f))...), 0o644); err != nil {
				t.Fatal(err)
			}
			c, id := startCostTurn(t, f)
			f.endpoint.script(
				onGo(toolReply("call_read", "Read", map[string]any{"path": "notes.txt"}), 0.125),
				onGo(toolReply("call_search", "Shell", map[string]any{"command": "cat notes.txt"}), 0.125),
				map[string]any{"http_status": 400, "error": map[string]any{
					"code": "context_length_exceeded", "message": "maximum context length exceeded"}},
				onGo(textReply("The notes were read. Nothing else was done."), 0.5),
				onGo(textReply("Done."), 1),
			)
			c.call("session/prompt", textPrompt(id, "Read the notes."))
			if titles := c.updatesOf("session_info_update"); len(titles) != 1 || titles[0]["title"] != "Read the notes" {
				t.Errorf("the title came as %v", titles)
			}
			f.endpoint.mu.Lock()
			left := len(f.endpoint.replies)
			f.endpoint.mu.Unlock()
			if left != 0 {
				t.Fatalf("%d replies were not asked for; log:\n%s", left, c.log.String())
			}
			if got := c.lastTurnCost(); got != goCost(tc.want) {
				t.Errorf("the turn cost %s, want %s", got, goCost(tc.want))
			}
		})
	}
}

// A pass a background process wakes belongs to the turn that started the
// process, which the client keeps open for it, so its cost is added.
func TestACPTurnCostGoesOnThroughWokenPasses(t *testing.T) {
	f := newACPFixture(t, "")
	c, id := startCostTurn(t, f)
	f.endpoint.script(onGo(textReply("The build is running."), 0.5), onGo(textReply("The build finished."), 1))
	c.call("session/prompt", textPrompt(id, "Start the build."))
	if got, want := c.lastTurnCost(), goCost(0.5); got != want {
		t.Errorf("when the prompt was answered the turn cost %s, want %s", got, want)
	}
	// What watchTasks does once a process has ended.
	_, inboxDir, err := sessionProcesses(id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := inbox.Deliver(inboxDir, inbox.Message{Kind: inbox.KindProcessEvent, Text: "Background process bg1 ended."}); err != nil {
		t.Fatal(err)
	}
	go c.agent.wake(c.agent.session(id))
	c.waitForUpdate(func(map[string]any) bool { return len(c.turnCosts()) == 2 })
	if got, want := c.lastTurnCost(), goCost(1.5); got != want {
		t.Errorf("after the woken pass the turn cost %s, want %s", got, want)
	}
}

// A turn that fails was paid for up to there.
func TestACPTurnCostOfAFailedTurn(t *testing.T) {
	f := newACPFixture(t, "")
	c, id := startCostTurn(t, f)
	f.endpoint.script(onGo(toolReply("call_read", "Read", map[string]any{"path": "none.txt"}), 0.25))
	for range 20 {
		f.endpoint.script(map[string]any{"http_status": 400, "error": map[string]any{"message": "no"}})
	}
	if _, rpcErr := c.wait(c.start("session/prompt", textPrompt(id, "Read it."))); rpcErr == nil {
		t.Fatal("the turn did not fail")
	}
	if got := c.turnCosts(); len(got) != 1 || got[0] != goCost(0.25) {
		t.Errorf("the turn's costs were %v, want %s once", got, goCost(0.25))
	}
}

// A subscription used up half-way leaves the rest to the balance, and the two
// are told apart. The session's own cost stays what it was before turns had
// one: OpenRouter's, which this endpoint is not.
func TestACPTurnCostMixed(t *testing.T) {
	f := newACPFixture(t, "")
	c, id := startCostTurn(t, f)
	f.endpoint.script(
		onGo(toolReply("call_read", "Read", map[string]any{"path": "none.txt"}), 0.5),
		costing(textReply("Done."), "balance", 0.25, 0.25, 0),
	)
	c.call("session/prompt", textPrompt(id, "Read it."))
	if got, want := c.lastTurnCost(), `{"apiUsd":0.75,"billingSource":"mixed","chargedUsd":0.25}`; got != want {
		t.Errorf("the turn cost %s, want %s", got, want)
	}
	if cost, ok := c.updatesOf("usage_update")[0]["cost"]; ok {
		t.Errorf("the session's cost was sent as %v", cost)
	}
}

// Where the endpoint does not give costs as OpenCode does, no update has a turn
// cost, none is added before a question, and OpenRouter's cost of the session
// is sent as it was.
func TestACPNoTurnCostFromOtherProviders(t *testing.T) {
	f := newACPFixture(t, "")
	c, id := startCostTurn(t, f)
	c.form = func(map[string]any) map[string]any {
		if n := len(c.updatesOf("usage_update")); n != 0 {
			t.Errorf("%d usage updates before the question, want none", n)
		}
		return map[string]any{"action": "decline"}
	}
	openRouter := func(reply map[string]any) map[string]any {
		reply["usage"].(map[string]any)["cost"] = 0.5
		return reply
	}
	f.endpoint.script(
		openRouter(toolReply("call_ask", "Question", map[string]any{"questions": []any{map[string]any{"question": "Proceed?"}}})),
		openRouter(textReply("Done.")),
	)
	c.call("session/prompt", textPrompt(id, "Go."))
	updates := c.updatesOf("usage_update")
	if len(updates) != 1 || updates[0]["_meta"] != nil {
		t.Errorf("usage updates %v, want one with no _meta", updates)
	}
}

// The plan's limits, the session's cost and the turn's cost go out together.
func TestUsageUpdateHasPlanSessionAndTurnCost(t *testing.T) {
	used, api, charged := 0.37, 1.25, 0.0
	encoded, err := json.Marshal(usageUpdate(1000000, 104700, 0.5,
		[]llm.PlanWindow{{Name: "five_hour", Used: &used}}, &llm.TurnCost{APIUSD: &api, ChargedUSD: &charged, BillingSource: "go"}))
	if err != nil {
		t.Fatal(err)
	}
	want := `{"_meta":{"kvit":{"planUsage":[{"window":"five_hour","utilization":0.37}],` +
		`"turnCost":{"apiUsd":1.25,"chargedUsd":0,"billingSource":"go"}}},` +
		`"cost":{"amount":0.5,"currency":"USD"},"sessionUpdate":"usage_update","size":1000000,"used":104700}`
	if string(encoded) != want {
		t.Errorf("usage_update %s\nwant %s", encoded, want)
	}
}

// A -p run, which is also what kvit-coder-ui runs for each turn, says what the
// turn cost below its answer, and --json in its document. With an endpoint that
// gives no prices neither says anything.
func TestHeadlessTurnCost(t *testing.T) {
	type stats struct {
		Stats map[string]json.RawMessage `json:"stats"`
	}
	run := func(priced bool, args ...string) headlessRun {
		f := newACPFixture(t, "")
		read, done := toolReply("call_read", "Read", map[string]any{"path": "none.txt"}), textReply("Done.")
		if priced {
			read, done = onGo(read, 0.25), onGo(done, 0.5)
		}
		f.endpoint.script(read, done)
		return runHeadless(t, f, append(args, "-p", "Read it.")...)
	}
	const line = "Cost: $0.75 at API prices, $0 charged (Go plan)"
	if out := run(true); !strings.Contains(out.stderr, line) {
		t.Errorf("the run did not print %q:\n%s", line, out.stderr)
	}
	if out := run(false); strings.Contains(out.stderr, "Cost:") {
		t.Errorf("a run with no prices printed a cost:\n%s", out.stderr)
	}
	for priced, want := range map[bool]string{
		true:  `{"api_usd":0.75,"charged_usd":0,"billing_source":"go","allowance":0.375}`,
		false: "",
	} {
		out := run(priced, "--json")
		var doc stats
		if err := json.Unmarshal([]byte(out.stdout), &doc); err != nil {
			t.Fatalf("--json printed %q: %v", out.stdout, err)
		}
		var got bytes.Buffer
		if raw := doc.Stats["turn_cost"]; raw != nil {
			if err := json.Compact(&got, raw); err != nil {
				t.Fatal(err)
			}
		}
		if got.String() != want {
			t.Errorf("with prices %v, turn_cost is %s, want %s", priced, got.String(), want)
		}
	}
}

// What a subagent answers is not the turn's answer: a script that reads
// standard output, or the content of the --json document, gets the turn's alone,
// also when the subagent answers after it.
func TestHeadlessSubagentsAnswerIsNotTheTurns(t *testing.T) {
	call := map[string]any{"description": "look around", "prompt": "Look."}
	for name, replies := range map[string][]map[string]any{
		"waited for": {onGo(toolReply("call_sub", "Subagent", call), 0.25), onGo(textReply("The turn's."), 0.25)},
		"left running": {onGo(startChild(), 0.25), onGo(textReply("The turn's."), 0.25),
			onGo(textReply("The turn's."), 0.25), onGo(textReply("The turn's."), 0.25)},
	} {
		t.Run(name, func(t *testing.T) {
			run := func(args ...string) headlessRun {
				f := newACPFixture(t, "")
				f.endpoint.childReplies = []map[string]any{after(func() {
					if name == "left running" {
						for deadline := time.Now().Add(20 * time.Second); f.endpoint.requestCount() < 5 && time.Now().Before(deadline); {
							time.Sleep(10 * time.Millisecond)
						}
						time.Sleep(300 * time.Millisecond)
					}
				}, onGo(textReply("The subagent's."), 0.25))}
				f.endpoint.script(replies...)
				return runHeadless(t, f, args...)
			}
			if out := run("-pq", "Look."); strings.TrimSpace(out.stdout) != "The turn's." {
				t.Errorf("-pq printed %q", out.stdout)
			}
			out := run("--json", "-p", "Look.")
			var doc struct {
				Content string `json:"content"`
			}
			if err := json.Unmarshal([]byte(out.stdout), &doc); err != nil || doc.Content != "The turn's." {
				t.Errorf("--json gave the answer %q, %v", doc.Content, err)
			}
			if out := run("-p", "Look."); strings.Contains(out.stdout, "The subagent's.") || !strings.Contains(out.stderr, "The subagent's.") {
				t.Errorf("-p printed %q, and on standard error\n%s", out.stdout, out.stderr)
			}
		})
	}
}
