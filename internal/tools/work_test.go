package tools

import (
	"encoding/json"
	"testing"
)

// shellTestTool is named as a shell tool is and says which commands only read
// the way Shell does.
type shellTestTool struct{ batchTestTool }

func (s *shellTestTool) ReadOnlyCall(args json.RawMessage) bool {
	return !ChangingCommand(&batchTestTool{name: "Shell.start"}, args)
}

// ChangingCommand counts a shell command as work unless every part of it
// only looks, and counts nothing that is not a shell tool.
func TestChangingCommand(t *testing.T) {
	cases := []struct {
		tool, command string
		want          bool
	}{
		{"Shell.start", "go test ./...", true},
		{"Shell.start", "tail -f server.log", false},
		{"Shell.start", "cat a.txt | grep x | wc -l", false},
		{"Shell.start", "git status && git log -3 && git diff && git show HEAD", false},
		{"Shell.start", "find . -name '*.go'", false},
		{"Shell.start", "find . -name '*.tmp' -delete", true},
		{"Shell.start", "find . -exec rm {} ;", true},
		{"Shell.start", "ls > out.txt", true},
		{"Shell.start", "rg foo && git add .", true},
		{"Read", "rm -rf /", false},
		{"Question", "go test", false},
	}
	for _, c := range cases {
		args, _ := json.Marshal(map[string]string{"command": c.command})
		if got := ChangingCommand(&batchTestTool{name: c.tool}, args); got != c.want {
			t.Errorf("%s %q: %v, want %v", c.tool, c.command, got, c.want)
		}
	}
	shell := &shellTestTool{batchTestTool{name: "Shell"}}
	if !ChangingCommand(shell, json.RawMessage(`{"command":"make"}`)) {
		t.Error("Shell running make is not work")
	}
	if ChangingCommand(shell, json.RawMessage(`{"command":"ls -la"}`)) {
		t.Error("Shell running ls is work")
	}
	if !ChangingCommand(&batchTestTool{name: "Shell"}, json.RawMessage(`{"command":"ls"}`)) {
		t.Error("a Shell that cannot say what reads is trusted to only read")
	}
}

// Every successful file write is work, and so is a command that does more
// than look inside a Batch; a read-only command in a Batch is not.
func TestWorkIsCounted(t *testing.T) {
	tc := NewToolContext()
	tc.RecordEditedPath("/tmp/a.txt")
	tc.RecordEditedPath("/tmp/a.txt")
	if n := tc.WorkDone(); n != 2 {
		t.Errorf("two writes counted as %d", n)
	}

	shell := &shellTestTool{batchTestTool{name: "Shell"}}
	batch := newBatchTool(t, shell)
	batch.SetToolContext(tc)
	runBatch(t, batch,
		map[string]any{"tool": "Shell", "args": map[string]any{"command": "git status"}},
	)
	if n := tc.WorkDone(); n != 2 {
		t.Errorf("a read-only command in a Batch was counted: %d", n)
	}
	runBatch(t, batch,
		map[string]any{"tool": "Shell", "args": map[string]any{"command": "go generate ./..."}},
		map[string]any{"tool": "Shell", "args": map[string]any{"command": "ls"}},
	)
	if n := tc.WorkDone(); n != 3 {
		t.Errorf("after a Batch with one command that changes things, work is %d, want 3", n)
	}
}
