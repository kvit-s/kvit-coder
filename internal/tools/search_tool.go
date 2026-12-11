package tools

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"

	"github.com/kvit-s/kvit-coder/internal/config"
)

// searchBackend represents the available search command
type searchBackend int

const (
	backendRipgrep searchBackend = iota
	backendGrep
	backendGo
	backendNone
)

var (
	detectedBackend     searchBackend
	backendDetectedOnce sync.Once
)

// detectSearchBackend checks which search command is available.
// Order is rg, then grep (unix) or the pure-Go fallback, then pure Go: rg
// works on Windows when installed, neither shell fallback does, so on
// Windows the WalkDir fallback outranks grep and removes the 2>/dev/null|xargs
// quoting surface where quoting differs most. Pure Go is always available,
// so backendNone is only a zero value, never returned.
func detectSearchBackend() searchBackend {
	backendDetectedOnce.Do(func() {
		// Try ripgrep first
		if _, err := exec.LookPath("rg"); err == nil {
			detectedBackend = backendRipgrep
			return
		}
		if runtime.GOOS == "windows" {
			detectedBackend = backendGo
			return
		}
		// Fall back to grep
		if _, err := exec.LookPath("grep"); err == nil {
			detectedBackend = backendGrep
			return
		}
		detectedBackend = backendGo
	})
	return detectedBackend
}

// IsRipgrepAvailable returns true if ripgrep (rg) is available on the system
func IsRipgrepAvailable() bool {
	return detectSearchBackend() == backendRipgrep
}

// SearchTool searches for code patterns and returns snippets with line numbers
type SearchTool struct {
	config        *config.Config
	workspaceRoot string
	tempFileMgr   *TempFileManager
	// toolCtx carries the subagent-child mark for the path-prompt deny.
	toolCtx *ToolContext
}

func NewSearchTool(cfg *config.Config, tempFileMgr *TempFileManager) *SearchTool {
	// Trigger backend detection at initialization
	detectSearchBackend()
	return &SearchTool{
		config:        cfg,
		workspaceRoot: cfg.Workspace.Root,
		tempFileMgr:   tempFileMgr,
	}
}

// ParallelSafe says Search can run alongside other reads in a Batch.
func (t *SearchTool) ParallelSafe() bool { return true }

func (t *SearchTool) Name() string {
	return "Search"
}

func (t *SearchTool) Description() string {
	return "Search for code patterns and return snippets with line numbers. Results can be directly used with edit. Use before editing to find exact locations."
}

func (t *SearchTool) Check(ctx context.Context, args json.RawMessage) error {
	return nil
}

// SetToolContext gives the tool the context it needs to deny prompts inside
// a subagent child.
func (t *SearchTool) SetToolContext(toolCtx *ToolContext) { t.toolCtx = toolCtx }

func (t *SearchTool) JSONSchema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"pattern": map[string]any{
				"type":        "string",
				"description": "Text or regex pattern to search for",
			},
			"path": map[string]any{
				"type":        "string",
				"description": "Path to search in (default: workspace root)",
			},
			"file_pattern": map[string]any{
				"type":        "string",
				"description": "File glob pattern, e.g., '*.py', '*.go'",
			},
			"context_lines": map[string]any{
				"type":        "integer",
				"description": "Lines of context around match (default: 3)",
			},
		},
		"required": []string{"pattern"},
	}
}

func (t *SearchTool) PromptCategory() string     { return "filesystem" }
func (t *SearchTool) PromptOrder() int           { return 5 } // Before read
func (t *SearchTool) PromptTemplateName() string { return "search" }
func (t *SearchTool) PromptSection() string {
	return `### Search - Find Code Patterns

**Usage:** ` + "`" + `Search {"pattern": "<text or regex>"}` + "`" + `

Examples:
- ` + "`" + `Search {"pattern": "class AuthForm", "file_pattern": "*.py"}` + "`" + `
- ` + "`" + `Search {"pattern": "def authenticate", "path": "src/"}` + "`" + `
- ` + "`" + `Search {"pattern": "func.*Handler", "file_pattern": "*.go"}` + "`" + `

**Parameters:**
- ` + "`pattern`" + ` (required): Text or regex to search for
- ` + "`path`" + ` (optional): Directory to search in (default: workspace root)
- ` + "`file_pattern`" + ` (optional): File glob, e.g., "*.py", "*.go"
- ` + "`context_lines`" + ` (optional): Lines of context around match (default: 3)`
}

