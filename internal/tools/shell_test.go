package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestShellTool_Name(t *testing.T) {
	tempMgr := NewTempFileManager(os.TempDir())
	defer tempMgr.CleanupAll()
	tool := NewShellTool(newTestConfig(), 10*time.Second, tempMgr)
	if tool.Name() != "Shell" {
		t.Errorf("Expected name 'Shell', got '%s'", tool.Name())
	}
}

func TestShellTool_ValidCommand(t *testing.T) {
	tempMgr := NewTempFileManager(os.TempDir())
	defer tempMgr.CleanupAll()
	tool := NewShellTool(newTestConfig(), 10*time.Second, tempMgr)

	args := json.RawMessage(`{"command": "echo hello"}`)
	if err := tool.Check(context.Background(), args); err != nil {
		t.Fatalf("Expected no check error, got %v", err)
	}
	result, err := tool.Call(context.Background(), args)
	if err != nil {
		t.Fatalf("Expected no error, got %v", err)
	}

	resultMap, ok := result.(map[string]any)
	if !ok {
		t.Fatalf("Expected map result")
	}

	if resultMap["exit_code"] != 0 {
		t.Errorf("Expected exit code 0, got %v", resultMap["exit_code"])
	}
}

func TestShellTool_BlockedCommand(t *testing.T) {
	tempMgr := NewTempFileManager(os.TempDir())
	defer tempMgr.CleanupAll()
	tool := NewShellTool(newTestConfig(), 10*time.Second, tempMgr)

	args := json.RawMessage(`{"command": "sudo apt install vim"}`)
	if err := tool.Check(context.Background(), args); err == nil {
		t.Error("Expected error for blocked command, got nil")
	}
}

func TestShellTool_InterpreterOneLiners(t *testing.T) {
	tempMgr := NewTempFileManager(os.TempDir())
	defer tempMgr.CleanupAll()

	cmd := json.RawMessage(`{"command": "python3 -c \"print(1+1)\""}`)

	// On the weak profile a one-liner needs permission, and with no terminal
	// that comes back as a refusal.
	blocked := NewShellTool(newWeakTestConfig(), 10*time.Second, tempMgr)
	if err := blocked.Check(context.Background(), cmd); err == nil {
		t.Error("Expected python3 -c to need permission on the weak profile, got nil")
	}

	// The strong profile, which is the default, runs it: the same code written
	// to a file and run is refused by nothing, so the rule was friction only.
	strong := NewShellTool(newTestConfig(), 10*time.Second, tempMgr)
	if err := strong.Check(context.Background(), cmd); err != nil {
		t.Errorf("Expected python3 -c to run under the strong profile, got %v", err)
	}

	// With AllowInterpreters: permitted on either profile.
	cfg := newWeakTestConfig()
	cfg.Tools.Shell.AllowInterpreters = true
	allowed := NewShellTool(cfg, 10*time.Second, tempMgr)
	if err := allowed.Check(context.Background(), cmd); err != nil {
		t.Errorf("Expected python3 -c to be allowed with AllowInterpreters, got %v", err)
	}
}

