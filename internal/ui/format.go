package ui

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/kvit-s/kvit-coder/internal/llm"
)

// MakePrompt creates a colored prompt with white text on gray background
func MakePrompt(text string) string {
	// ANSI codes for white on gray background
	colorStart := "\033[97;100m"
	colorEnd := "\033[0m"
	return colorStart + text + colorEnd
}

// FormatToolArgs formats tool arguments for compact display.
// Keys are sorted so the terminal line is deterministic.
func FormatToolArgs(args map[string]any) string {
	if len(args) == 0 {
		return ""
	}

	keys := make([]string, 0, len(args))
	for key := range args {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	var parts []string
	for _, key := range keys {
		val := args[key]
		var valStr string
		switch v := val.(type) {
		case string:
			// Truncate long strings
			if len(v) > 50 {
				valStr = fmt.Sprintf("%q", v[:47]+"...")
			} else {
				valStr = fmt.Sprintf("%q", v)
			}
		case float64, int, bool:
			valStr = fmt.Sprintf("%v", v)
		default:
			// For complex types, use JSON
			jsonBytes, _ := json.Marshal(v)
			valStr = string(jsonBytes)
		}
		parts = append(parts, fmt.Sprintf("%s=%s", key, valStr))
	}
	return strings.Join(parts, ", ")
}

// FormatShellDisplay renders shell command and working directory relative to workspace.
func FormatShellDisplay(cmd, workingDir, workspaceRoot string) string {
	display := cmd

	root := workspaceRoot
	if root == "" {
		if cwd, err := os.Getwd(); err == nil {
			root = cwd
		}
	}
	root = filepath.Clean(root)

	resolvedDir := root
	if workingDir != "" {
		wd := workingDir
		if strings.HasPrefix(wd, "~/") {
			if home, err := os.UserHomeDir(); err == nil {
				wd = filepath.Join(home, wd[2:])
			}
		}
		if filepath.IsAbs(wd) {
			resolvedDir = wd
		} else {
			resolvedDir = filepath.Join(root, wd)
		}
		resolvedDir = filepath.Clean(resolvedDir)
	}

	if rel, err := filepath.Rel(root, resolvedDir); err == nil && rel != "." && !strings.HasPrefix(rel, "..") {
		return fmt.Sprintf("%s@%s", display, rel)
	}

	if resolvedDir != "" && resolvedDir != root {
		return fmt.Sprintf("%s@%s", display, resolvedDir)
	}

	return display
}

// FormatDuration formats a duration in a human-readable way, omitting zero values
func FormatDuration(d time.Duration) string {
	hours := int(d.Hours())
	minutes := int(d.Minutes()) % 60
	seconds := int(d.Seconds()) % 60

	var parts []string
	if hours > 0 {
		parts = append(parts, fmt.Sprintf("%dh", hours))
	}
	if minutes > 0 {
		parts = append(parts, fmt.Sprintf("%dm", minutes))
	}
	if seconds > 0 || len(parts) == 0 {
		parts = append(parts, fmt.Sprintf("%ds", seconds))
	}
	return strings.Join(parts, " ")
}

// ShortenBlockMessage creates a user-friendly short summary of a block message.
// The full message (with diff) is still sent to the LLM.
func ShortenBlockMessage(blockMsg string) string {
	// Extract file path from "pending edit on 'PATH'"
	// Format: "BLOCKED: Your X call was blocked due to a pending edit on 'PATH'."
	if idx := strings.Index(blockMsg, "pending edit on '"); idx != -1 {
		start := idx + len("pending edit on '")
		if end := strings.Index(blockMsg[start:], "'"); end != -1 {
			path := blockMsg[start : start+end]
			return fmt.Sprintf("BLOCKED: pending edit on '%s'", path)
		}
	}
	// Fallback: just return first line
	if idx := strings.Index(blockMsg, "\n"); idx != -1 {
		return blockMsg[:idx]
	}
	return blockMsg
}

// FormatTokens renders a token count on a k/M scale: "8.4k", "128k", "1.0M".
// The M scale starts just under a million so 999999 rounds to "1.0M" rather
// than an unreadable "1000k".
func FormatTokens(n int) string {
	switch {
	case n >= 995000:
		return fmt.Sprintf("%.1fM", float64(n)/1000000)
	case n >= 100000:
		return fmt.Sprintf("%.0fk", float64(n)/1000)
	case n >= 1000:
		return fmt.Sprintf("%.1fk", float64(n)/1000)
	default:
		return fmt.Sprintf("%d", n)
	}
}

// FormatContextUsed reports how much of the window a turn's peak context
// reached, e.g. "8.4k / 1.0M (1%)". The used count and the window share the
// same k/M scale (FormatTokens), and the share rounds the way
// FormatContextStr rounds it. No configured window (window <= 0) leaves the
// bare used count, mirroring how the per-step status drops the percent.
func FormatContextUsed(used, window int) string {
	count := FormatTokens(used)
	if window <= 0 {
		return count
	}
	pct := 100 * float64(used) / float64(window)
	return fmt.Sprintf("%s / %s (%.0f%%)", count, FormatTokens(window), pct)
}

// FormatPlanUsage is a subscription plan's limits on one line, e.g.
// "5-hour 37% (resets 08:08) · weekly 1% (resets Mon 19:00) · monthly 21%
// (resets 25 Oct)", with a window that refuses requests as "5-hour used up";
// "" for no windows. A reset is shown in now's time zone: the time alone when
// it is today, the weekday and time within the week, the date after that.
func FormatPlanUsage(windows []llm.PlanWindow, now time.Time) string {
	parts := make([]string, 0, len(windows))
	for _, w := range windows {
		part := planWindowLabel(w.Name)
		switch {
		case w.Status == "rejected":
			part += " used up"
		case w.Used != nil:
			part += fmt.Sprintf(" %.0f%%", 100**w.Used)
		}
		if !w.ResetsAt.IsZero() {
			part += " (resets " + formatReset(w.ResetsAt, now) + ")"
		}
		parts = append(parts, part)
	}
	return strings.Join(parts, " · ")
}

// FormatTurnCost is what a turn cost on one line: its price at the models' API
// rates and what was charged for it, e.g. "$0.0123 at API prices, $0 charged
// (Go plan)", or "$0.0123 charged (balance)" when the two are the same. "" when
// neither is known.
func FormatTurnCost(c *llm.TurnCost) string {
	if c == nil {
		return ""
	}
	var parts []string
	same := c.APIUSD != nil && c.ChargedUSD != nil && *c.APIUSD == *c.ChargedUSD
	if c.APIUSD != nil && !same {
		parts = append(parts, formatDollars(*c.APIUSD)+" at API prices")
	}
	if c.ChargedUSD != nil {
		parts = append(parts, formatDollars(*c.ChargedUSD)+" charged")
	}
	if len(parts) == 0 {
		return ""
	}
	line := strings.Join(parts, ", ")
	if source := billingLabel(c.BillingSource); source != "" {
		line += " (" + source + ")"
	}
	return line
}

func billingLabel(source string) string {
	switch source {
	case "go":
		return "Go plan"
	case "go-plus":
		return "Go Plus plan"
	case "free":
		return "free model"
	case "byok":
		return "your own provider key"
	case llm.MixedBilling:
		return "paid for in more than one way"
	}
	return source
}

// formatDollars shows an amount to the cent from ten cents up, and to a
// hundredth of one below that, where most turns are.
func formatDollars(amount float64) string {
	switch {
	case amount <= 0:
		return "$0"
	case amount < 0.0001:
		return "under $0.0001"
	case amount < 0.1:
		return fmt.Sprintf("$%.4f", amount)
	}
	return fmt.Sprintf("$%.2f", amount)
}

func planWindowLabel(name string) string {
	switch name {
	case "five_hour":
		return "5-hour"
	case "seven_day":
		return "weekly"
	}
	return strings.ReplaceAll(name, "_", " ")
}

func formatReset(at, now time.Time) string {
	at = at.In(now.Location())
	switch {
	case at.Year() == now.Year() && at.YearDay() == now.YearDay():
		return at.Format("15:04")
	case at.Sub(now) < 6*24*time.Hour:
		return at.Format("Mon 15:04")
	}
	return at.Format("2 Jan")
}

// FormatContextStr formats context usage for display.
// It shows what is used and the share of the window in use, e.g. "8.4k 1%":
// the raw count on its own never said whether anything needed doing about it.
func FormatContextStr(totalTokens, contextLimit int) string {
	return FormatContextStrWithProcs(totalTokens, contextLimit, 0)
}

// FormatContextStrWithProcs adds the background-process count to the context
// status: "8.4k 1% ★2" when running > 0, the plain base otherwise. Only
// running processes count — finished ones already surface through the inbox —
// and zero keeps the header exactly as before. It counts every running
// process; use FormatContextStrWithProcs2 to split ephemeral from persistent.
func FormatContextStrWithProcs(totalTokens, contextLimit, running int) string {
	return FormatContextStrWithProcs2(totalTokens, contextLimit, running, 0)
}

// FormatContextStrWithProcs2 splits the count: blue "★N" for ephemeral
// processes (die at turn end), red "★N!" for persistent ones (survive, need
// stopping). Either zero hides its star; both zero keep the header exactly
// as before.
func FormatContextStrWithProcs2(totalTokens, contextLimit, ephemeral, persistent int) string {
	var base string
	if totalTokens <= 0 {
		if contextLimit > 0 {
			base = "0k 0%"
		} else {
			base = "0k"
		}
	} else {
		tokensK := float64(totalTokens) / 1000.0
		tokensStr := fmt.Sprintf("%.1fk", tokensK)
		if contextLimit > 0 {
			percent := 100 * float64(totalTokens) / float64(contextLimit)
			base = fmt.Sprintf("%s %.0f%%", tokensStr, percent)
		} else {
			base = tokensStr
		}
	}
	if ephemeral < 0 {
		ephemeral = 0
	}
	if persistent < 0 {
		persistent = 0
	}
	switch {
	case ephemeral > 0 && persistent > 0:
		return fmt.Sprintf("%s ★%d ★%d!", base, ephemeral, persistent)
	case ephemeral > 0:
		return fmt.Sprintf("%s ★%d", base, ephemeral)
	case persistent > 0:
		return fmt.Sprintf("%s ★%d!", base, persistent)
	}
	return base
}

// SingleLine collapses a message to one display line: newlines, carriage
// returns and tabs become spaces, runs of whitespace fold to one, and the
// result is trimmed and truncated to maxChars (with an ellipsis) when maxChars
// is positive.
func SingleLine(s string, maxChars int) string {
	s = strings.ReplaceAll(s, "\r\n", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\t", " ")
	fields := strings.Fields(s)
	if len(fields) == 0 {
		return ""
	}
	s = strings.Join(fields, " ")
	if maxChars > 0 && len(s) > maxChars {
		if maxChars <= 1 {
			return "…"
		}
		// Truncate on a byte boundary that keeps the string valid UTF-8.
		cut := maxChars - 1
		for cut > 0 && !isUTF8Boundary(s[cut]) {
			cut--
		}
		s = s[:cut] + "…"
	}
	return s
}

func isUTF8Boundary(b byte) bool {
	// Continuation bytes have the form 10xxxxxx.
	return b&0xC0 != 0x80
}