// searchMatch represents a single search match with context
type searchMatch struct {
	File    string   `json:"file"`
	Line    int      `json:"line"`
	Match   string   `json:"match"`
	Snippet string   `json:"snippet"`
	Before  []string `json:"context_before,omitempty"`
	After   []string `json:"context_after,omitempty"`
}

func (t *SearchTool) Call(ctx context.Context, args json.RawMessage) (any, error) {
	var params struct {
		Pattern      string `json:"pattern"`
		Path         string `json:"path"`
		FilePattern  string `json:"file_pattern"`
		ContextLines int    `json:"context_lines"`
	}
	if err := json.Unmarshal(args, &params); err != nil {
		return nil, err
	}

	if params.Pattern == "" {
		return map[string]any{
			"success": false,
			"error":   "missing_pattern",
			"message": "Pattern is required",
		}, nil
	}

	if params.ContextLines == 0 {
		params.ContextLines = 3
	}

	searchPath := t.workspaceRoot
	if params.Path != "" {
		// Check path permissions (for denied_paths)
		result, err := t.config.CheckPathPermission(params.Path, config.AccessRead)
		if err != nil && result == config.PermissionDenied {
			return map[string]any{
				"success": false,
				"error":   "access_denied",
				"message": fmt.Sprintf("Access denied: %v", err),
			}, nil
		}

		// Normalize and validate path using shared utility
		fullPath, outside, err := NormalizeAndValidatePath(t.workspaceRoot, params.Path)
		if err != nil {
			return map[string]any{
				"success": false,
				"error":   "invalid_path",
				"message": fmt.Sprintf("Invalid path: %v", err),
			}, nil
		}

		// For outside-workspace paths, use CheckPathSafety which respects path_safety_mode.
		// A subagent child has no one to answer a prompt: fail closed first.
		if outside {
			if err := subagentPathPromptDeny(t.toolCtx, t.config, "search", params.Path); err != nil {
				return nil, err
			}
			if err := t.config.CheckPathSafety("search", params.Path); err != nil {
				return map[string]any{
					"success": false,
					"error":   "path_outside_workspace",
					"message": err.Error(),
				}, nil
			}
		}
		searchPath = fullPath
	}

	backend := detectSearchBackend()

	var matches []searchMatch
	if backend == backendGo {
		// Pure-Go WalkDir fallback: no external tool, no shell quoting.
		var err error
		matches, err = t.searchWithGo(ctx, params.Pattern, searchPath, params.FilePattern, params.ContextLines)
		if err != nil {
			return nil, fmt.Errorf("search failed: %w", err)
		}
	} else {
		if backend == backendNone {
			return map[string]any{
				"success": false,
				"error":   "no_search_command",
				"message": "Neither 'rg' (ripgrep) nor 'grep' found in PATH. Please install one of them.",
			}, nil
		}

		var output []byte
		var err error

		if backend == backendRipgrep {
			output, err = t.searchWithRipgrep(ctx, params.Pattern, searchPath, params.FilePattern, params.ContextLines)
		} else {
			output, err = t.searchWithGrep(ctx, params.Pattern, searchPath, params.FilePattern, params.ContextLines)
		}

		// Both rg and grep exit with 1 if no matches found, which is not an error
		if err != nil {
			if exitErr, ok := err.(*exec.ExitError); ok {
				if exitErr.ExitCode() == 1 {
					// No matches found
					return map[string]any{
						"success":       true,
						"matches":       []searchMatch{},
						"total_matches": 0,
						"message":       "No matches found",
					}, nil
				}
				// Exit 2+ means the search itself failed (e.g. bad regex,
				// unreadable path). cmd.Output captures stderr into
				// ExitError.Stderr, so surface it: a bare "exit status 2"
				// tells the model nothing actionable.
				if stderr := strings.TrimSpace(string(exitErr.Stderr)); stderr != "" {
					return nil, fmt.Errorf("search failed: %w: %s", err, stderr)
				}
			}
			return nil, fmt.Errorf("search failed: %w", err)
		}

		// Parse output (format is the same for both rg and grep with our options)
		matches = parseSearchOutput(string(output), params.ContextLines)

		// The tool printed lines but none could be read as a match. Saying
		// "No matches found" here would tell the model something false, so
		// say what came back instead.
		if len(matches) == 0 {
			if first := firstOutputLine(output); first != "" {
				name := "grep"
				if backend == backendRipgrep {
					name = "rg"
				}
				return nil, fmt.Errorf("search failed: %s printed output that kvit-coder could not read as matches; first line: %q", name, first)
			}
		}
	}
	totalMatches := len(matches)

	// Get thresholds from config (with defaults)
	maxSnippet := t.config.Tools.Search.MaxSnippetResults
	if maxSnippet == 0 {
		maxSnippet = 20
	}
	maxCompact := t.config.Tools.Search.MaxCompactResults
	if maxCompact == 0 {
		maxCompact = 100
	}

	result := map[string]any{
		"success":       true,
		"total_matches": totalMatches,
	}

	if totalMatches == 0 {
		result["matches"] = []searchMatch{}
		result["message"] = "No matches found"
		return result, nil
	}

	// Helper to generate read hint
	readHint := func(file string, line int) string {
		startLine := line - params.ContextLines
		if startLine < 1 {
			startLine = 1
		}
		if t.config.Tools.Read.Enabled {
			// Quote the path as JSON: a Windows path's backslashes written
			// bare would make the example call invalid JSON.
			quoted, _ := json.Marshal(file)
			return fmt.Sprintf("Read {\"path\": %s, \"start\": %d, \"limit\": 20}", quoted, startLine)
		}
		return fmt.Sprintf("Shell {\"command\": \"cat -n %s | head -%d\"}", file, startLine+20)
	}

	// Tiered output based on match count
	if totalMatches <= maxSnippet {
		// Tier 1: Full snippets
		result["matches"] = matches
		first := matches[0]
		result["hint"] = "To read more context: " + readHint(first.File, first.Line)
	} else if totalMatches <= maxCompact {
		// Tier 2: Compact format (file:line:match trimmed)
		compact := make([]map[string]any, len(matches))
		for i, m := range matches {
			match := m.Match
			if len(match) > 50 {
				match = match[:50] + "..."
			}
			compact[i] = map[string]any{
				"file":  m.File,
				"line":  m.Line,
				"match": match,
			}
		}
		result["matches"] = compact
		result["format"] = "compact"
		result["message"] = fmt.Sprintf("Showing %d matches in compact format.", totalMatches)
		first := matches[0]
		result["hint"] = "To read match context: " + readHint(first.File, first.Line)
	} else {
		// Tier 3: Too many matches - save to temp file within workspace (if available)
		showFirst := 10
		showLast := 10
		trimMatch := func(s string) string {
			if len(s) > 50 {
				return s[:50] + "..."
			}
			return s
		}

		var preview []map[string]any
		for i := 0; i < showFirst && i < len(matches); i++ {
			m := matches[i]
			preview = append(preview, map[string]any{"file": m.File, "line": m.Line, "match": trimMatch(m.Match)})
		}

		result["matches_preview"] = preview
		result["format"] = "truncated"
		result["message"] = fmt.Sprintf("Too many matches (%d). First %d shown.", totalMatches, showFirst)

		// Add last few matches
		if len(matches) > showFirst+showLast {
			var lastPreview []map[string]any
			for i := len(matches) - showLast; i < len(matches); i++ {
				m := matches[i]
				lastPreview = append(lastPreview, map[string]any{"file": m.File, "line": m.Line, "match": trimMatch(m.Match)})
			}
			result["matches_last"] = lastPreview
		}

		// Try to save to temp file if TempFileManager is available
		if t.tempFileMgr != nil {
			tempFile, err := t.tempFileMgr.CreateTempFile()
			if err == nil {
				defer tempFile.Close()
				// Write all matches to temp file
				for _, m := range matches {
					fmt.Fprintf(tempFile, "%s:%d: %s\n", m.File, m.Line, m.Match)
				}
				result["results_file"] = tempFile.Name()
				if t.config.Tools.Read.Enabled {
					quoted, _ := json.Marshal(tempFile.Name())
					result["hint"] = fmt.Sprintf("Full results: Read {\"path\": %s}", quoted)
				} else {
					result["hint"] = fmt.Sprintf("Full results: %s", tempFile.Name())
				}
			}
		}

		// Hints for reading match context
		first := matches[0]
		result["hint_context"] = "To read match context: " + readHint(first.File, first.Line)
	}

	return result, nil
}