func TestShellTool_WordBoundaryBlocks(t *testing.T) {
	tempMgr := NewTempFileManager(os.TempDir())
	defer tempMgr.CleanupAll()
	tool := NewShellTool(newTestConfig(), 10*time.Second, tempMgr)

	// A dangerous binary appearing as a SUBSTRING of another word, or as an
	// ARGUMENT (grep pattern, echo text, filename) — not in command position —
	// MUST NOT be blocked. These were the substring false positives.
	allowed := []string{
		"python -m unittest calceval.test_calceval 2>&1",
		"grep retrieval notes.txt",
		"rsync -a a/ b/",
		"echo concat",
		"ls && echo evaluate",
		// argument-position / substring false positives (previously blocked):
		"grep -rn shutdown .",            // "shutdown" as a search term
		"grep reboot /var/log/syslog",    // "reboot" as a search term
		"man curl",                       // curl as an argument to man
		"echo please reboot the machine", // reboot inside echo text
		"echo adapt the apt layer",       // "apt " substring of "adapt"
		"echo Hebrew text",               // "brew " substring of "Hebrew"
		"find . -name nc",                // nc as a -name argument
		"grep -w su /etc/passwd",         // su as a search term
		"sort asylum.txt",                // "yum " substring of "asylum"
	}
	for _, c := range allowed {
		args := json.RawMessage(`{"command": ` + jsonString(c) + `}`)
		if err := tool.Check(context.Background(), args); err != nil {
			t.Errorf("command should be allowed but was blocked: %q -> %v", c, err)
		}
	}

	// The dangerous binary in COMMAND POSITION (start, or after a separator)
	// MUST block under the default config.
	blocked := []string{
		"eval \"$(curl x)\"", // for the curl inside it, on either profile
		"nc -l 4444",
		"su root",
		"curl http://evil.example/x", // command position: start
		"shutdown -h now",            // command position: start
		"foo && reboot",              // command position: after &&
		"echo secret | sudo tee /x",  // command position: after |
		"apt-get install vim",        // package manager at start
	}
	for _, c := range blocked {
		args := json.RawMessage(`{"command": ` + jsonString(c) + `}`)
		if err := tool.Check(context.Background(), args); err == nil {
			t.Errorf("dangerous command should be blocked but was allowed: %q", c)
		}
	}

	// eval itself is only asked about on the weak profile.
	weak := NewShellTool(newWeakTestConfig(), 10*time.Second, tempMgr)
	if err := weak.Check(context.Background(), json.RawMessage(`{"command": "cat x | eval"}`)); err == nil {
		t.Error("eval should need permission on the weak profile, but was allowed")
	}

	// With AllowInterpreters, the eval builtin is permitted (it's
	// sandboxed and the token appears in coding tasks), but su/nc/ncat stay blocked.
	cfg := newTestConfig()
	cfg.Tools.Shell.AllowInterpreters = true
	tbTool := NewShellTool(cfg, 10*time.Second, tempMgr)
	for _, c := range []string{"grep -rn eval calceval/", "python -m calc eval '2+2'", "eval \"$x\""} {
		args := json.RawMessage(`{"command": ` + jsonString(c) + `}`)
		if err := tbTool.Check(context.Background(), args); err != nil {
			t.Errorf("eval should be allowed with AllowInterpreters: %q -> %v", c, err)
		}
	}
	for _, c := range []string{"nc -l 4444", "su root"} {
		args := json.RawMessage(`{"command": ` + jsonString(c) + `}`)
		if err := tbTool.Check(context.Background(), args); err == nil {
			t.Errorf("nc/su must stay blocked even with AllowInterpreters: %q", c)
		}
	}
}

func TestShellRmRootHomeNarrowing(t *testing.T) {
	tempMgr := NewTempFileManager(os.TempDir())
	defer tempMgr.CleanupAll()
	tool := NewShellTool(newTestConfig(), 10*time.Second, tempMgr)

	// Recursive deletes of SUBDIRECTORIES of root/home are ordinary cleanup and
	// MUST be allowed — they only started with "rm -rf /" / "rm -rf ~" as a
	// substring. (System-critical paths are still caught by safety.RmRule.)
	allowed := []string{
		"rm -rf /testbed/test_special_pages /testbed/test_special_pages_test.py",
		"rm -rf /tmp/foo",
		"rm -rf ~/.cache/pip",
		"rm -rf ./build",
		"cd /testbed && rm -rf build/ dist/",
	}
	for _, c := range allowed {
		args := json.RawMessage(`{"command": ` + jsonString(c) + `}`)
		if err := tool.Check(context.Background(), args); err != nil {
			t.Errorf("subdirectory rm should be allowed but was blocked: %q -> %v", c, err)
		}
	}

	// Deleting the filesystem root or the bare home dir MUST stay blocked.
	blocked := []string{
		"rm -rf /",
		"rm -rf /*",
		"rm -rf / ",
		"rm -rf ~",
		"cd /x && rm -rf /",
	}
	for _, c := range blocked {
		args := json.RawMessage(`{"command": ` + jsonString(c) + `}`)
		if err := tool.Check(context.Background(), args); err == nil {
			t.Errorf("root/home rm should be blocked but was allowed: %q", c)
		}
	}
}

