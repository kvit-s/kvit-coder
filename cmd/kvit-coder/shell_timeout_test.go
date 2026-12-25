package main

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/kvit-s/kvit-coder/internal/config"
)

// The program that starts kvit-coder decides how long its commands may run
// through two environment variables. These tests give the config file limits
// of 1 second and run a command that takes longer, in each way a turn starts.

// slowCommand prints "slept-42" at its end, which its own text does not have.
const slowCommand = `sleep 2; echo "slept-$((40+2))"`

// newShortTimeoutFixture is an acpFixture whose config ends commands after one
// second and allows no more than one, started with the two variables given.
// "" leaves a variable out of the environment.
func newShortTimeoutFixture(t *testing.T, defaultEnv, maxEnv string) *acpFixture {
	t.Helper()
	f := newACPFixture(t, "")
	body, err := os.ReadFile(f.config)
	if err != nil {
		t.Fatal(err)
	}
	const shell = "  shell:\n    enabled: true\n"
	if !strings.Contains(string(body), shell) {
		t.Fatalf("the test config has no shell section:\n%s", body)
	}
	short := strings.Replace(string(body), shell, shell+"    default_timeout: 1\n    max_timeout: 1\n", 1)
	if err := os.WriteFile(f.config, []byte(short), 0o644); err != nil {
		t.Fatal(err)
	}
	for name, value := range map[string]string{
		config.ShellDefaultTimeoutEnv: defaultEnv,
		config.ShellMaxTimeoutEnv:     maxEnv,
	} {
		t.Setenv(name, value)
		if value == "" {
			os.Unsetenv(name)
		}
	}
	return f
}

// promptOverACP runs one prompt through `kvit-coder acp`.
func promptOverACP(t *testing.T, f *acpFixture) {
	t.Helper()
	c := startACP(t, f.config)
	c.call("initialize", map[string]any{"protocolVersion": 1, "clientCapabilities": map[string]any{}})
	created := c.call("session/new", map[string]any{"cwd": f.workspace, "mcpServers": []any{}})
	id, _ := created["sessionId"].(string)
	if result := c.call("session/prompt", textPrompt(id, "Run it.")); result["stopReason"] != "end_turn" {
		t.Fatalf("stopReason %v, want end_turn", result["stopReason"])
	}
}

// promptHeadless runs one prompt through `kvit-coder -p`.
func promptHeadless(t *testing.T, f *acpFixture) {
	t.Helper()
	if run := runHeadless(t, f, "-s", "slow", "-p", "Run it."); run.code != 0 {
		t.Fatalf("exit status %d, want 0\nstderr:\n%s", run.code, run.stderr)
	}
}

// The environment belongs to the whole process, so the cases run in groups that
// share the two values, and side by side within a group.
func TestShellTimeoutsFromTheEnvironment(t *testing.T) {
	const finished, ended = "slept-42", "timed out after 1s"
	type shellCase struct {
		name          string
		run           func(*testing.T, *acpFixture)
		tool          string
		timeout       int // what the call asks for, 0 for nothing
		child         bool
		want, wantNot string
	}
	for _, group := range []struct {
		name, defaultEnv, maxEnv string
		cases                    []shellCase
	}{
		{"default raised", "5", "", []shellCase{
			{name: "acp", run: promptOverACP, tool: "Shell", want: finished, wantNot: ended},
			{name: "headless", run: promptHeadless, tool: "Shell", want: finished, wantNot: ended},
			{name: "subagent", run: promptOverACP, tool: "Shell", child: true, want: finished, wantNot: ended},
		}},
		{"maximum raised", "", "5", []shellCase{
			{name: "acp", run: promptOverACP, tool: "Shell.advanced", timeout: 4, want: finished, wantNot: ended},
			{name: "subagent", run: promptOverACP, tool: "Shell", timeout: 4, child: true, want: finished, wantNot: ended},
		}},
		{"not set", "", "", []shellCase{
			{name: "acp", run: promptOverACP, tool: "Shell", want: ended, wantNot: finished},
			{name: "acp, asking for more", run: promptOverACP, tool: "Shell.advanced", timeout: 4, want: ended, wantNot: finished},
			{name: "headless", run: promptHeadless, tool: "Shell", want: ended, wantNot: finished},
		}},
		{"bad value", "5s", "", []shellCase{
			{name: "acp", run: promptOverACP, tool: "Shell", want: ended, wantNot: finished},
		}},
	} {
		t.Run(group.name, func(t *testing.T) {
			for _, tc := range group.cases {
				// Made here because it sets the environment, which a parallel
				// test may not.
				f := newShortTimeoutFixture(t, group.defaultEnv, group.maxEnv)
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					args := map[string]any{"command": slowCommand}
					if tc.timeout > 0 {
						args["timeout"] = tc.timeout
					}
					// The request that has the command's result comes after the call,
					// from the subagent when it was the one that made it.
					resultRequest := 1
					if tc.child {
						f.endpoint.script(toolReply("call_sub", "Subagent", map[string]any{
							"description": "run it", "prompt": "Run the command.", "subagent_type": "general",
						}))
						resultRequest = 2
					}
					f.endpoint.script(toolReply("call_slow", tc.tool, args), textReply("Done."), textReply("Done."))

					tc.run(t, f)

					if n := f.endpoint.requestCount(); n <= resultRequest {
						t.Fatalf("%d requests, want more than %d", n, resultRequest)
					}
					f.endpoint.mu.Lock()
					data, _ := json.Marshal(f.endpoint.requests[resultRequest]["messages"])
					f.endpoint.mu.Unlock()
					if got := string(data); !strings.Contains(got, tc.want) || strings.Contains(got, tc.wantNot) {
						t.Errorf("the model was not told %q alone:\n%s", tc.want, got)
					}
				})
			}
		})
	}
}