// searchWithRipgrep executes search using ripgrep.
//
// --null ends each file name with a zero byte instead of ':' or '-', because
// the parser cannot tell a separator from a colon or dash inside the path: on
// Windows every absolute path has one after the drive letter
// (C:\work\notes.md:2:text), so splitting at colons dropped every match and
// Search answered "No matches found". --no-config keeps a user's ripgreprc
// from changing the output format the parser depends on.
func (t *SearchTool) searchWithRipgrep(ctx context.Context, pattern, searchPath, filePattern string, contextLines int) ([]byte, error) {
	cmdArgs := []string{
		"--no-config",                     // ignore RIPGREP_CONFIG_PATH: the format below is fixed
		"-n",                              // line numbers
		fmt.Sprintf("-C%d", contextLines), // context
		"--no-heading",                    // each line is its own result
		"--with-filename",                 // include filename
		"--null",                          // zero byte after the file name (see above)
	}

	if filePattern != "" {
		cmdArgs = append(cmdArgs, "-g", filePattern)
	}

	cmdArgs = append(cmdArgs, "--", pattern, searchPath)

	cmd := exec.CommandContext(ctx, "rg", cmdArgs...)
	return cmd.Output()
}

// searchWithGrep executes search using grep (with find for file patterns).
// Grep runs with -E (extended regex) so its dialect matches ripgrep and what
// the model writes: '|' is alternation and '\(' is a literal paren. Without
// -E, grep defaults to BRE where it is the other way round: '|' is literal
// and '\(' opens a group, so a pattern like `Open\(` fails with
// "Unmatched ( or \(" (exit status 2) instead of matching.
func (t *SearchTool) searchWithGrep(ctx context.Context, pattern, searchPath, filePattern string, contextLines int) ([]byte, error) {
	// Directories to exclude from search
	excludeDirs := []string{".git", "node_modules", "__pycache__", ".venv", "venv", ".tox", ".mypy_cache"}

	// For grep, we need to use find + grep for file patterns, or grep -r directly
	if filePattern != "" {
		// Build exclusion part for find
		var excludeParts []string
		for _, dir := range excludeDirs {
			excludeParts = append(excludeParts, fmt.Sprintf("-name %q -prune -o", dir))
		}
		excludeStr := strings.Join(excludeParts, " ")

		// Build find | xargs grep command. -print0/-0 pass file names with
		// spaces intact; -Z ends each file name in the output with a zero
		// byte, as --null does for ripgrep.
		findCmd := fmt.Sprintf("find %q %s -type f -name %q -print0 2>/dev/null | xargs -0 grep -E -n -H -Z -C%d -e %q 2>/dev/null || true",
			searchPath, excludeStr, filePattern, contextLines, pattern)

		cmd := exec.CommandContext(ctx, "sh", "-c", findCmd)
		return cmd.Output()
	}

	// Build exclusion arguments for grep
	var excludeArgs []string
	for _, dir := range excludeDirs {
		excludeArgs = append(excludeArgs, fmt.Sprintf("--exclude-dir=%s", dir))
	}

	// Simple recursive grep
	cmdArgs := []string{
		"-E",                              // extended regex: same dialect as rg
		"-r",                              // recursive
		"-n",                              // line numbers
		"-H",                              // include filename
		"-Z",                              // zero byte after the file name, as rg --null
		fmt.Sprintf("-C%d", contextLines), // context
	}
	cmdArgs = append(cmdArgs, excludeArgs...)
	cmdArgs = append(cmdArgs, "-e", pattern, searchPath)

	cmd := exec.CommandContext(ctx, "grep", cmdArgs...)
	return cmd.Output()
}