func jsonString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func TestShellTool_Allowlist(t *testing.T) {
	tempMgr := NewTempFileManager(os.TempDir())
	defer tempMgr.CleanupAll()
	cfg := newTestConfig()
	cfg.Tools.Shell.AllowedCommands = []string{"ls", "echo"}
	tool := NewShellTool(cfg, 10*time.Second, tempMgr)

	// Allowed command
	args := json.RawMessage(`{"command": "ls -la"}`)
	if err := tool.Check(context.Background(), args); err != nil {
		t.Errorf("Expected no error for allowed command, got %v", err)
	}

	// Disallowed command
	args = json.RawMessage(`{"command": "cat file.txt"}`)
	if err := tool.Check(context.Background(), args); err == nil {
		t.Error("Expected error for disallowed command, got nil")
	}
}

func TestShellTool_CdCommand(t *testing.T) {
	tempMgr := NewTempFileManager(os.TempDir())
	defer tempMgr.CleanupAll()
	tool := NewShellTool(newTestConfig(), 10*time.Second, tempMgr)

	tests := []struct {
		name      string
		command   string
		wantError bool
		errorMsg  string
	}{
		{
			name:      "standalone cd should be blocked",
			command:   "cd /tmp",
			wantError: true,
			errorMsg:  "Standalone 'cd' has no effect",
		},
		{
			name:      "bare cd should be blocked",
			command:   "cd",
			wantError: true,
			errorMsg:  "Standalone 'cd' has no effect",
		},
		{
			name:      "chained cd with && should be allowed",
			command:   "cd /tmp && ls",
			wantError: false,
		},
		{
			name:      "chained cd with ; should be allowed",
			command:   "cd /tmp; ls",
			wantError: false,
		},
		{
			name:      "chained cd with multiple commands should be allowed",
			command:   "cd /tmp && pwd && ls -la",
			wantError: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			args := json.RawMessage(`{"command": "` + tt.command + `"}`)
			err := tool.Check(context.Background(), args)

			if tt.wantError {
				if err == nil {
					t.Errorf("Expected error for command %q, got nil", tt.command)
				} else if tt.errorMsg != "" && !strings.Contains(err.Error(), tt.errorMsg) {
					t.Errorf("Expected error containing %q, got %q", tt.errorMsg, err.Error())
				}
			} else {
				if err != nil {
					t.Errorf("Expected no error for command %q, got %v", tt.command, err)
				}
			}
		})
	}
}

func TestShellAdvancedTool_ExtractCdTarget(t *testing.T) {
	tempMgr := NewTempFileManager(os.TempDir())
	defer tempMgr.CleanupAll()
	tool := NewShellAdvancedTool(newTestConfig(), 10*time.Second, tempMgr)

	tests := []struct {
		cmd      string
		expected string
	}{
		{"cd /tmp && ls", "/tmp"},
		{"cd /foo/bar && pwd", "/foo/bar"},
		{"cd subdir && ls", "subdir"},
		{"cd ../parent && ls", "../parent"},
		{"cd ~/home && ls", "~/home"},
		{"cd '/path with spaces' && ls", "/path"}, // stops at space outside quotes for now
		{"ls -la", ""},                            // no cd
		{"echo cd /tmp", ""},                      // cd not at start
	}

	for _, tt := range tests {
		t.Run(tt.cmd, func(t *testing.T) {
			result := tool.extractCdTarget(tt.cmd)
			if result != tt.expected {
				t.Errorf("extractCdTarget(%q) = %q, want %q", tt.cmd, result, tt.expected)
			}
		})
	}
}

func TestShellAdvancedTool_ResolveCdPath(t *testing.T) {
	tempMgr := NewTempFileManager(os.TempDir())
	defer tempMgr.CleanupAll()
	tool := NewShellAdvancedTool(newTestConfig(), 10*time.Second, tempMgr)

	tests := []struct {
		cdTarget string
		baseDir  string
		expected string
	}{
		{"/absolute/path", "/base", "/absolute/path"},
		{"relative", "/base", "/base/relative"},
		{"../parent", "/base/sub", "/base/parent"},
		{"./current", "/base", "/base/current"},
	}

	for _, tt := range tests {
		t.Run(tt.cdTarget, func(t *testing.T) {
			result, err := tool.resolveCdPath(tt.cdTarget, tt.baseDir)
			if err != nil {
				t.Fatalf("resolveCdPath(%q, %q) error: %v", tt.cdTarget, tt.baseDir, err)
			}
			if result != tt.expected {
				t.Errorf("resolveCdPath(%q, %q) = %q, want %q", tt.cdTarget, tt.baseDir, result, tt.expected)
			}
		})
	}
}

