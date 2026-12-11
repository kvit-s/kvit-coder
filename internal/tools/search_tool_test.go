package tools

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// The grep fallback must speak the same regex dialect as ripgrep (extended
// regex: '|' is alternation, '\(' is a literal paren). Without -E, grep
// defaults to BRE where it is reversed, so a model-written pattern like
// `Open\(` fails with "Unmatched ( or \(" (exit status 2) instead of matching.
// Regression test for the Search failure on
// `FirstPrompt|Summary|Title|GenerateSessionName|Open\(|NewManager`.
func TestSearchWithGrepUsesExtendedRegex(t *testing.T) {
	if _, err := exec.LookPath("grep"); err != nil {
		t.Skip("grep not available")
	}
	dir := t.TempDir()
	content := "package main\n\nfunc FirstPrompt() {}\nfunc Open(name string) {}\nvar NewManager = 1\n"
	target := filepath.Join(dir, "main.go")
	if err := os.WriteFile(target, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}

	cfg := newTestConfig()
	cfg.Workspace.Root = dir
	tool := NewSearchTool(cfg, nil)
	ctx := context.Background()

	// The exact shape of the reported failure: alternation plus an escaped
	// paren. Under BRE this exits 2 with "Unmatched ( or \("; under -E it
	// matches.
	out, err := tool.searchWithGrep(ctx, `FirstPrompt|Summary|Title|GenerateSessionName|Open\(|NewManager`, target, "", 0)
	if err != nil {
		t.Fatalf("searchWithGrep returned error (was exit status 2 under BRE): %v", err)
	}
	if !strings.Contains(string(out), "FirstPrompt") {
		t.Errorf("expected match for FirstPrompt, got:\n%s", out)
	}
	if !strings.Contains(string(out), "Open(") {
		t.Errorf("expected match for literal Open(, got:\n%s", out)
	}

	// Bare alternation must act as OR, not as a literal pipe.
	out, err = tool.searchWithGrep(ctx, "FirstPrompt|NewManager", target, "", 0)
	if err != nil {
		t.Fatalf("alternation search returned error: %v", err)
	}
	if !strings.Contains(string(out), "FirstPrompt") || !strings.Contains(string(out), "NewManager") {
		t.Errorf("expected both alternation branches to match, got:\n%s", out)
	}
}

// End to end through Call with the reported arguments: whatever backend is
// active (rg where installed, grep otherwise), the pattern must not fail
// with "exit status 2".
func TestSearchCallWithFunctionCallPattern(t *testing.T) {
	if _, err := exec.LookPath("grep"); err != nil {
		t.Skip("grep not available")
	}
	if _, err := exec.LookPath("rg"); err != nil && detectSearchBackend() == backendNone {
		t.Skip("no search backend available")
	}
	dir := t.TempDir()
	content := "package main\n\nfunc FirstPrompt() {}\nfunc Open(name string) {}\nvar NewManager = 1\n"
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte(content), 0644); err != nil {
		t.Fatal(err)
	}

	cfg := newTestConfig()
	cfg.Workspace.Root = dir
	tool := NewSearchTool(cfg, nil)

	args, _ := json.Marshal(map[string]any{
		"pattern":       `FirstPrompt|Summary|Title|GenerateSessionName|Open\(|NewManager`,
		"path":          filepath.Join(dir, "main.go"),
		"context_lines": 1,
	})
	res, err := tool.Call(context.Background(), args)
	if err != nil {
		t.Fatalf("Call returned error (was 'search failed: exit status 2' under BRE): %v", err)
	}
	m, ok := res.(map[string]any)
	if !ok {
		t.Fatalf("unexpected result type %T", res)
	}
	if m["success"] != true {
		t.Fatalf("expected success, got: %v", res)
	}
	if n, ok := m["total_matches"].(int); !ok || n == 0 {
		t.Errorf("expected matches, got: %v", res)
	}
}

// On Windows every absolute path has a colon after the drive letter, so
// splitting a line at its first two colons read "C" as the file and
// "\Users\..." as the line number, and every match was dropped: Search
// answered "No matches found" whenever ripgrep was installed. The file name
// now ends at a zero byte (rg --null, grep -Z). The lines below are the
// shape ripgrep printed on Windows, with that byte.
func TestParseSearchOutputWindowsPaths(t *testing.T) {
	out := "C:\\Users\\sk\\work\\notes.md\x001-Quarterly report\n" +
		"C:\\Users\\sk\\work\\notes.md\x002:revenue grew.\n" +
		"C:\\Users\\sk\\work\\notes.md\x003-costs: flat\n"
	got := parseSearchOutput(out, 1)
	if len(got) != 1 {
		t.Fatalf("want 1 match, got %d: %+v", len(got), got)
	}
	m := got[0]
	if m.File != `C:\Users\sk\work\notes.md` || m.Line != 2 || m.Match != "revenue grew." {
		t.Errorf("wrong match: %+v", m)
	}
	if len(m.Before) != 1 || m.Before[0] != "Quarterly report" {
		t.Errorf("context before: %q", m.Before)
	}
	if len(m.After) != 1 || m.After[0] != "costs: flat" {
		t.Errorf("context after: %q", m.After)
	}
}