// firstOutputLine returns the first non-blank line of a search tool's output
// other than the "--" group separator, cut to 200 bytes, for an error message.
func firstOutputLine(output []byte) string {
	for _, line := range strings.Split(string(output), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || line == "--" {
			continue
		}
		if len(line) > 200 {
			line = line[:200]
		}
		return line
	}
	return ""
}

// parseSearchLine splits one line of `rg --null` or `grep -Z` output. The
// file name ends at the first zero byte; then come the line number and ':'
// for a matching line or '-' for a context line, then the line's text. ok is
// false for anything else: the "--" between groups, or a message such as
// grep's "Binary file x matches".
func parseSearchLine(line string) (file string, lineNum int, content string, isMatch, ok bool) {
	nul := strings.IndexByte(line, 0)
	if nul < 0 {
		return "", 0, "", false, false
	}
	file, rest := line[:nul], line[nul+1:]
	digits := 0
	for digits < len(rest) && rest[digits] >= '0' && rest[digits] <= '9' {
		digits++
	}
	if digits == 0 || digits == len(rest) {
		return "", 0, "", false, false
	}
	n, err := strconv.Atoi(rest[:digits])
	if err != nil || n == 0 {
		return "", 0, "", false, false
	}
	switch rest[digits] {
	case ':':
		isMatch = true
	case '-':
		isMatch = false
	default:
		return "", 0, "", false, false
	}
	return file, n, rest[digits+1:], isMatch, true
}