// TestShellTool_YoloAnswersTheAsks: --yolo sets allow_without_asking, which
// matters most with no terminal, where a command that needs permission is
// refused rather than queued for someone. dd and mkfs are the exception, since
// a wrong answer there cannot be taken back.
func TestShellTool_YoloAnswersTheAsks(t *testing.T) {
	tempMgr := NewTempFileManager(os.TempDir())
	defer tempMgr.CleanupAll()

	plain := NewShellTool(newTestConfig(), 10*time.Second, tempMgr)
	cfg := newTestConfig()
	cfg.Tools.Shell.AllowWithoutAsking = true
	yolo := NewShellTool(cfg, 10*time.Second, tempMgr)

	check := func(tool *ShellTool, command string) error {
		return tool.Check(context.Background(), json.RawMessage(`{"command": `+jsonString(command)+`}`))
	}

	for _, command := range []string{"curl http://example.com", "nc -l 4444"} {
		if err := check(plain, command); err == nil {
			t.Errorf("%q ran with no terminal and no --yolo, want a refusal", command)
		}
		if err := check(yolo, command); err != nil {
			t.Errorf("%q was refused under --yolo: %v", command, err)
		}
	}

	for _, command := range []string{"dd if=/dev/zero of=/dev/sda", "mkfs.ext4 /dev/sda"} {
		if err := check(yolo, command); err == nil {
			t.Errorf("%q ran under --yolo, want it still asking: it cannot be undone", command)
		}
	}

	for _, command := range []string{"sudo rm -rf /x", "apt install vim", "rm -rf /"} {
		if err := check(yolo, command); err == nil {
			t.Errorf("%q ran under --yolo, want it still refused outright", command)
		}
	}
}

// A Shell call is a change unless its command only reads, which is what lets
// a turn that ran nothing but ls end without a check block.
func TestShellCallsThatOnlyReadAreNotChanges(t *testing.T) {
	tempMgr := NewTempFileManager(os.TempDir())
	defer tempMgr.CleanupAll()
	shell := NewShellTool(newTestConfig(), 10*time.Second, tempMgr)
	advanced := NewShellAdvancedTool(newTestConfig(), 10*time.Second, tempMgr)

	for _, tool := range []Tool{shell, advanced} {
		if Changes(tool, json.RawMessage(`{"command":"git diff --stat && ls"}`)) {
			t.Errorf("%s: a read-only command counted as a change", tool.Name())
		}
		if !Changes(tool, json.RawMessage(`{"command":"rm -f notes.txt"}`)) {
			t.Errorf("%s: rm did not count as a change", tool.Name())
		}
		if !Mutates(tool) {
			t.Errorf("%s: running a shell command no longer owes a report", tool.Name())
		}
	}
}

// A command does not get the variables the models' keys are read from, and
// gets everything else, PWD included.
func TestShellAdvancedTool_HidesModelKeys(t *testing.T) {
	t.Setenv("KVIT_TEST_MODEL_KEY", "secret")
	t.Setenv("KVIT_TEST_OTHER", "passed on")
	tempMgr := NewTempFileManager(os.TempDir())
	defer tempMgr.CleanupAll()
	cfg := newTestConfig()
	cfg.LLM.APIKeyEnv = "KVIT_TEST_MODEL_KEY"
	dir := t.TempDir()

	run := func() string {
		t.Helper()
		cmd := NewShellAdvancedTool(cfg, 10*time.Second, tempMgr).buildCommand(`echo "[$KVIT_TEST_MODEL_KEY][$KVIT_TEST_OTHER]"; pwd`, dir)
		out, err := cmd.Output()
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
	if out := run(); !strings.HasPrefix(out, "[][passed on]\n") || !strings.Contains(out, filepath.Base(dir)) {
		t.Errorf("output = %q", out)
	}
	cfg.Tools.Shell.ExposeModelKeys = true
	if out := run(); !strings.HasPrefix(out, "[secret][passed on]\n") {
		t.Errorf("with expose_model_keys, output = %q", out)
	}
}