// Dashes and colons in a path, and colons or digits in a line's text, must
// not move where the file name or the line number is read from.
func TestParseSearchOutputSeparatorsInPathAndText(t *testing.T) {
	out := "/home/x/kvit-coder/my-dir/a-b.txt\x001-alpha\n" +
		"/home/x/kvit-coder/my-dir/a-b.txt\x002:revenue grew.\n" +
		"/home/x/kvit-coder/my-dir/a-b.txt\x003-x:12:y\n" +
		"--\n" +
		"/home/x/kvit-coder/c:d.txt\x007:12-34: revenue\n" +
		"Binary file /home/x/blob matches\n"
	got := parseSearchOutput(out, 1)
	if len(got) != 2 {
		t.Fatalf("want 2 matches, got %d: %+v", len(got), got)
	}
	if got[0].File != "/home/x/kvit-coder/my-dir/a-b.txt" || got[0].Line != 2 {
		t.Errorf("first match: %+v", got[0])
	}
	if len(got[0].Before) != 1 || got[0].Before[0] != "alpha" {
		t.Errorf("context before from a path with dashes was dropped: %q", got[0].Before)
	}
	if len(got[0].After) != 1 || got[0].After[0] != "x:12:y" {
		t.Errorf("context line with colons in its text was misread: %q", got[0].After)
	}
	if got[1].File != "/home/x/kvit-coder/c:d.txt" || got[1].Line != 7 || got[1].Match != "12-34: revenue" {
		t.Errorf("second match: %+v", got[1])
	}
}

// Each external backend, run for real, must produce output the parser reads:
// matches found, context kept, in a directory whose name has a dash.
func TestSearchBackendsOutputIsParsed(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "my-dir")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	content := "alpha\nrevenue grew.\nbeta: x: y\n"
	if err := os.WriteFile(filepath.Join(dir, "a-b.txt"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	tool := NewSearchTool(newTestConfig(), nil)
	ctx := context.Background()

	type run struct {
		name string
		bin  string
		fn   func() ([]byte, error)
	}
	runs := []run{
		{"rg", "rg", func() ([]byte, error) { return tool.searchWithRipgrep(ctx, "revenue", dir, "", 1) }},
		{"rg with file pattern", "rg", func() ([]byte, error) { return tool.searchWithRipgrep(ctx, "revenue", dir, "*.txt", 1) }},
		{"grep", "grep", func() ([]byte, error) { return tool.searchWithGrep(ctx, "revenue", dir, "", 1) }},
		{"find and grep", "grep", func() ([]byte, error) { return tool.searchWithGrep(ctx, "revenue", dir, "*.txt", 1) }},
	}
	for _, r := range runs {
		t.Run(r.name, func(t *testing.T) {
			if _, err := exec.LookPath(r.bin); err != nil {
				t.Skipf("%s not available", r.bin)
			}
			if r.bin == "grep" && runtime.GOOS == "windows" {
				t.Skip("the grep backend is not used on Windows")
			}
			out, err := r.fn()
			if err != nil {
				t.Fatalf("search: %v", err)
			}
			got := parseSearchOutput(string(out), 1)
			if len(got) != 1 {
				t.Fatalf("want 1 match, got %d from output %q", len(got), out)
			}
			m := got[0]
			if filepath.Base(m.File) != "a-b.txt" || m.Line != 2 || m.Match != "revenue grew." {
				t.Errorf("wrong match: %+v", m)
			}
			if len(m.Before) != 1 || m.Before[0] != "alpha" || len(m.After) != 1 || m.After[0] != "beta: x: y" {
				t.Errorf("context lost: before %q after %q", m.Before, m.After)
			}
		})
	}
}

// The example Read call in a result must be valid JSON for a Windows path.
func TestSearchHintQuotesPath(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "n.txt"), []byte("revenue\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := newTestConfig()
	cfg.Workspace.Root = dir
	cfg.Tools.Read.Enabled = true
	tool := NewSearchTool(cfg, nil)
	args, _ := json.Marshal(map[string]any{"pattern": "revenue"})
	res, err := tool.Call(context.Background(), args)
	if err != nil {
		t.Fatal(err)
	}
	m := res.(map[string]any)
	if n, _ := m["total_matches"].(int); n != 1 {
		t.Fatalf("want 1 match, got %v", res)
	}
	hint, _ := m["hint"].(string)
	call := hint[strings.Index(hint, "{"):]
	var parsed struct {
		Path string `json:"path"`
	}
	if err := json.Unmarshal([]byte(call), &parsed); err != nil {
		t.Fatalf("hint's example call is not valid JSON: %q: %v", call, err)
	}
	if filepath.Base(parsed.Path) != "n.txt" {
		t.Errorf("hint path %q", parsed.Path)
	}
}