// parseSearchOutput parses `rg --null` / `grep -Z` output with context; both
// produce the same format with the options searchWithRipgrep and
// searchWithGrep pass.
func parseSearchOutput(output string, contextLines int) []searchMatch {
	var matches []searchMatch
	var currentMatch *searchMatch
	var contextBuffer []string
	var afterCount int

	scanner := bufio.NewScanner(strings.NewReader(output))
	// A minified file can put a whole bundle on one line; the default 64 KB
	// limit would stop the scan there and drop every later match.
	scanner.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	for scanner.Scan() {
		line := scanner.Text()

		file, lineNum, content, isMatch, ok := parseSearchLine(line)

		// Skip separator lines (--)
		if line == "--" {
			if currentMatch != nil {
				matches = append(matches, *currentMatch)
				currentMatch = nil
			}
			contextBuffer = nil
			afterCount = 0
			continue
		}

		if !ok {
			continue // Couldn't parse line
		}

		if isMatch {
			// This is an actual match
			if currentMatch != nil {
				matches = append(matches, *currentMatch)
			}

			currentMatch = &searchMatch{
				File:   file,
				Line:   lineNum,
				Match:  content,
				Before: contextBuffer,
			}
			contextBuffer = nil
			afterCount = 0
		} else if currentMatch != nil {
			// This is a context line after match
			currentMatch.After = append(currentMatch.After, content)
			afterCount++
			if afterCount >= contextLines {
				matches = append(matches, *currentMatch)
				currentMatch = nil
				afterCount = 0
			}
		} else {
			// Context line before match
			contextBuffer = append(contextBuffer, content)
			if len(contextBuffer) > contextLines {
				contextBuffer = contextBuffer[1:]
			}
		}
	}

	// Don't forget the last match
	if currentMatch != nil {
		matches = append(matches, *currentMatch)
	}

	// Build snippets
	for i := range matches {
		m := &matches[i]
		var snippetLines []string
		startLine := m.Line - len(m.Before)
		for j, line := range m.Before {
			snippetLines = append(snippetLines, fmt.Sprintf("%4d│%s", startLine+j, line))
		}
		snippetLines = append(snippetLines, fmt.Sprintf("%4d│%s", m.Line, m.Match))
		for j, line := range m.After {
			snippetLines = append(snippetLines, fmt.Sprintf("%4d│%s", m.Line+j+1, line))
		}
		m.Snippet = strings.Join(snippetLines, "\n")
	}

	return matches
}
