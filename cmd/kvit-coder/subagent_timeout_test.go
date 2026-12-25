package main

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/kvit-s/kvit-coder/internal/config"
)

// The program that starts kvit-coder decides how long a subagent may run
// through an environment variable. The config file here allows 1 second, and
// the subagent runs a command that takes 2.
//
// The environment belongs to the whole process, so the cases run in groups that
// share a value of the variable, and side by side within a group.
func TestSubagentTimeoutFromTheEnvironment(t *testing.T) {
	const finished, stopped = "the command ran to its end", "stopped after 1s"
	ways := []struct {
		name       string
		run        func(*testing.T, *acpFixture)
		background bool
	}{
		{"acp", promptOverACP, false},
		{"acp, background", promptOverACP, true},
		{"headless", promptHeadless, false},
		{"headless, background", promptHeadless, true},
	}
	for _, group := range []struct {
		name, env     string // env "" leaves the variable out of the environment
		want, wantNot string
	}{
		{"raised", "5", finished, stopped},
		{"not set", "", stopped, finished},
		{"not a number", "5s", stopped, finished},
	} {
		t.Run(group.name, func(t *testing.T) {
			t.Setenv(config.SubagentTimeoutEnv, group.env)
			if group.env == "" {
				os.Unsetenv(config.SubagentTimeoutEnv)
			}
			for _, w := range ways {
				// Made here because it sets HOME, which a parallel test may not.
				f := newACPFixture(t, "    timeout_s: 1\n") // the config ends in its subagent section
				t.Run(w.name, func(t *testing.T) {
					t.Parallel()
					call := map[string]any{"description": "run it", "prompt": "Run the command.", "subagent_type": "general"}
					if w.background {
						f.endpoint.script(
							toolReply("call_start", "Subagent.start", call),
							toolReply("call_output", "Subagent.output", map[string]any{"handle": "sub1", "wait": true}))
					} else {
						f.endpoint.script(toolReply("call_sub", "Subagent", call))
					}
					f.endpoint.script(textReply("Done."))
					f.endpoint.childReplies = []map[string]any{
						toolReply("call_slow", "Shell", map[string]any{"command": slowCommand}),
						textReply(finished),
					}

					w.run(t, f)

					// The turn's last request has what it was told of the subagent.
					last := f.endpoint.lastRequest()
					if fromSubagent(last) {
						t.Fatal("the last request is the subagent's, want the turn's")
					}
					data, _ := json.Marshal(last["messages"])
					if got := string(data); !strings.Contains(got, group.want) || strings.Contains(got, group.wantNot) {
						t.Errorf("the model was not told %q alone:\n%s", group.want, got)
					}
				})
			}
		})
	}
}
